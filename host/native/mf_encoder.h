#pragma once
#include <mfapi.h>
#include <mfidl.h>
#include <mftransform.h>
#include <icodecapi.h>
#include <stdint.h>
#include <string>
#include <vector>

class MFH264Encoder {
public:
    MFH264Encoder();
    ~MFH264Encoder();

    bool Init(int width, int height, int fps, int bitrate_kbps, int codec = 0);
    void Shutdown();

    static bool ProbeCodec(int codec);

    bool EncodeNV12(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns,
                    bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe);

    void RequestIDR();
    void SetBitrate(int bitrate_kbps);
    void SetFPS(int fps);

    const std::string& EncoderName() const { return encoder_name_; }
    bool IsHardware() const { return is_hardware_; }
    int ActiveCodec() const { return codec_; }
    int Width() const { return width_; }
    int Height() const { return height_; }

private:
    bool InitExact(int width, int height, int fps, int bitrate_kbps, int codec);
    bool TryCreateMFT(UINT32 flags, bool hardware, int codec);
    bool ConfigureTypes();
    void ConfigureCodecAPI();
    void ExtractSeqHeaderFromOutputType();
    void ParseAndCacheParamSets(const uint8_t* data, size_t len, bool& has_vps, bool& has_sps, bool& has_pps, bool& has_idr);
    bool PullOutput(std::vector<uint8_t>& out_annexb, bool& out_keyframe);
    bool DrainAsyncUntilOutput(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns,
                               bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe);
    IMFSample* CreateInputSample(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns);

    bool mf_started_ = false;
    bool is_async_ = false;
    bool is_hardware_ = false;
    bool streaming_started_ = false;
    bool need_idr_ = true;
    int pending_inputs_ = 0;

    int codec_ = 0; // 0 = H.264, 1 = H.265/HEVC
    int width_ = 0;
    int height_ = 0;
    int fps_ = 60;
    int bitrate_kbps_ = 4000;
    std::string encoder_name_;

    IMFTransform* mft_ = nullptr;
    IMFMediaEventGenerator* event_gen_ = nullptr;
    ICodecAPI* codec_api_ = nullptr;
    DWORD input_id_ = 0;
    DWORD output_id_ = 0;

    std::vector<uint8_t> cached_vps_;
    std::vector<uint8_t> cached_sps_;
    std::vector<uint8_t> cached_pps_;
    std::vector<uint8_t> tmp_buf_;
};
