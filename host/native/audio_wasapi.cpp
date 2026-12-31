#include "audio_wasapi.h"

#include <windows.h>
#include <mmdeviceapi.h>
#include <audioclient.h>
#include <propidl.h>
#include <ks.h>
#include <ksmedia.h>

#include <algorithm>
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

static bool ParseWaveFormat(const WAVEFORMATEX* fmt, uint32_t& rate, uint16_t& ch, uint16_t& bits, bool& is_float) {
    if (!fmt || fmt->nSamplesPerSec < 8000 || fmt->nSamplesPerSec > 384000 || fmt->nChannels == 0 || fmt->nChannels > 16) return false;
    rate = fmt->nSamplesPerSec;
    ch = fmt->nChannels;
    bits = fmt->wBitsPerSample;
    is_float = false;

    if (fmt->wFormatTag == WAVE_FORMAT_IEEE_FLOAT) {
        is_float = true;
        return bits == 32;
    }
    if (fmt->wFormatTag == WAVE_FORMAT_PCM) {
        return bits == 16 || bits == 32;
    }
    if (fmt->wFormatTag == WAVE_FORMAT_EXTENSIBLE && fmt->cbSize >= 22) {
        const auto* ext = reinterpret_cast<const WAVEFORMATEXTENSIBLE*>(fmt);
        if (IsEqualGUID(ext->SubFormat, kSubTypeIEEEFloat)) {
            is_float = true;
            return bits == 32;
        }
        if (IsEqualGUID(ext->SubFormat, kSubTypePCM)) {
            return bits == 16 || bits == 32;
        }
    }
    return false;
}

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

    fifo_.reserve(kMaxFifoFloats + kFrameFloats);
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
    if (enumerator_) {
        enumerator_->Release();
        enumerator_ = nullptr;
    }
    fifo_.clear();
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
    DWORD flags = AUDCLNT_STREAMFLAGS_LOOPBACK |
                  AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM |
                  AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY;

    hr = client_->Initialize(AUDCLNT_SHAREMODE_SHARED, flags, buffer_duration, 0, &desired, nullptr);
    if (SUCCEEDED(hr)) {
        src_rate_ = kTargetRate;
        src_channels_ = kTargetChannels;
        src_bits_ = 32;
        src_is_float_ = true;
    } else {
        // Fallback: open with native device mix format and convert in software.
        hr = client_->GetMixFormat(&mix_fmt_);
        if (FAILED(hr) || !mix_fmt_) {
            std::fprintf(stderr, "[audio] GetMixFormat failed: 0x%08lx\n", static_cast<unsigned long>(hr));
            return false;
        }
        if (!ParseWaveFormat(mix_fmt_, src_rate_, src_channels_, src_bits_, src_is_float_)) {
            std::fprintf(stderr, "[audio] unsupported mix format tag=%u ch=%u bits=%u rate=%u\n",
                         mix_fmt_->wFormatTag, mix_fmt_->nChannels, mix_fmt_->wBitsPerSample,
                         static_cast<unsigned>(mix_fmt_->nSamplesPerSec));
            return false;
        }
        hr = client_->Initialize(AUDCLNT_SHAREMODE_SHARED, AUDCLNT_STREAMFLAGS_LOOPBACK,
                                 buffer_duration, 0, mix_fmt_, nullptr);
        if (FAILED(hr)) {
            std::fprintf(stderr, "[audio] IAudioClient::Initialize(fallback) failed: 0x%08lx\n",
                         static_cast<unsigned long>(hr));
            return false;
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
    return true;
}

void AudioCapturer::PushStereoFloat(float l, float r) {
    if (l > 1.0f) l = 1.0f;
    else if (l < -1.0f) l = -1.0f;
    if (r > 1.0f) r = 1.0f;
    else if (r < -1.0f) r = -1.0f;

    if (src_rate_ == kTargetRate) {
        fifo_.push_back(l);
        fifo_.push_back(r);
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
        fifo_.push_back(prev_l_ + (l - prev_l_) * t);
        fifo_.push_back(prev_r_ + (r - prev_r_) * t);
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
        for (uint32_t i = 0; i < frames; ++i) {
            float l = 0.0f, r = 0.0f;
            const size_t base = static_cast<size_t>(i) * src_channels_;
            if (src_is_float_ && src_bits_ == 32) {
                const auto* p = reinterpret_cast<const float*>(data) + base;
                l = p[0];
                r = (src_channels_ >= 2) ? p[1] : p[0];
            } else if (!src_is_float_ && src_bits_ == 16) {
                const auto* p = reinterpret_cast<const int16_t*>(data) + base;
                l = static_cast<float>(p[0]) / 32768.0f;
                r = (src_channels_ >= 2) ? (static_cast<float>(p[1]) / 32768.0f) : l;
            } else if (!src_is_float_ && src_bits_ == 32) {
                const auto* p = reinterpret_cast<const int32_t*>(data) + base;
                l = static_cast<float>(p[0]) / 2147483648.0f;
                r = (src_channels_ >= 2) ? (static_cast<float>(p[1]) / 2147483648.0f) : l;
            }
            PushStereoFloat(l, r);
        }
    }

    // Drop oldest frames if FIFO grows beyond 100ms to prevent latency drift.
    if (fifo_.size() > kMaxFifoFloats) {
        size_t excess = fifo_.size() - kMaxFifoFloats;
        excess = (excess / kTargetChannels) * kTargetChannels;
        fifo_.erase(fifo_.begin(), fifo_.begin() + static_cast<std::ptrdiff_t>(excess));
    }
}

void AudioCapturer::DrainDeviceSamples() {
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
    while (fifo_.size() < kFrameFloats) {
        DrainDeviceSamples();
        if (fifo_.size() >= kFrameFloats) break;
        if (std::chrono::steady_clock::now() >= deadline) {
            return 0;
        }
        Sleep(1);
    }

    // Check if frame is essentially silent so we send 0 kbps during idle.
    float peak = 0.0f;
    for (size_t i = 0; i < kFrameFloats; ++i) {
        float a = std::fabs(fifo_[i]);
        if (a > peak) peak = a;
    }
    bool is_silent = (peak < 1e-5f);

    if (is_silent && silence_tail_ <= 0) {
        fifo_.erase(fifo_.begin(), fifo_.begin() + static_cast<std::ptrdiff_t>(kFrameFloats));
        return 0;
    }

    if (is_silent) {
        silence_tail_--;
    } else {
        silence_tail_ = 5; // send 5 zero frames after active audio to drain smoothly
    }

    opus_int32 n = opus_encode_float(encoder_, fifo_.data(), kFrameSamples, out_buf, max_len);
    fifo_.erase(fifo_.begin(), fifo_.begin() + static_cast<std::ptrdiff_t>(kFrameFloats));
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
