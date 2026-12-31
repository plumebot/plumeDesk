# PlumeDesk 系统架构与协议规范

> 本文档描述 `PlumeDesk` 当前（Milestone 1 ~ 4 及 5.1 / 5.2 全部完成）的系统架构、真实目录映射、通信协议、Native C ABI 以及构建部署速查。返回 [文档中心](README.md) · 后续演进计划见 [ROADMAP.md](ROADMAP.md)。

---

## 一、整体架构

```text
                    ┌──────────────────────────────────────────┐
                    │   plume-server (纯 Go 单二进制, ~12.5MB)  │
                    │  - 密码鉴权 / HMAC-SHA1 短期 TURN 凭证    │
                    │  - WebSocket 信令房间 (/ws)               │
                    │  - 内嵌 pion/turn/v4 (UDP+TCP 中继兜底)   │
                    │  - selfsigned / autocert HTTPS           │
                    │  - go:embed 内嵌 Web / PWA 静态资源       │
                    └────────────────────┬─────────────────────┘
                                         │ WSS/WS (仅信令与在线状态)
              ┌──────────────────────────┴──────────────────────────┐
              ▼                                                     ▼
┌──────────────────────────────────────────┐      ┌──────────────────────────────────────────┐
│   plume-host (Windows 被控端, ~15.9MB)    │      │   主控端 (PC / 手机浏览器 Web / PWA)      │
│  [Go 主进程, CGO_ENABLED=0]               │      │  [纯原生 HTML5 / CSS3 / ES6, 零构建]      │
│   - pion/webrtc/v4 推流 + PLI 触发 IDR    │◄════►│   - RTCPeerConnection 接收 H.264 硬解     │
│   - playout-delay (min=0, max=0) 扩展头   │ P2P  │   - input DataChannel (5B 二进制鼠标/滚轮) │
│   - SendInput 键鼠注入 + 断线自动释放按键  │ 或   │   - ctrl DataChannel (按键/模式/剪贴板)    │
│   - Win32 UTF-16 剪贴板读写               │ TURN │   - PC: 绝对坐标 / PointerLock 锁视角      │
│   - syscall.NewLazyDLL 加载原生 DLL       │      │   - 手机: 触控板 / 直触 / WASD 虚拟手柄     │
│  [plume-capture.dll (MinGW C++17, 0.6MB)]│      └──────────────────────────────────────────┘
│   - DXGI Desktop Duplication (GDI 兜底)  │
│   - Media Foundation H.264 (NVENC/AMF/   │
│     QSV 硬编优先, 软编回退, 补 SPS/PPS)   │
└──────────────────────────────────────────┘
```

---

## 二、目录结构映射

```text
plumeDesk/
├── proto/
│   ├── protocol.go                # 信令 JSON、二进制 input 帧、ctrl JSON 定义
│   ├── protocol_test.go           # 信令与控制协议编解码单元测试
│   ├── file_proto.go              # file DataChannel JSON 与 16KB 分片帧定义
│   └── file_proto_test.go         # 文件传输协议单元测试
├── cmd/
│   ├── plume-server/main.go       # 服务端入口（HTTP/HTTPS、/ws、/api/server-info、/healthz、config.json、内嵌 TURN）
│   └── plume-host/
│       ├── main.go                # Windows 被控端入口（重连、-worker、-test-* 冒烟模式）
│       └── service_windows.go     # Windows Service（install / uninstall / service）
├── internal/
│   ├── server/
│   │   ├── hub.go                 # WebSocket 鉴权（bcrypt/TOTP/限流）、设备列表、WOL 与会话信令中转
│   │   ├── config.go / _test.go   # config.json 持久化、bcrypt 哈希、纯 Go RFC 6238 TOTP
│   │   ├── ratelimit.go / _test.go # 登录失败限流与临时封禁
│   │   ├── audit.go               # 结构化 JSON 审计日志
│   │   ├── wol.go / _test.go      # Wake-on-LAN 102B Magic Packet 构造与广播
│   │   ├── turn.go                # 内嵌 pion/turn/v4 与 HMAC-SHA1 凭证校验
│   │   ├── tls.go                 # 内存自签 ECDSA P-256 证书（含本机 LAN IP SAN）
│   │   └── hub_test.go            # 信令、安全鉴权、限流与 TURN 凭证单元测试
│   └── host/
│       ├── abr.go                 # 轻量 AIMD 弱网自适应码率控制器
│       ├── abr_test.go            # ABR 单元测试
│       ├── audio_windows.go       # 纯 Go syscall 封装 WASAPI+Opus 音频导出
│       ├── capture_windows.go     # 纯 Go syscall.NewLazyDLL 封装 plume-capture.dll（含显示器枚举）
│       ├── cursor_windows.go      # Win32 GetCursorInfo 光标形态监听（映射 14 种 CSS 光标）
│       ├── input_windows.go       # Per-Monitor DPI v2、多屏坐标映射、SendInput 与 ReleaseAllKeys
│       ├── keymap.go              # W3C KeyboardEvent.code → Windows VK 映射表
│       ├── keymap_test.go         # 键位映射单元测试
│       ├── clipboard_windows.go   # Win32 UTF-16 剪贴板读写 + 自动监听防回环
│       ├── file_transfer.go       # 双向文件传输与目录浏览（背压流控 + SHA-256）
│       ├── file_transfer_test.go  # 2.2MB 双向分片、背压与取消清理单元测试
│       ├── gamepad_windows.go     # 纯 Go ViGEmBus IOCTL 虚拟 Xbox 360 手柄注入
│       ├── gamepad_test.go        # ViGEmBus 结构体大小与 IOCTL 常量单元测试
│       ├── display_windows.go     # 隐私屏 (WDA_EXCLUDEFROMCAPTURE)、VDD 探测与分辨率匹配/还原
│       ├── display_test.go        # Win32 DEVMODEW/DISPLAY_DEVICEW 尺寸与模式选择单测
│       ├── power_windows.go       # 远程电源控制（锁屏/睡眠/重启/关机）与主网卡 MAC 探测
│       ├── session_watch_windows.go # SYSTEM 服务会话守护与活动桌面同步
│       ├── session_watch_test.go  # Worker 参数构造单元测试
│       ├── playout_delay.go       # RTP playout-delay=0 拦截器
│       └── peer.go                # 单会话 WebRTC PeerConnection、音视频推流、HEVC 协商、ABR 与系统控制
├── host/native/
│   ├── capture_api.h / .cpp       # extern "C" 视频+音频导出层与线程安全封装
│   ├── audio_wasapi.h / .cpp      # WASAPI Loopback 采集 + 静态 libopus 48kHz 编码
│   ├── dxgi_capture.h / .cpp      # 多显卡 DXGI 抓屏 + VideoProcessor 缩放/NV12 + GDI 兜底
│   ├── mf_encoder.h / .cpp        # Media Foundation H.264 异步/同步 MFT 编码器
│   ├── mf_guids.h                 # MinGW 缺失的 CODECAPI_* GUID 声明
│   ├── CMakeLists.txt             # CMake 构建描述
│   └── build.ps1                  # MinGW g++ 一键构建脚本 → build/plume-capture.dll
├── web/
│   ├── embed.go                   # //go:embed 导出静态文件系统（含 sw.js）
│   ├── index.html                 # 登录 / 设备列表 / 远程全屏与控制抽屉
│   ├── manifest.json / icon.svg   # PWA 横屏全屏清单与图标
│   ├── sw.js                      # Service Worker 静态壳缓存（network-first）
│   ├── css/style.css              # 深色主题与触控/HUD 样式
│   └── js/
│       ├── app.js                 # 页面状态、抽屉交互、设备分组/备注、文件浏览器与自动剪贴板
│       ├── file_transfer.js       # 双向分片文件传输客户端与拖拽上传
│       ├── keymap_editor.js       # 手机端虚拟键位自定义编辑器与多指视角
│       ├── rtc.js                 # 信令客户端（含自动重连）、WebRTC 连接、getStats 与通道管理
│       ├── input_pc.js            # PC 绝对/PointerLock 相对键鼠映射（含黑边换算）
│       ├── input_gamepad.js       # 物理手柄 Gamepad API → XUSB 0x04 二进制帧
│       └── input_touch.js         # 手机触控板/直触、光标形态与 Wake Lock
├── deploy/
│   ├── config.example.json        # 服务端 JSON 配置模板
│   ├── Dockerfile                 # 多阶段零 CGO 镜像构建
│   ├── docker-compose.yml         # host 网络模式部署模板（适配 TURN UDP）
│   └── plume-server.service       # Linux systemd 服务模板
├── scripts/
│   └── build-release.ps1          # 一键构建全平台产物、发布 zip 与 SHA256SUMS.txt
├── docs/
│   ├── ROADMAP.md                 # 完整开发计划与里程碑
│   └── ARCHITECTURE.md            # 本文档
└── build/                         # 编译产物（已加入 .gitignore）
```

---

## 三、通信协议规范

### 3.1 WebSocket 信令协议（JSON，`proto.SignalMsg`）

首条消息必须为 `auth`，校验通过后服务端下发 `auth_ok` 及 `ice_servers`（STUN + 短期 HMAC TURN 凭证）。

| `type` | 方向 | 关键字段 | 说明 |
| :--- | :---: | :--- | :--- |
| `auth` | Host/Client → Server | `token`, `totp`, `role` (`host` \| `client`) | 鉴权（支持 bcrypt/TOTP/限流）并声明角色 |
| `auth_ok` | Server → Host/Client | `device_id`, `ice_servers` | 鉴权成功，返回 ICE 列表 |
| `auth_err` | Server → Host/Client | `message` | 鉴权失败并关闭连接 |
| `host_register` | Host → Server | `device_name`, `mac_address`, `width`, `height`, `encoder`, `hevc_supported` | 上报设备能力（含 HEVC 与 MAC），持久化并广播 |
| `device_list` | Server → Client | `devices[]` (`online`, `mac_address`, `note`, `last_seen`) | 当前在线及记忆的离线设备列表 |
| `wol` / `wol_result` | Client ↔ Server | `device_id`, `mac_address`, `ok`, `message` | 发送 Wake-on-LAN 唤醒离线设备 |
| `session_start` | Client → Server → Host | `target_id` / `session_id`, `codec` (`h264`\|`h265`), `ice_servers` | 请求建立远控会话并协商视频编码 |
| `offer` | Host → Server → Client | `session_id`, `sdp` | WebRTC SDP Offer |
| `answer` | Client → Server → Host | `session_id`, `sdp` | WebRTC SDP Answer |
| `ice` | 双向 | `session_id`, `candidate` | Trickle ICE Candidate |
| `session_stop` | 双向 | `session_id`, `message` | 主动断开或对端离线通知 |
| `ping` / `pong` | 双向 | - | 信令心跳保活 |
| `error` | Server → Client | `message` | 会话建立等错误提示 |

### 3.2 `input` DataChannel（不可靠、无序，小端序紧凑二进制）

配置：`ordered: false, maxRetransmits: 0`，专传高频输入，彻底避免队头阻塞。

| Opcode | 名称 | 格式 | 说明 |
| :---: | :--- | :--- | :--- |
| `0x01` | `InputMouseMoveAbs` | `[type:u8][x:u16][y:u16]` (5B) | 归一化绝对坐标（`0..65535`），适配任意分辨率 |
| `0x02` | `InputMouseMoveRel` | `[type:u8][dx:i16][dy:i16]` (5B) | 相对位移（PC 游戏 Pointer Lock / 手机触控板） |
| `0x03` | `InputMouseWheel` | `[type:u8][dx:i16][dy:i16]` (5B) | 滚轮增量 |
| `0x04` | `InputGamepad` | `[type:u8][index:u8][buttons:u16][lt:u8][rt:u8][lx:i16][ly:i16][rx:i16][ry:i16]` (14B) | 标准 Xbox 360 (XUSB) 手柄状态帧 |

### 3.3 `ctrl` DataChannel（可靠、有序，JSON，`proto.CtrlMsg`）

| `type` | 方向 | 关键字段 | 说明 |
| :--- | :---: | :--- | :--- |
| `mouse_btn` | Client → Host | `button` (0/1/2), `down`, 可选 `x`/`y` | 鼠标按压/抬起（可靠传输防卡键） |
| `key` | Client → Host | `code` (W3C), `down` | 键盘按键按压/抬起 |
| `type_text` | Client → Host | `text` | Unicode 文本注入（方便手机软键盘输入） |
| `mode` | Client → Host | `mode` (`office`\|`game`), `fps`, `bitrate_kbps`, `auto_bitrate` | 动态切换模式、码率上限与 ABR 开关 |
| `display` | Client → Host | `monitor_index`, `scale_height` (0/1080/720) | 动态切换显示器与等比缩放分辨率 |
| `client_stats` | Client → Host | `loss_pct`, `jitter_ms`, `rtt_ms` | 周期上报弱网质量反馈，驱动 AIMD ABR |
| `cursor` | Host → Client | `cursor` (`default`\|`text`\|`pointer`\|`none` 等) | 光标形态变化时同步 CSS / 虚拟光标 |
| `audio` | Client → Host | `audio_enabled` (bool) | 开启/静音远端系统音频采集推流 |
| `gamepad_disconnect` | Client → Host | `gamepad_index` | 归零并卸载指定槽位的虚拟 Xbox 360 手柄 |
| `privacy` | Client → Host | `privacy_enabled` (bool) | 开启/关闭防截屏隐私遮罩层（断线自动恢复） |
| `match_res` | Client → Host | `width`, `height`, `restore` | 按客户端比例匹配分辨率或恢复原分辨率 |
| `power` | Client → Host | `action` (`lock`\|`sleep`\|`restart`\|`shutdown`) | 受控电源管理操作 |
| `request_idr` | Client → Host | - | 请求立即输出关键帧 |
| `ping` / `pong` | Client ↔ Host | `ts`, `cur_fps`, `encoder`, `codec`, `hevc_supported`, `width`, `height`, `monitor_index`, `scale_height`, `monitors[]`, `actual_kbps`, `audio_available`, `audio_enabled`, `gamepad_available`, `gamepad_active`, `privacy_enabled`, `virtual_display` | 应用层 RTT、显示器列表、音频/编码/ABR、手柄与显示/隐私状态 |
| `clipboard_set` | Client → Host | `text` | 写入 Windows 剪贴板 |
| `clipboard_get` | Client → Host | - | 请求读取 Windows 剪贴板 |
| `clipboard_data` | Host → Client | `text`, `auto` | 返回/自动推送 Windows 剪贴板文本 |

### 3.4 `file` DataChannel（可靠、有序，`proto/file_proto.go`）

- JSON 控制消息：`list_req`/`list_resp`（目录与盘符浏览）、`upload_meta`/`upload_ack`/`upload_done`、`download_req`/`download_meta`/`download_done`、`cancel`、`result`。
- 二进制分片帧：`[id_len:1B][id_utf8][payload(≤16000B)]`，双端均配置 `1MB` 高水位 / `256KB` 低水位 `OnBufferedAmountLow` 背压流控。

---

## 四、Native C ABI（`host/native/capture_api.h`）

采用 **阻塞拉取模式**（而非 C++→Go 线程回调），彻底消除跨语言回调带来的堆栈与 GC 隐患：

```c
typedef struct CaptureConfig {
    int32_t width;         // 0 = auto（原生或按 height 等比缩放）
    int32_t height;        // 0 = 原生高度；1080/720 等比缩放并偶数对齐
    int32_t fps;           // 目标帧率 (如 30, 60)
    int32_t bitrate_kbps;  // 目标码率 (kbps)
    int32_t office_mode;   // 1 = 静态画面 0 推帧, 0 = 游戏稳帧
    int32_t monitor_index; // 0 = 主屏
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
    int32_t codec;         // 实际生效编码：0 = H.264, 1 = H.265
    char encoder_name[64];
} CaptureInfo;

typedef struct AudioInfo {
    int32_t sample_rate;
    int32_t channels;
    int32_t bitrate_bps;
    char device_name[128];
} AudioInfo;

void*   CaptureCreate(const CaptureConfig* cfg);
int32_t CaptureNextFrame(void* ctx, uint8_t* out_buf, int32_t max_len, int32_t* is_keyframe, int32_t timeout_ms);
int32_t CaptureRequestIDR(void* ctx);
int32_t CaptureUpdateConfig(void* ctx, const CaptureConfig* cfg);
int32_t CaptureGetInfo(void* ctx, CaptureInfo* out_info);
int32_t CaptureGetMonitors(void* ctx, MonitorInfo* out_list, int32_t max_count);
int32_t CaptureProbeCodec(int32_t codec);
void    CaptureDestroy(void* ctx);

void*   AudioCreate(int32_t bitrate_bps);
int32_t AudioNextPacket(void* ctx, uint8_t* out_buf, int32_t max_len, int32_t* duration_ms, int32_t timeout_ms);
int32_t AudioGetInfo(void* ctx, AudioInfo* out_info);
void    AudioDestroy(void* ctx);
```

- `CaptureNextFrame` 返回值：`> 0` 写入的 Annex-B 帧字节数；`0` 超时或办公模式画面无变化；`-2` 输出缓冲不足；其它 `< 0` 致命错误。
- Go 端通过 `internal/host/capture_windows.go` 中的 `syscall.NewLazyDLL` 调用，全程保持 `CGO_ENABLED=0`。

---

## 五、低延迟核心机制

1. **RTP `playout-delay=0` 扩展**：`internal/host/playout_delay.go` 为视频包写入 `http://www.webrtc.org/experiments/rtp-hdrext/playout-delay`（3 字节全 0），通知浏览器立刻渲染，压低 JitterBuffer 缓冲。
2. **禁用 B 帧 + 长 GOP + 按需 IDR**：`mf_encoder.cpp` 设置 `AVLowLatencyMode = TRUE`、`AVEncMPVDefaultBPictureCount = 0`，收到 RTCP `PLI` / `FIR` 时立刻调 `CaptureRequestIDR()` 补帧。
3. **SPS/PPS 强保证**：缓存码流或 `MF_MT_MPEG_SEQUENCE_HEADER` 中的 SPS(7)/PPS(8)，每个 IDR(5) 输出前保证包含 `00 00 00 01` 起始码的 SPS+PPS。
4. **双模式流量调度**：办公模式依托 DXGI 帧更新通知，静态画面不编不发（0 kbps）；游戏模式按目标帧率持续输出并放开码率。
5. **通道物理隔离**：高频鼠标移动/滚轮走无序不可靠 `input` 通道，点击/按键/模式控制走可靠 `ctrl` 通道，断线自动调用 `ReleaseAllKeys()` 防止修饰键卡死。

---

## 六、构建与部署速查

### 1. 编译原生 DLL（Windows + MinGW）
```powershell
powershell -ExecutionPolicy Bypass -File host\native\build.ps1
```
产物：`build\plume-capture.dll`（静态链接 libgcc/libstdc++，仅依赖 Windows 系统 DLL）。

### 2. 编译 Go 服务端与被控端（零 CGO）
```powershell
$env:CGO_ENABLED = '0'
go build -o build\plume-server.exe .\cmd\plume-server
go build -o build\plume-host.exe .\cmd\plume-host
go test -v ./...
```
Linux 服务端交叉编译：
```powershell
$env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
go build -o build\plume-server-linux-amd64 .\cmd\plume-server
```

### 3. 本地自测与局域网 / 手机 PWA
```powershell
# 采编与编码器快速自检（输出 3 帧 H.264 信息后退出）
.\build\plume-host.exe -test-capture

# 局域网自签 HTTPS（手机 Chrome 支持剪贴板/全屏/PWA）
.\build\plume-server.exe -listen :8443 -tls-mode selfsigned -password mypass
.\build\plume-host.exe -server wss://<本机局域网IP>:8443/ws -password mypass -insecure
```

### 4. 公网 VPS 一条命令部署（Autocert HTTPS + 内嵌 TURN）
```bash
./plume-server -listen :443 -tls-mode autocert -domain your.domain.com -password 强密码 -turn-public-ip <VPS公网IP> -turn-port 3478
```
防火墙需放行：`TCP 443`、`TCP/UDP 3478`，以及 TURN 分配中继使用的 UDP 端口范围。
