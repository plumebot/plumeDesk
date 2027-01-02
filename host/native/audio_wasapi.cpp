#include "audio_wasapi.h"

#include <windows.h>
#include <mmdeviceapi.h>
#include <audioclient.h>
#include <propidl.h>
#include <ks.h>
#include <ksmedia.h>

#include <algorithm>
#include <atomic>
#include <chrono>
#include <cmath>
#include <cstdio>
#include <cstring>

#ifdef PLUME_HAS_OPUS
#include <opus/opus.h>
#endif

// Explicit GUID definitions to avoid MinGW missing symbol issues.
static const CLSID kCLSID_MMDeviceEnumerator = {
    0xBCDE0395, 0xE52F, 0x467C, {0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}
};
static const IID kIID_IMMDeviceEnumerator = {
    0xA95664D2, 0x9614, 0x4F35, {0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}
};
static const IID kIID_IAudioClient = {
    0x1CB9AD4C, 0xDBFA, 0x4C32, {0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}
};
static const IID kIID_IAudioCaptureClient = {
    0xC8ADBD64, 0xE71E, 0x48A0, {0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}
};
static const GUID kSubTypeIEEEFloat = {
    0x00000003, 0x0000, 0x0010, {0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}
};
static const GUID kSubTypePCM = {
    0x00000001, 0x0000, 0x0010, {0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}
};
static const PROPERTYKEY kPKEY_Device_FriendlyName = {
    {0xa45c254e, 0xdf1c, 0x4efd, {0x80, 0x20, 0x67, 0xd1, 0x46, 0xa8, 0x50, 0xe0}},
    14
};

#ifndef AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM
#define AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM 0x80000000
#endif
#ifndef AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY
#define AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY 0x08000000
#endif

static constexpr int kTargetRate = 48000;
static constexpr int kTargetChannels = 2;
static constexpr int kFrameSamples = 960; // 20ms @ 48kHz
static constexpr size_t kFrameFloats = kFrameSamples * kTargetChannels;
static constexpr size_t kMaxFifoFloats = kFrameFloats * 5; // 100ms cap to keep latency low

static std::string WideToUTF8Audio(const WCHAR* ws) {
    if (!ws || !*ws) return "";
    int needed = WideCharToMultiByte(CP_UTF8, 0, ws, -1, nullptr, 0, nullptr, nullptr);
    if (needed <= 1) return "";
    std::string s(static_cast<size_t>(needed - 1), '\0');
    WideCharToMultiByte(CP_UTF8, 0, ws, -1, s.data(), needed, nullptr, nullptr);
    return s;
}

static bool ParseWaveFormat(const WAVEFORMATEX* fmt,
                            uint32_t& rate,
                            uint16_t& ch,
                            uint16_t& bits,
                            uint16_t& valid_bits,
                            uint16_t& block_align,
                            uint32_t& channel_mask,
                            bool& is_float) {
    if (!fmt || fmt->nSamplesPerSec < 8000 || fmt->nSamplesPerSec > 384000 ||
        fmt->nChannels == 0 || fmt->nChannels > 16) {
        return false;
    }
    rate = fmt->nSamplesPerSec;
    ch = fmt->nChannels;
    bits = fmt->wBitsPerSample;
    valid_bits = bits;
    block_align = fmt->nBlockAlign;
    channel_mask = 0;
    is_float = false;

    if (bits != 16 && bits != 24 && bits != 32) {
        return false;
    }
    const uint32_t expected_align = static_cast<uint32_t>(ch) * (bits / 8);
    if (block_align == 0 || block_align != expected_align) {
        return false;
    }

    if (fmt->wFormatTag == WAVE_FORMAT_IEEE_FLOAT) {
        is_float = true;
        return bits == 32;
    }
    if (fmt->wFormatTag == WAVE_FORMAT_PCM) {
        return bits == 16 || bits == 24 || bits == 32;
    }
    if (fmt->wFormatTag == WAVE_FORMAT_EXTENSIBLE && fmt->cbSize >= 22) {
        const auto* ext = reinterpret_cast<const WAVEFORMATEXTENSIBLE*>(fmt);
        channel_mask = ext->dwChannelMask;
        if (ext->Samples.wValidBitsPerSample > 0) {
            if (ext->Samples.wValidBitsPerSample > bits) {
                return false;
            }
            valid_bits = ext->Samples.wValidBitsPerSample;
        }
        if (IsEqualGUID(ext->SubFormat, kSubTypeIEEEFloat)) {
            is_float = true;
            return bits == 32;
        }
        if (IsEqualGUID(ext->SubFormat, kSubTypePCM)) {
            return bits == 16 || bits == 24 || bits == 32;
        }
    }
    return false;
}

class AudioEndpointNotifyClient final : public IMMNotificationClient {
public:
    AudioEndpointNotifyClient() = default;

    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        if (riid == __uuidof(IUnknown) || riid == __uuidof(IMMNotificationClient)) {
            *ppv = static_cast<IMMNotificationClient*>(this);
            AddRef();
            return S_OK;
        }
        *ppv = nullptr;
        return E_NOINTERFACE;
    }

    STDMETHODIMP_(ULONG) AddRef() override {
        return ref_count_.fetch_add(1, std::memory_order_relaxed) + 1;
    }

    STDMETHODIMP_(ULONG) Release() override {
        ULONG r = ref_count_.fetch_sub(1, std::memory_order_acq_rel) - 1;
        if (r == 0) {
            delete this;
        }
        return r;
    }

    STDMETHODIMP OnDeviceStateChanged(LPCWSTR, DWORD) override { return S_OK; }
    STDMETHODIMP OnDeviceAdded(LPCWSTR) override { return S_OK; }
    STDMETHODIMP OnDeviceRemoved(LPCWSTR) override { return S_OK; }
    STDMETHODIMP OnPropertyValueChanged(LPCWSTR, const PROPERTYKEY) override { return S_OK; }

    STDMETHODIMP OnDefaultDeviceChanged(EDataFlow flow, ERole role, LPCWSTR) override {
        if (flow == eRender && role == eConsole) {
            default_device_changed_.store(true, std::memory_order_release);
        }
        return S_OK;
    }

    bool ConsumeDefaultDeviceChanged() {
        return default_device_changed_.exchange(false, std::memory_order_acq_rel);
    }

private:
    std::atomic<ULONG> ref_count_{1};
    std::atomic<bool> default_device_changed_{false};
};

AudioCapturer::AudioCapturer() = default;

AudioCapturer::~AudioCapturer() {
    Shutdown();
}

bool AudioCapturer::Init(int bitrate_bps) {
    Shutdown();

    if (bitrate_bps <= 0) bitrate_bps = 96000;
    bitrate_bps_ = std::max(24000, std::min(256000, bitrate_bps));

#ifndef PLUME_HAS_OPUS
    std::fprintf(stderr, "[audio] libopus not linked at build time\n");
    return false;
#else
    if (!OpenDefaultDevice()) {
        Shutdown();
        return false;
    }

    int err = OPUS_OK;
    encoder_ = opus_encoder_create(kTargetRate, kTargetChannels, OPUS_APPLICATION_RESTRICTED_LOWDELAY, &err);
    if (err != OPUS_OK || !encoder_) {
        std::fprintf(stderr, "[audio] opus_encoder_create failed: %d\n", err);
        Shutdown();
        return false;
    }
    opus_encoder_ctl(encoder_, OPUS_SET_BITRATE(bitrate_bps_));
    opus_encoder_ctl(encoder_, OPUS_SET_INBAND_FEC(1));
    opus_encoder_ctl(encoder_, OPUS_SET_PACKET_LOSS_PERC(5));
    opus_encoder_ctl(encoder_, OPUS_SET_COMPLEXITY(5));
    opus_encoder_ctl(encoder_, OPUS_SET_SIGNAL(OPUS_SIGNAL_MUSIC));

    ring_.assign(kMaxFifoFloats + kFrameFloats, 0.0f);
    ring_head_ = 0;
    ring_count_ = 0;
    frame_buf_.assign(kFrameFloats, 0.0f);
    return true;
#endif
}

void AudioCapturer::Shutdown() {
    CloseDevice();
#ifdef PLUME_HAS_OPUS
    if (encoder_) {
        opus_encoder_destroy(encoder_);
        encoder_ = nullptr;
    }
#endif
    if (enumerator_ && notify_client_) {
        enumerator_->UnregisterEndpointNotificationCallback(notify_client_);
    }
    if (notify_client_) {
        notify_client_->Release();
        notify_client_ = nullptr;
    }
    if (enumerator_) {
        enumerator_->Release();
        enumerator_ = nullptr;
    }
    ring_.clear();
    ring_head_ = 0;
    ring_count_ = 0;
    frame_buf_.clear();
    device_name_.clear();
    silence_tail_ = 0;
}

void AudioCapturer::CloseDevice() {
    if (client_ && started_) {
        client_->Stop();
        started_ = false;
    }
    if (capture_) {
        capture_->Release();
        capture_ = nullptr;
    }
    if (client_) {
        client_->Release();
        client_ = nullptr;
    }
    if (sample_event_) {
        CloseHandle(static_cast<HANDLE>(sample_event_));
        sample_event_ = nullptr;
    }
    use_event_ = false;
    if (mix_fmt_) {
        CoTaskMemFree(mix_fmt_);
        mix_fmt_ = nullptr;
    }
    if (device_) {
        device_->Release();
        device_ = nullptr;
    }
    has_prev_ = false;
    resample_pos_ = 0.0;
}

bool AudioCapturer::OpenDefaultDevice() {
    CloseDevice();

    struct FailureGuard {
        AudioCapturer* self;
        bool armed = true;
        ~FailureGuard() {
            if (armed) {
                self->CloseDevice();
            }
        }
    } guard{this};

    if (!enumerator_) {
        HRESULT hr = CoCreateInstance(
            kCLSID_MMDeviceEnumerator,
            nullptr,
            CLSCTX_ALL,
            kIID_IMMDeviceEnumerator,
            reinterpret_cast<void**>(&enumerator_));
        if (FAILED(hr) || !enumerator_) {
            std::fprintf(stderr, "[audio] CoCreateInstance(MMDeviceEnumerator) failed: 0x%08lx\n",
                         static_cast<unsigned long>(hr));
            return false;
        }
    }

    if (!notify_client_) {
        notify_client_ = new AudioEndpointNotifyClient();
        if (FAILED(enumerator_->RegisterEndpointNotificationCallback(notify_client_))) {
            notify_client_->Release();
            notify_client_ = nullptr;
        }
    }

    HRESULT hr = enumerator_->GetDefaultAudioEndpoint(eRender, eConsole, &device_);
    if (FAILED(hr) || !device_) {
        std::fprintf(stderr, "[audio] GetDefaultAudioEndpoint failed: 0x%08lx\n",
                     static_cast<unsigned long>(hr));
        return false;
    }

    device_name_ = "Default Audio Output";
    IPropertyStore* store = nullptr;
    if (SUCCEEDED(device_->OpenPropertyStore(STGM_READ, &store)) && store) {
        PROPVARIANT pv;
        PropVariantInit(&pv);
        if (SUCCEEDED(store->GetValue(kPKEY_Device_FriendlyName, &pv)) && pv.vt == VT_LPWSTR && pv.pwszVal) {
            device_name_ = WideToUTF8Audio(pv.pwszVal);
        }
        PropVariantClear(&pv);
        store->Release();
    }

    hr = device_->Activate(kIID_IAudioClient, CLSCTX_ALL, nullptr, reinterpret_cast<void**>(&client_));
    if (FAILED(hr) || !client_) {
        std::fprintf(stderr, "[audio] Activate(IAudioClient) failed: 0x%08lx\n",
                     static_cast<unsigned long>(hr));
        return false;
    }

    // Prefer asking Windows audio engine to autoconvert to 48kHz stereo float.
    WAVEFORMATEX desired{};
    desired.wFormatTag = WAVE_FORMAT_IEEE_FLOAT;
    desired.nChannels = kTargetChannels;
    desired.nSamplesPerSec = kTargetRate;
    desired.wBitsPerSample = 32;
    desired.nBlockAlign = desired.nChannels * (desired.wBitsPerSample / 8);
    desired.nAvgBytesPerSec = desired.nSamplesPerSec * desired.nBlockAlign;
    desired.cbSize = 0;

    REFERENCE_TIME buffer_duration = 400000; // 40ms in 100ns units
    DWORD auto_flags = AUDCLNT_STREAMFLAGS_LOOPBACK |
                       AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM |
                       AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY;
    HANDLE ev = CreateEventW(nullptr, FALSE, FALSE, nullptr);
    sample_event_ = ev;
    use_event_ = false;

    auto reactivate_client = [&]() -> bool {
        if (client_) {
            client_->Release();
            client_ = nullptr;
        }
        HRESULT rhr = device_->Activate(kIID_IAudioClient, CLSCTX_ALL, nullptr, reinterpret_cast<void**>(&client_));
        return SUCCEEDED(rhr) && client_;
    };

    // 1. Try 48kHz stereo float with event callback.
    hr = E_FAIL;
    if (ev) {
        hr = client_->Initialize(AUDCLNT_SHAREMODE_SHARED,
                                 auto_flags | AUDCLNT_STREAMFLAGS_EVENTCALLBACK,
                                 buffer_duration, 0, &desired, nullptr);
        if (SUCCEEDED(hr)) {
            if (SUCCEEDED(client_->SetEventHandle(ev))) {
                use_event_ = true;
                src_rate_ = kTargetRate;
                src_channels_ = kTargetChannels;
                src_bits_ = 32;
                src_valid_bits_ = 32;
                src_block_align_ = desired.nBlockAlign;
                src_channel_mask_ = 0;
                src_is_float_ = true;
            } else {
                if (!reactivate_client()) return false;
                hr = E_FAIL;
            }
        } else {
            if (!reactivate_client()) return false;
            hr = E_FAIL;
        }
    }

    // 2. Fallback: 48kHz stereo float without event callback.
    if (FAILED(hr)) {
        hr = client_->Initialize(AUDCLNT_SHAREMODE_SHARED, auto_flags, buffer_duration, 0, &desired, nullptr);
        if (SUCCEEDED(hr)) {
            src_rate_ = kTargetRate;
            src_channels_ = kTargetChannels;
            src_bits_ = 32;
            src_valid_bits_ = 32;
            src_block_align_ = desired.nBlockAlign;
            src_channel_mask_ = 0;
            src_is_float_ = true;
        } else {
            if (!reactivate_client()) return false;
        }
    }

    if (FAILED(hr)) {
        // 3/4. Fallback: open with native device mix format (try event callback first).
        hr = client_->GetMixFormat(&mix_fmt_);
        if (FAILED(hr) || !mix_fmt_) {
            std::fprintf(stderr, "[audio] GetMixFormat failed: 0x%08lx\n", static_cast<unsigned long>(hr));
            return false;
        }
        if (!ParseWaveFormat(mix_fmt_, src_rate_, src_channels_, src_bits_,
                             src_valid_bits_, src_block_align_, src_channel_mask_, src_is_float_)) {
            std::fprintf(stderr, "[audio] unsupported mix format tag=%u ch=%u bits=%u align=%u rate=%u\n",
                         mix_fmt_->wFormatTag, mix_fmt_->nChannels, mix_fmt_->wBitsPerSample,
                         mix_fmt_->nBlockAlign, static_cast<unsigned>(mix_fmt_->nSamplesPerSec));
            return false;
        }
        hr = E_FAIL;
        if (ev) {
            hr = client_->Initialize(AUDCLNT_SHAREMODE_SHARED,
                                     AUDCLNT_STREAMFLAGS_LOOPBACK | AUDCLNT_STREAMFLAGS_EVENTCALLBACK,
                                     buffer_duration, 0, mix_fmt_, nullptr);
            if (SUCCEEDED(hr)) {
                if (SUCCEEDED(client_->SetEventHandle(ev))) {
                    use_event_ = true;
                } else {
                    if (!reactivate_client()) return false;
                    hr = E_FAIL;
                }
            } else {
                if (!reactivate_client()) return false;
                hr = E_FAIL;
            }
        }
        if (FAILED(hr)) {
            hr = client_->Initialize(AUDCLNT_SHAREMODE_SHARED, AUDCLNT_STREAMFLAGS_LOOPBACK,
                                     buffer_duration, 0, mix_fmt_, nullptr);
            if (FAILED(hr)) {
                std::fprintf(stderr, "[audio] IAudioClient::Initialize(fallback) failed: 0x%08lx\n",
                             static_cast<unsigned long>(hr));
                return false;
            }
        }
    }

    hr = client_->GetService(kIID_IAudioCaptureClient, reinterpret_cast<void**>(&capture_));
    if (FAILED(hr) || !capture_) {
        std::fprintf(stderr, "[audio] GetService(IAudioCaptureClient) failed: 0x%08lx\n",
                     static_cast<unsigned long>(hr));
        return false;
    }

    hr = client_->Start();
    if (FAILED(hr)) {
        std::fprintf(stderr, "[audio] IAudioClient::Start failed: 0x%08lx\n",
                     static_cast<unsigned long>(hr));
        return false;
    }
    started_ = true;
    guard.armed = false;
    return true;
}

void AudioCapturer::RingPush(float l, float r) {
    const size_t cap = ring_.size();
    if (cap < 2) return;
    if (ring_count_ + 2 > cap) {
        RingDropFront(ring_count_ + 2 - cap);
    }
    size_t tail = ring_head_ + ring_count_;
    if (tail >= cap) tail -= cap;
    ring_[tail] = l;
    size_t tail1 = tail + 1;
    if (tail1 >= cap) tail1 = 0;
    ring_[tail1] = r;
    ring_count_ += 2;
}

void AudioCapturer::RingDropFront(size_t count) {
    const size_t cap = ring_.size();
    if (cap == 0) return;
    if (count >= ring_count_) {
        ring_head_ = 0;
        ring_count_ = 0;
        return;
    }
    ring_head_ = (ring_head_ + count) % cap;
    ring_count_ -= count;
}

void AudioCapturer::RingCopyOut(float* dst, size_t count) const {
    const size_t cap = ring_.size();
    if (cap == 0 || count == 0) return;
    size_t first = std::min(count, cap - ring_head_);
    std::memcpy(dst, ring_.data() + ring_head_, first * sizeof(float));
    if (first < count) {
        std::memcpy(dst + first, ring_.data(), (count - first) * sizeof(float));
    }
}

void AudioCapturer::PushStereoFloat(float l, float r) {
    if (!std::isfinite(l)) l = 0.0f;
    if (!std::isfinite(r)) r = 0.0f;
    if (l > 1.0f) l = 1.0f;
    else if (l < -1.0f) l = -1.0f;
    if (r > 1.0f) r = 1.0f;
    else if (r < -1.0f) r = -1.0f;

    if (src_rate_ == kTargetRate) {
        RingPush(l, r);
        return;
    }

    if (!has_prev_) {
        prev_l_ = l;
        prev_r_ = r;
        has_prev_ = true;
        resample_pos_ = 0.0;
        return;
    }
    const double step = static_cast<double>(src_rate_) / static_cast<double>(kTargetRate);
    while (resample_pos_ < 1.0) {
        float t = static_cast<float>(resample_pos_);
        RingPush(prev_l_ + (l - prev_l_) * t, prev_r_ + (r - prev_r_) * t);
        resample_pos_ += step;
    }
    resample_pos_ -= 1.0;
    prev_l_ = l;
    prev_r_ = r;
}

void AudioCapturer::AppendConvertedFrame(const uint8_t* data, uint32_t frames, bool silent) {
    if (frames == 0) return;

    if (silent || !data) {
        for (uint32_t i = 0; i < frames; ++i) {
            PushStereoFloat(0.0f, 0.0f);
        }
    } else {
        auto read_sample = [&](const uint8_t* frame_ptr, uint16_t ch_idx) -> float {
            if (src_is_float_ && src_bits_ == 32) {
                float v = 0.0f;
                std::memcpy(&v, frame_ptr + static_cast<size_t>(ch_idx) * 4, 4);
                return v;
            }
            if (!src_is_float_ && src_bits_ == 16) {
                int16_t v = 0;
                std::memcpy(&v, frame_ptr + static_cast<size_t>(ch_idx) * 2, 2);
                return static_cast<float>(v) / 32768.0f;
            }
            if (!src_is_float_ && src_bits_ == 24) {
                const uint8_t* p = frame_ptr + static_cast<size_t>(ch_idx) * 3;
                int32_t v = (static_cast<int32_t>(p[0]) << 8) |
                            (static_cast<int32_t>(p[1]) << 16) |
                            (static_cast<int32_t>(p[2]) << 24);
                v >>= 8;
                return static_cast<float>(v) / 8388608.0f;
            }
            if (!src_is_float_ && src_bits_ == 32) {
                int32_t v = 0;
                std::memcpy(&v, frame_ptr + static_cast<size_t>(ch_idx) * 4, 4);
                return static_cast<float>(v) / 2147483648.0f;
            }
            return 0.0f;
        };

        constexpr float kInvSqrt2 = 0.70710678f;
        const size_t stride = src_block_align_ > 0
                                  ? static_cast<size_t>(src_block_align_)
                                  : static_cast<size_t>(src_channels_) * (src_bits_ / 8);

        for (uint32_t i = 0; i < frames; ++i) {
            const uint8_t* fp = data + static_cast<size_t>(i) * stride;
            float l = 0.0f, r = 0.0f;
            if (src_channels_ == 1) {
                l = r = read_sample(fp, 0);
            } else if (src_channels_ == 2) {
                l = read_sample(fp, 0);
                r = read_sample(fp, 1);
            } else if (src_channel_mask_ != 0) {
                float wl = 0.0f, wr = 0.0f;
                uint16_t ci = 0;
                for (uint32_t bit = 0; bit < 32 && ci < src_channels_; ++bit) {
                    const uint32_t mask = 1u << bit;
                    if (!(src_channel_mask_ & mask)) continue;
                    const float s = read_sample(fp, ci++);
                    switch (mask) {
                        case SPEAKER_FRONT_LEFT:
                            l += s; wl += 1.0f; break;
                        case SPEAKER_FRONT_RIGHT:
                            r += s; wr += 1.0f; break;
                        case SPEAKER_FRONT_CENTER:
                            l += s * kInvSqrt2; r += s * kInvSqrt2;
                            wl += kInvSqrt2; wr += kInvSqrt2;
                            break;
                        case SPEAKER_BACK_LEFT:
                        case SPEAKER_SIDE_LEFT:
                        case SPEAKER_FRONT_LEFT_OF_CENTER:
                            l += s * kInvSqrt2; wl += kInvSqrt2; break;
                        case SPEAKER_BACK_RIGHT:
                        case SPEAKER_SIDE_RIGHT:
                        case SPEAKER_FRONT_RIGHT_OF_CENTER:
                            r += s * kInvSqrt2; wr += kInvSqrt2; break;
                        case SPEAKER_BACK_CENTER:
                            l += s * 0.5f; r += s * 0.5f;
                            wl += 0.5f; wr += 0.5f;
                            break;
                        case SPEAKER_LOW_FREQUENCY:
                        default:
                            break;
                    }
                }
                const float norm = std::max({1.0f, wl, wr});
                l /= norm;
                r /= norm;
            } else if (src_channels_ == 6) {
                // Standard 5.1 layout: FL, FR, FC, LFE, BL, BR
                const float fl = read_sample(fp, 0);
                const float fr = read_sample(fp, 1);
                const float fc = read_sample(fp, 2);
                const float bl = read_sample(fp, 4);
                const float br = read_sample(fp, 5);
                const float norm = 1.0f + kInvSqrt2 + kInvSqrt2;
                l = (fl + fc * kInvSqrt2 + bl * kInvSqrt2) / norm;
                r = (fr + fc * kInvSqrt2 + br * kInvSqrt2) / norm;
            } else if (src_channels_ == 8) {
                // Standard 7.1 layout: FL, FR, FC, LFE, BL, BR, SL, SR
                const float fl = read_sample(fp, 0);
                const float fr = read_sample(fp, 1);
                const float fc = read_sample(fp, 2);
                const float bl = read_sample(fp, 4);
                const float br = read_sample(fp, 5);
                const float sl = read_sample(fp, 6);
                const float sr = read_sample(fp, 7);
                const float norm = 1.0f + kInvSqrt2 * 3.0f;
                l = (fl + fc * kInvSqrt2 + bl * kInvSqrt2 + sl * kInvSqrt2) / norm;
                r = (fr + fc * kInvSqrt2 + br * kInvSqrt2 + sr * kInvSqrt2) / norm;
            } else {
                l = read_sample(fp, 0);
                r = read_sample(fp, 1);
            }
            PushStereoFloat(l, r);
        }
    }

    // Drop oldest frames if FIFO grows beyond 100ms to prevent latency drift.
    if (ring_count_ > kMaxFifoFloats) {
        size_t excess = ring_count_ - kMaxFifoFloats;
        excess = (excess / kTargetChannels) * kTargetChannels;
        RingDropFront(excess);
    }
}

void AudioCapturer::DrainDeviceSamples() {
    if (notify_client_ && notify_client_->ConsumeDefaultDeviceChanged()) {
        std::fprintf(stderr, "[audio] default render device changed, reopening\n");
        OpenDefaultDevice();
        return;
    }
    if (!capture_) return;

    UINT32 packet_len = 0;
    HRESULT hr = capture_->GetNextPacketSize(&packet_len);
    if (hr == AUDCLNT_E_DEVICE_INVALIDATED) {
        OpenDefaultDevice();
        return;
    }
    if (FAILED(hr)) return;

    while (packet_len > 0) {
        BYTE* data = nullptr;
        UINT32 frames = 0;
        DWORD flags = 0;
        hr = capture_->GetBuffer(&data, &frames, &flags, nullptr, nullptr);
        if (hr == AUDCLNT_E_DEVICE_INVALIDATED) {
            OpenDefaultDevice();
            return;
        }
        if (FAILED(hr)) break;

        bool silent = (flags & AUDCLNT_BUFFERFLAGS_SILENT) != 0;
        AppendConvertedFrame(data, frames, silent);
        capture_->ReleaseBuffer(frames);

        hr = capture_->GetNextPacketSize(&packet_len);
        if (FAILED(hr)) break;
    }
}

int AudioCapturer::NextPacket(uint8_t* out_buf, int max_len, int* out_duration_ms, int timeout_ms) {
#ifndef PLUME_HAS_OPUS
    (void)out_buf;
    (void)max_len;
    (void)out_duration_ms;
    (void)timeout_ms;
    return -1;
#else
    if (!encoder_ || !out_buf || max_len <= 0) return -1;
    if (!capture_) {
        if (!OpenDefaultDevice()) {
            Sleep(100);
            return 0;
        }
    }

    const auto deadline = std::chrono::steady_clock::now() + std::chrono::milliseconds(std::max(0, timeout_ms));
    while (ring_count_ < kFrameFloats) {
        DrainDeviceSamples();
        if (!capture_) {
            return 0;
        }
        if (ring_count_ >= kFrameFloats) break;
        auto now = std::chrono::steady_clock::now();
        if (now >= deadline) {
            return 0;
        }
        if (use_event_ && sample_event_) {
            DWORD wait_ms = static_cast<DWORD>(std::max<int64_t>(
                1, std::chrono::duration_cast<std::chrono::milliseconds>(deadline - now).count()));
            WaitForSingleObject(static_cast<HANDLE>(sample_event_), wait_ms);
        } else {
            Sleep(1);
        }
    }

    RingCopyOut(frame_buf_.data(), kFrameFloats);
    RingDropFront(kFrameFloats);

    // Check if frame is essentially silent so we send 0 kbps during idle.
    float peak = 0.0f;
    for (size_t i = 0; i < kFrameFloats; ++i) {
        float a = std::fabs(frame_buf_[i]);
        if (a > peak) peak = a;
    }
    bool is_silent = (peak < 1e-5f);

    if (is_silent && silence_tail_ <= 0) {
        return 0;
    }

    if (is_silent) {
        silence_tail_--;
    } else {
        silence_tail_ = 5; // send 5 zero frames after active audio to drain smoothly
    }

    opus_int32 n = opus_encode_float(encoder_, frame_buf_.data(), kFrameSamples, out_buf, max_len);
    if (n == OPUS_BUFFER_TOO_SMALL) {
        return -2;
    }
    if (n < 0) {
        return -1;
    }
    if (out_duration_ms) *out_duration_ms = 20;
    return static_cast<int>(n);
#endif
}
