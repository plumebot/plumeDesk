#pragma once
#include <d3d11.h>
#include <dxgi1_2.h>
#include <stdint.h>
#include <chrono>
#include <string>
#include <vector>

struct MonitorEntry {
    int index = 0;
    int adapter_index = -1;
    int output_index = -1;
    int left = 0;
    int top = 0;
    int width = 0;
    int height = 0;
    bool is_primary = false;
    std::string name;
};

class ScreenCapturer {
public:
    ScreenCapturer();
    ~ScreenCapturer();

    bool Init(int monitor_index = 0, int target_width = 0, int target_height = 0);
    bool SetTargetResolution(int target_width, int target_height);
    void Shutdown();

    int Width() const { return out_width_; }
    int Height() const { return out_height_; }
    int SrcWidth() const { return src_width_; }
    int SrcHeight() const { return src_height_; }
    int DesktopWidth() const { return desktop_width_ > 0 ? desktop_width_ : src_width_; }
    int DesktopHeight() const { return desktop_height_ > 0 ? desktop_height_ : src_height_; }
    int MonitorIndex() const { return monitor_index_; }
    int MonitorLeft() const { return monitor_left_; }
    int MonitorTop() const { return monitor_top_; }
    const std::vector<MonitorEntry>& Monitors() const { return monitors_; }

    bool HasFrame() const { return has_frame_; }
    bool HasCPUFrame() const { return has_cpu_frame_; }
    bool IsDeviceLost() const { return device_lost_; }
    const uint8_t* NV12Data() const { return nv12_.data(); }
    int NV12Size() const { return static_cast<int>(nv12_.size()); }
    bool UsingGDI() const { return use_gdi_ || temp_gdi_fallback_; }
    bool UsingVideoProcessor() const { return use_vp_ && !temp_gdi_fallback_; }

    ID3D11Device* D3D11Device() const { return device_; }
    bool CanZeroCopy() const {
        return !use_gdi_ && !temp_gdi_fallback_ && use_vp_ &&
               device_ != nullptr && vp_out_tex_[0] != nullptr;
    }
    void SetZeroCopyMode(bool enabled) { zero_copy_mode_ = enabled; }
    bool ZeroCopyMode() const { return zero_copy_mode_; }
    bool HasGPUFrame() const { return has_gpu_frame_ && last_gpu_tex_ != nullptr; }
    ID3D11Texture2D* LastGPUTexture() const { return last_gpu_tex_; }
    bool ReadbackLastGPUTextureToNV12();

    // Captures a frame into the internal NV12 buffer or GPU VP output ring.
    // Returns:
    //   1 : new frame captured
    //   0 : timeout / unchanged frame
    //  -1 : error (caller may retry)
    //  -2 : D3D11 device removed/reset (caller must re-init device and encoder)
    int Capture(int timeout_ms, bool force_initial);

    static std::vector<MonitorEntry> EnumerateMonitors();
    static void ComputeOutputSize(int src_w, int src_h, int req_w, int req_h, int& out_w, int& out_h);

private:
    bool InitDXGI(int target_width, int target_height);
    bool RecreateDuplication(bool skip_enum = false);
    bool InitVideoProcessor();
    void ReleaseVideoProcessor();
    void ReleaseDXGI();
    bool InitGDI(int target_width, int target_height);
    void ReleaseGDI();
    bool SyncInputDesktop();
    bool CheckDeviceLost(HRESULT hr);
    int AcquireFreeVPSlot();
    int CaptureDXGI(int timeout_ms, bool force_initial);
    int CaptureGDI();
    int CaptureGDIOnce();
    void ConvertBGRAtoNV12(const uint8_t* bgra, int stride);
    void ConvertBGRAtoNV12Scaled(const uint8_t* bgra, int stride);

    std::vector<MonitorEntry> monitors_;
    int monitor_index_ = 0;
    int adapter_index_ = -1;
    int output_index_ = -1;
    int monitor_left_ = 0;
    int monitor_top_ = 0;
    int desktop_width_ = 0;
    int desktop_height_ = 0;

    int src_width_ = 0;
    int src_height_ = 0;
    int out_width_ = 0;
    int out_height_ = 0;
    int req_width_ = 0;
    int req_height_ = 0;
    DXGI_FORMAT dupl_format_ = DXGI_FORMAT_B8G8R8A8_UNORM;
    bool has_frame_ = false;
    bool has_cpu_frame_ = false;
    bool device_lost_ = false;
    bool use_gdi_ = false;
    bool use_vp_ = false;
    bool temp_gdi_fallback_ = false;
    int dxgi_retry_ticks_ = 0;
    std::chrono::steady_clock::time_point last_desk_sync_{};
    bool has_desk_sync_ = false;
    std::wstring current_desktop_name_;

    // D3D11 / DXGI
    ID3D11Device* device_ = nullptr;
    ID3D11DeviceContext* context_ = nullptr;
    IDXGIOutputDuplication* dupl_ = nullptr;
    ID3D11Texture2D* staging_ = nullptr;

    // D3D11 Video Processor (GPU scaling + BGRA -> NV12)
    static constexpr int kVPOutRingSize = 6;
    ID3D11VideoDevice* video_device_ = nullptr;
    ID3D11VideoContext* video_context_ = nullptr;
    ID3D11VideoProcessorEnumerator* vp_enum_ = nullptr;
    ID3D11VideoProcessor* vp_ = nullptr;
    ID3D11Texture2D* vp_in_tex_ = nullptr;
    ID3D11VideoProcessorInputView* vp_in_view_ = nullptr;
    ID3D11Texture2D* vp_out_tex_[kVPOutRingSize] = {};
    ID3D11VideoProcessorOutputView* vp_out_view_[kVPOutRingSize] = {};
    ULONG vp_out_base_ref_[kVPOutRingSize] = {};
    int vp_ring_idx_ = 0;
    ID3D11Texture2D* last_gpu_tex_ = nullptr;
    bool has_gpu_frame_ = false;
    bool zero_copy_mode_ = false;
    ID3D11Texture2D* nv12_staging_ = nullptr;

    // GDI fallback
    HDC screen_dc_ = nullptr;
    HDC mem_dc_ = nullptr;
    HBITMAP dib_ = nullptr;
    HGDIOBJ old_bmp_ = nullptr;
    void* dib_bits_ = nullptr;

    std::vector<uint8_t> nv12_;
    std::vector<int> scale_x_lut_;
    int scale_lut_sw_ = 0;
    int scale_lut_dw_ = 0;
};
