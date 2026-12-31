#include "mf_encoder.h"
#include "mf_guids.h"
#include <codecapi.h>
#include <mferror.h>
#include <objbase.h>
#include <algorithm>
#include <chrono>
#include <cstring>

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
    bool ok = probe.InitExact(640, 360, 30, 1000, codec);
    bool match = ok && (probe.ActiveCodec() == codec);
    probe.Shutdown();
    return match;
}

bool MFH264Encoder::Init(int width, int height, int fps, int bitrate_kbps, int codec) {
    if (codec == 1) {
        if (InitExact(width, height, fps, bitrate_kbps, 1)) {
            return true;
        }
        // Fallback to H.264 if HEVC encoder is unavailable.
        return InitExact(width, height, fps, bitrate_kbps, 0);
    }
    return InitExact(width, height, fps, bitrate_kbps, 0);
}

bool MFH264Encoder::InitExact(int width, int height, int fps, int bitrate_kbps, int codec) {
    Shutdown();
    codec_ = (codec == 1) ? 1 : 0;
    width_ = std::clamp(width & ~1, 64, 16384);
    height_ = std::clamp(height & ~1, 64, 16384);
    fps_ = std::clamp(fps, 1, 240);
    bitrate_kbps_ = std::clamp(bitrate_kbps, 300, 200000);
    need_idr_ = true;
    pending_inputs_ = 0;

    HRESULT hr = MFStartup(MF_VERSION, MFSTARTUP_LITE);
    if (FAILED(hr)) {
        return false;
    }
    mf_started_ = true;

    // 1. Try Hardware MFT first (NVENC / AMF / QSV).
    if (!TryCreateMFT(MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_ASYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER, true, codec_)) {
        // 2. Fallback to Software MFT.
        if (!TryCreateMFT(MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER, false, codec_)) {
            Shutdown();
            return false;
        }
    }

    return true;
}

void MFH264Encoder::Shutdown() {
    if (codec_api_) {
        codec_api_->Release();
        codec_api_ = nullptr;
    }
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
    if (mf_started_) {
        MFShutdown();
        mf_started_ = false;
    }
    cached_vps_.clear();
    cached_sps_.clear();
    cached_pps_.clear();
    is_async_ = false;
    is_hardware_ = false;
    pending_inputs_ = 0;
    encoder_name_.clear();
}

bool MFH264Encoder::TryCreateMFT(UINT32 flags, bool hardware, int codec) {
    MFT_REGISTER_TYPE_INFO out_info{};
    out_info.guidMajorType = MFMediaType_Video;
    out_info.guidSubtype = (codec == 1) ? MFVideoFormat_HEVC : MFVideoFormat_H264;

    IMFActivate** activates = nullptr;
    UINT32 count = 0;
    HRESULT hr = MFTEnumEx(MFT_CATEGORY_VIDEO_ENCODER, flags, nullptr, &out_info, &activates, &count);
    if (FAILED(hr) || count == 0 || !activates) {
        return false;
    }

    bool ok = false;
    for (UINT32 i = 0; i < count; ++i) {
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
        if (SUCCEEDED(candidate->GetAttributes(&attrs)) && attrs) {
            attrs->GetUINT32(MF_TRANSFORM_ASYNC, &async_flag);
            if (async_flag) {
                attrs->SetUINT32(MF_TRANSFORM_ASYNC_UNLOCK, TRUE);
            }
            attrs->Release();
        }

        mft_ = candidate;
        is_async_ = (async_flag != 0);
        is_hardware_ = hardware;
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

        mft_->QueryInterface(__uuidof(ICodecAPI), reinterpret_cast<void**>(&codec_api_));

        if (ConfigureTypes()) {
            ConfigureCodecAPI();
            ExtractSeqHeaderFromOutputType();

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

            HRESULT hr = mft_->SetOutputType(output_id_, out_type, 0);
            out_type->Release();
            if (SUCCEEDED(hr)) {
                out_ok = true;
                break;
            }
        }
    } else {
        UINT32 profiles[] = {
            eAVEncH264VProfile_Base,
            eAVEncH264VProfile_Main,
            eAVEncH264VProfile_High,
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

    HRESULT hr = mft_->SetInputType(input_id_, in_type, 0);
    in_type->Release();
    return SUCCEEDED(hr);
}

void MFH264Encoder::ConfigureCodecAPI() {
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

void MFH264Encoder::SetFPS(int fps) {
    fps_ = std::clamp(fps, 1, 240);
    if (!codec_api_) return;
    VARIANT v;
    VariantInit(&v);
    v.vt = VT_UI4;
    v.ulVal = static_cast<ULONG>(fps_ * 2);
    codec_api_->SetValue(&PLUME_CODECAPI_AVEncMPVGOPSize, &v);
    VariantClear(&v);
}

IMFSample* MFH264Encoder::CreateInputSample(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns) {
    IMFMediaBuffer* buffer = nullptr;
    if (FAILED(MFCreateMemoryBuffer(static_cast<DWORD>(nv12_size), &buffer))) {
        return nullptr;
    }
    BYTE* dst = nullptr;
    DWORD max_len = 0;
    if (FAILED(buffer->Lock(&dst, &max_len, nullptr))) {
        buffer->Release();
        return nullptr;
    }
    std::memcpy(dst, nv12, static_cast<size_t>(nv12_size));
    buffer->Unlock();
    buffer->SetCurrentLength(static_cast<DWORD>(nv12_size));

    IMFSample* sample = nullptr;
    if (FAILED(MFCreateSample(&sample))) {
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
    MFT_OUTPUT_STREAM_INFO info{};
    if (FAILED(mft_->GetOutputStreamInfo(output_id_, &info))) {
        return false;
    }

    MFT_OUTPUT_DATA_BUFFER out_buf{};
    out_buf.dwStreamID = output_id_;
    bool mft_allocates = (info.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES) != 0;

    IMFSample* sample = nullptr;
    IMFMediaBuffer* mem_buf = nullptr;
    if (!mft_allocates) {
        if (FAILED(MFCreateSample(&sample))) return false;
        DWORD cb = std::max<DWORD>(info.cbSize, static_cast<DWORD>(width_ * height_));
        if (FAILED(MFCreateMemoryBuffer(cb, &mem_buf))) {
            sample->Release();
            return false;
        }
        sample->AddBuffer(mem_buf);
        out_buf.pSample = sample;
    }

    DWORD status = 0;
    HRESULT hr = mft_->ProcessOutput(0, 1, &out_buf, &status);
    if (hr == MF_E_TRANSFORM_STREAM_CHANGE) {
        // Re-negotiate output type once
        IMFMediaType* new_type = nullptr;
        if (SUCCEEDED(mft_->GetOutputAvailableType(output_id_, 0, &new_type)) && new_type) {
            mft_->SetOutputType(output_id_, new_type, 0);
            new_type->Release();
            ExtractSeqHeaderFromOutputType();
        }
        if (mem_buf) mem_buf->Release();
        if (sample) sample->Release();
        if (out_buf.pEvents) out_buf.pEvents->Release();
        return false;
    }
    if (FAILED(hr) || !out_buf.pSample) {
        if (mem_buf) mem_buf->Release();
        if (sample) sample->Release();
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
    } else {
        if (mem_buf) mem_buf->Release();
        if (sample) sample->Release();
    }
    return !out_annexb.empty();
}

bool MFH264Encoder::DrainAsyncUntilOutput(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns,
                                          bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe) {
    if (!event_gen_) return false;
    bool input_sent = false;
    const auto deadline = std::chrono::steady_clock::now() + std::chrono::milliseconds(250);

    auto feed_input = [&]() -> bool {
        if (force_idr && codec_api_) {
            VARIANT v;
            VariantInit(&v);
            v.vt = VT_UI4;
            v.ulVal = 1;
            codec_api_->SetValue(&PLUME_CODECAPI_AVEncVideoForceKeyFrame, &v);
            VariantClear(&v);
        }
        IMFSample* sample = CreateInputSample(nv12, nv12_size, pts_100ns, dur_100ns);
        if (!sample) return false;
        HRESULT phr = mft_->ProcessInput(input_id_, sample, 0);
        sample->Release();
        if (FAILED(phr)) return false;
        pending_inputs_--;
        input_sent = true;
        return true;
    };

    // Consume a previously banked NeedInput credit immediately without dropping it.
    if (pending_inputs_ > 0) {
        if (!feed_input()) {
            return false;
        }
    }

    while (std::chrono::steady_clock::now() < deadline) {
        IMFMediaEvent* ev = nullptr;
        HRESULT hr = event_gen_->GetEvent(MF_EVENT_FLAG_NO_WAIT, &ev);
        if (hr == MF_E_NO_EVENTS_AVAILABLE) {
            Sleep(1);
            continue;
        }
        if (FAILED(hr) || !ev) {
            return false;
        }
        MediaEventType met = MEUnknown;
        ev->GetType(&met);
        ev->Release();

        if (met == METransformNeedInput) {
            pending_inputs_++;
            if (!input_sent) {
                if (!feed_input()) {
                    return false;
                }
            } else {
                // Keep the banked credit for the next call so pipelined MFTs never deadlock.
                return false;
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

bool MFH264Encoder::EncodeNV12(const uint8_t* nv12, int nv12_size, int64_t pts_100ns, int64_t dur_100ns,
                               bool force_idr, std::vector<uint8_t>& out_annexb, bool& out_keyframe) {
    if (!mft_ || !nv12 || nv12_size <= 0) return false;

    bool want_idr = force_idr || need_idr_;
    out_annexb.clear();
    out_keyframe = false;

    bool ok = false;
    if (is_async_) {
        ok = DrainAsyncUntilOutput(nv12, nv12_size, pts_100ns, dur_100ns, want_idr, out_annexb, out_keyframe);
    } else {
        if (want_idr && codec_api_) {
            VARIANT v;
            VariantInit(&v);
            v.vt = VT_UI4;
            v.ulVal = 1;
            codec_api_->SetValue(&PLUME_CODECAPI_AVEncVideoForceKeyFrame, &v);
            VariantClear(&v);
        }
        IMFSample* sample = CreateInputSample(nv12, nv12_size, pts_100ns, dur_100ns);
        if (!sample) return false;
        HRESULT hr = mft_->ProcessInput(input_id_, sample, 0);
        sample->Release();
        if (SUCCEEDED(hr)) {
            ok = PullOutput(out_annexb, out_keyframe);
        }
    }

    if (ok && want_idr && out_keyframe) {
        need_idr_ = false;
    } else if (ok && !need_idr_) {
        // already cleared
    }
    return ok;
}
