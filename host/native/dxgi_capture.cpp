#include "dxgi_capture.h"
#include <d3d10.h>
#include <algorithm>
#include <cstdio>
#include <cstring>
#if defined(__SSE2__) || defined(_M_X64)
#include <emmintrin.h>
#endif

static std::string WideToUTF8(const WCHAR* ws) {
    if (!ws || !*ws) return "";
    int needed = WideCharToMultiByte(CP_UTF8, 0, ws, -1, nullptr, 0, nullptr, nullptr);
    if (needed <= 1) return "";
    std::string s(static_cast<size_t>(needed - 1), '\0');
    WideCharToMultiByte(CP_UTF8, 0, ws, -1, s.data(), needed, nullptr, nullptr);
    return s;
}

struct EnumMonCtx {
    std::vector<MonitorEntry> entries;
};

static BOOL CALLBACK Win32MonitorEnumProc(HMONITOR hmon, HDC, LPRECT, LPARAM data) {
    auto* ctx = reinterpret_cast<EnumMonCtx*>(data);
    MONITORINFOEXW mi{};
    mi.cbSize = sizeof(mi);
    if (!GetMonitorInfoW(hmon, &mi)) {
        return TRUE;
    }
    MonitorEntry e;
    e.adapter_index = -1;
    e.output_index = -1;
    e.left = mi.rcMonitor.left;
    e.top = mi.rcMonitor.top;
    e.width = (mi.rcMonitor.right - mi.rcMonitor.left);
    e.height = (mi.rcMonitor.bottom - mi.rcMonitor.top);
    e.is_primary = (mi.dwFlags & MONITORINFOF_PRIMARY) != 0;
    e.name = WideToUTF8(mi.szDevice);
    ctx->entries.push_back(e);
    return TRUE;
}

static void SortAndLabelMonitors(std::vector<MonitorEntry>& entries) {
    std::sort(entries.begin(), entries.end(), [](const MonitorEntry& a, const MonitorEntry& b) {
        if (a.is_primary != b.is_primary) return a.is_primary > b.is_primary;
        if (a.left != b.left) return a.left < b.left;
        return a.top < b.top;
    });
    for (size_t i = 0; i < entries.size(); ++i) {
        entries[i].index = static_cast<int>(i);
        char label[64];
        if (entries[i].is_primary) {
            std::snprintf(label, sizeof(label), "显示器 %d (主屏)", static_cast<int>(i + 1));
        } else {
            std::snprintf(label, sizeof(label), "显示器 %d", static_cast<int>(i + 1));
        }
        entries[i].name = label;
    }
}

std::vector<MonitorEntry> ScreenCapturer::EnumerateMonitors() {
    std::vector<MonitorEntry> hw_entries;
    std::vector<MonitorEntry> sw_entries;

    IDXGIFactory1* factory = nullptr;
    if (SUCCEEDED(CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(&factory))) && factory) {
        IDXGIAdapter1* adapter = nullptr;
        for (UINT ai = 0; factory->EnumAdapters1(ai, &adapter) != DXGI_ERROR_NOT_FOUND; ++ai) {
            DXGI_ADAPTER_DESC1 adesc{};
            adapter->GetDesc1(&adesc);
            bool is_sw = (adesc.Flags & DXGI_ADAPTER_FLAG_SOFTWARE) != 0;

            IDXGIOutput* output = nullptr;
            for (UINT oi = 0; adapter->EnumOutputs(oi, &output) != DXGI_ERROR_NOT_FOUND; ++oi) {
                DXGI_OUTPUT_DESC odesc{};
                if (SUCCEEDED(output->GetDesc(&odesc)) && odesc.AttachedToDesktop) {
                    MonitorEntry e;
                    e.adapter_index = static_cast<int>(ai);
                    e.output_index = static_cast<int>(oi);
                    e.left = odesc.DesktopCoordinates.left;
                    e.top = odesc.DesktopCoordinates.top;
                    e.width = odesc.DesktopCoordinates.right - odesc.DesktopCoordinates.left;
                    e.height = odesc.DesktopCoordinates.bottom - odesc.DesktopCoordinates.top;
                    e.is_primary = (e.left == 0 && e.top == 0);
                    e.name = WideToUTF8(odesc.DeviceName);
                    if (e.width > 0 && e.height > 0) {
                        if (is_sw) {
                            sw_entries.push_back(e);
                        } else {
                            hw_entries.push_back(e);
                        }
                    }
                }
                output->Release();
            }
            adapter->Release();
        }
        factory->Release();
    }

    auto contains_rect = [](const std::vector<MonitorEntry>& list, const MonitorEntry& e) {
        for (const auto& x : list) {
            if (x.left == e.left && x.top == e.top && x.width == e.width && x.height == e.height) {
                return true;
            }
        }
        return false;
    };

    std::vector<MonitorEntry> result = std::move(hw_entries);
    for (auto& sw : sw_entries) {
        if (!contains_rect(result, sw)) {
            result.push_back(std::move(sw));
        }
    }

    EnumMonCtx ctx;
    EnumDisplayMonitors(nullptr, nullptr, Win32MonitorEnumProc, reinterpret_cast<LPARAM>(&ctx));
    for (auto& wm : ctx.entries) {
        if (wm.width > 0 && wm.height > 0 && !contains_rect(result, wm)) {
            result.push_back(std::move(wm));
        }
    }

    if (result.empty()) {
        MonitorEntry fallback;
        fallback.left = 0;
        fallback.top = 0;
        fallback.width = GetSystemMetrics(SM_CXSCREEN);
        fallback.height = GetSystemMetrics(SM_CYSCREEN);
        fallback.is_primary = true;
        result.push_back(fallback);
    }

    SortAndLabelMonitors(result);
    return result;
}

void ScreenCapturer::ComputeOutputSize(int src_w, int src_h, int req_w, int req_h, int& out_w, int& out_h) {
    src_w = std::clamp(src_w & ~1, 2, 16384);
    src_h = std::clamp(src_h & ~1, 2, 16384);
    if (req_w > 16384) req_w = 16384;
    if (req_h > 16384) req_h = 16384;

    if (req_w <= 0 && req_h <= 0) {
        out_w = src_w;
        out_h = src_h;
        return;
    }

    if (req_h > 0 && req_w <= 0) {
        if (req_h >= src_h) {
            out_w = src_w;
            out_h = src_h;
            return;
        }
        out_h = std::max(64, req_h & ~1);
        int64_t scaled_w = (static_cast<int64_t>(src_w) * out_h) / src_h;
        out_w = std::max(64, static_cast<int>(scaled_w) & ~1);
        return;
    }

    if (req_w > 0 && req_h <= 0) {
        if (req_w >= src_w) {
            out_w = src_w;
            out_h = src_h;
            return;
        }
        out_w = std::max(64, req_w & ~1);
        int64_t scaled_h = (static_cast<int64_t>(src_h) * out_w) / src_w;
        out_h = std::max(64, static_cast<int>(scaled_h) & ~1);
        return;
    }

    out_w = std::max(64, req_w & ~1);
    out_h = std::max(64, req_h & ~1);
}

ScreenCapturer::ScreenCapturer() = default;

ScreenCapturer::~ScreenCapturer() {
    Shutdown();
}

bool ScreenCapturer::Init(int monitor_index, int target_width, int target_height) {
    Shutdown();

    monitors_ = EnumerateMonitors();
    if (monitor_index < 0 || monitor_index >= static_cast<int>(monitors_.size())) {
        monitor_index = 0;
    }
    const MonitorEntry& mon = monitors_[monitor_index];
    monitor_index_ = mon.index;
    adapter_index_ = mon.adapter_index;
    output_index_ = mon.output_index;
    monitor_left_ = mon.left;
    monitor_top_ = mon.top;
    req_width_ = target_width;
    req_height_ = target_height;

    if (InitDXGI(target_width, target_height)) {
        use_gdi_ = false;
        nv12_.resize(static_cast<size_t>(out_width_) * out_height_ * 3 / 2);
        return true;
    }
    ReleaseDXGI();

    if (InitGDI(target_width, target_height)) {
        use_gdi_ = true;
        use_vp_ = false;
        nv12_.resize(static_cast<size_t>(out_width_) * out_height_ * 3 / 2);
        return true;
    }
    ReleaseGDI();
    return false;
}

bool ScreenCapturer::SetTargetResolution(int target_width, int target_height) {
    req_width_ = target_width;
    req_height_ = target_height;

    if (use_gdi_ || !device_ || !dupl_) {
        has_frame_ = false;
        has_cpu_frame_ = false;
        has_gpu_frame_ = false;
        last_gpu_tex_ = nullptr;
        scale_lut_sw_ = 0;
        scale_lut_dw_ = 0;
        if (InitGDI(target_width, target_height)) {
            nv12_.resize(static_cast<size_t>(out_width_) * out_height_ * 3 / 2);
            return true;
        }
        return false;
    }

    int new_out_w = 0;
    int new_out_h = 0;
    ComputeOutputSize(src_width_, src_height_, target_width, target_height, new_out_w, new_out_h);
    if (new_out_w == out_width_ && new_out_h == out_height_) {
        return true;
    }

    out_width_ = new_out_w;
    out_height_ = new_out_h;
    has_frame_ = false;
    has_cpu_frame_ = false;
    has_gpu_frame_ = false;
    last_gpu_tex_ = nullptr;
    scale_lut_sw_ = 0;
    scale_lut_dw_ = 0;
    nv12_.resize(static_cast<size_t>(out_width_) * out_height_ * 3 / 2);

    if (temp_gdi_fallback_) {
        InitGDI(target_width, target_height);
    }

    // Reuse existing ID3D11Device and IDXGIOutputDuplication; only rebuild VideoProcessor outputs.
    ReleaseVideoProcessor();
    if (!temp_gdi_fallback_ && InitVideoProcessor()) {
        use_vp_ = true;
        return true;
    }
    ReleaseVideoProcessor();
    if (device_lost_) {
        return false;
    }
    use_vp_ = false;

    if (staging_) {
        D3D11_TEXTURE2D_DESC sd{};
        staging_->GetDesc(&sd);
        if (sd.Width != static_cast<UINT>(src_width_) || sd.Height != static_cast<UINT>(src_height_)) {
            staging_->Release();
            staging_ = nullptr;
        }
    }
    if (!staging_) {
        D3D11_TEXTURE2D_DESC td{};
        td.Width = static_cast<UINT>(src_width_);
        td.Height = static_cast<UINT>(src_height_);
        td.MipLevels = 1;
        td.ArraySize = 1;
        td.Format = dupl_format_;
        td.SampleDesc.Count = 1;
        td.Usage = D3D11_USAGE_STAGING;
        td.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
        HRESULT hr = device_->CreateTexture2D(&td, nullptr, &staging_);
        if (FAILED(hr) || !staging_) {
            CheckDeviceLost(hr);
            return false;
        }
    }
    return true;
}

void ScreenCapturer::Shutdown() {
    ReleaseDXGI();
    ReleaseGDI();
    nv12_.clear();
    src_width_ = 0;
    src_height_ = 0;
    desktop_width_ = 0;
    desktop_height_ = 0;
    out_width_ = 0;
    out_height_ = 0;
    has_frame_ = false;
    has_cpu_frame_ = false;
    device_lost_ = false;
    use_gdi_ = false;
    use_vp_ = false;
    temp_gdi_fallback_ = false;
    dxgi_retry_ticks_ = 0;
    last_gpu_tex_ = nullptr;
    has_gpu_frame_ = false;
    zero_copy_mode_ = false;
    scale_x_lut_.clear();
    scale_lut_sw_ = 0;
    scale_lut_dw_ = 0;
}

bool ScreenCapturer::InitDXGI(int target_width, int target_height) {
    if (adapter_index_ < 0 || output_index_ < 0) {
        std::fprintf(stderr, "[dxgi] no DXGI adapter/output matched for monitor %d\n", monitor_index_);
        return false;
    }

    IDXGIFactory1* factory = nullptr;
    HRESULT hr = CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(&factory));
    if (FAILED(hr) || !factory) {
        std::fprintf(stderr, "[dxgi] CreateDXGIFactory1 failed: 0x%08lx\n", static_cast<unsigned long>(hr));
        return false;
    }

    IDXGIAdapter1* adapter = nullptr;
    hr = factory->EnumAdapters1(static_cast<UINT>(adapter_index_), &adapter);
    factory->Release();
    if (FAILED(hr) || !adapter) {
        std::fprintf(stderr, "[dxgi] EnumAdapters1(%d) failed: 0x%08lx\n", adapter_index_, static_cast<unsigned long>(hr));
        return false;
    }

    DXGI_ADAPTER_DESC1 adesc{};
    adapter->GetDesc1(&adesc);
    std::string adapter_name = WideToUTF8(adesc.Description);

    D3D_FEATURE_LEVEL feature_levels[] = {
        D3D_FEATURE_LEVEL_11_1,
        D3D_FEATURE_LEVEL_11_0,
        D3D_FEATURE_LEVEL_10_1,
        D3D_FEATURE_LEVEL_10_0,
    };
    D3D_FEATURE_LEVEL selected = D3D_FEATURE_LEVEL_11_0;

    // pAdapter != nullptr requires D3D_DRIVER_TYPE_UNKNOWN.
    hr = D3D11CreateDevice(
        adapter,
        D3D_DRIVER_TYPE_UNKNOWN,
        nullptr,
        D3D11_CREATE_DEVICE_BGRA_SUPPORT | D3D11_CREATE_DEVICE_VIDEO_SUPPORT,
        feature_levels,
        sizeof(feature_levels) / sizeof(feature_levels[0]),
        D3D11_SDK_VERSION,
        &device_,
        &selected,
        &context_);
    if (FAILED(hr) || !device_ || !context_) {
        std::fprintf(stderr, "[dxgi] D3D11CreateDevice(VIDEO_SUPPORT) on %s (adapter=%d) failed: 0x%08lx, retrying\n",
                     adapter_name.c_str(), adapter_index_, static_cast<unsigned long>(hr));
        hr = D3D11CreateDevice(
            adapter,
            D3D_DRIVER_TYPE_UNKNOWN,
            nullptr,
            D3D11_CREATE_DEVICE_BGRA_SUPPORT,
            feature_levels,
            sizeof(feature_levels) / sizeof(feature_levels[0]),
            D3D11_SDK_VERSION,
            &device_,
            &selected,
            &context_);
    }
    adapter->Release();

    if (FAILED(hr) || !device_ || !context_) {
        std::fprintf(stderr, "[dxgi] D3D11CreateDevice on %s (adapter=%d) failed: 0x%08lx\n",
                     adapter_name.c_str(), adapter_index_, static_cast<unsigned long>(hr));
        return false;
    }

    ID3D10Multithread* mt = nullptr;
    if (SUCCEEDED(device_->QueryInterface(__uuidof(ID3D10Multithread), reinterpret_cast<void**>(&mt))) && mt) {
        mt->SetMultithreadProtected(TRUE);
        mt->Release();
    }

    std::fprintf(stderr, "[dxgi] selected adapter=%d (%s) output=%d\n",
                 adapter_index_, adapter_name.c_str(), output_index_);
    req_width_ = target_width;
    req_height_ = target_height;
    return RecreateDuplication(true);
}

bool ScreenCapturer::CheckDeviceLost(HRESULT hr) {
    if (hr == DXGI_ERROR_DEVICE_REMOVED || hr == DXGI_ERROR_DEVICE_RESET) {
        device_lost_ = true;
        return true;
    }
    if (device_) {
        HRESULT reason = device_->GetDeviceRemovedReason();
        if (FAILED(reason)) {
            device_lost_ = true;
            return true;
        }
    }
    return false;
}

int ScreenCapturer::AcquireFreeVPSlot() {
    for (int attempt = 0; attempt < kVPOutRingSize; ++attempt) {
        int idx = (vp_ring_idx_ + attempt) % kVPOutRingSize;
        if (!vp_out_tex_[idx] || !vp_out_view_[idx]) continue;
        vp_out_tex_[idx]->AddRef();
        ULONG ref = vp_out_tex_[idx]->Release();
        if (ref <= vp_out_base_ref_[idx]) {
            vp_ring_idx_ = (idx + 1) % kVPOutRingSize;
            return idx;
        }
    }
    return -1;
}

bool ScreenCapturer::RecreateDuplication(bool skip_enum) {
    ReleaseVideoProcessor();
    if (dupl_) {
        dupl_->Release();
        dupl_ = nullptr;
    }
    if (staging_) {
        staging_->Release();
        staging_ = nullptr;
    }
    if (!device_ || output_index_ < 0) {
        return false;
    }

    IDXGIDevice* dxgi_device = nullptr;
    HRESULT hr = device_->QueryInterface(__uuidof(IDXGIDevice), reinterpret_cast<void**>(&dxgi_device));
    if (FAILED(hr) || !dxgi_device) {
        CheckDeviceLost(hr);
        return false;
    }

    IDXGIAdapter* adapter = nullptr;
    hr = dxgi_device->GetAdapter(&adapter);
    dxgi_device->Release();
    if (FAILED(hr) || !adapter) {
        CheckDeviceLost(hr);
        return false;
    }

    IDXGIOutput* output = nullptr;
    hr = adapter->EnumOutputs(static_cast<UINT>(output_index_), &output);
    adapter->Release();
    if (FAILED(hr) || !output) {
        CheckDeviceLost(hr);
        return false;
    }

    DXGI_OUTPUT_DESC odesc{};
    if (SUCCEEDED(output->GetDesc(&odesc))) {
        monitor_left_ = odesc.DesktopCoordinates.left;
        monitor_top_ = odesc.DesktopCoordinates.top;
        desktop_width_ = odesc.DesktopCoordinates.right - odesc.DesktopCoordinates.left;
        desktop_height_ = odesc.DesktopCoordinates.bottom - odesc.DesktopCoordinates.top;
    }

    if (!skip_enum) {
        monitors_ = EnumerateMonitors();
    }
    bool matched_mon = false;
    for (const auto& m : monitors_) {
        if (m.adapter_index == adapter_index_ && m.output_index == output_index_) {
            monitor_index_ = m.index;
            matched_mon = true;
            break;
        }
    }
    if (!matched_mon) {
        for (const auto& m : monitors_) {
            if (m.left == monitor_left_ && m.top == monitor_top_ &&
                m.width == desktop_width_ && m.height == desktop_height_) {
                monitor_index_ = m.index;
                break;
            }
        }
    }

    IDXGIOutput1* output1 = nullptr;
    hr = output->QueryInterface(__uuidof(IDXGIOutput1), reinterpret_cast<void**>(&output1));
    output->Release();
    if (FAILED(hr) || !output1) {
        CheckDeviceLost(hr);
        return false;
    }

    hr = output1->DuplicateOutput(device_, &dupl_);
    output1->Release();
    if (FAILED(hr) || !dupl_) {
        std::fprintf(stderr, "[dxgi] DuplicateOutput(adapter=%d, output=%d) failed: 0x%08lx\n",
                     adapter_index_, output_index_, static_cast<unsigned long>(hr));
        CheckDeviceLost(hr);
        return false;
    }

    DXGI_OUTDUPL_DESC desc{};
    dupl_->GetDesc(&desc);
    dupl_format_ = desc.ModeDesc.Format != DXGI_FORMAT_UNKNOWN
                       ? desc.ModeDesc.Format
                       : DXGI_FORMAT_B8G8R8A8_UNORM;
    src_width_ = static_cast<int>(desc.ModeDesc.Width) & ~1;
    src_height_ = static_cast<int>(desc.ModeDesc.Height) & ~1;
    if (src_width_ <= 0 || src_height_ <= 0) {
        std::fprintf(stderr, "[dxgi] invalid output dimensions: %dx%d\n", src_width_, src_height_);
        return false;
    }

    int old_out_w = out_width_;
    int old_out_h = out_height_;
    ComputeOutputSize(src_width_, src_height_, req_width_, req_height_, out_width_, out_height_);
    if (old_out_w != out_width_ || old_out_h != out_height_) {
        has_cpu_frame_ = false;
        has_frame_ = false;
        scale_lut_sw_ = 0;
        scale_lut_dw_ = 0;
    }
    nv12_.resize(static_cast<size_t>(out_width_) * out_height_ * 3 / 2);

    // Try GPU VideoProcessor for hardware scaling + BGRA->NV12 first.
    if (InitVideoProcessor()) {
        use_vp_ = true;
        return true;
    }
    ReleaseVideoProcessor();
    if (device_lost_) {
        return false;
    }
    use_vp_ = false;

    // Fallback: BGRA staging texture + CPU conversion/scaling.
    D3D11_TEXTURE2D_DESC td{};
    td.Width = static_cast<UINT>(desc.ModeDesc.Width);
    td.Height = static_cast<UINT>(desc.ModeDesc.Height);
    td.MipLevels = 1;
    td.ArraySize = 1;
    td.Format = desc.ModeDesc.Format;
    td.SampleDesc.Count = 1;
    td.Usage = D3D11_USAGE_STAGING;
    td.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
    hr = device_->CreateTexture2D(&td, nullptr, &staging_);
    if (FAILED(hr) || !staging_) {
        CheckDeviceLost(hr);
        return false;
    }
    return true;
}

bool ScreenCapturer::InitVideoProcessor() {
    if (!device_ || !context_) return false;

    HRESULT hr = device_->QueryInterface(__uuidof(ID3D11VideoDevice), reinterpret_cast<void**>(&video_device_));
    if (FAILED(hr) || !video_device_) {
        std::fprintf(stderr, "[dxgi-vp] QueryInterface(ID3D11VideoDevice) failed: 0x%08lx\n", static_cast<unsigned long>(hr));
        return false;
    }

    hr = context_->QueryInterface(__uuidof(ID3D11VideoContext), reinterpret_cast<void**>(&video_context_));
    if (FAILED(hr) || !video_context_) {
        std::fprintf(stderr, "[dxgi-vp] QueryInterface(ID3D11VideoContext) failed: 0x%08lx\n", static_cast<unsigned long>(hr));
        return false;
    }

    D3D11_VIDEO_PROCESSOR_CONTENT_DESC cdesc{};
    cdesc.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
    cdesc.InputWidth = static_cast<UINT>(src_width_);
    cdesc.InputHeight = static_cast<UINT>(src_height_);
    cdesc.OutputWidth = static_cast<UINT>(out_width_);
    cdesc.OutputHeight = static_cast<UINT>(out_height_);
    cdesc.Usage = D3D11_VIDEO_USAGE_OPTIMAL_SPEED;

    hr = video_device_->CreateVideoProcessorEnumerator(&cdesc, &vp_enum_);
    if (FAILED(hr) || !vp_enum_) {
        std::fprintf(stderr, "[dxgi-vp] CreateVideoProcessorEnumerator failed: 0x%08lx\n", static_cast<unsigned long>(hr));
        return false;
    }

    UINT in_flags = 0;
    UINT out_flags = 0;
    DXGI_FORMAT vp_in_fmt = dupl_format_;
    if (FAILED(vp_enum_->CheckVideoProcessorFormat(vp_in_fmt, &in_flags)) ||
        !(in_flags & D3D11_VIDEO_PROCESSOR_FORMAT_SUPPORT_INPUT)) {
        std::fprintf(stderr, "[dxgi-vp] unsupported input format=%u flags=0x%x\n",
                     static_cast<unsigned>(vp_in_fmt), in_flags);
        return false;
    }
    if (FAILED(vp_enum_->CheckVideoProcessorFormat(DXGI_FORMAT_NV12, &out_flags)) ||
        !(out_flags & D3D11_VIDEO_PROCESSOR_FORMAT_SUPPORT_OUTPUT)) {
        std::fprintf(stderr, "[dxgi-vp] unsupported NV12 output flags=0x%x\n", out_flags);
        return false;
    }

    hr = video_device_->CreateVideoProcessor(vp_enum_, 0, &vp_);
    if (FAILED(hr) || !vp_) {
        std::fprintf(stderr, "[dxgi-vp] CreateVideoProcessor failed: 0x%08lx\n", static_cast<unsigned long>(hr));
        return false;
    }

    // Input texture (matches duplication format, default usage)
    D3D11_TEXTURE2D_DESC in_td{};
    in_td.Width = static_cast<UINT>(src_width_);
    in_td.Height = static_cast<UINT>(src_height_);
    in_td.MipLevels = 1;
    in_td.ArraySize = 1;
    in_td.Format = vp_in_fmt;
    in_td.SampleDesc.Count = 1;
    in_td.Usage = D3D11_USAGE_DEFAULT;
    in_td.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
    hr = device_->CreateTexture2D(&in_td, nullptr, &vp_in_tex_);
    if (FAILED(hr) || !vp_in_tex_) {
        std::fprintf(stderr, "[dxgi-vp] CreateTexture2D(vp_in) failed: 0x%08lx\n", static_cast<unsigned long>(hr));
        return false;
    }

    D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC ivd{};
    ivd.FourCC = 0;
    ivd.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
    ivd.Texture2D.MipSlice = 0;
    ivd.Texture2D.ArraySlice = 0;
    hr = video_device_->CreateVideoProcessorInputView(vp_in_tex_, vp_enum_, &ivd, &vp_in_view_);
    if (FAILED(hr) || !vp_in_view_) return false;

    // Output texture ring (NV12, default usage) for zero-copy sharing with hardware MFT.
    D3D11_TEXTURE2D_DESC out_td{};
    out_td.Width = static_cast<UINT>(out_width_);
    out_td.Height = static_cast<UINT>(out_height_);
    out_td.MipLevels = 1;
    out_td.ArraySize = 1;
    out_td.Format = DXGI_FORMAT_NV12;
    out_td.SampleDesc.Count = 1;
    out_td.Usage = D3D11_USAGE_DEFAULT;
    out_td.MiscFlags = 0;

    D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC ovd{};
    ovd.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
    ovd.Texture2D.MipSlice = 0;

    for (int i = 0; i < kVPOutRingSize; ++i) {
        out_td.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
        hr = device_->CreateTexture2D(&out_td, nullptr, &vp_out_tex_[i]);
        if (FAILED(hr) || !vp_out_tex_[i]) {
            out_td.BindFlags = D3D11_BIND_RENDER_TARGET;
            hr = device_->CreateTexture2D(&out_td, nullptr, &vp_out_tex_[i]);
        }
        if (FAILED(hr) || !vp_out_tex_[i]) {
            std::fprintf(stderr, "[dxgi-vp] CreateTexture2D(vp_out[%d]) failed: 0x%08lx\n",
                         i, static_cast<unsigned long>(hr));
            return false;
        }
        hr = video_device_->CreateVideoProcessorOutputView(vp_out_tex_[i], vp_enum_, &ovd, &vp_out_view_[i]);
        if (FAILED(hr) || !vp_out_view_[i]) {
            std::fprintf(stderr, "[dxgi-vp] CreateVideoProcessorOutputView[%d] failed: 0x%08lx\n",
                         i, static_cast<unsigned long>(hr));
            CheckDeviceLost(hr);
            return false;
        }
        // Record baseline COM refcount (self + output view, if driver counts view as external ref).
        vp_out_tex_[i]->AddRef();
        vp_out_base_ref_[i] = vp_out_tex_[i]->Release();
    }
    vp_ring_idx_ = 0;
    last_gpu_tex_ = nullptr;
    has_gpu_frame_ = false;

    // Staging texture (NV12, CPU read)
    D3D11_TEXTURE2D_DESC st_td{};
    st_td.Width = static_cast<UINT>(out_width_);
    st_td.Height = static_cast<UINT>(out_height_);
    st_td.MipLevels = 1;
    st_td.ArraySize = 1;
    st_td.Format = DXGI_FORMAT_NV12;
    st_td.SampleDesc.Count = 1;
    st_td.Usage = D3D11_USAGE_STAGING;
    st_td.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
    hr = device_->CreateTexture2D(&st_td, nullptr, &nv12_staging_);
    if (FAILED(hr) || !nv12_staging_) {
        CheckDeviceLost(hr);
        return false;
    }

    // Configure color space: full-range RGB -> studio-range BT.709 (>=720p) or BT.601 YCbCr
    const bool use_bt709 = (out_height_ >= 720 || out_width_ >= 1280);
    D3D11_VIDEO_PROCESSOR_COLOR_SPACE in_cs{};
    in_cs.Usage = 0;
    in_cs.RGB_Range = 0; // full range 0..255
    in_cs.YCbCr_Matrix = 0;
    in_cs.Nominal_Range = D3D11_VIDEO_PROCESSOR_NOMINAL_RANGE_0_255;
    video_context_->VideoProcessorSetStreamColorSpace(vp_, 0, &in_cs);

    D3D11_VIDEO_PROCESSOR_COLOR_SPACE out_cs{};
    out_cs.Usage = 0;
    out_cs.RGB_Range = 0;
    out_cs.YCbCr_Matrix = use_bt709 ? 1 : 0; // 1 = BT.709, 0 = BT.601
    out_cs.Nominal_Range = D3D11_VIDEO_PROCESSOR_NOMINAL_RANGE_16_235;
    video_context_->VideoProcessorSetOutputColorSpace(vp_, &out_cs);

    RECT src_rect = {0, 0, src_width_, src_height_};
    RECT dst_rect = {0, 0, out_width_, out_height_};
    video_context_->VideoProcessorSetStreamFrameFormat(vp_, 0, D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE);
    video_context_->VideoProcessorSetStreamSourceRect(vp_, 0, TRUE, &src_rect);
    video_context_->VideoProcessorSetStreamDestRect(vp_, 0, TRUE, &dst_rect);
    video_context_->VideoProcessorSetOutputTargetRect(vp_, TRUE, &dst_rect);
    video_context_->VideoProcessorSetStreamAutoProcessingMode(vp_, 0, FALSE);
    return true;
}

void ScreenCapturer::ReleaseVideoProcessor() {
    if (nv12_staging_) { nv12_staging_->Release(); nv12_staging_ = nullptr; }
    for (int i = 0; i < kVPOutRingSize; ++i) {
        if (vp_out_view_[i]) { vp_out_view_[i]->Release(); vp_out_view_[i] = nullptr; }
        if (vp_out_tex_[i]) { vp_out_tex_[i]->Release(); vp_out_tex_[i] = nullptr; }
        vp_out_base_ref_[i] = 0;
    }
    vp_ring_idx_ = 0;
    last_gpu_tex_ = nullptr;
    has_gpu_frame_ = false;
    if (!has_cpu_frame_) {
        has_frame_ = false;
    }
    if (vp_in_view_) { vp_in_view_->Release(); vp_in_view_ = nullptr; }
    if (vp_in_tex_) { vp_in_tex_->Release(); vp_in_tex_ = nullptr; }
    if (vp_) { vp_->Release(); vp_ = nullptr; }
    if (vp_enum_) { vp_enum_->Release(); vp_enum_ = nullptr; }
    if (video_context_) { video_context_->Release(); video_context_ = nullptr; }
    if (video_device_) { video_device_->Release(); video_device_ = nullptr; }
    use_vp_ = false;
}

bool ScreenCapturer::ReadbackLastGPUTextureToNV12() {
    if (!device_ || !context_ || !nv12_staging_ || !last_gpu_tex_ || out_width_ <= 0 || out_height_ <= 0) {
        return false;
    }
    const size_t need = static_cast<size_t>(out_width_) * out_height_ * 3 / 2;
    if (nv12_.size() != need) {
        nv12_.resize(need);
    }
    context_->CopyResource(nv12_staging_, last_gpu_tex_);
    D3D11_MAPPED_SUBRESOURCE mapped{};
    HRESULT hr = context_->Map(nv12_staging_, 0, D3D11_MAP_READ, 0, &mapped);
    if (FAILED(hr) || !mapped.pData) {
        CheckDeviceLost(hr);
        return false;
    }
    bool ok = false;
    if (mapped.RowPitch >= static_cast<UINT>(out_width_)) {
        const uint8_t* src_y = static_cast<const uint8_t*>(mapped.pData);
        const uint8_t* src_uv = src_y + static_cast<size_t>(mapped.RowPitch) * out_height_;
        uint8_t* dst_y = nv12_.data();
        uint8_t* dst_uv = dst_y + static_cast<size_t>(out_width_) * out_height_;
        for (int row = 0; row < out_height_; ++row) {
            std::memcpy(dst_y + static_cast<size_t>(row) * out_width_,
                        src_y + static_cast<size_t>(row) * mapped.RowPitch,
                        static_cast<size_t>(out_width_));
        }
        int uv_rows = out_height_ / 2;
        for (int row = 0; row < uv_rows; ++row) {
            std::memcpy(dst_uv + static_cast<size_t>(row) * out_width_,
                        src_uv + static_cast<size_t>(row) * mapped.RowPitch,
                        static_cast<size_t>(out_width_));
        }
        has_cpu_frame_ = true;
        ok = true;
    }
    context_->Unmap(nv12_staging_, 0);
    return ok;
}

void ScreenCapturer::ReleaseDXGI() {
    ReleaseVideoProcessor();
    if (staging_) { staging_->Release(); staging_ = nullptr; }
    if (dupl_) { dupl_->Release(); dupl_ = nullptr; }
    if (context_) { context_->Release(); context_ = nullptr; }
    if (device_) { device_->Release(); device_ = nullptr; }
}

bool ScreenCapturer::InitGDI(int target_width, int target_height) {
    ReleaseGDI();
    screen_dc_ = GetDC(nullptr);
    if (!screen_dc_) return false;

    if (monitor_index_ >= 0 && monitor_index_ < static_cast<int>(monitors_.size())) {
        const MonitorEntry& mon = monitors_[monitor_index_];
        monitor_left_ = mon.left;
        monitor_top_ = mon.top;
        desktop_width_ = mon.width;
        desktop_height_ = mon.height;
        src_width_ = mon.width & ~1;
        src_height_ = mon.height & ~1;
    } else {
        monitor_left_ = 0;
        monitor_top_ = 0;
        desktop_width_ = GetSystemMetrics(SM_CXSCREEN);
        desktop_height_ = GetSystemMetrics(SM_CYSCREEN);
        src_width_ = desktop_width_ & ~1;
        src_height_ = desktop_height_ & ~1;
    }
    if (src_width_ <= 0 || src_height_ <= 0) return false;

    ComputeOutputSize(src_width_, src_height_, target_width, target_height, out_width_, out_height_);

    mem_dc_ = CreateCompatibleDC(screen_dc_);
    if (!mem_dc_) {
        ReleaseGDI();
        return false;
    }

    BITMAPINFO bmi{};
    bmi.bmiHeader.biSize = sizeof(BITMAPINFOHEADER);
    bmi.bmiHeader.biWidth = src_width_;
    bmi.bmiHeader.biHeight = -src_height_; // top-down
    bmi.bmiHeader.biPlanes = 1;
    bmi.bmiHeader.biBitCount = 32;
    bmi.bmiHeader.biCompression = BI_RGB;

    dib_ = CreateDIBSection(screen_dc_, &bmi, DIB_RGB_COLORS, &dib_bits_, nullptr, 0);
    if (!dib_ || !dib_bits_) {
        ReleaseGDI();
        return false;
    }

    old_bmp_ = SelectObject(mem_dc_, dib_);
    nv12_.resize(static_cast<size_t>(out_width_) * out_height_ * 3 / 2);
    has_cpu_frame_ = false;
    has_gpu_frame_ = false;
    last_gpu_tex_ = nullptr;
    has_frame_ = false;
    return true;
}

void ScreenCapturer::ReleaseGDI() {
    if (mem_dc_ && old_bmp_) {
        SelectObject(mem_dc_, old_bmp_);
        old_bmp_ = nullptr;
    }
    if (dib_) {
        DeleteObject(dib_);
        dib_ = nullptr;
        dib_bits_ = nullptr;
    }
    if (mem_dc_) {
        DeleteDC(mem_dc_);
        mem_dc_ = nullptr;
    }
    if (screen_dc_) {
        ReleaseDC(nullptr, screen_dc_);
        screen_dc_ = nullptr;
    }
}

bool ScreenCapturer::SyncInputDesktop() {
    auto get_desk_name = [](HDESK hDesk) -> std::wstring {
        if (!hDesk) return L"";
        wchar_t buf[128]{};
        DWORD needed = 0;
        if (GetUserObjectInformationW(hDesk, UOI_NAME, buf, sizeof(buf) - sizeof(wchar_t), &needed)) {
            return std::wstring(buf);
        }
        return L"";
    };

    HDESK hInput = OpenInputDesktop(0, FALSE, GENERIC_READ | DESKTOP_READOBJECTS | DESKTOP_SWITCHDESKTOP);
    if (!hInput) {
        hInput = OpenInputDesktop(0, FALSE, MAXIMUM_ALLOWED);
    }
    if (!hInput) {
        return false;
    }

    std::wstring input_name = get_desk_name(hInput);
    std::wstring thread_name = get_desk_name(GetThreadDesktop(GetCurrentThreadId()));
    bool same = !input_name.empty() && _wcsicmp(input_name.c_str(), thread_name.c_str()) == 0;
    if (same) {
        CloseDesktop(hInput);
        if (current_desktop_name_.empty()) {
            current_desktop_name_ = input_name;
        }
        return false;
    }

    BOOL ok = SetThreadDesktop(hInput);
    CloseDesktop(hInput);
    if (!ok) {
        return false;
    }
    bool changed = current_desktop_name_.empty() || _wcsicmp(current_desktop_name_.c_str(), input_name.c_str()) != 0;
    current_desktop_name_ = input_name;
    return changed;
}

int ScreenCapturer::Capture(int timeout_ms, bool force_initial) {
    auto now = std::chrono::steady_clock::now();
    bool desk_changed = false;
    if (!has_desk_sync_ || (now - last_desk_sync_) >= std::chrono::milliseconds(500)) {
        last_desk_sync_ = now;
        has_desk_sync_ = true;
        desk_changed = SyncInputDesktop();
    }
    if (desk_changed) {
        std::fprintf(stderr, "[capture] input desktop changed, resetting capturer\n");
        ReleaseGDI();
        ReleaseVideoProcessor();
        if (dupl_) {
            dupl_->Release();
            dupl_ = nullptr;
        }
        if (staging_) {
            staging_->Release();
            staging_ = nullptr;
        }
        if (use_gdi_) {
            InitGDI(req_width_, req_height_);
        } else if (RecreateDuplication()) {
            temp_gdi_fallback_ = false;
            dxgi_retry_ticks_ = 0;
        } else if (device_lost_) {
            return -2;
        } else {
            temp_gdi_fallback_ = true;
            dxgi_retry_ticks_ = 0;
            InitGDI(req_width_, req_height_);
        }
    }

    if (use_gdi_) {
        return CaptureGDI();
    }
    if (temp_gdi_fallback_) {
        dxgi_retry_ticks_++;
        if (dxgi_retry_ticks_ >= 20) {
            dxgi_retry_ticks_ = 0;
            if (RecreateDuplication()) {
                temp_gdi_fallback_ = false;
                ReleaseGDI();
                return CaptureDXGI(timeout_ms, force_initial);
            }
            if (device_lost_) {
                return -2;
            }
        }
        return CaptureGDI();
    }
    int r = CaptureDXGI(timeout_ms, force_initial);
    if (r == -2) {
        return -2;
    }
    if (r == 0 && force_initial && !has_frame_) {
        // Desktop is completely static on first frame; grab once via temporary GDI DC/DIB
        // without mutating DXGI dimensions or retaining a large DIB in memory.
        return CaptureGDIOnce();
    }
    return r;
}

int ScreenCapturer::CaptureDXGI(int timeout_ms, bool /*force_initial*/) {
    if (device_lost_) {
        return -2;
    }
    if (!dupl_ || (!use_vp_ && !staging_)) {
        if (!RecreateDuplication()) {
            if (device_lost_) {
                return -2;
            }
            temp_gdi_fallback_ = true;
            dxgi_retry_ticks_ = 0;
            if (InitGDI(req_width_, req_height_)) {
                return CaptureGDI();
            }
            return -1;
        }
    }

    IDXGIResource* resource = nullptr;
    DXGI_OUTDUPL_FRAME_INFO info{};
    HRESULT hr = dupl_->AcquireNextFrame(static_cast<UINT>(std::max(0, timeout_ms)), &info, &resource);
    if (hr == DXGI_ERROR_WAIT_TIMEOUT) {
        return 0;
    }
    if (hr == DXGI_ERROR_DEVICE_REMOVED || hr == DXGI_ERROR_DEVICE_RESET) {
        std::fprintf(stderr, "[dxgi] AcquireNextFrame device lost: 0x%08lx\n", static_cast<unsigned long>(hr));
        device_lost_ = true;
        return -2;
    }
    if (hr == DXGI_ERROR_ACCESS_LOST || hr == E_ACCESSDENIED) {
        if (CheckDeviceLost(hr)) {
            std::fprintf(stderr, "[dxgi] device removed during ACCESS_LOST\n");
            return -2;
        }
        SyncInputDesktop();
        if (RecreateDuplication()) {
            temp_gdi_fallback_ = false;
            return 0;
        }
        if (device_lost_) {
            return -2;
        }
        temp_gdi_fallback_ = true;
        dxgi_retry_ticks_ = 0;
        if (InitGDI(req_width_, req_height_)) {
            return CaptureGDI();
        }
        return 0;
    }
    if (FAILED(hr) || !resource) {
        if (CheckDeviceLost(hr)) {
            std::fprintf(stderr, "[dxgi] AcquireNextFrame failed with device lost: 0x%08lx\n",
                         static_cast<unsigned long>(hr));
            return -2;
        }
        return -1;
    }

    // Skip pointer-only updates when we already have a frame.
    if (has_frame_ && info.LastPresentTime.QuadPart == 0) {
        resource->Release();
        dupl_->ReleaseFrame();
        return 0;
    }

    ID3D11Texture2D* tex = nullptr;
    hr = resource->QueryInterface(__uuidof(ID3D11Texture2D), reinterpret_cast<void**>(&tex));
    resource->Release();
    if (FAILED(hr) || !tex) {
        dupl_->ReleaseFrame();
        if (CheckDeviceLost(hr)) {
            return -2;
        }
        return -1;
    }

    bool ok = false;
    bool frame_released = false;
    if (use_vp_) {
        D3D11_TEXTURE2D_DESC tex_desc{};
        tex->GetDesc(&tex_desc);
        if (tex_desc.Width < static_cast<UINT>(src_width_) ||
            tex_desc.Height < static_cast<UINT>(src_height_)) {
            std::fprintf(stderr, "[dxgi-vp] texture smaller than expected (%ux%u < %dx%d), recreating duplication\n",
                         tex_desc.Width, tex_desc.Height, src_width_, src_height_);
            tex->Release();
            tex = nullptr;
            dupl_->ReleaseFrame();
            frame_released = true;
            if (!RecreateDuplication() && device_lost_) {
                return -2;
            }
            return 0;
        }

        D3D11_BOX box{};
        box.left = 0;
        box.top = 0;
        box.front = 0;
        box.right = static_cast<UINT>(src_width_);
        box.bottom = static_cast<UINT>(src_height_);
        box.back = 1;
        context_->CopySubresourceRegion(vp_in_tex_, 0, 0, 0, 0, tex, 0, &box);

        // Release DWM desktop frame lock immediately after GPU copy.
        tex->Release();
        tex = nullptr;
        dupl_->ReleaseFrame();
        frame_released = true;

        const int slot = AcquireFreeVPSlot();
        if (slot < 0) {
            // All ring textures are currently held by async MFT; skip this frame to avoid race.
            return 0;
        }

        D3D11_VIDEO_PROCESSOR_STREAM stream{};
        stream.Enable = TRUE;
        stream.pInputSurface = vp_in_view_;

        hr = video_context_->VideoProcessorBlt(vp_, vp_out_view_[slot], 0, 1, &stream);
        if (SUCCEEDED(hr)) {
            last_gpu_tex_ = vp_out_tex_[slot];
            has_gpu_frame_ = true;
            if (zero_copy_mode_) {
                // Non-blocking submit so the hardware MFT observes the VP output texture immediately.
                context_->Flush();
                has_frame_ = true;
                ok = true;
            } else {
                ok = ReadbackLastGPUTextureToNV12();
                if (ok) {
                    has_frame_ = true;
                } else if (device_lost_) {
                    return -2;
                }
            }
        } else {
            if (CheckDeviceLost(hr)) {
                std::fprintf(stderr, "[dxgi-vp] VideoProcessorBlt device lost: 0x%08lx\n",
                             static_cast<unsigned long>(hr));
                return -2;
            }
            // Runtime VideoProcessor failure: drop VP and fall back to BGRA staging next time.
            ReleaseVideoProcessor();
            tex_desc.Usage = D3D11_USAGE_STAGING;
            tex_desc.BindFlags = 0;
            tex_desc.MiscFlags = 0;
            tex_desc.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
            HRESULT chr = device_->CreateTexture2D(&tex_desc, nullptr, &staging_);
            if (FAILED(chr) && CheckDeviceLost(chr)) {
                return -2;
            }
            return 0;
        }
    }

    if (!ok && !use_vp_ && staging_ && tex) {
        context_->CopyResource(staging_, tex);
        // Release DWM desktop frame lock immediately after GPU copy.
        tex->Release();
        tex = nullptr;
        dupl_->ReleaseFrame();
        frame_released = true;

        D3D11_MAPPED_SUBRESOURCE mapped{};
        hr = context_->Map(staging_, 0, D3D11_MAP_READ, 0, &mapped);
        if (SUCCEEDED(hr) && mapped.pData) {
            if (mapped.RowPitch >= static_cast<UINT>(src_width_) * 4) {
                if (src_width_ == out_width_ && src_height_ == out_height_) {
                    ConvertBGRAtoNV12(static_cast<const uint8_t*>(mapped.pData), static_cast<int>(mapped.RowPitch));
                } else {
                    ConvertBGRAtoNV12Scaled(static_cast<const uint8_t*>(mapped.pData), static_cast<int>(mapped.RowPitch));
                }
                has_gpu_frame_ = false;
                last_gpu_tex_ = nullptr;
                has_cpu_frame_ = true;
                has_frame_ = true;
                ok = true;
            }
            context_->Unmap(staging_, 0);
        } else if (CheckDeviceLost(hr)) {
            std::fprintf(stderr, "[dxgi] staging Map device lost: 0x%08lx\n", static_cast<unsigned long>(hr));
            return -2;
        }
    }

    if (tex) tex->Release();
    if (!frame_released) dupl_->ReleaseFrame();
    return ok ? 1 : -1;
}

int ScreenCapturer::CaptureGDI() {
    if (!screen_dc_ || !mem_dc_ || !dib_bits_) {
        if (!InitGDI(req_width_, req_height_)) return -1;
    }
    if (BitBlt(mem_dc_, 0, 0, src_width_, src_height_, screen_dc_, monitor_left_, monitor_top_, SRCCOPY)) {
        if (src_width_ == out_width_ && src_height_ == out_height_) {
            ConvertBGRAtoNV12(static_cast<const uint8_t*>(dib_bits_), src_width_ * 4);
        } else {
            ConvertBGRAtoNV12Scaled(static_cast<const uint8_t*>(dib_bits_), src_width_ * 4);
        }
        has_gpu_frame_ = false;
        last_gpu_tex_ = nullptr;
        has_cpu_frame_ = true;
        has_frame_ = true;
        return 1;
    }
    return -1;
}

int ScreenCapturer::CaptureGDIOnce() {
    if (src_width_ <= 0 || src_height_ <= 0 || out_width_ <= 0 || out_height_ <= 0) {
        return 0;
    }
    HDC sdc = GetDC(nullptr);
    if (!sdc) return 0;
    HDC mdc = CreateCompatibleDC(sdc);
    if (!mdc) {
        ReleaseDC(nullptr, sdc);
        return 0;
    }
    BITMAPINFO bmi{};
    bmi.bmiHeader.biSize = sizeof(BITMAPINFOHEADER);
    bmi.bmiHeader.biWidth = src_width_;
    bmi.bmiHeader.biHeight = -src_height_; // top-down
    bmi.bmiHeader.biPlanes = 1;
    bmi.bmiHeader.biBitCount = 32;
    bmi.bmiHeader.biCompression = BI_RGB;
    void* bits = nullptr;
    HBITMAP bmp = CreateDIBSection(sdc, &bmi, DIB_RGB_COLORS, &bits, nullptr, 0);
    if (!bmp || !bits) {
        if (bmp) DeleteObject(bmp);
        DeleteDC(mdc);
        ReleaseDC(nullptr, sdc);
        return 0;
    }
    HGDIOBJ old = SelectObject(mdc, bmp);
    int ret = 0;
    if (BitBlt(mdc, 0, 0, src_width_, src_height_, sdc, monitor_left_, monitor_top_, SRCCOPY)) {
        if (use_vp_ && zero_copy_mode_ && context_ && video_context_ && vp_ && vp_in_tex_ &&
            vp_out_tex_[0] && dupl_format_ == DXGI_FORMAT_B8G8R8A8_UNORM) {
            const int slot = AcquireFreeVPSlot();
            if (slot >= 0) {
                context_->UpdateSubresource(vp_in_tex_, 0, nullptr, bits, static_cast<UINT>(src_width_ * 4), 0);
                D3D11_VIDEO_PROCESSOR_STREAM stream{};
                stream.Enable = TRUE;
                stream.pInputSurface = vp_in_view_;
                HRESULT hr = video_context_->VideoProcessorBlt(vp_, vp_out_view_[slot], 0, 1, &stream);
                if (SUCCEEDED(hr)) {
                    context_->Flush();
                    last_gpu_tex_ = vp_out_tex_[slot];
                    has_gpu_frame_ = true;
                    has_frame_ = true;
                    ret = 1;
                } else if (CheckDeviceLost(hr)) {
                    ret = -2;
                }
            }
        }
        if (ret == 0) {
            nv12_.resize(static_cast<size_t>(out_width_) * out_height_ * 3 / 2);
            if (src_width_ == out_width_ && src_height_ == out_height_) {
                ConvertBGRAtoNV12(static_cast<const uint8_t*>(bits), src_width_ * 4);
            } else {
                ConvertBGRAtoNV12Scaled(static_cast<const uint8_t*>(bits), src_width_ * 4);
            }
            has_gpu_frame_ = false;
            last_gpu_tex_ = nullptr;
            has_cpu_frame_ = true;
            has_frame_ = true;
            ret = 1;
        }
    }
    SelectObject(mdc, old);
    DeleteObject(bmp);
    DeleteDC(mdc);
    ReleaseDC(nullptr, sdc);
    return ret;
}

static inline uint8_t clamp_u8(int v) {
    if (v < 0) return 0;
    if (v > 255) return 255;
    return static_cast<uint8_t>(v);
}

#if defined(__SSE2__) || defined(_M_X64)
// Converts an 8x2 block of BGRA pixels into 8x2 Y + 4 UV pairs (NV12, studio-range BT.709 or BT.601).
template <bool BT709>
static inline void Convert8PixelsBGRAtoNV12_SSE2(
    const __m128i p0_lo, const __m128i p0_hi,
    const __m128i p1_lo, const __m128i p1_hi,
    uint8_t* y0_out, uint8_t* y1_out, uint8_t* uv_out) {
    const __m128i mask_ff = _mm_set1_epi32(0xFF);
    const __m128i c_y_r = _mm_set1_epi16(BT709 ? 47 : 66);
    const __m128i c_y_g = _mm_set1_epi16(BT709 ? 157 : 129);
    const __m128i c_y_b = _mm_set1_epi16(BT709 ? 16 : 25);
    const __m128i c_u_r = _mm_set1_epi16(BT709 ? -26 : -38);
    const __m128i c_u_g = _mm_set1_epi16(BT709 ? -86 : -74);
    const __m128i c_u_b = _mm_set1_epi16(112);
    const __m128i c_v_r = _mm_set1_epi16(112);
    const __m128i c_v_g = _mm_set1_epi16(BT709 ? -102 : -94);
    const __m128i c_v_b = _mm_set1_epi16(BT709 ? -10 : -18);
    const __m128i c_128 = _mm_set1_epi16(128);
    const __m128i c_16 = _mm_set1_epi16(16);

    const __m128i b0 = _mm_packs_epi32(_mm_and_si128(p0_lo, mask_ff), _mm_and_si128(p0_hi, mask_ff));
    const __m128i g0 = _mm_packs_epi32(_mm_and_si128(_mm_srli_epi32(p0_lo, 8), mask_ff),
                                       _mm_and_si128(_mm_srli_epi32(p0_hi, 8), mask_ff));
    const __m128i r0 = _mm_packs_epi32(_mm_and_si128(_mm_srli_epi32(p0_lo, 16), mask_ff),
                                       _mm_and_si128(_mm_srli_epi32(p0_hi, 16), mask_ff));

    const __m128i b1 = _mm_packs_epi32(_mm_and_si128(p1_lo, mask_ff), _mm_and_si128(p1_hi, mask_ff));
    const __m128i g1 = _mm_packs_epi32(_mm_and_si128(_mm_srli_epi32(p1_lo, 8), mask_ff),
                                       _mm_and_si128(_mm_srli_epi32(p1_hi, 8), mask_ff));
    const __m128i r1 = _mm_packs_epi32(_mm_and_si128(_mm_srli_epi32(p1_lo, 16), mask_ff),
                                       _mm_and_si128(_mm_srli_epi32(p1_hi, 16), mask_ff));

    // Max Y sum = 220*255 + 128 = 56228 (< 65536), so unsigned shift _mm_srli_epi16 is required.
    const __m128i y0_sum = _mm_add_epi16(_mm_add_epi16(_mm_mullo_epi16(r0, c_y_r), _mm_mullo_epi16(g0, c_y_g)),
                                         _mm_add_epi16(_mm_mullo_epi16(b0, c_y_b), c_128));
    const __m128i y1_sum = _mm_add_epi16(_mm_add_epi16(_mm_mullo_epi16(r1, c_y_r), _mm_mullo_epi16(g1, c_y_g)),
                                         _mm_add_epi16(_mm_mullo_epi16(b1, c_y_b), c_128));
    const __m128i y0_u16 = _mm_add_epi16(_mm_srli_epi16(y0_sum, 8), c_16);
    const __m128i y1_u16 = _mm_add_epi16(_mm_srli_epi16(y1_sum, 8), c_16);
    _mm_storel_epi64(reinterpret_cast<__m128i*>(y0_out), _mm_packus_epi16(y0_u16, y0_u16));
    _mm_storel_epi64(reinterpret_cast<__m128i*>(y1_out), _mm_packus_epi16(y1_u16, y1_u16));

    // 2x2 average of R, G, B into 4 lower 16-bit lanes.
    const __m128i mask_ffff = _mm_set1_epi32(0xFFFF);
    const __m128i r_pair = _mm_add_epi16(r0, r1);
    const __m128i g_pair = _mm_add_epi16(g0, g1);
    const __m128i b_pair = _mm_add_epi16(b0, b1);
    const __m128i r_avg32 = _mm_srli_epi32(_mm_add_epi32(_mm_and_si128(r_pair, mask_ffff), _mm_srli_epi32(r_pair, 16)), 2);
    const __m128i g_avg32 = _mm_srli_epi32(_mm_add_epi32(_mm_and_si128(g_pair, mask_ffff), _mm_srli_epi32(g_pair, 16)), 2);
    const __m128i b_avg32 = _mm_srli_epi32(_mm_add_epi32(_mm_and_si128(b_pair, mask_ffff), _mm_srli_epi32(b_pair, 16)), 2);
    const __m128i r_avg = _mm_packs_epi32(r_avg32, _mm_setzero_si128());
    const __m128i g_avg = _mm_packs_epi32(g_avg32, _mm_setzero_si128());
    const __m128i b_avg = _mm_packs_epi32(b_avg32, _mm_setzero_si128());

    // Signed U/V sums lie in [-28432, 28688], fitting signed int16 cleanly.
    const __m128i u_sum = _mm_add_epi16(
        _mm_add_epi16(_mm_mullo_epi16(r_avg, c_u_r), _mm_mullo_epi16(g_avg, c_u_g)),
        _mm_add_epi16(_mm_mullo_epi16(b_avg, c_u_b), c_128));
    const __m128i v_sum = _mm_add_epi16(
        _mm_add_epi16(_mm_mullo_epi16(r_avg, c_v_r), _mm_mullo_epi16(g_avg, c_v_g)),
        _mm_add_epi16(_mm_mullo_epi16(b_avg, c_v_b), c_128));
    const __m128i u16 = _mm_add_epi16(_mm_srai_epi16(u_sum, 8), c_128);
    const __m128i v16 = _mm_add_epi16(_mm_srai_epi16(v_sum, 8), c_128);
    const __m128i uv16 = _mm_unpacklo_epi16(u16, v16);
    _mm_storel_epi64(reinterpret_cast<__m128i*>(uv_out), _mm_packus_epi16(uv16, uv16));
}
#endif

// Fast integer studio-range BGRA -> NV12 conversion (1:1 size; BT.709 for >=720p, BT.601 otherwise).
void ScreenCapturer::ConvertBGRAtoNV12(const uint8_t* bgra, int stride) {
    const int w = out_width_;
    const int h = out_height_;
    const bool bt709 = (h >= 720 || w >= 1280);
    const int cy_r = bt709 ? 47 : 66;
    const int cy_g = bt709 ? 157 : 129;
    const int cy_b = bt709 ? 16 : 25;
    const int cu_r = bt709 ? -26 : -38;
    const int cu_g = bt709 ? -86 : -74;
    const int cv_g = bt709 ? -102 : -94;
    const int cv_b = bt709 ? -10 : -18;
    uint8_t* y_plane = nv12_.data();
    uint8_t* uv_plane = y_plane + static_cast<size_t>(w) * h;

    for (int j = 0; j < h; j += 2) {
        const uint8_t* row0 = bgra + static_cast<size_t>(j) * stride;
        const uint8_t* row1 = bgra + static_cast<size_t>(j + 1) * stride;
        uint8_t* y0 = y_plane + static_cast<size_t>(j) * w;
        uint8_t* y1 = y0 + w;
        uint8_t* uv = uv_plane + static_cast<size_t>(j / 2) * w;

        int i = 0;
#if defined(__SSE2__) || defined(_M_X64)
        for (; i + 8 <= w; i += 8) {
            const __m128i p0_lo = _mm_loadu_si128(reinterpret_cast<const __m128i*>(row0 + i * 4));
            const __m128i p0_hi = _mm_loadu_si128(reinterpret_cast<const __m128i*>(row0 + i * 4 + 16));
            const __m128i p1_lo = _mm_loadu_si128(reinterpret_cast<const __m128i*>(row1 + i * 4));
            const __m128i p1_hi = _mm_loadu_si128(reinterpret_cast<const __m128i*>(row1 + i * 4 + 16));
            if (bt709) {
                Convert8PixelsBGRAtoNV12_SSE2<true>(p0_lo, p0_hi, p1_lo, p1_hi, y0 + i, y1 + i, uv + i);
            } else {
                Convert8PixelsBGRAtoNV12_SSE2<false>(p0_lo, p0_hi, p1_lo, p1_hi, y0 + i, y1 + i, uv + i);
            }
        }
#endif
        for (; i < w; i += 2) {
            const uint8_t* p00 = row0 + i * 4;
            const uint8_t* p01 = p00 + 4;
            const uint8_t* p10 = row1 + i * 4;
            const uint8_t* p11 = p10 + 4;

            int b00 = p00[0], g00 = p00[1], r00 = p00[2];
            int b01 = p01[0], g01 = p01[1], r01 = p01[2];
            int b10 = p10[0], g10 = p10[1], r10 = p10[2];
            int b11 = p11[0], g11 = p11[1], r11 = p11[2];

            y0[i]     = clamp_u8(((cy_r * r00 + cy_g * g00 + cy_b * b00 + 128) >> 8) + 16);
            y0[i + 1] = clamp_u8(((cy_r * r01 + cy_g * g01 + cy_b * b01 + 128) >> 8) + 16);
            y1[i]     = clamp_u8(((cy_r * r10 + cy_g * g10 + cy_b * b10 + 128) >> 8) + 16);
            y1[i + 1] = clamp_u8(((cy_r * r11 + cy_g * g11 + cy_b * b11 + 128) >> 8) + 16);

            int r = (r00 + r01 + r10 + r11) >> 2;
            int g = (g00 + g01 + g10 + g11) >> 2;
            int b = (b00 + b01 + b10 + b11) >> 2;

            uv[i]     = clamp_u8(((cu_r * r + cu_g * g + 112 * b + 128) >> 8) + 128);
            uv[i + 1] = clamp_u8(((112 * r + cv_g * g + cv_b * b + 128) >> 8) + 128);
        }
    }
}

// Nearest-neighbor scaled integer studio-range BGRA -> NV12 fallback (LUT + SSE2; BT.709 for >=720p, BT.601 otherwise).
void ScreenCapturer::ConvertBGRAtoNV12Scaled(const uint8_t* bgra, int stride) {
    const int sw = src_width_;
    const int sh = src_height_;
    const int dw = out_width_;
    const int dh = out_height_;
    const bool bt709 = (dh >= 720 || dw >= 1280);
    const int cy_r = bt709 ? 47 : 66;
    const int cy_g = bt709 ? 157 : 129;
    const int cy_b = bt709 ? 16 : 25;
    const int cu_r = bt709 ? -26 : -38;
    const int cu_g = bt709 ? -86 : -74;
    const int cv_g = bt709 ? -102 : -94;
    const int cv_b = bt709 ? -10 : -18;

    if (scale_lut_sw_ != sw || scale_lut_dw_ != dw || static_cast<int>(scale_x_lut_.size()) != dw) {
        scale_x_lut_.resize(static_cast<size_t>(dw));
        for (int i = 0; i < dw; ++i) {
            int sx = static_cast<int>((static_cast<int64_t>(i) * sw) / dw);
            if (sx >= sw) sx = sw - 1;
            scale_x_lut_[static_cast<size_t>(i)] = sx * 4;
        }
        scale_lut_sw_ = sw;
        scale_lut_dw_ = dw;
    }

    const int* x_lut = scale_x_lut_.data();
    uint8_t* y_plane = nv12_.data();
    uint8_t* uv_plane = y_plane + static_cast<size_t>(dw) * dh;

    for (int j = 0; j < dh; j += 2) {
        int sy0 = static_cast<int>((static_cast<int64_t>(j) * sh) / dh);
        int sy1 = static_cast<int>((static_cast<int64_t>(j + 1) * sh) / dh);
        if (sy0 >= sh) sy0 = sh - 1;
        if (sy1 >= sh) sy1 = sh - 1;
        const uint8_t* row0 = bgra + static_cast<size_t>(sy0) * stride;
        const uint8_t* row1 = bgra + static_cast<size_t>(sy1) * stride;
        uint8_t* y0 = y_plane + static_cast<size_t>(j) * dw;
        uint8_t* y1 = y0 + dw;
        uint8_t* uv = uv_plane + static_cast<size_t>(j / 2) * dw;

        int i = 0;
#if defined(__SSE2__) || defined(_M_X64)
        for (; i + 8 <= dw; i += 8) {
            auto load_px = [](const uint8_t* row, int off) -> int32_t {
                uint32_t px;
                std::memcpy(&px, row + off, sizeof(px));
                return static_cast<int32_t>(px);
            };
            const __m128i p0_lo = _mm_set_epi32(
                load_px(row0, x_lut[i + 3]), load_px(row0, x_lut[i + 2]),
                load_px(row0, x_lut[i + 1]), load_px(row0, x_lut[i + 0]));
            const __m128i p0_hi = _mm_set_epi32(
                load_px(row0, x_lut[i + 7]), load_px(row0, x_lut[i + 6]),
                load_px(row0, x_lut[i + 5]), load_px(row0, x_lut[i + 4]));
            const __m128i p1_lo = _mm_set_epi32(
                load_px(row1, x_lut[i + 3]), load_px(row1, x_lut[i + 2]),
                load_px(row1, x_lut[i + 1]), load_px(row1, x_lut[i + 0]));
            const __m128i p1_hi = _mm_set_epi32(
                load_px(row1, x_lut[i + 7]), load_px(row1, x_lut[i + 6]),
                load_px(row1, x_lut[i + 5]), load_px(row1, x_lut[i + 4]));
            if (bt709) {
                Convert8PixelsBGRAtoNV12_SSE2<true>(p0_lo, p0_hi, p1_lo, p1_hi, y0 + i, y1 + i, uv + i);
            } else {
                Convert8PixelsBGRAtoNV12_SSE2<false>(p0_lo, p0_hi, p1_lo, p1_hi, y0 + i, y1 + i, uv + i);
            }
        }
#endif
        for (; i < dw; i += 2) {
            const int off0 = x_lut[i];
            const int off1 = x_lut[i + 1];

            const uint8_t* p00 = row0 + off0;
            const uint8_t* p01 = row0 + off1;
            const uint8_t* p10 = row1 + off0;
            const uint8_t* p11 = row1 + off1;

            int b00 = p00[0], g00 = p00[1], r00 = p00[2];
            int b01 = p01[0], g01 = p01[1], r01 = p01[2];
            int b10 = p10[0], g10 = p10[1], r10 = p10[2];
            int b11 = p11[0], g11 = p11[1], r11 = p11[2];

            y0[i]     = clamp_u8(((cy_r * r00 + cy_g * g00 + cy_b * b00 + 128) >> 8) + 16);
            y0[i + 1] = clamp_u8(((cy_r * r01 + cy_g * g01 + cy_b * b01 + 128) >> 8) + 16);
            y1[i]     = clamp_u8(((cy_r * r10 + cy_g * g10 + cy_b * b10 + 128) >> 8) + 16);
            y1[i + 1] = clamp_u8(((cy_r * r11 + cy_g * g11 + cy_b * b11 + 128) >> 8) + 16);

            int r = (r00 + r01 + r10 + r11) >> 2;
            int g = (g00 + g01 + g10 + g11) >> 2;
            int b = (b00 + b01 + b10 + b11) >> 2;

            uv[i]     = clamp_u8(((cu_r * r + cu_g * g + 112 * b + 128) >> 8) + 128);
            uv[i + 1] = clamp_u8(((112 * r + cv_g * g + cv_b * b + 128) >> 8) + 128);
        }
    }
}
