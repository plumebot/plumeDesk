#pragma once
#include <stdint.h>
#include <string>
#include <vector>

struct IMMDeviceEnumerator;
struct IMMDevice;
struct IAudioClient;
struct IAudioCaptureClient;
struct tWAVEFORMATEX;
struct OpusEncoder;
class AudioEndpointNotifyClient;

class AudioCapturer {
public:
    AudioCapturer();
    ~AudioCapturer();

    bool Init(int bitrate_bps = 96000);
    void Shutdown();

    int SampleRate() const { return 48000; }
    int Channels() const { return 2; }
    int BitrateBps() const { return bitrate_bps_; }
    const std::string& DeviceName() const { return device_name_; }

    // Fetch next Opus-encoded 20ms stereo packet (48kHz).
    // Returns:
    //   > 0 : encoded byte count written to out_buf
    //     0 : timeout / sustained silence (no packet needed)
    //   < 0 : fatal error or buffer too small (-2)
    int NextPacket(uint8_t* out_buf, int max_len, int* out_duration_ms, int timeout_ms);

private:
    bool OpenDefaultDevice();
    void CloseDevice();
    void DrainDeviceSamples();
    void AppendConvertedFrame(const uint8_t* data, uint32_t frames, bool silent);
    void PushStereoFloat(float l, float r);
    void RingPush(float l, float r);
    void RingDropFront(size_t count);
    void RingCopyOut(float* dst, size_t count) const;

    int bitrate_bps_ = 96000;
    std::string device_name_;

    IMMDeviceEnumerator* enumerator_ = nullptr;
    AudioEndpointNotifyClient* notify_client_ = nullptr;
    IMMDevice* device_ = nullptr;
    IAudioClient* client_ = nullptr;
    IAudioCaptureClient* capture_ = nullptr;
    tWAVEFORMATEX* mix_fmt_ = nullptr;
    void* sample_event_ = nullptr; // HANDLE
    bool use_event_ = false;

    uint32_t src_rate_ = 48000;
    uint16_t src_channels_ = 2;
    uint16_t src_bits_ = 32;
    uint16_t src_valid_bits_ = 32;
    uint16_t src_block_align_ = 8;
    uint32_t src_channel_mask_ = 0;
    bool src_is_float_ = true;
    bool started_ = false;

    // Resampler state (linear interpolation from src_rate_ -> 48000)
    double resample_pos_ = 0.0;
    float prev_l_ = 0.0f;
    float prev_r_ = 0.0f;
    bool has_prev_ = false;

    // Interleaved 48kHz stereo float ring buffer (zero memmove)
    std::vector<float> ring_;
    size_t ring_head_ = 0;
    size_t ring_count_ = 0;
    std::vector<float> frame_buf_;
    int silence_tail_ = 0;

    OpusEncoder* encoder_ = nullptr;
};
