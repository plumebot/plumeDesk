#pragma once
#include <stdint.h>

#ifdef _WIN32
  #ifdef PLUME_BUILD_DLL
    #define PLUME_API __declspec(dllexport)
  #else
    #define PLUME_API __declspec(dllimport)
  #endif
#else
  #define PLUME_API
#endif

#ifdef __cplusplus
extern "C" {
#endif

#define PLUME_CODEC_H264 0
#define PLUME_CODEC_H265 1

typedef struct CaptureConfig {
    int32_t width;         // 0 = auto (native or proportional from height)
    int32_t height;        // 0 = primary monitor native height; e.g. 1080/720 scales proportionally
    int32_t fps;           // target fps (e.g. 30, 60)
    int32_t bitrate_kbps;  // target bitrate in kbps
    int32_t office_mode;   // 1 = skip unchanged frames (0 kbps static), 0 = steady fps
    int32_t monitor_index; // 0 = primary monitor
    int32_t codec;         // PLUME_CODEC_H264 (0) | PLUME_CODEC_H265 (1)
} CaptureConfig;

typedef struct MonitorInfo {
    int32_t index;
    int32_t left;
    int32_t top;
    int32_t width;
    int32_t height;
    int32_t is_primary;
    char name[64];
} MonitorInfo;

typedef struct CaptureInfo {
    int32_t width;
    int32_t height;
    int32_t src_width;
    int32_t src_height;
    int32_t monitor_index;
    int32_t monitor_left;
    int32_t monitor_top;
    int32_t monitor_count;
    int32_t codec;         // active codec: PLUME_CODEC_H264 (0) | PLUME_CODEC_H265 (1)
    char encoder_name[64];
} CaptureInfo;

// Create a capture + H.264 encoder context. Returns NULL on failure.
PLUME_API void* CaptureCreate(const CaptureConfig* cfg);

// Fetch next Annex-B H.264 frame into out_buf.
// Returns:
//   > 0 : byte length written to out_buf
//     0 : timeout / unchanged frame (office mode)
//   < 0 : fatal error or buffer too small (-2)
PLUME_API int32_t CaptureNextFrame(void* ctx, uint8_t* out_buf, int32_t max_len, int32_t* is_keyframe, int32_t timeout_ms);

// Request an immediate IDR keyframe on the next encoded frame.
PLUME_API int32_t CaptureRequestIDR(void* ctx);

// Dynamically update fps, bitrate, office_mode, monitor_index, or target resolution.
PLUME_API int32_t CaptureUpdateConfig(void* ctx, const CaptureConfig* cfg);

// Lightweight lock-free bitrate update for ABR (no monitor enumeration, no GOP reset).
PLUME_API int32_t CaptureSetBitrate(void* ctx, int32_t bitrate_kbps);

// Query actual capture resolution, monitor metadata, and encoder name.
PLUME_API int32_t CaptureGetInfo(void* ctx, CaptureInfo* out_info);

// Return a monotonically increasing version number incremented whenever cached capture info changes.
PLUME_API uint64_t CaptureGetInfoSeq(void* ctx);

// Query capture and encode duration (in microseconds) of the most recent successful frame.
PLUME_API int32_t CaptureGetLastTimings(void* ctx, int64_t* capture_us, int64_t* encode_us);

// Enumerate attached monitors. Returns total monitor count written (up to max_count).
PLUME_API int32_t CaptureGetMonitors(void* ctx, MonitorInfo* out_list, int32_t max_count);

// Probe whether a given video codec (PLUME_CODEC_H264 / PLUME_CODEC_H265) can be initialized.
// Returns 1 if supported, 0 otherwise.
PLUME_API int32_t CaptureProbeCodec(int32_t codec);

typedef struct AudioInfo {
    int32_t sample_rate;
    int32_t channels;
    int32_t bitrate_bps;
    char device_name[128];
} AudioInfo;

// Release all resources.
PLUME_API void CaptureDestroy(void* ctx);

// Create a WASAPI loopback + Opus stereo (48kHz) audio context. Returns NULL on failure.
PLUME_API void* AudioCreate(int32_t bitrate_bps);

// Fetch next Opus-encoded 20ms packet into out_buf.
// Returns > 0 byte length, 0 timeout/sustained silence, < 0 error.
PLUME_API int32_t AudioNextPacket(void* ctx, uint8_t* out_buf, int32_t max_len, int32_t* duration_ms, int32_t timeout_ms);

// Query audio device info and encoder configuration.
PLUME_API int32_t AudioGetInfo(void* ctx, AudioInfo* out_info);

// Release audio capture and encoder resources.
PLUME_API void AudioDestroy(void* ctx);

#ifdef __cplusplus
}
#endif
