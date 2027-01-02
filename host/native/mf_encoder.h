#pragma once
#include <mfapi.h>
#include <mfidl.h>
#include <mftransform.h>
#include <icodecapi.h>
#include <stdint.h>
#include <string>
#include <vector>

class MFTEventCallback;
struct ID3D11Device;
struct ID3D11Texture2D;

class MFH264Encoder {
public:
    MFH264Encoder();
    ~MFH264Encoder();

    bool Init(int width, int height, int fps, int bitrate_kbps, int codec = 0, ID3D11Device* d3d11_device = nullptr);
    void Shutdown();

    static bool ProbeCodec(int codec);

    bool EncodeNV12(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns,
                    bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe);
    bool EncodeD3D11(ID3D11Texture2D* tex, int64_t pts_100ns, int64_t dur_100ns,
                     bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe, bool& out_input_error);

    void RequestIDR();
    void SetBitrate(int bitrate_kbps);
    bool SetFPS(int fps);

    const std::string& EncoderName() const { return encoder_name_; }
    bool IsHardware() const { return is_hardware_; }
    bool UsingZeroCopy() const { return using_zero_copy_; }
    bool LastInputSent() const { return last_input_sent_; }
    int ActiveCodec() const { return codec_; }
    int Width() const { return width_; }
    int Height() const { return height_; }

private:
    bool InitExact(int width, int height, int fps, int bitrate_kbps, int codec, ID3D11Device* d3d11_device);
    bool TryCreateMFT(UINT32 flags, bool hardware, int codec, ID3D11Device* d3d11_device);
    bool ConfigureTypes();
    void ConfigureCodecAPISession();
    void ConfigureCodecAPIDynamic();
    void ExtractSeqHeaderFromOutputType();
    void ParseAndCacheParamSets(const uint8_t* data, size_t len, bool& has_vps, bool& has_sps, bool& has_pps, bool& has_idr);
    bool PullOutput(std::vector<uint8_t>& out_annexb, bool& out_keyframe);
    bool EncodeInternal(const uint8_t* nv12, int nv12_size, ID3D11Texture2D* d3d_tex,
                        int64_t pts_100ns, int64_t dur_100ns, bool force_idr,
                        std::vector<uint8_t>& out_annexb, bool& out_keyframe, bool& out_input_error);
    bool DrainAsyncUntilOutput(const uint8_t* nv12, int nv12_size, ID3D11Texture2D* d3d_tex,
                               int64_t pts_100ns, int64_t dur_100ns, bool force_idr,
                               std::vector<uint8_t>& out_annexb, bool& out_keyframe, bool& out_input_error);
    IMFSample* CreateInputSample(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns);
    IMFSample* CreateD3D11InputSample(ID3D11Texture2D* tex, int64_t pts_100ns, int64_t dur_100ns);

    bool mf_started_ = false;
    bool is_async_ = false;
    bool is_hardware_ = false;
    bool using_zero_copy_ = false;
    bool streaming_started_ = false;
    bool need_idr_ = true;
    bool last_input_sent_ = false;
    int pending_inputs_ = 0;

    int codec_ = 0; // 0 = H.264, 1 = H.265/HEVC
    int width_ = 0;
    int height_ = 0;
    int fps_ = 60;
    int bitrate_kbps_ = 4000;
    std::string encoder_name_;

    IMFTransform* mft_ = nullptr;
    IMFDXGIDeviceManager* dxgi_mgr_ = nullptr;
    UINT dxgi_reset_token_ = 0;
    IMFMediaEventGenerator* event_gen_ = nullptr;
    MFTEventCallback* event_cb_ = nullptr;
    ICodecAPI* codec_api_ = nullptr;
    MFT_OUTPUT_STREAM_INFO out_stream_info_{};
    bool out_stream_info_valid_ = false;
    IMFSample* out_sample_ = nullptr;
    IMFMediaBuffer* out_mem_buf_ = nullptr;
    DWORD out_mem_cap_ = 0;
    static constexpr int kCPUInPoolSize = 3;
    IMFSample* in_samples_[kCPUInPoolSize] = {};
    IMFMediaBuffer* in_bufs_[kCPUInPoolSize] = {};
    DWORD in_buf_caps_[kCPUInPoolSize] = {};
    int in_pool_idx_ = 0;
    DWORD input_id_ = 0;
    DWORD output_id_ = 0;

    std::vector<uint8_t> cached_vps_;
    std::vector<uint8_t> cached_sps_;
    std::vector<uint8_t> cached_pps_;
};
