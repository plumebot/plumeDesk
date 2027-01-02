#include "capture_api.h"
#include "audio_wasapi.h"
#include "dxgi_capture.h"
#include "mf_encoder.h"
#include <objbase.h>
#include <algorithm>
#include <atomic>
#include <chrono>
#include <cstring>
#include <mutex>
#include <string>
#include <vector>

static inline void EnsureThreadCOM() {
    thread_local bool com_inited = false;
    if (!com_inited) {
        HRESULT hr = CoInitializeEx(nullptr, COINIT_MULTITHREADED);
        if (hr == S_OK || hr == S_FALSE || hr == RPC_E_CHANGED_MODE) {
            com_inited = true;
        }
    }
}

struct CaptureCtx {
    ScreenCapturer capturer;
    MFH264Encoder encoder;
    std::mutex mu;
    std::mutex info_mu;
    std::atomic<uint64_t> info_seq{0};
    CaptureInfo cached_info{};
    std::vector<MonitorEntry> cached_monitors;
    std::atomic<bool> force_idr{true};
    std::atomic<bool> bitrate_dirty{false};
    std::atomic<int32_t> fps{60};
    std::atomic<int32_t> bitrate_kbps{4000};
    std::atomic<int32_t> office_mode{1};
    std::atomic<int64_t> last_capture_us{0};
    std::atomic<int64_t> last_encode_us{0};
    int32_t monitor_index = 0;
    int32_t req_width = 0;
    int32_t req_height = 0;
    int32_t req_codec = PLUME_CODEC_H264;
    bool zero_copy_disabled = false;
    std::chrono::steady_clock::time_point start_time;
    std::chrono::steady_clock::time_point last_encode_time;
    std::vector<uint8_t> encoded;
};

static std::string BuildEncoderLabel(const ScreenCapturer& cap, const MFH264Encoder& enc) {
    std::string suffix;
    if (cap.UsingGDI()) {
        suffix = " [GDI]";
    } else if (cap.UsingVideoProcessor() && enc.UsingZeroCopy()) {
        suffix = " [DXGI+VP+ZC]";
    } else if (cap.UsingVideoProcessor()) {
        suffix = " [DXGI+VP]";
    } else {
        suffix = " [DXGI]";
    }
    std::string name = enc.EncoderName();
    constexpr size_t kMaxLabel = 63;
    if (name.size() + suffix.size() > kMaxLabel) {
        size_t keep = (kMaxLabel > suffix.size()) ? (kMaxLabel - suffix.size()) : 0;
        name.resize(keep);
    }
    return name + suffix;
}

static bool InitEncoderForCapturer(CaptureCtx* ctx, int32_t fps, int32_t bitrate_kbps, int32_t codec) {
    ID3D11Device* d3d_dev = (!ctx->zero_copy_disabled && ctx->capturer.CanZeroCopy())
                                ? ctx->capturer.D3D11Device()
                                : nullptr;
    if (!ctx->encoder.Init(ctx->capturer.Width(), ctx->capturer.Height(), fps, bitrate_kbps, codec, d3d_dev)) {
        ctx->capturer.SetZeroCopyMode(false);
        return false;
    }
    ctx->capturer.SetZeroCopyMode(ctx->encoder.UsingZeroCopy());
    ctx->req_codec = ctx->encoder.ActiveCodec();
    return true;
}

static void RefreshCachedInfo(CaptureCtx* ctx) {
    CaptureInfo info{};
    info.width = ctx->capturer.Width();
    info.height = ctx->capturer.Height();
    info.src_width = ctx->capturer.DesktopWidth();
    info.src_height = ctx->capturer.DesktopHeight();
    info.monitor_index = ctx->capturer.MonitorIndex();
    info.monitor_left = ctx->capturer.MonitorLeft();
    info.monitor_top = ctx->capturer.MonitorTop();
    info.monitor_count = static_cast<int32_t>(ctx->capturer.Monitors().size());
    info.codec = ctx->encoder.ActiveCodec();
    std::string label = BuildEncoderLabel(ctx->capturer, ctx->encoder);
    std::memcpy(info.encoder_name, label.data(), label.size());
    auto mons = ctx->capturer.Monitors();

    std::lock_guard<std::mutex> ilock(ctx->info_mu);
    ctx->cached_info = info;
    ctx->cached_monitors = std::move(mons);
    ctx->info_seq.fetch_add(1, std::memory_order_release);
}

extern "C" {

PLUME_API void* CaptureCreate(const CaptureConfig* cfg) {
    EnsureThreadCOM();
    auto* ctx = new CaptureCtx();

    if (cfg) {
        ctx->fps.store(std::max(1, cfg->fps > 0 ? cfg->fps : 60));
        ctx->bitrate_kbps.store(std::max(300, cfg->bitrate_kbps > 0 ? cfg->bitrate_kbps : 4000));
        ctx->office_mode.store(cfg->office_mode ? 1 : 0);
        ctx->monitor_index = std::max(0, cfg->monitor_index);
        ctx->req_width = std::max(0, cfg->width);
        ctx->req_height = std::max(0, cfg->height);
        ctx->req_codec = (cfg->codec == PLUME_CODEC_H265) ? PLUME_CODEC_H265 : PLUME_CODEC_H264;
    }

    if (!ctx->capturer.Init(ctx->monitor_index, ctx->req_width, ctx->req_height)) {
        delete ctx;
        return nullptr;
    }
    ctx->monitor_index = ctx->capturer.MonitorIndex();

    if (!InitEncoderForCapturer(ctx, ctx->fps.load(), ctx->bitrate_kbps.load(), ctx->req_codec)) {
        ctx->capturer.Shutdown();
        delete ctx;
        return nullptr;
    }
    RefreshCachedInfo(ctx);

    ctx->start_time = std::chrono::steady_clock::now();
    ctx->last_encode_time = ctx->start_time - std::chrono::seconds(1);
    ctx->force_idr.store(true);
    return ctx;
}

PLUME_API int32_t CaptureNextFrame(void* raw_ctx, uint8_t* out_buf, int32_t max_len, int32_t* is_keyframe, int32_t timeout_ms) {
    if (!raw_ctx || !out_buf || max_len <= 0) return -1;
    EnsureThreadCOM();
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);

    std::lock_guard<std::mutex> lock(ctx->mu);

    if (ctx->bitrate_dirty.exchange(false, std::memory_order_acq_rel)) {
        ctx->encoder.SetBitrate(ctx->bitrate_kbps.load(std::memory_order_acquire));
    }

    const bool office = (ctx->office_mode.load() != 0);
    bool want_idr = ctx->force_idr.exchange(false);
    const int target_fps = std::max(1, ctx->fps.load());
    const int64_t frame_dur_ms = std::max<int64_t>(1, 1000 / target_fps);

    int cap_timeout = std::max(1, timeout_ms);
    if (!office) {
        cap_timeout = std::min(cap_timeout, static_cast<int>(frame_dur_ms));
    }

    bool need_first = !ctx->capturer.HasFrame();
    auto cap_t0 = std::chrono::steady_clock::now();
    int cap_ret = ctx->capturer.Capture(cap_timeout, need_first || want_idr);
    auto cap_t1 = std::chrono::steady_clock::now();
    ctx->last_capture_us.store(
        std::chrono::duration_cast<std::chrono::microseconds>(cap_t1 - cap_t0).count(),
        std::memory_order_release);
    if (cap_ret < 0) {
        if (want_idr) ctx->force_idr.store(true);
        return -1;
    }

    const bool size_mismatch = ctx->capturer.Width() > 0 && ctx->capturer.Height() > 0 &&
                               (ctx->capturer.Width() != ctx->encoder.Width() ||
                                ctx->capturer.Height() != ctx->encoder.Height());
    const bool zc_lost = ctx->encoder.UsingZeroCopy() && ctx->capturer.UsingGDI();
    const bool zc_recovered = !ctx->zero_copy_disabled && !ctx->encoder.UsingZeroCopy() && ctx->capturer.CanZeroCopy();

    if (size_mismatch || zc_lost || zc_recovered) {
        if (!InitEncoderForCapturer(ctx, target_fps, ctx->bitrate_kbps.load(), ctx->req_codec)) {
            if (want_idr) ctx->force_idr.store(true);
            return -1;
        }
        RefreshCachedInfo(ctx);
        want_idr = true;
    } else {
        std::string cur_label = BuildEncoderLabel(ctx->capturer, ctx->encoder);
        bool meta_changed = false;
        {
            std::lock_guard<std::mutex> ilock(ctx->info_mu);
            meta_changed =
                ctx->cached_info.src_width != ctx->capturer.DesktopWidth() ||
                ctx->cached_info.src_height != ctx->capturer.DesktopHeight() ||
                ctx->cached_info.monitor_left != ctx->capturer.MonitorLeft() ||
                ctx->cached_info.monitor_top != ctx->capturer.MonitorTop() ||
                ctx->cached_info.monitor_count != static_cast<int32_t>(ctx->capturer.Monitors().size()) ||
                cur_label != ctx->cached_info.encoder_name;
        }
        if (meta_changed) {
            RefreshCachedInfo(ctx);
        }
    }

    bool should_encode = false;
    if (cap_ret > 0) {
        should_encode = true;
    } else if (ctx->capturer.HasFrame() && (want_idr || !office)) {
        should_encode = true;
    }

    if (!should_encode || !ctx->capturer.HasFrame()) {
        if (want_idr) ctx->force_idr.store(true);
        return 0;
    }

    auto now = std::chrono::steady_clock::now();
    int64_t pts_100ns = std::chrono::duration_cast<std::chrono::nanoseconds>(now - ctx->start_time).count() / 100;
    int64_t dur_100ns = 10000000LL / target_fps;

    bool key = false;
    bool ok = false;
    auto enc_t0 = std::chrono::steady_clock::now();
    if (ctx->encoder.UsingZeroCopy() && ctx->capturer.HasGPUFrame()) {
        bool input_error = false;
        ok = ctx->encoder.EncodeD3D11(
            ctx->capturer.LastGPUTexture(),
            pts_100ns,
            dur_100ns,
            want_idr,
            ctx->encoded,
            key,
            input_error);
        if (!ok && input_error) {
            // Runtime D3D11 zero-copy failure: fall back permanently (until display re-init) to CPU NV12.
            ctx->zero_copy_disabled = true;
            ctx->capturer.SetZeroCopyMode(false);
            bool have_cpu = ctx->capturer.ReadbackLastGPUTextureToNV12();
            if (!InitEncoderForCapturer(ctx, target_fps, ctx->bitrate_kbps.load(), ctx->req_codec)) {
                if (want_idr) ctx->force_idr.store(true);
                return -1;
            }
            RefreshCachedInfo(ctx);
            want_idr = true;
            if (have_cpu) {
                ok = ctx->encoder.EncodeNV12(
                    ctx->capturer.NV12Data(),
                    ctx->capturer.NV12Size(),
                    pts_100ns,
                    dur_100ns,
                    true,
                    ctx->encoded,
                    key);
            }
        }
    } else {
        if (ctx->encoder.UsingZeroCopy()) {
            // No GPU texture available while encoder expects D3D11 input; switch to CPU mode.
            ctx->zero_copy_disabled = true;
            ctx->capturer.SetZeroCopyMode(false);
            if (!InitEncoderForCapturer(ctx, target_fps, ctx->bitrate_kbps.load(), ctx->req_codec)) {
                if (want_idr) ctx->force_idr.store(true);
                return -1;
            }
            RefreshCachedInfo(ctx);
            want_idr = true;
        }
        ok = ctx->encoder.EncodeNV12(
            ctx->capturer.NV12Data(),
            ctx->capturer.NV12Size(),
            pts_100ns,
            dur_100ns,
            want_idr,
            ctx->encoded,
            key);
    }

    auto enc_t1 = std::chrono::steady_clock::now();
    ctx->last_encode_us.store(
        std::chrono::duration_cast<std::chrono::microseconds>(enc_t1 - enc_t0).count(),
        std::memory_order_release);

    if (!ok) {
        if (want_idr) ctx->force_idr.store(true);
        return 0; // MFT may buffer initial frame before emitting output
    }

    ctx->last_encode_time = now;
    if (static_cast<int32_t>(ctx->encoded.size()) > max_len) {
        if (key || want_idr) ctx->force_idr.store(true);
        return -2;
    }

    std::memcpy(out_buf, ctx->encoded.data(), ctx->encoded.size());
    if (is_keyframe) *is_keyframe = key ? 1 : 0;
    return static_cast<int32_t>(ctx->encoded.size());
}

PLUME_API int32_t CaptureRequestIDR(void* raw_ctx) {
    if (!raw_ctx) return -1;
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    ctx->force_idr.store(true);
    return 0;
}

PLUME_API int32_t CaptureUpdateConfig(void* raw_ctx, const CaptureConfig* cfg) {
    if (!raw_ctx || !cfg) return -1;
    EnsureThreadCOM();
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    std::lock_guard<std::mutex> lock(ctx->mu);

    int32_t old_fps = ctx->fps.load();
    if (cfg->fps > 0) {
        ctx->fps.store(std::max(1, cfg->fps));
    }
    if (cfg->bitrate_kbps > 0) {
        ctx->bitrate_kbps.store(std::max(300, cfg->bitrate_kbps), std::memory_order_release);
        ctx->bitrate_dirty.store(false, std::memory_order_release);
    }
    ctx->office_mode.store(cfg->office_mode ? 1 : 0);

    int32_t new_mon = std::max(0, cfg->monitor_index);
    int32_t new_w = std::max(0, cfg->width);
    int32_t new_h = std::max(0, cfg->height);
    int32_t new_codec = (cfg->codec == PLUME_CODEC_H265) ? PLUME_CODEC_H265 : PLUME_CODEC_H264;
    bool display_changed = (new_mon != ctx->monitor_index) || (new_w != ctx->req_width) || (new_h != ctx->req_height);
    bool codec_changed = (new_codec != ctx->req_codec);

    if (!display_changed) {
        auto mons = ScreenCapturer::EnumerateMonitors();
        std::lock_guard<std::mutex> ilock(ctx->info_mu);
        if (static_cast<int32_t>(mons.size()) != ctx->cached_info.monitor_count) {
            display_changed = true;
        } else if (new_mon >= 0 && new_mon < static_cast<int32_t>(mons.size())) {
            const MonitorEntry& m = mons[new_mon];
            if (m.left != ctx->cached_info.monitor_left ||
                m.top != ctx->cached_info.monitor_top ||
                m.width != ctx->cached_info.src_width ||
                m.height != ctx->cached_info.src_height) {
                display_changed = true;
            }
        }
    }

    if (display_changed) {
        int old_w = ctx->capturer.Width();
        int old_h = ctx->capturer.Height();
        int old_mon = ctx->monitor_index;
        int old_rw = ctx->req_width;
        int old_rh = ctx->req_height;

        ctx->zero_copy_disabled = false;
        // Release zero-copy encoder before ScreenCapturer::Init destroys/recreates ID3D11Device.
        bool enc_was_shutdown = false;
        if (ctx->encoder.UsingZeroCopy()) {
            ctx->encoder.Shutdown();
            enc_was_shutdown = true;
        }

        if (!ctx->capturer.Init(new_mon, new_w, new_h)) {
            // Try restoring previous display configuration on failure.
            if (ctx->capturer.Init(old_mon, old_rw, old_rh)) {
                InitEncoderForCapturer(ctx, ctx->fps.load(), ctx->bitrate_kbps.load(), ctx->req_codec);
            }
            RefreshCachedInfo(ctx);
            return -1;
        }
        ctx->monitor_index = ctx->capturer.MonitorIndex();
        ctx->req_width = new_w;
        ctx->req_height = new_h;

        bool need_reinit = enc_was_shutdown ||
                           (ctx->capturer.Width() != old_w) ||
                           (ctx->capturer.Height() != old_h) ||
                           codec_changed ||
                           (ctx->encoder.Width() <= 0) ||
                           (ctx->capturer.CanZeroCopy() != ctx->encoder.UsingZeroCopy());
        if (need_reinit) {
            if (!InitEncoderForCapturer(ctx, ctx->fps.load(), ctx->bitrate_kbps.load(), new_codec)) {
                RefreshCachedInfo(ctx);
                return -2;
            }
        } else {
            ctx->encoder.SetFPS(ctx->fps.load());
            ctx->encoder.SetBitrate(ctx->bitrate_kbps.load());
        }
        ctx->force_idr.store(true);
        ctx->encoder.RequestIDR();
        RefreshCachedInfo(ctx);
    } else if (codec_changed) {
        if (!InitEncoderForCapturer(ctx, ctx->fps.load(), ctx->bitrate_kbps.load(), new_codec)) {
            RefreshCachedInfo(ctx);
            return -2;
        }
        ctx->force_idr.store(true);
        ctx->encoder.RequestIDR();
        RefreshCachedInfo(ctx);
    } else {
        if (ctx->fps.load() != old_fps) {
            ctx->encoder.SetFPS(ctx->fps.load());
        }
        ctx->encoder.SetBitrate(ctx->bitrate_kbps.load());
    }
    return 0;
}

PLUME_API int32_t CaptureSetBitrate(void* raw_ctx, int32_t bitrate_kbps) {
    if (!raw_ctx) return -1;
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    int32_t clamped = std::clamp(bitrate_kbps, 300, 200000);
    ctx->bitrate_kbps.store(clamped, std::memory_order_release);
    ctx->bitrate_dirty.store(true, std::memory_order_release);
    return 0;
}

PLUME_API int32_t CaptureGetInfo(void* raw_ctx, CaptureInfo* out_info) {
    if (!raw_ctx || !out_info) return -1;
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    std::lock_guard<std::mutex> ilock(ctx->info_mu);
    *out_info = ctx->cached_info;
    return 0;
}

PLUME_API uint64_t CaptureGetInfoSeq(void* raw_ctx) {
    if (!raw_ctx) return 0;
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    return ctx->info_seq.load(std::memory_order_acquire);
}

PLUME_API int32_t CaptureGetLastTimings(void* raw_ctx, int64_t* capture_us, int64_t* encode_us) {
    if (!raw_ctx) return -1;
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    if (capture_us) {
        *capture_us = ctx->last_capture_us.load(std::memory_order_acquire);
    }
    if (encode_us) {
        *encode_us = ctx->last_encode_us.load(std::memory_order_acquire);
    }
    return 0;
}

PLUME_API int32_t CaptureGetMonitors(void* raw_ctx, MonitorInfo* out_list, int32_t max_count) {
    std::vector<MonitorEntry> list;
    if (raw_ctx) {
        auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
        std::lock_guard<std::mutex> ilock(ctx->info_mu);
        list = ctx->cached_monitors;
    } else {
        EnsureThreadCOM();
        list = ScreenCapturer::EnumerateMonitors();
    }
    if (!out_list || max_count <= 0) {
        return static_cast<int32_t>(list.size());
    }
    int32_t n = std::min<int32_t>(static_cast<int32_t>(list.size()), max_count);
    for (int32_t i = 0; i < n; ++i) {
        std::memset(&out_list[i], 0, sizeof(MonitorInfo));
        out_list[i].index = list[i].index;
        out_list[i].left = list[i].left;
        out_list[i].top = list[i].top;
        out_list[i].width = list[i].width;
        out_list[i].height = list[i].height;
        out_list[i].is_primary = list[i].is_primary ? 1 : 0;
        size_t copy_len = std::min<size_t>(list[i].name.size(), sizeof(out_list[i].name) - 1);
        std::memcpy(out_list[i].name, list[i].name.data(), copy_len);
    }
    return n;
}

PLUME_API int32_t CaptureProbeCodec(int32_t codec) {
    EnsureThreadCOM();
    return MFH264Encoder::ProbeCodec(codec == PLUME_CODEC_H265 ? 1 : 0) ? 1 : 0;
}

PLUME_API void CaptureDestroy(void* raw_ctx) {
    if (!raw_ctx) return;
    EnsureThreadCOM();
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    {
        std::lock_guard<std::mutex> lock(ctx->mu);
        ctx->encoder.Shutdown();
        ctx->capturer.Shutdown();
    }
    delete ctx;
}

struct AudioCtx {
    AudioCapturer capturer;
    std::mutex mu;
};

PLUME_API void* AudioCreate(int32_t bitrate_bps) {
    EnsureThreadCOM();
    auto* ctx = new AudioCtx();
    if (!ctx->capturer.Init(bitrate_bps)) {
        delete ctx;
        return nullptr;
    }
    return ctx;
}

PLUME_API int32_t AudioNextPacket(void* raw_ctx, uint8_t* out_buf, int32_t max_len, int32_t* duration_ms, int32_t timeout_ms) {
    if (!raw_ctx || !out_buf || max_len <= 0) return -1;
    EnsureThreadCOM();
    auto* ctx = static_cast<AudioCtx*>(raw_ctx);
    std::lock_guard<std::mutex> lock(ctx->mu);
    int dur = 20;
    int r = ctx->capturer.NextPacket(out_buf, max_len, &dur, timeout_ms);
    if (duration_ms) *duration_ms = dur;
    return r;
}

PLUME_API int32_t AudioGetInfo(void* raw_ctx, AudioInfo* out_info) {
    if (!raw_ctx || !out_info) return -1;
    auto* ctx = static_cast<AudioCtx*>(raw_ctx);
    std::lock_guard<std::mutex> lock(ctx->mu);
    std::memset(out_info, 0, sizeof(*out_info));
    out_info->sample_rate = ctx->capturer.SampleRate();
    out_info->channels = ctx->capturer.Channels();
    out_info->bitrate_bps = ctx->capturer.BitrateBps();
    const std::string& name = ctx->capturer.DeviceName();
    size_t copy_len = std::min<size_t>(name.size(), sizeof(out_info->device_name) - 1);
    std::memcpy(out_info->device_name, name.data(), copy_len);
    return 0;
}

PLUME_API void AudioDestroy(void* raw_ctx) {
    if (!raw_ctx) return;
    EnsureThreadCOM();
    auto* ctx = static_cast<AudioCtx*>(raw_ctx);
    {
        std::lock_guard<std::mutex> lock(ctx->mu);
        ctx->capturer.Shutdown();
    }
    delete ctx;
}

}
