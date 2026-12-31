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

struct ThreadCOMGuard {
    bool inited = false;
    ThreadCOMGuard() {
        HRESULT hr = CoInitializeEx(nullptr, COINIT_MULTITHREADED);
        inited = SUCCEEDED(hr);
    }
    ~ThreadCOMGuard() {
        if (inited) {
            CoUninitialize();
        }
    }
};

static void EnsureThreadCOM() {
    thread_local ThreadCOMGuard guard;
    (void)guard;
}

struct CaptureCtx {
    ScreenCapturer capturer;
    MFH264Encoder encoder;
    std::mutex mu;
    std::atomic<bool> force_idr{true};
    std::atomic<int32_t> fps{60};
    std::atomic<int32_t> bitrate_kbps{4000};
    std::atomic<int32_t> office_mode{1};
    int32_t monitor_index = 0;
    int32_t req_width = 0;
    int32_t req_height = 0;
    int32_t req_codec = PLUME_CODEC_H264;
    std::chrono::steady_clock::time_point start_time;
    std::chrono::steady_clock::time_point last_encode_time;
    std::vector<uint8_t> encoded;
};

static std::string BuildEncoderLabel(const ScreenCapturer& cap, const MFH264Encoder& enc) {
    std::string label = enc.EncoderName();
    if (cap.UsingGDI()) {
        label += " [GDI]";
    } else if (cap.UsingVideoProcessor()) {
        label += " [DXGI+VP]";
    } else {
        label += " [DXGI]";
    }
    if (label.size() > 63) {
        label.resize(63);
    }
    return label;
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

    if (!ctx->encoder.Init(ctx->capturer.Width(), ctx->capturer.Height(), ctx->fps.load(), ctx->bitrate_kbps.load(), ctx->req_codec)) {
        ctx->capturer.Shutdown();
        delete ctx;
        return nullptr;
    }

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

    const bool office = (ctx->office_mode.load() != 0);
    const bool want_idr = ctx->force_idr.exchange(false);
    const int target_fps = std::max(1, ctx->fps.load());
    const int64_t frame_dur_ms = std::max<int64_t>(1, 1000 / target_fps);

    int cap_timeout = std::max(1, timeout_ms);
    if (!office) {
        cap_timeout = std::min(cap_timeout, static_cast<int>(frame_dur_ms));
    }

    bool need_first = !ctx->capturer.HasFrame();
    int cap_ret = ctx->capturer.Capture(cap_timeout, need_first || want_idr);
    if (cap_ret < 0) {
        if (want_idr) ctx->force_idr.store(true);
        return -1;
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
    bool ok = ctx->encoder.EncodeNV12(
        ctx->capturer.NV12Data(),
        ctx->capturer.NV12Size(),
        pts_100ns,
        dur_100ns,
        want_idr,
        ctx->encoded,
        key);

    if (!ok) {
        if (want_idr) ctx->force_idr.store(true);
        return 0; // MFT may buffer initial frame before emitting output
    }

    ctx->last_encode_time = now;
    if (static_cast<int32_t>(ctx->encoded.size()) > max_len) {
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
    std::lock_guard<std::mutex> lock(ctx->mu);
    ctx->encoder.RequestIDR();
    return 0;
}

PLUME_API int32_t CaptureUpdateConfig(void* raw_ctx, const CaptureConfig* cfg) {
    if (!raw_ctx || !cfg) return -1;
    EnsureThreadCOM();
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    if (cfg->fps > 0) {
        ctx->fps.store(std::max(1, cfg->fps));
    }
    if (cfg->bitrate_kbps > 0) {
        ctx->bitrate_kbps.store(std::max(300, cfg->bitrate_kbps));
    }
    ctx->office_mode.store(cfg->office_mode ? 1 : 0);

    std::lock_guard<std::mutex> lock(ctx->mu);

    int32_t new_mon = std::max(0, cfg->monitor_index);
    int32_t new_w = std::max(0, cfg->width);
    int32_t new_h = std::max(0, cfg->height);
    int32_t new_codec = (cfg->codec == PLUME_CODEC_H265) ? PLUME_CODEC_H265 : PLUME_CODEC_H264;
    bool display_changed = (new_mon != ctx->monitor_index) || (new_w != ctx->req_width) || (new_h != ctx->req_height);
    bool codec_changed = (new_codec != ctx->req_codec);

    if (display_changed) {
        int old_w = ctx->capturer.Width();
        int old_h = ctx->capturer.Height();
        int old_mon = ctx->monitor_index;
        int old_rw = ctx->req_width;
        int old_rh = ctx->req_height;

        if (!ctx->capturer.Init(new_mon, new_w, new_h)) {
            // Try restoring previous display configuration on failure.
            ctx->capturer.Init(old_mon, old_rw, old_rh);
            return -1;
        }
        ctx->monitor_index = ctx->capturer.MonitorIndex();
        ctx->req_width = new_w;
        ctx->req_height = new_h;

        if (ctx->capturer.Width() != old_w || ctx->capturer.Height() != old_h || codec_changed) {
            if (!ctx->encoder.Init(ctx->capturer.Width(), ctx->capturer.Height(), ctx->fps.load(), ctx->bitrate_kbps.load(), new_codec)) {
                return -2;
            }
            ctx->req_codec = new_codec;
        }
        ctx->force_idr.store(true);
        ctx->encoder.RequestIDR();
    } else if (codec_changed) {
        if (!ctx->encoder.Init(ctx->capturer.Width(), ctx->capturer.Height(), ctx->fps.load(), ctx->bitrate_kbps.load(), new_codec)) {
            return -2;
        }
        ctx->req_codec = new_codec;
        ctx->force_idr.store(true);
        ctx->encoder.RequestIDR();
    } else {
        ctx->encoder.SetFPS(ctx->fps.load());
        ctx->encoder.SetBitrate(ctx->bitrate_kbps.load());
    }
    return 0;
}

PLUME_API int32_t CaptureGetInfo(void* raw_ctx, CaptureInfo* out_info) {
    if (!raw_ctx || !out_info) return -1;
    auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
    std::lock_guard<std::mutex> lock(ctx->mu);
    std::memset(out_info, 0, sizeof(*out_info));
    out_info->width = ctx->capturer.Width();
    out_info->height = ctx->capturer.Height();
    out_info->src_width = ctx->capturer.SrcWidth();
    out_info->src_height = ctx->capturer.SrcHeight();
    out_info->monitor_index = ctx->capturer.MonitorIndex();
    out_info->monitor_left = ctx->capturer.MonitorLeft();
    out_info->monitor_top = ctx->capturer.MonitorTop();
    out_info->monitor_count = static_cast<int32_t>(ctx->capturer.Monitors().size());
    out_info->codec = ctx->encoder.ActiveCodec();
    std::string label = BuildEncoderLabel(ctx->capturer, ctx->encoder);
    std::memcpy(out_info->encoder_name, label.data(), label.size());
    return 0;
}

PLUME_API int32_t CaptureGetMonitors(void* raw_ctx, MonitorInfo* out_list, int32_t max_count) {
    EnsureThreadCOM();
    std::vector<MonitorEntry> list;
    if (raw_ctx) {
        auto* ctx = static_cast<CaptureCtx*>(raw_ctx);
        std::lock_guard<std::mutex> lock(ctx->mu);
        list = ctx->capturer.Monitors();
    } else {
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
    auto* ctx = static_cast<AudioCtx*>(raw_ctx);
    {
        std::lock_guard<std::mutex> lock(ctx->mu);
        ctx->capturer.Shutdown();
    }
    delete ctx;
}

}
