#include "mf_encoder.h"
#include "mf_guids.h"
#include <codecapi.h>
#include <d3d11.h>
#include <mferror.h>
#include <objbase.h>
#include <algorithm>
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstdio>
#include <cstring>
#include <deque>
#include <mutex>
#include <vector>

class MFTEventCallback final : public IMFAsyncCallback {
public:
    MFTEventCallback() : event_handle_(CreateEventW(nullptr, TRUE, FALSE, nullptr)) {}

    ~MFTEventCallback() {
        Stop();
        if (event_handle_) {
            CloseHandle(event_handle_);
            event_handle_ = nullptr;
        }
    }

    STDMETHODIMP QueryInterface(REFIID riid, void** ppv) override {
        if (!ppv) return E_POINTER;
        if (riid == __uuidof(IUnknown) || riid == __uuidof(IMFAsyncCallback)) {
            *ppv = static_cast<IMFAsyncCallback*>(this);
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

    STDMETHODIMP GetParameters(DWORD*, DWORD*) override {
        return E_NOTIMPL;
    }

    STDMETHODIMP Invoke(IMFAsyncResult* result) override {
        IMFMediaEventGenerator* gen = nullptr;
        {
            std::lock_guard<std::mutex> lock(mtx_);
            if (stopped_ || !gen_) {
                return S_OK;
            }
            gen = gen_;
            gen->AddRef();
            active_callbacks_++;
        }

        struct ActiveGuard {
            MFTEventCallback* self;
            IMFMediaEventGenerator* gen;
            ~ActiveGuard() {
                if (gen) {
                    gen->Release();
                }
                std::lock_guard<std::mutex> lock(self->mtx_);
                self->active_callbacks_--;
                if (self->active_callbacks_ == 0) {
                    self->cv_.notify_all();
                }
            }
        } guard{this, gen};

        IMFMediaEvent* ev = nullptr;
        HRESULT hr = gen->EndGetEvent(result, &ev);
        if (SUCCEEDED(hr) && ev) {
            MediaEventType met = MEUnknown;
            ev->GetType(&met);
            ev->Release();

            bool rearm = false;
            {
                std::lock_guard<std::mutex> lock(mtx_);
                if (!stopped_) {
                    queue_.push_back(met);
                    rearm = (met != MEError);
                    if (event_handle_) {
                        SetEvent(event_handle_);
                    }
                }
            }
            if (rearm) {
                HRESULT bhr = gen->BeginGetEvent(this, nullptr);
                if (FAILED(bhr)) {
                    std::lock_guard<std::mutex> lock(mtx_);
                    if (!stopped_) {
                        queue_.push_back(MEError);
                        if (event_handle_) {
                            SetEvent(event_handle_);
                        }
                    }
                }
            }
        } else {
            std::lock_guard<std::mutex> lock(mtx_);
            if (!stopped_) {
                queue_.push_back(MEError);
                if (event_handle_) {
                    SetEvent(event_handle_);
                }
            }
        }
        return S_OK;
    }

    bool Start(IMFMediaEventGenerator* gen) {
        if (!gen || !event_handle_) return false;
        {
            std::lock_guard<std::mutex> lock(mtx_);
            if (gen_) {
                gen_->Release();
            }
            gen_ = gen;
            gen_->AddRef();
            stopped_ = false;
            queue_.clear();
            if (event_handle_) {
                ResetEvent(event_handle_);
            }
        }
        HRESULT hr = gen->BeginGetEvent(this, nullptr);
        if (FAILED(hr)) {
            Stop();
            return false;
        }
        return true;
    }

    void Stop() {
        IMFMediaEventGenerator* to_release = nullptr;
        {
            std::unique_lock<std::mutex> lock(mtx_);
            stopped_ = true;
            to_release = gen_;
            gen_ = nullptr;
            if (event_handle_) {
                SetEvent(event_handle_);
            }
            cv_.wait(lock, [this]() { return active_callbacks_ == 0; });
        }
        if (to_release) {
            to_release->Release();
        }
    }

    bool PopEvent(uint32_t timeout_ms, MediaEventType& out_met) {
        const auto deadline = std::chrono::steady_clock::now() + std::chrono::milliseconds(timeout_ms);
        while (true) {
            {
                std::lock_guard<std::mutex> lock(mtx_);
                if (!queue_.empty()) {
                    out_met = queue_.front();
                    queue_.pop_front();
                    if (queue_.empty() && !stopped_ && event_handle_) {
                        ResetEvent(event_handle_);
                    }
                    return true;
                }
                if (stopped_) {
                    return false;
                }
                if (event_handle_) {
                    ResetEvent(event_handle_);
                }
            }
            auto now = std::chrono::steady_clock::now();
            if (!event_handle_ || now >= deadline) {
                return false;
            }
            DWORD rem = static_cast<DWORD>(std::max<int64_t>(
                1, std::chrono::duration_cast<std::chrono::milliseconds>(deadline - now).count()));
            DWORD wr = WaitForSingleObject(event_handle_, rem);
            if (wr == WAIT_TIMEOUT) {
                std::lock_guard<std::mutex> lock(mtx_);
                if (!queue_.empty()) {
                    out_met = queue_.front();
                    queue_.pop_front();
                    if (queue_.empty() && !stopped_ && event_handle_) {
                        ResetEvent(event_handle_);
                    }
                    return true;
                }
                return false;
            }
            if (wr != WAIT_OBJECT_0) {
                return false;
            }
        }
    }

private:
    std::atomic<ULONG> ref_count_{1};
    HANDLE event_handle_ = nullptr;
    std::mutex mtx_;
    std::condition_variable cv_;
    std::deque<MediaEventType> queue_;
    IMFMediaEventGenerator* gen_ = nullptr;
    int active_callbacks_ = 0;
    bool stopped_ = false;
};

static std::string WideToUTF8(const WCHAR* ws) {
    if (!ws || !*ws) return "";
    int needed = WideCharToMultiByte(CP_UTF8, 0, ws, -1, nullptr, 0, nullptr, nullptr);
    if (needed <= 1) return "";
    std::string s(static_cast<size_t>(needed - 1), '\0');
    WideCharToMultiByte(CP_UTF8, 0, ws, -1, s.data(), needed, nullptr, nullptr);
    return s;
}

static bool IsStartCode4(const uint8_t* p, size_t rem) {
    return rem >= 4 && p[0] == 0 && p[1] == 0 && p[2] == 0 && p[3] == 1;
}

static bool IsStartCode3(const uint8_t* p, size_t rem) {
    return rem >= 3 && p[0] == 0 && p[1] == 0 && p[2] == 1;
}

static void AppendStartCode(std::vector<uint8_t>& dst) {
    dst.push_back(0);
    dst.push_back(0);
    dst.push_back(0);
    dst.push_back(1);
}

MFH264Encoder::MFH264Encoder() = default;

MFH264Encoder::~MFH264Encoder() {
    Shutdown();
}

bool MFH264Encoder::ProbeCodec(int codec) {
    MFH264Encoder probe;
    bool ok = probe.InitExact(640, 360, 30, 1000, codec, nullptr);
    bool match = ok && (probe.ActiveCodec() == codec);
    probe.Shutdown();
    return match;
}

bool MFH264Encoder::Init(int width, int height, int fps, int bitrate_kbps, int codec, ID3D11Device* d3d11_device) {
    if (codec == 1) {
        if (InitExact(width, height, fps, bitrate_kbps, 1, d3d11_device)) {
            return true;
        }
        // Fallback to H.264 if HEVC encoder is unavailable.
        return InitExact(width, height, fps, bitrate_kbps, 0, d3d11_device);
    }
    return InitExact(width, height, fps, bitrate_kbps, 0, d3d11_device);
}

bool MFH264Encoder::InitExact(int width, int height, int fps, int bitrate_kbps, int codec, ID3D11Device* d3d11_device) {
    Shutdown();
    codec_ = (codec == 1) ? 1 : 0;
    width_ = std::clamp(width & ~1, 64, 16384);
    height_ = std::clamp(height & ~1, 64, 16384);
    fps_ = std::clamp(fps, 1, 240);
    bitrate_kbps_ = std::clamp(bitrate_kbps, 300, 200000);
    need_idr_ = true;
    last_input_sent_ = false;
    pending_inputs_ = 0;

    HRESULT hr = MFStartup(MF_VERSION, MFSTARTUP_LITE);
    if (FAILED(hr)) {
        return false;
    }
    mf_started_ = true;

    // 1. Try Hardware MFT first (NVENC / AMF / QSV).
    if (!TryCreateMFT(MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_ASYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER, true, codec_, d3d11_device)) {
        // 2. Fallback to Software MFT.
        if (!TryCreateMFT(MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER, false, codec_, nullptr)) {
            Shutdown();
            return false;
        }
    }

    return true;
}

void MFH264Encoder::Shutdown() {
    if (event_cb_) {
        event_cb_->Stop();
    }
    if (codec_api_) {
        codec_api_->Release();
        codec_api_ = nullptr;
    }
    for (int i = 0; i < kCPUInPoolSize; ++i) {
        if (in_bufs_[i]) {
            in_bufs_[i]->Release();
            in_bufs_[i] = nullptr;
        }
        if (in_samples_[i]) {
            in_samples_[i]->Release();
            in_samples_[i] = nullptr;
        }
        in_buf_caps_[i] = 0;
    }
    in_pool_idx_ = 0;
    if (out_mem_buf_) {
        out_mem_buf_->Release();
        out_mem_buf_ = nullptr;
        out_mem_cap_ = 0;
    }
    if (out_sample_) {
        out_sample_->Release();
        out_sample_ = nullptr;
    }
    out_stream_info_ = {};
    out_stream_info_valid_ = false;
    if (event_gen_) {
        event_gen_->Release();
        event_gen_ = nullptr;
    }
    if (mft_) {
        if (streaming_started_) {
            mft_->ProcessMessage(MFT_MESSAGE_COMMAND_FLUSH, 0);
            mft_->ProcessMessage(MFT_MESSAGE_NOTIFY_END_OF_STREAM, 0);
            streaming_started_ = false;
        }
        IMFShutdown* shutdown = nullptr;
        if (SUCCEEDED(mft_->QueryInterface(__uuidof(IMFShutdown), reinterpret_cast<void**>(&shutdown))) && shutdown) {
            shutdown->Shutdown();
            shutdown->Release();
        }
        mft_->Release();
        mft_ = nullptr;
    }
    if (dxgi_mgr_) {
        dxgi_mgr_->Release();
        dxgi_mgr_ = nullptr;
    }
    dxgi_reset_token_ = 0;
    using_zero_copy_ = false;
    if (event_cb_) {
        event_cb_->Release();
        event_cb_ = nullptr;
    }
    if (mf_started_) {
        MFShutdown();
        mf_started_ = false;
    }
    cached_vps_.clear();
    cached_sps_.clear();
    cached_pps_.clear();
    is_async_ = false;
    is_hardware_ = false;
    last_input_sent_ = false;
    pending_inputs_ = 0;
    encoder_name_.clear();
}

bool MFH264Encoder::TryCreateMFT(UINT32 flags, bool hardware, int codec, ID3D11Device* d3d11_device) {
    MFT_REGISTER_TYPE_INFO out_info{};
    out_info.guidMajorType = MFMediaType_Video;
    out_info.guidSubtype = (codec == 1) ? MFVideoFormat_HEVC : MFVideoFormat_H264;

    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    HRESULT hr = MFTEnumEx(MFT_CATEGORY_VIDEO_ENCODER, flags, nullptr, &out_info, &activates, &count);
    if (FAILED(hr) || count == 0 || !activates) {
        return false;
    }

    // Read target adapter LUID so multi-GPU systems prefer the encoder on the capture GPU.
    bool has_target_luid = false;
    UINT64 target_luid = 0;
    if (hardware && d3d11_device) {
        IDXGIDevice* dxgi_dev = nullptr;
        if (SUCCEEDED(d3d11_device->QueryInterface(__uuidof(IDXGIDevice), reinterpret_cast<void**>(&dxgi_dev))) && dxgi_dev) {
            IDXGIAdapter* adapter = nullptr;
            if (SUCCEEDED(dxgi_dev->GetAdapter(&adapter)) && adapter) {
                DXGI_ADAPTER_DESC adesc{};
                if (SUCCEEDED(adapter->GetDesc(&adesc))) {
                    std::memcpy(&target_luid, &adesc.AdapterLuid, sizeof(UINT64));
                    has_target_luid = true;
                }
                adapter->Release();
            }
            dxgi_dev->Release();
        }
    }

    struct CandidateOrder {
        UINT32 idx;
        int priority; // 0 = matching LUID, 1 = LUID absent, 2 = different LUID
    };
    std::vector<CandidateOrder> order;
    order.reserve(count);
    for (UINT32 i = 0; i < count; ++i) {
        int prio = 1;
        if (activates[i] && has_target_luid) {
            UINT64 mft_luid = 0;
            if (SUCCEEDED(activates[i]->GetUINT64(PLUME_MFT_ENUM_ADAPTER_LUID, &mft_luid))) {
                prio = (mft_luid == target_luid) ? 0 : 2;
            }
        }
        order.push_back({i, prio});
    }
    std::stable_sort(order.begin(), order.end(), [](const CandidateOrder& a, const CandidateOrder& b) {
        return a.priority < b.priority;
    });

    bool ok = false;
    for (const auto& entry : order) {
        const UINT32 i = entry.idx;
        if (!activates[i]) continue;

        WCHAR name_buf[128] = {};
        UINT32 name_len = 0;
        activates[i]->GetString(MFT_FRIENDLY_NAME_Attribute, name_buf, 128, &name_len);
        std::string friendly = WideToUTF8(name_buf);

        IMFTransform* candidate = nullptr;
        hr = activates[i]->ActivateObject(__uuidof(IMFTransform), reinterpret_cast<void**>(&candidate));
        if (FAILED(hr) || !candidate) continue;

        IMFAttributes* attrs = nullptr;
        UINT32 async_flag = 0;
        UINT32 d3d11_aware = 0;
        if (SUCCEEDED(candidate->GetAttributes(&attrs)) && attrs) {
            attrs->GetUINT32(MF_TRANSFORM_ASYNC, &async_flag);
            if (async_flag) {
                attrs->SetUINT32(MF_TRANSFORM_ASYNC_UNLOCK, TRUE);
            }
            if (hardware && d3d11_device) {
                if (FAILED(attrs->GetUINT32(MF_SA_D3D11_AWARE, &d3d11_aware)) || !d3d11_aware) {
                    attrs->GetUINT32(MF_SA_D3D_AWARE, &d3d11_aware);
                }
            }
            attrs->Release();
        }

        mft_ = candidate;
        is_async_ = (async_flag != 0);
        is_hardware_ = hardware;
        using_zero_copy_ = false;
        const char* default_name = (codec == 1)
            ? (hardware ? "HW HEVC MFT" : "SW HEVC MFT")
            : (hardware ? "HW H.264 MFT" : "SW H.264 MFT");
        encoder_name_ = friendly.empty() ? default_name : friendly;
        if (is_async_) {
            mft_->QueryInterface(__uuidof(IMFMediaEventGenerator), reinterpret_cast<void**>(&event_gen_));
            if (!event_gen_) {
                IMFShutdown* shutdown = nullptr;
                if (SUCCEEDED(mft_->QueryInterface(__uuidof(IMFShutdown), reinterpret_cast<void**>(&shutdown))) && shutdown) {
                    shutdown->Shutdown();
                    shutdown->Release();
                }
                mft_->Release();
                mft_ = nullptr;
                activates[i]->ShutdownObject();
                is_async_ = false;
                is_hardware_ = false;
                encoder_name_.clear();
                continue;
            }
        }

        // Bind D3D11 device manager for zero-copy input textures before negotiating media types.
        if (hardware && d3d11_device && d3d11_aware) {
            UINT reset_token = 0;
            IMFDXGIDeviceManager* dev_mgr = nullptr;
            hr = MFCreateDXGIDeviceManager(&reset_token, &dev_mgr);
            if (SUCCEEDED(hr) && dev_mgr) {
                hr = dev_mgr->ResetDevice(d3d11_device, reset_token);
                if (SUCCEEDED(hr)) {
                    hr = mft_->ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, reinterpret_cast<ULONG_PTR>(dev_mgr));
                    if (SUCCEEDED(hr)) {
                        dxgi_mgr_ = dev_mgr;
                        dxgi_reset_token_ = reset_token;
                        using_zero_copy_ = true;
                        std::fprintf(stderr, "[mf-enc] zero-copy D3D11 enabled on %s\n", encoder_name_.c_str());
                    } else {
                        std::fprintf(stderr, "[mf-enc] MFT_MESSAGE_SET_D3D_MANAGER failed on %s: 0x%08lx\n",
                                     encoder_name_.c_str(), static_cast<unsigned long>(hr));
                        dev_mgr->Release();
                    }
                } else {
                    std::fprintf(stderr, "[mf-enc] ResetDevice failed on %s: 0x%08lx\n",
                                 encoder_name_.c_str(), static_cast<unsigned long>(hr));
                    dev_mgr->Release();
                }
            } else {
                std::fprintf(stderr, "[mf-enc] MFCreateDXGIDeviceManager failed: 0x%08lx\n",
                             static_cast<unsigned long>(hr));
            }
        }

        mft_->QueryInterface(__uuidof(ICodecAPI), reinterpret_cast<void**>(&codec_api_));

        // Set core low-latency session properties BEFORE negotiating media types.
        ConfigureCodecAPISession();

        bool types_ok = ConfigureTypes();
        if (!types_ok && using_zero_copy_) {
            // Retry on the same hardware MFT without D3D manager if zero-copy type negotiation failed.
            std::fprintf(stderr, "[mf-enc] ConfigureTypes failed with zero-copy on %s, retrying CPU NV12\n",
                         encoder_name_.c_str());
            mft_->ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, 0);
            if (dxgi_mgr_) {
                dxgi_mgr_->Release();
                dxgi_mgr_ = nullptr;
            }
            dxgi_reset_token_ = 0;
            using_zero_copy_ = false;
            ConfigureCodecAPISession();
            types_ok = ConfigureTypes();
        }

        if (types_ok) {
            ConfigureCodecAPIDynamic();
            ExtractSeqHeaderFromOutputType();
            if (SUCCEEDED(mft_->GetOutputStreamInfo(output_id_, &out_stream_info_))) {
                out_stream_info_valid_ = true;
            }
            if (is_async_ && event_gen_) {
                event_cb_ = new MFTEventCallback();
                if (!event_cb_->Start(event_gen_)) {
                    event_cb_->Release();
                    event_cb_ = nullptr;
                }
            }

            mft_->ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0);
            mft_->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);
            streaming_started_ = true;
            ok = true;
            break;
        }

        // Failed to configure this candidate; clean up and try next MFT.
        if (codec_api_) { codec_api_->Release(); codec_api_ = nullptr; }
        if (event_gen_) { event_gen_->Release(); event_gen_ = nullptr; }
        IMFShutdown* shutdown = nullptr;
        if (SUCCEEDED(mft_->QueryInterface(__uuidof(IMFShutdown), reinterpret_cast<void**>(&shutdown))) && shutdown) {
            shutdown->Shutdown();
            shutdown->Release();
        }
        mft_->Release();
        mft_ = nullptr;
        if (dxgi_mgr_) { dxgi_mgr_->Release(); dxgi_mgr_ = nullptr; }
        dxgi_reset_token_ = 0;
        using_zero_copy_ = false;
        activates[i]->ShutdownObject();
        is_async_ = false;
        is_hardware_ = false;
        encoder_name_.clear();
    }

    for (UINT32 i = 0; i < count; ++i) {
        if (activates[i]) activates[i]->Release();
    }
    CoTaskMemFree(activates);
    return ok;
}

bool MFH264Encoder::ConfigureTypes() {
    DWORD in_count = 0, out_count = 0;
    if (SUCCEEDED(mft_->GetStreamCount(&in_count, &out_count)) && in_count > 0 && out_count > 0) {
        std::vector<DWORD> in_ids(in_count), out_ids(out_count);
        if (SUCCEEDED(mft_->GetStreamIDs(in_count, in_ids.data(), out_count, out_ids.data()))) {
            input_id_ = in_ids[0];
            output_id_ = out_ids[0];
        } else {
            input_id_ = 0;
            output_id_ = 0;
        }
    }

    const bool is_hd = (height_ >= 720 || width_ >= 1280);
    auto set_color_info = [is_hd](IMFMediaType* t) {
        if (is_hd) {
            t->SetUINT32(MF_MT_YUV_MATRIX, MFVideoTransferMatrix_BT709);
            t->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, MFNominalRange_16_235);
            t->SetUINT32(MF_MT_VIDEO_PRIMARIES, MFVideoPrimaries_BT709);
            t->SetUINT32(MF_MT_TRANSFER_FUNCTION, MFVideoTransFunc_709);
        } else {
            t->SetUINT32(MF_MT_YUV_MATRIX, MFVideoTransferMatrix_BT601);
            t->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, MFNominalRange_16_235);
        }
    };

    bool out_ok = false;
    if (codec_ == 1) {
        // HEVC: try explicit Main 4:2:0 8-bit first, then omit profile for MFTs that reject it.
        UINT32 hevc_profiles[] = { static_cast<UINT32>(eAVEncH265VProfile_Main_420_8), 0 };
        for (UINT32 profile : hevc_profiles) {
            IMFMediaType* out_type = nullptr;
            if (FAILED(MFCreateMediaType(&out_type))) continue;
            out_type->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
            out_type->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_HEVC);
            out_type->SetUINT32(MF_MT_AVG_BITRATE, static_cast<UINT32>(bitrate_kbps_) * 1000);
            out_type->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
            if (profile != 0) {
                out_type->SetUINT32(MF_MT_MPEG2_PROFILE, profile);
            }
            MFSetAttributeSize(out_type, MF_MT_FRAME_SIZE, static_cast<UINT32>(width_), static_cast<UINT32>(height_));
            MFSetAttributeRatio(out_type, MF_MT_FRAME_RATE, static_cast<UINT32>(fps_), 1);
            MFSetAttributeRatio(out_type, MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
            set_color_info(out_type);

            HRESULT hr = mft_->SetOutputType(output_id_, out_type, 0);
            out_type->Release();
            if (SUCCEEDED(hr)) {
                out_ok = true;
                break;
            }
        }
    } else {
        UINT32 profiles[] = {
            eAVEncH264VProfile_High,
            eAVEncH264VProfile_Main,
            eAVEncH264VProfile_Base,
        };
        for (UINT32 profile : profiles) {
            IMFMediaType* out_type = nullptr;
            if (FAILED(MFCreateMediaType(&out_type))) continue;
            out_type->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
            out_type->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_H264);
            out_type->SetUINT32(MF_MT_AVG_BITRATE, static_cast<UINT32>(bitrate_kbps_) * 1000);
            out_type->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
            out_type->SetUINT32(MF_MT_MPEG2_PROFILE, profile);
            MFSetAttributeSize(out_type, MF_MT_FRAME_SIZE, static_cast<UINT32>(width_), static_cast<UINT32>(height_));
            MFSetAttributeRatio(out_type, MF_MT_FRAME_RATE, static_cast<UINT32>(fps_), 1);
            MFSetAttributeRatio(out_type, MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
            set_color_info(out_type);

            HRESULT hr = mft_->SetOutputType(output_id_, out_type, 0);
            out_type->Release();
            if (SUCCEEDED(hr)) {
                out_ok = true;
                break;
            }
        }
    }
    if (!out_ok) return false;

    IMFMediaType* in_type = nullptr;
    if (FAILED(MFCreateMediaType(&in_type))) return false;
    in_type->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
    in_type->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_NV12);
    in_type->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
    MFSetAttributeSize(in_type, MF_MT_FRAME_SIZE, static_cast<UINT32>(width_), static_cast<UINT32>(height_));
    MFSetAttributeRatio(in_type, MF_MT_FRAME_RATE, static_cast<UINT32>(fps_), 1);
    MFSetAttributeRatio(in_type, MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
    set_color_info(in_type);

    HRESULT hr = mft_->SetInputType(input_id_, in_type, 0);
    in_type->Release();
    return SUCCEEDED(hr);
}

void MFH264Encoder::ConfigureCodecAPISession() {
    if (!codec_api_) return;

    VARIANT v;
    VariantInit(&v);

    // Low latency mode
    v.vt = VT_BOOL;
    v.boolVal = VARIANT_TRUE;
    codec_api_->SetValue(&PLUME_CODECAPI_AVLowLatencyMode, &v);

    // Zero B-frames to eliminate reorder latency
    v.vt = VT_UI4;
    v.ulVal = 0;
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncMPVDefaultBPictureCount, &v);

    // Rate control: CBR
    v.vt = VT_UI4;
    v.ulVal = PLUME_RATE_CONTROL_CBR;
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncCommonRateControlMode, &v);

    VariantClear(&v);
}

void MFH264Encoder::ConfigureCodecAPIDynamic() {
    if (!codec_api_) return;

    VARIANT v;
    VariantInit(&v);

    // Mean bitrate
    v.vt = VT_UI4;
    v.ulVal = static_cast<ULONG>(bitrate_kbps_) * 1000;
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncCommonMeanBitRate, &v);

    // Max bitrate
    v.vt = VT_UI4;
    v.ulVal = static_cast<ULONG>(bitrate_kbps_) * 1200;
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncCommonMaxBitRate, &v);

    // Long GOP (rely on PLI/RequestIDR for recovery)
    v.vt = VT_UI4;
    v.ulVal = static_cast<ULONG>(fps_ * 10);
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncMPVGOPSize, &v);

    // Favor speed for low latency
    v.vt = VT_UI4;
    v.ulVal = 0;
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncCommonQualityVsSpeed, &v);

    VariantClear(&v);
}

void MFH264Encoder::ExtractSeqHeaderFromOutputType() {
    IMFMediaType* cur = nullptr;
    if (FAILED(mft_->GetOutputCurrentType(output_id_, &cur)) || !cur) return;

    UINT32 blob_size = 0;
    if (SUCCEEDED(cur->GetBlobSize(MF_MT_MPEG_SEQUENCE_HEADER, &blob_size)) && blob_size > 0) {
        std::vector<uint8_t> blob(blob_size);
        if (SUCCEEDED(cur->GetBlob(MF_MT_MPEG_SEQUENCE_HEADER, blob.data(), blob_size, &blob_size))) {
            bool hv = false, hs = false, hp = false, hi = false;
            ParseAndCacheParamSets(blob.data(), blob_size, hv, hs, hp, hi);
        }
    }
    cur->Release();
}

void MFH264Encoder::ParseAndCacheParamSets(const uint8_t* data, size_t len, bool& has_vps, bool& has_sps, bool& has_pps, bool& has_idr) {
    has_vps = false;
    has_sps = false;
    has_pps = false;
    has_idr = false;

    size_t i = 0;
    while (i < len) {
        size_t sc_len = 0;
        if (IsStartCode4(data + i, len - i)) {
            sc_len = 4;
        } else if (IsStartCode3(data + i, len - i)) {
            sc_len = 3;
        } else {
            ++i;
            continue;
        }

        size_t nal_start = i + sc_len;
        size_t nal_end = nal_start;
        while (nal_end < len && !IsStartCode4(data + nal_end, len - nal_end) && !IsStartCode3(data + nal_end, len - nal_end)) {
            ++nal_end;
        }

        if (nal_start < nal_end) {
            if (codec_ == 1) {
                if (nal_end - nal_start >= 2) {
                    uint8_t nal_type = (data[nal_start] >> 1) & 0x3F;
                    if (nal_type == 32) {
                        has_vps = true;
                        cached_vps_.assign(data + nal_start, data + nal_end);
                    } else if (nal_type == 33) {
                        has_sps = true;
                        cached_sps_.assign(data + nal_start, data + nal_end);
                    } else if (nal_type == 34) {
                        has_pps = true;
                        cached_pps_.assign(data + nal_start, data + nal_end);
                    } else if (nal_type >= 16 && nal_type <= 21) {
                        has_idr = true;
                    }
                }
            } else {
                uint8_t nal_type = data[nal_start] & 0x1F;
                if (nal_type == 7) {
                    has_sps = true;
                    cached_sps_.assign(data + nal_start, data + nal_end);
                } else if (nal_type == 8) {
                    has_pps = true;
                    cached_pps_.assign(data + nal_start, data + nal_end);
                } else if (nal_type == 5) {
                    has_idr = true;
                }
            }
        }
        i = nal_end;
    }
}

void MFH264Encoder::RequestIDR() {
    need_idr_ = true;
}

void MFH264Encoder::SetBitrate(int bitrate_kbps) {
    bitrate_kbps_ = std::clamp(bitrate_kbps, 300, 200000);
    if (!codec_api_) return;
    VARIANT v;
    VariantInit(&v);
    v.vt = VT_UI4;
    v.ulVal = static_cast<ULONG>(bitrate_kbps_) * 1000;
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncCommonMeanBitRate, &v);
    v.ulVal = static_cast<ULONG>(bitrate_kbps_) * 1200;
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncCommonMaxBitRate, &v);
    VariantClear(&v);
}

bool MFH264Encoder::SetFPS(int fps) {
    fps_ = std::clamp(fps, 1, 240);
    if (!mft_) return true;

    bool types_updated = true;
    IMFMediaType* out_type = nullptr;
    if (SUCCEEDED(mft_->GetOutputCurrentType(output_id_, &out_type)) && out_type) {
        MFSetAttributeRatio(out_type, MF_MT_FRAME_RATE, static_cast<UINT32>(fps_), 1);
        if (FAILED(mft_->SetOutputType(output_id_, out_type, 0))) {
            types_updated = false;
        }
        out_type->Release();
    } else {
        types_updated = false;
    }

    IMFMediaType* in_type = nullptr;
    if (types_updated) {
        if (SUCCEEDED(mft_->GetInputCurrentType(input_id_, &in_type)) && in_type) {
            MFSetAttributeRatio(in_type, MF_MT_FRAME_RATE, static_cast<UINT32>(fps_), 1);
            if (FAILED(mft_->SetInputType(input_id_, in_type, 0))) {
                types_updated = false;
            }
            in_type->Release();
        } else {
            types_updated = false;
        }
    }

    if (codec_api_) {
        VARIANT v;
        VariantInit(&v);
        v.vt = VT_UI4;
        v.ulVal = static_cast<ULONG>(fps_ * 10);
        codec_api_->SetValue(&PLUME_CODECAPI_AVEncMPVGOPSize, &v);
        VariantClear(&v);
    }
    return types_updated;
}

IMFSample* MFH264Encoder::CreateInputSample(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns) {
    const DWORD need = static_cast<DWORD>(nv12_size);
    int reuse_slot = -1;
    for (int attempt = 0; attempt < kCPUInPoolSize; ++attempt) {
        const int idx = (in_pool_idx_ + attempt) % kCPUInPoolSize;
        if (!in_samples_[idx]) {
            reuse_slot = idx;
            break;
        }
        in_samples_[idx]->AddRef();
        ULONG s_rc = in_samples_[idx]->Release();
        ULONG b_rc = 0;
        if (s_rc == 1 && in_bufs_[idx]) {
            in_bufs_[idx]->AddRef();
            b_rc = in_bufs_[idx]->Release();
        }
        if (s_rc == 1 && (!in_bufs_[idx] || b_rc == 2)) {
            reuse_slot = idx;
            break;
        }
    }

    IMFSample* sample = nullptr;
    IMFMediaBuffer* buffer = nullptr;
    bool cached = false;

    if (reuse_slot >= 0) {
        in_pool_idx_ = (reuse_slot + 1) % kCPUInPoolSize;
        if (in_samples_[reuse_slot] && in_bufs_[reuse_slot] && in_buf_caps_[reuse_slot] >= need) {
            sample = in_samples_[reuse_slot];
            buffer = in_bufs_[reuse_slot];
            cached = true;
        } else {
            if (in_bufs_[reuse_slot]) { in_bufs_[reuse_slot]->Release(); in_bufs_[reuse_slot] = nullptr; }
            if (in_samples_[reuse_slot]) { in_samples_[reuse_slot]->Release(); in_samples_[reuse_slot] = nullptr; }
            in_buf_caps_[reuse_slot] = 0;
            if (SUCCEEDED(MFCreateMemoryBuffer(need, &buffer)) && SUCCEEDED(MFCreateSample(&sample))) {
                sample->AddBuffer(buffer);
                in_samples_[reuse_slot] = sample;
                in_bufs_[reuse_slot] = buffer;
                in_buf_caps_[reuse_slot] = need;
                cached = true;
            } else {
                if (buffer) buffer->Release();
                if (sample) sample->Release();
                return nullptr;
            }
        }
    } else {
        if (FAILED(MFCreateMemoryBuffer(need, &buffer))) {
            return nullptr;
        }
        if (FAILED(MFCreateSample(&sample))) {
            buffer->Release();
            return nullptr;
        }
        sample->AddBuffer(buffer);
        buffer->Release();
    }

    BYTE* dst = nullptr;
    DWORD max_len = 0;
    if (FAILED(buffer->Lock(&dst, &max_len, nullptr))) {
        if (!cached) sample->Release();
        return nullptr;
    }
    std::memcpy(dst, nv12, static_cast<size_t>(nv12_size));
    buffer->Unlock();
    buffer->SetCurrentLength(need);

    sample->SetSampleTime(pts_100ns);
    sample->SetSampleDuration(dur_100ns);
    if (cached) {
        sample->AddRef();
    }
    return sample;
}

IMFSample* MFH264Encoder::CreateD3D11InputSample(ID3D11Texture2D* tex, int64_t pts_100ns, int64_t dur_100ns) {
    if (!tex) return nullptr;
    IMFMediaBuffer* buffer = nullptr;
    HRESULT hr = MFCreateDXGISurfaceBuffer(__uuidof(ID3D11Texture2D), tex, 0, FALSE, &buffer);
    if (FAILED(hr) || !buffer) {
        std::fprintf(stderr, "[mf-enc] MFCreateDXGISurfaceBuffer failed: 0x%08lx\n", static_cast<unsigned long>(hr));
        return nullptr;
    }

    DWORD surf_len = 0;
    IMF2DBuffer* buf2d = nullptr;
    if (SUCCEEDED(buffer->QueryInterface(__uuidof(IMF2DBuffer), reinterpret_cast<void**>(&buf2d))) && buf2d) {
        if (FAILED(buf2d->GetContiguousLength(&surf_len)) || surf_len == 0) {
            surf_len = static_cast<DWORD>(width_) * static_cast<DWORD>(height_) * 3 / 2;
        }
        buf2d->Release();
    } else {
        surf_len = static_cast<DWORD>(width_) * static_cast<DWORD>(height_) * 3 / 2;
    }
    buffer->SetCurrentLength(surf_len);

    IMFSample* sample = nullptr;
    hr = MFCreateSample(&sample);
    if (FAILED(hr) || !sample) {
        buffer->Release();
        return nullptr;
    }
    sample->AddBuffer(buffer);
    buffer->Release();
    sample->SetSampleTime(pts_100ns);
    sample->SetSampleDuration(dur_100ns);
    return sample;
}

bool MFH264Encoder::PullOutput(std::vector<uint8_t>& out_annexb, bool& out_keyframe) {
    MFT_OUTPUT_DATA_BUFFER out_buf{};
    bool mft_allocates = false;
    HRESULT hr = E_FAIL;

    for (int attempt = 0; attempt < 2; ++attempt) {
        if (!out_stream_info_valid_) {
            if (FAILED(mft_->GetOutputStreamInfo(output_id_, &out_stream_info_))) {
                return false;
            }
            out_stream_info_valid_ = true;
        }

        out_buf = {};
        out_buf.dwStreamID = output_id_;
        mft_allocates = (out_stream_info_.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES) != 0;

        if (!mft_allocates) {
            DWORD cb = std::max<DWORD>(out_stream_info_.cbSize, static_cast<DWORD>(width_ * height_));
            if (!out_sample_ || !out_mem_buf_ || out_mem_cap_ < cb) {
                if (out_mem_buf_) { out_mem_buf_->Release(); out_mem_buf_ = nullptr; out_mem_cap_ = 0; }
                if (out_sample_) { out_sample_->Release(); out_sample_ = nullptr; }
                if (FAILED(MFCreateSample(&out_sample_))) return false;
                if (FAILED(MFCreateMemoryBuffer(cb, &out_mem_buf_))) {
                    out_sample_->Release();
                    out_sample_ = nullptr;
                    return false;
                }
                out_sample_->AddBuffer(out_mem_buf_);
                out_mem_cap_ = cb;
            }
            out_mem_buf_->SetCurrentLength(0);
            out_buf.pSample = out_sample_;
        }

        DWORD status = 0;
        hr = mft_->ProcessOutput(0, 1, &out_buf, &status);
        if (hr == MF_E_TRANSFORM_STREAM_CHANGE && attempt == 0) {
            if (out_buf.pEvents) {
                out_buf.pEvents->Release();
                out_buf.pEvents = nullptr;
            }
            if (mft_allocates && out_buf.pSample) {
                out_buf.pSample->Release();
                out_buf.pSample = nullptr;
            }
            IMFMediaType* new_type = nullptr;
            if (SUCCEEDED(mft_->GetOutputAvailableType(output_id_, 0, &new_type)) && new_type) {
                mft_->SetOutputType(output_id_, new_type, 0);
                new_type->Release();
                ExtractSeqHeaderFromOutputType();
            }
            out_stream_info_valid_ = SUCCEEDED(mft_->GetOutputStreamInfo(output_id_, &out_stream_info_));
            continue;
        }
        break;
    }

    if (FAILED(hr) || !out_buf.pSample) {
        if (out_buf.pEvents) out_buf.pEvents->Release();
        return false;
    }

    IMFSample* got = out_buf.pSample;
    UINT32 clean = 0;
    got->GetUINT32(MFSampleExtension_CleanPoint, &clean);

    IMFMediaBuffer* contig = nullptr;
    if (SUCCEEDED(got->ConvertToContiguousBuffer(&contig)) && contig) {
        BYTE* ptr = nullptr;
        DWORD len = 0;
        if (SUCCEEDED(contig->Lock(&ptr, nullptr, &len)) && ptr && len > 0) {
            bool has_vps = false, has_sps = false, has_pps = false, has_idr = false;
            ParseAndCacheParamSets(ptr, len, has_vps, has_sps, has_pps, has_idr);

            out_keyframe = (clean != 0) || has_idr;
            out_annexb.clear();

            if (codec_ == 1) {
                // Guarantee WebRTC HEVC decoders receive VPS+SPS+PPS before every IRAP/IDR frame.
                if (out_keyframe && !cached_vps_.empty() && !cached_sps_.empty() && !cached_pps_.empty() &&
                    (!has_vps || !has_sps || !has_pps)) {
                    AppendStartCode(out_annexb);
                    out_annexb.insert(out_annexb.end(), cached_vps_.begin(), cached_vps_.end());
                    AppendStartCode(out_annexb);
                    out_annexb.insert(out_annexb.end(), cached_sps_.begin(), cached_sps_.end());
                    AppendStartCode(out_annexb);
                    out_annexb.insert(out_annexb.end(), cached_pps_.begin(), cached_pps_.end());
                }
            } else {
                // Guarantee WebRTC H.264 decoders receive SPS+PPS before every IDR frame.
                if (out_keyframe && !cached_sps_.empty() && !cached_pps_.empty() && (!has_sps || !has_pps)) {
                    AppendStartCode(out_annexb);
                    out_annexb.insert(out_annexb.end(), cached_sps_.begin(), cached_sps_.end());
                    AppendStartCode(out_annexb);
                    out_annexb.insert(out_annexb.end(), cached_pps_.begin(), cached_pps_.end());
                }
            }
            out_annexb.insert(out_annexb.end(), ptr, ptr + len);
            contig->Unlock();
        }
        contig->Release();
    }

    if (out_buf.pEvents) out_buf.pEvents->Release();
    if (mft_allocates) {
        got->Release();
    }
    return !out_annexb.empty();
}

bool MFH264Encoder::DrainAsyncUntilOutput(const uint8_t* nv12, int nv12_size, ID3D11Texture2D* d3d_tex,
                                          int64_t pts_100ns, int64_t dur_100ns, bool force_idr,
                                          std::vector<uint8_t>& out_annexb, bool& out_keyframe, bool& out_input_error) {
    if (!event_gen_) return false;
    bool input_sent = false;
    auto deadline = std::chrono::steady_clock::now() + std::chrono::milliseconds(250);

    auto feed_input = [&]() -> bool {
        if (force_idr && codec_api_) {
            VARIANT v;
            VariantInit(&v);
            v.vt = VT_UI4;
            v.ulVal = 1;
            codec_api_->SetValue(&PLUME_CODECAPI_AVEncVideoForceKeyFrame, &v);
            VariantClear(&v);
        }
        IMFSample* sample = d3d_tex
            ? CreateD3D11InputSample(d3d_tex, pts_100ns, dur_100ns)
            : CreateInputSample(nv12, nv12_size, pts_100ns, dur_100ns);
        if (!sample) {
            out_input_error = true;
            return false;
        }
        HRESULT phr = mft_->ProcessInput(input_id_, sample, 0);
        sample->Release();
        if (FAILED(phr)) {
            if (d3d_tex) {
                std::fprintf(stderr, "[mf-enc] ProcessInput(D3D11) failed: 0x%08lx\n", static_cast<unsigned long>(phr));
            }
            out_input_error = true;
            return false;
        }
        pending_inputs_--;
        input_sent = true;
        last_input_sent_ = true;
        return true;
    };

    // Consume a previously banked NeedInput credit immediately without dropping it.
    if (pending_inputs_ > 0) {
        if (!feed_input()) {
            return false;
        }
    }

    while (true) {
        auto now = std::chrono::steady_clock::now();
        if (now >= deadline) {
            return false;
        }
        MediaEventType met = MEUnknown;
        if (event_cb_) {
            auto rem_ms = static_cast<uint32_t>(std::max<int64_t>(
                1, std::chrono::duration_cast<std::chrono::milliseconds>(deadline - now).count()));
            if (!event_cb_->PopEvent(rem_ms, met)) {
                return false;
            }
        } else {
            IMFMediaEvent* ev = nullptr;
            HRESULT hr = event_gen_->GetEvent(MF_EVENT_FLAG_NO_WAIT, &ev);
            if (hr == MF_E_NO_EVENTS_AVAILABLE) {
                Sleep(1);
                continue;
            }
            if (FAILED(hr) || !ev) {
                return false;
            }
            ev->GetType(&met);
            ev->Release();
        }

        if (met == METransformNeedInput) {
            pending_inputs_++;
            if (!input_sent) {
                if (!feed_input()) {
                    return false;
                }
            } else {
                // Bank the extra NeedInput credit, but keep waiting briefly (up to 25ms)
                // for METransformHaveOutput so office mode does not drop the last frame.
                auto short_deadline = std::chrono::steady_clock::now() + std::chrono::milliseconds(25);
                if (short_deadline < deadline) {
                    deadline = short_deadline;
                }
            }
        } else if (met == METransformHaveOutput) {
            if (PullOutput(out_annexb, out_keyframe)) {
                return true;
            }
        } else if (met == MEError) {
            return false;
        }
    }
    return false;
}

bool MFH264Encoder::EncodeInternal(const uint8_t* nv12, int nv12_size, ID3D11Texture2D* d3d_tex,
                                   int64_t pts_100ns, int64_t dur_100ns, bool force_idr,
                                   std::vector<uint8_t>& out_annexb, bool& out_keyframe, bool& out_input_error) {
    out_input_error = false;
    last_input_sent_ = false;
    if (!mft_) return false;
    if (!d3d_tex && (!nv12 || nv12_size <= 0)) return false;

    bool want_idr = force_idr || need_idr_;
    out_annexb.clear();
    out_keyframe = false;

    bool ok = false;
    if (is_async_) {
        ok = DrainAsyncUntilOutput(nv12, nv12_size, d3d_tex, pts_100ns, dur_100ns, want_idr, out_annexb, out_keyframe, out_input_error);
    } else {
        if (want_idr && codec_api_) {
            VARIANT v;
            VariantInit(&v);
            v.vt = VT_UI4;
            v.ulVal = 1;
            codec_api_->SetValue(&PLUME_CODECAPI_AVEncVideoForceKeyFrame, &v);
            VariantClear(&v);
        }
        IMFSample* sample = d3d_tex
            ? CreateD3D11InputSample(d3d_tex, pts_100ns, dur_100ns)
            : CreateInputSample(nv12, nv12_size, pts_100ns, dur_100ns);
        if (!sample) {
            out_input_error = true;
            return false;
        }
        HRESULT hr = mft_->ProcessInput(input_id_, sample, 0);
        sample->Release();
        if (SUCCEEDED(hr)) {
            last_input_sent_ = true;
            ok = PullOutput(out_annexb, out_keyframe);
        } else {
            if (d3d_tex) {
                std::fprintf(stderr, "[mf-enc] ProcessInput(D3D11 sync) failed: 0x%08lx\n", static_cast<unsigned long>(hr));
            }
            out_input_error = true;
        }
    }

    if (ok && want_idr && out_keyframe) {
        need_idr_ = false;
    }
    return ok;
}

bool MFH264Encoder::EncodeNV12(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns,
                               bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe) {
    bool input_error = false;
    return EncodeInternal(nv12, nv12_size, nullptr, pts_100ns, dur_100ns, force_idr, out_annexb, out_keyframe, input_error);
}

bool MFH264Encoder::EncodeD3D11(ID3D11Texture2D* tex, int64_t pts_100ns, int64_t dur_100ns,
                                bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe, bool& out_input_error) {
    if (!tex) {
        out_input_error = true;
        return false;
    }
    return EncodeInternal(nullptr, 0, tex, pts_100ns, dur_100ns, force_idr, out_annexb, out_keyframe, out_input_error);
}
