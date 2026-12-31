# PlumeDesk 完整开发计划与路线图

> **更新日期**：2026-12-31  
> **当前阶段**：Milestone 1 ~ 4 及 Milestone 5.1 / 5.2 全部完成（5.3 Wails 桌面壳按需可选）

---

## 一、项目定位与核心技术原则

1. **目标场景**：个人自用，专注于 **「PC / 手机浏览器 → Windows 电脑」** 的低延迟远程控制，同时兼顾 **游戏串流（低延迟、高帧率）** 与 **日常办公（省流量、清晰稳定）**。
2. **极简轻量**：
   - **服务器端**：纯 Go 单二进制（`CGO_ENABLED=0`），内嵌 WebSocket 信令、`pion/turn/v4`（STUN/TURN 中继）、自签/Autocert HTTPS 和 Web/PWA 静态资源，**不依赖 MySQL / Redis / Nginx / Coturn**。
   - **Windows 被控端**：纯 Go 主进程（`CGO_ENABLED=0`）通过 `syscall.NewLazyDLL` 动态加载零外部依赖的 MinGW C++17 DLL（`plume-capture.dll`），避免 CGO 交叉编译问题与 FFmpeg 重型 DLL 打包。
   - **主控端**：纯原生 HTML5 / CSS3 / ES6 Modules（Web/PWA），**零 Node.js / npm 构建依赖**，PC 与手机浏览器共用一套界面。
3. **工具链约束**：本机仅依赖 Go（当前 `go1.27.3`）与 MinGW-W64 `g++` + `CMake`，不强制依赖 Visual Studio 或 Android SDK。

---

## 二、Milestone 1 — 最小闭环 MVP（已完成基线）

### 已实现模块
- **共享协议层**：`proto/protocol.go`（信令 JSON、5 字节紧凑二进制 `input` 包、可靠 `ctrl` JSON 指令）及单元测试 `proto/protocol_test.go`。
- **服务端**：`cmd/plume-server/main.go`、`internal/server/hub.go`、`internal/server/turn.go`（HMAC-SHA1 短期凭证）、`internal/server/tls.go`（自签 ECDSA P-256 证书 + `autocert` 自动证书）及单元测试 `internal/server/hub_test.go`。
- **原生采编 DLL**：`host/native/capture_api.{h,cpp}`、`dxgi_capture.{h,cpp}`（DXGI 抓屏 + GDI 自动兜底）、`mf_encoder.{h,cpp}`（Media Foundation H.264 硬编优先、自动回退软编、强制补齐 SPS+PPS+IDR）、`mf_guids.h`、`build.ps1`、`CMakeLists.txt`。
- **Windows 被控端**：`cmd/plume-host/main.go`、`internal/host/capture_windows.go`、`input_windows.go`、`keymap.go`、`keymap_test.go`、`clipboard_windows.go`、`playout_delay.go`、`peer.go`。
- **Web/PWA 客户端**：`web/embed.go`、`index.html`、`manifest.json`、`icon.svg`、`css/style.css`、`js/{app,rtc,input_pc,input_touch}.js`（支持办公/游戏双模切换、PC Pointer Lock、手机触控板/直触切换、基础 WASD 虚拟手柄、快捷键栏、剪贴板读写、Wake Lock）。

### 构建产物与实测基线
| 产物 | 体积 | 状态 |
| :--- | :---: | :--- |
| `build/plume-server.exe` | 12.53 MB | `CGO_ENABLED=0` 编译通过，`/healthz` 与 `/` 返回 HTTP 200 |
| `build/plume-host.exe` | 15.93 MB | `CGO_ENABLED=0` 编译通过，信令鉴权与设备注册冒烟测试通过 |
| `build/plume-capture.dll` | 0.61 MB | MinGW `g++` 编译通过（0 错误） |

- **单元测试**：`go test -v ./...` 全部通过（`proto`、`internal/server`、`internal/host`）。
- **本机采编实测**（`plume-host.exe -test-capture`）：
  - `2560x1600`，编码器：`NVIDIA H.264 Encoder MFT [GDI]`（已成功调用 NVIDIA 硬件编码器）。
  - 第 1 帧：`79413 bytes, keyframe=true, annexb=true, nals=[9 7 8 5]`（含 AUD+SPS+PPS+IDR）。
  - 第 2/3 帧：`3027 bytes` / `2601 bytes, keyframe=false, annexb=true, nals=[9 1]`。
- **已记录的待优化点**：当前本机双显卡环境下 `DXGI` 初始化回退到了 `[GDI]`，将在 Milestone 2.1 中优先修复。

---

## 三、Milestone 2 — 画面性能与音频闭环

> **目标**：把抓屏性能、清晰度/带宽效率与声音体验补齐，达到可日常流畅办公与玩游戏的基线。

### 2.1 双显卡 / 多显示器 DXGI 抓屏修复 + 缩放与硬件色空间转换（✅ 已完成实现）
- **已完成内容**：
  - 遍历 `IDXGIFactory1::EnumAdapters1` 与 `EnumOutputs`，在**真正挂载目标显示器的 GPU Adapter** 上创建 D3D11 设备（`D3D_DRIVER_TYPE_UNKNOWN` + `D3D11_CREATE_DEVICE_VIDEO_SUPPORT`）并调用 `DuplicateOutput`，同时跳过仅指针更新帧（`LastPresentTime == 0`）。
  - 增加显示器枚举（`CaptureGetMonitors`）与动态切换（`ctrl` 通道 `display` 指令），前端控制抽屉支持切换主/副屏；`input_windows.go` 已接入 Per-Monitor DPI v2 感知及多屏虚拟桌面坐标映射。
  - 支持目标输出分辨率等比缩放（原生 / 1080p / 720p），以及 `-scale` / `-monitor` 启动参数。
  - 集成 `ID3D11VideoProcessor` GPU 硬件缩放与 `dupl_format_`→NV12 色空间转换（按 `RowPitch` 逐行拷贝）；失败时自动回退 CPU 缩放转换与 GDI 兜底，并输出 `[DXGI+VP]` / `[DXGI]` / `[GDI]` 标签。
  - 增加 `thread_local` COM 初始化守卫（防止 Go 切换 OS 线程报 `CO_E_NOTINITIALIZED`）和精确 `HRESULT` 诊断日志。
- **验证状态**：
  - `build/plume-capture.dll`（693.2 KB）、`build/plume-server.exe`、`build/plume-host.exe` 编译通过。
  - `plume-host.exe -test-capture` 三组分辨率缩放实测通过（原生 `2560x1600`、`-scale 1080` → `1728x1080`、`-scale 720` → `1152x720`，首帧均含 AUD+SPS+PPS+IDR）。
  - 沙箱实测定位：`adapter=0 (NVIDIA GeForce RTX 4060 Laptop GPU) output=0` 已正确选中，但沙箱处于 `Low Mandatory Level (S-1-16-4096)` 导致 `DuplicateOutput` 返回 `0x80070005 (E_ACCESSDENIED)`；请在普通权限 PowerShell 中复测确认 `[DXGI+VP]`。

### 2.2 系统音频传输（WASAPI Loopback + Opus）（✅ 已完成实现）
- **已完成内容**：
  - 使用 `opus-1.5.2` + CMake/Ninja/MinGW 静态编译 `build/opus/lib/libopus.a`（含 AVX2/SSE4.1 优化，关闭测试/工具/DNN），静态链入 `plume-capture.dll`，保持运行时零外部 DLL 依赖与 Go `CGO_ENABLED=0`。
  - 新增 `host/native/audio_wasapi.{h,cpp}`：实现 WASAPI Loopback 默认渲染设备采集（优先请求 48kHz 立体声 float，失败自动回退设备原始格式并软件转换/线性重采样），`OPUS_APPLICATION_RESTRICTED_LOWDELAY` 20ms 打包编码（96kbps、In-Band FEC），静音期间发完尾帧即降为 0 带宽，支持热插拔设备自动重开。
  - 扩展 `capture_api.{h,cpp}` 导出 `AudioCreate`、`AudioNextPacket`、`AudioGetInfo`、`AudioDestroy`。
  - 新增 `internal/host/audio_windows.go` 并集成至 `peer.go`（注册 Opus 48kHz/2ch 音轨、独立 `audioLoop`、断线安全释放、静音控制）与 `cmd/plume-host`（新增 `-test-audio` 冒烟模式）。
  - Web/PWA 前端 `rtc.js` / `app.js` / `index.html` 支持音视频同流接收、浏览器自动播放策略兼容（受阻时自动静音回退并提示）、HUD 一键静音按钮及控制抽屉音量滑块。

### 2.3 弱网自适应码率与质量反馈（✅ 已完成实现）
- **已完成内容**：
  - 新增 `internal/host/abr.go` 及单元测试 `abr_test.go`（`TestABRControllerAIMD` 通过）：实现轻量 AIMD 码率控制器（重度拥塞 ×0.75、轻度拥塞 ×0.85、2s 冷却、连续 3 次良好平滑回升、下限 600 kbps）。
  - Web 端 `rtc.js` 每秒从 `inbound-rtp` 计算增量丢包率、抖动与 RTT，通过 `ctrl` 通道上报 `client_stats` 并评估网络健康状态（`good` / `warn` / `bad`）。
  - Web 端 HUD 胶囊新增网络健康指示灯与丢包率显示，控制抽屉新增「弱网自适应码率 (ABR)」开关与实际/上限码率对比显示。

### 2.4 远端光标形态与显示优化（✅ 已完成实现）
- **已完成内容**：
  - 新增 `internal/host/cursor_windows.go`，缓存 14 种系统标准光标句柄（箭头、工字输入、手型、等待、十字、缩放、禁止等），通过 `GetCursorInfo` 以 60ms 周期检测变化并推送 `ctrl` 通道 `cursor` 消息。
  - PC 端同步更新 `<video>` 的 CSS `cursor`；手机触控板模式同步更新虚拟光标样式（`.cursor-text` / `.cursor-pointer` / `.cursor-none`）。

---

## 四、Milestone 3 — 办公生产力与游戏操控深度增强

> **目标**：补齐 UU远程 级的高频办公功能与手机/手柄游戏操控体验。

### 3.1 双向文件传输（独立 `file` DataChannel）（✅ 已完成实现）
- **已完成内容**：
  - 新增 `proto/file_proto.go` 及 `file_proto_test.go`：定义 `16000B` 分片帧（`[id_len:1B][id_utf8][payload]`）与 JSON 控制消息（`list_req/resp`、`upload_meta/ack/done`、`download_req/meta/done`、`cancel`、`result`）。
  - 新增 `internal/host/file_transfer.go` 及 `file_transfer_test.go`：支持盘符/快捷目录浏览、上传防路径穿越与 `.plumedesk.part` 原子落盘、边传边算 SHA-256、1MB/256KB 高低水位背压流控与取消清理（2.2MB 双向分片 + 背压 + 取消单测全部通过）。
  - 新增 `web/js/file_transfer.js`，控制抽屉集成远端文件浏览/下载/上传与任务进度条，远控画面支持文件拖拽直接上传。

### 3.2 剪贴板自动双向同步（✅ 已完成实现）
- **已完成内容**：
  - 重构 `internal/host/clipboard_windows.go`：新增 `ClipboardWatcher`（包级 `sync.Once` 注册 `HWND_MESSAGE` 隐藏消息窗口 + `AddClipboardFormatListener`，失败自动回退 `GetClipboardSequenceNumber` 400ms 轮询），`MarkRemoteSet` + 防抖窗口彻底防止回环死循环。
  - `proto.CtrlMsg` 新增 `auto` 字段标记自动推送；Web 端增加「自动双向同步」开关，窗口获焦/`Ctrl+V` 时静默同步本地剪贴板，自动推送被浏览器权限拦截时静默缓存而不弹 `prompt`。

### 3.3 物理手柄透传（Gamepad API → ViGEmBus）（✅ 已完成实现）
- **已完成内容**：
  - 启用 `proto/protocol.go` 的 `0x04` 14 字节小端序手柄状态帧（`index`/`buttons`/`lt`/`rt`/`lx`/`ly`/`rx`/`ry`）及标准 XUSB 按键位掩码常量；`ctrl` 通道新增 `gamepad_disconnect`。
  - 新增纯 Go 零 CGO 的 `internal/host/gamepad_windows.go`（直接通过 `setupapi.dll` + `DeviceIoControl` 对接 ViGEmBus，无需额外打包 `ViGEmClient.dll`），支持最多 4 个虚拟 Xbox 360 手柄、按需热插拔、断线自动归零并卸载。
  - 新增 `internal/host/gamepad_test.go` 验证全部 6 个结构体对齐大小与 5 个 ViGEmBus IOCTL 常量；`cmd/plume-host` 新增 `-test-gamepad` 探测/冒烟模式。
  - 新增 `web/js/input_gamepad.js`（`PhysicalGamepadController`）：60Hz 采样 `navigator.getGamepads()`、摇杆死区（0.06）、Y 轴翻转、状态去重发包；控制抽屉新增「物理手柄透传」开关与状态提示。
- **验证状态**：
  - `TestInputPacketRoundTrip`、`TestViGEmStructSizesAndIOCTLs`、`TestGamepadInjectorSafeInitClose` 全部通过。
  - 沙箱实测已成功检测到本机 ViGEmBus 设备路径 `\\?\root#system#0003#{96e42b22-f5e9-42f8-b043-ed0f932f014f}`，但受沙箱低完整性级别限制 `CreateFile` 返回 `Access is denied`；请在普通权限 PowerShell 中运行 `.\build\plume-host.exe -test-gamepad` 复测插拔。

### 3.4 手机端虚拟键位自定义编辑器（✅ 已完成实现）
- **已完成内容**：
  - 新增 `web/js/keymap_editor.js`（`VirtualGamepadManager`）：内置 `FPS / 动作默认` 与 `MOBA / RPG 快捷` 两套方案，支持多指无冲突操控（独立左摇杆 + 技能/鼠标/宏组合键 + 全屏空白区域滑屏控制视角与灵敏度调节）。
  - 可视化编辑模式支持新增/删除按键、自由拖拽摆放、大小/透明度/视角灵敏度调节、多方案保存至 `localStorage` 及 JSON 导入导出。

### 3.5 H.265 (HEVC) 编码可选开关（✅ 已完成实现）
- **已完成内容**：
  - 扩展 `host/native/capture_api.h`、`capture_api.cpp`、`mf_encoder.{h,cpp}`：新增 `PLUME_CODEC_H264 (0)` / `PLUME_CODEC_H265 (1)`、`CaptureConfig.codec`、`CaptureInfo.codec` 与 `CaptureProbeCodec`，支持硬件 HEVC MFT 优先、失败自动回退 H.264，并缓存/强补 HEVC `VPS(32)+SPS(33)+PPS(34)`。
  - 扩展 `proto/protocol.go`、`internal/server/hub.go`、`internal/host/capture_windows.go`、`internal/host/peer.go` 与 `cmd/plume-host/main.go`（新增 `-codec` 参数）：设备列表上报 `hevc_supported`，`session_start` 协商 `codec`，在构建 `MediaEngine` 前完成采编初始化以精确注册 `video/H265`（PT 116）或 `video/H264`（PT 96/102）。
  - Web 端 `rtc.js` / `app.js` / `index.html` 新增 `视频编码` 切换下拉框、`supportsWebRTCH265()` 探测、设备卡片 `+ HEVC` 标记，并在浏览器 SDP Answer 拒绝 H.265 时自动无感回退 H.264。
- **验证状态**：
  - 产物：`build/plume-capture.dll`（1294.2 KB）、`build/plume-host.exe`（16.11 MB）、`build/plume-server.exe`（12.58 MB），全量 `go test -v ./...` 通过。
  - 本机实测：`HEVC (H.265) encoder supported: true`，`-test-capture -codec h264` 输出 `NVIDIA H.264 Encoder MFT [GDI]`（首帧 `88951 bytes, nals=[9 7 8 5]`）；`-test-capture -codec h265` 输出 `NVIDIA HEVC Encoder MFT [GDI]`（首帧 `64765 bytes, nals=[35 32 33 34 19]`，含 AUD+VPS+SPS+PPS+IDR，关键帧体积降低约 27%）。

---

## 五、Milestone 4 — 无人值守与系统级体验

> **目标**：让被控端真正做到开机即连、可处理锁屏与管理员弹窗，达到个人主力远控工具的稳定度。

### 4.1 Windows Service 后台常驻与 Session 守护（✅ 已完成实现）
- **已完成内容**：
  - 新增 `cmd/plume-host/service_windows.go`：基于 `golang.org/x/sys/windows/svc` 与 `svc/mgr` 实现 `install` / `uninstall` / `service` 子命令与服务自动识别，注册 `PlumeDeskHost`（自动启动 + 5s/10s/30s 崩溃重启恢复），监听 `Stop` / `Shutdown` / `SessionChange`。
  - 新增 `internal/host/session_watch_windows.go` 及单元测试 `session_watch_test.go`：实现 `SessionSupervisor` 监控活动控制台会话（`WTSGetActiveConsoleSessionId`），复制 `SYSTEM` 令牌修改 `TokenSessionId`（失败回退 `WTSQueryUserToken`）通过 `CreateProcessAsUserW` 拉起 `-worker` 子进程；提供 `SyncInputDesktop`（`OpenInputDesktop` + `SetThreadDesktop`）跟随锁屏/UAC 桌面。
- **验证状态**：`TestBuildWorkerArgs`、`TestActiveConsoleSessionIDDoesNotPanic` 通过；实际服务安装与锁屏/UAC 捕获需以管理员权限在普通 PowerShell 中运行 `.\build\plume-host.exe install` 复测。

### 4.2 虚拟显示器与隐私屏（✅ 已完成实现）
- **已完成内容**：
  - 新增 `internal/host/display_windows.go` 及单元测试 `display_test.go`（校验 `devModeW=220B`、`displayDeviceW=840B` 及分辨率匹配算法）：
    - `PrivacyScreen`：独立锁定线程创建全虚拟桌面无边框点击穿透纯黑置顶窗口，并强制启用 `SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE)`（仅系统支持防截屏时才显示，避免误黑屏采集），断线自动销毁。
    - `DisplayController` & `DetectVirtualDisplay`：探测 `Virtual-Display-Driver` 等虚拟显示驱动，支持按客户端比例切换最佳分辨率（`match_res`）并在断开/手动恢复时还原原始分辨率。
  - 控制抽屉新增「隐私屏」开关、「匹配当前比例」与「恢复原分辨率」按钮及虚拟显示器状态提示。

### 4.3 远程电源管理与局域网唤醒（WOL）（✅ 已完成实现）
- **已完成内容**：
  - 新增 `internal/host/power_windows.go`：实现 `ExecutePowerAction`（`lock` / `sleep` / `restart` / `shutdown`，重启关机自动启用 `SeShutdownPrivilege`）与 `DetectPrimaryMAC`。
  - 新增 `internal/server/wol.go` 及单元测试 `wol_test.go`：生成 102B 标准 Magic Packet 并广播至 `255.255.255.255:9/7` 与本机各子网广播地址；`hub.go` 新增 `wol` / `wol_result` 信令与离线设备列表展示。
  - 控制抽屉新增「电源管理」区（锁屏/睡眠/重启/关机均强制 `confirm` 二次确认），设备列表离线卡片支持 `⚡ 唤醒 (WOL)`。

### 4.4 安全加固与配置持久化（✅ 已完成实现）
- **已完成内容**：
  - 新增 `internal/server/config.go` 及单元测试 `config_test.go`：支持单文件 `config.json`（含原子写入与已知设备持久化）、`bcrypt` 密码哈希（`-password-hash` / `-hash-password` 工具）与纯 Go RFC 6238 TOTP（`-totp-secret` / `-gen-totp` 工具，含 ±30s 时钟偏移容忍）。
  - 新增 `internal/server/ratelimit.go` 及单元测试 `ratelimit_test.go`：按来源 IP 登录失败限流与临时封禁（默认 5 次 / 300s）。
  - 新增 `internal/server/audit.go`：结构化 JSON 审计日志（记录认证结果、设备注册、会话起止与时长、WOL 操作，支持 `-audit-log` 落盘）。
  - 服务端新增 `GET /api/server-info`（返回 `totp_required`），Web 登录页按需自动显示 TOTP 验证码输入框并在启用 2FA 时关闭无感自动登录。
- **验证状态**：
  - `build/plume-server.exe`（12.71 MB）、`build/plume-host.exe`（16.24 MB），全量 `go test -v ./...` 全部 23 项用例 PASS；`-hash-password` 与 `-gen-totp` CLI 实测通过。

---

## 六、Milestone 5 — 部署自动化与可选桌面壳

### 5.1 一键构建与容器/服务模板（✅ 已完成实现）
- **已完成内容**：
  - 新增 [scripts/build-release.ps1](../scripts/build-release.ps1)：一键编译 `plume-capture.dll` + Windows `plume-host.exe` / `plume-server.exe` + Linux `amd64` / `arm64` 服务端，生成 3 个发布压缩包并输出 `SHA256SUMS.txt`（支持 `-Version`、`-SkipNative`、`-NoZip`）。
  - 新增 [deploy/Dockerfile](../deploy/Dockerfile)、[deploy/docker-compose.yml](../deploy/docker-compose.yml)（`network_mode: host` 适配 TURN UDP 中继）、[deploy/plume-server.service](../deploy/plume-server.service)（`systemd` 模板，含 `CAP_NET_BIND_SERVICE`）与示例 [deploy/config.example.json](../deploy/config.example.json)。
- **验证状态**：`TestDeployExampleConfigValid` 通过，`build-release.ps1 -Version 1.0.0 -SkipNative` 成功生成全部平台产物、压缩包与 SHA-256 校验文件。

### 5.2 PWA 体验完善（✅ 已完成实现）
- **已完成内容**：
  - 新增 [web/sw.js](../web/sw.js)（网络优先、离线回退缓存静态壳，跳过 `/ws`、`/api/`、`/healthz`）并更新 [web/embed.go](../web/embed.go) 内嵌。
  - [web/js/rtc.js](../web/js/rtc.js) 增加 WebSocket 指数退避自动重连（`1.5s→15s`，主动退出、鉴权失败或使用一次性 TOTP 时禁止重连以防触发限流）。
  - [web/js/app.js](../web/js/app.js)、[web/index.html](../web/index.html)、[web/css/style.css](../web/css/style.css) 新增设备备注/分组标签筛选（持久化 `localStorage`）、在线优先排序及手机竖屏横屏操作提示条。
- **验证状态**：`TestEmbeddedWebAssets` 通过（确认 `sw.js` 等全部静态资源已内嵌）。

### 5.3 （可选）PC 端 Wails 轻量桌面壳
- 仅在浏览器无法满足全局快捷键劫持（如 `Alt+Tab`、`Win+L`）时按需推进。
- 直接复用 `web/` 前端页面，套一层 Go + WebView2 壳（安装包约 5MB），不维护第二套 UI。

---

## 七、关键技术风险与规避清单

| 风险项 | 影响 | 规避策略 |
| :--- | :--- | :--- |
| **双显卡笔记本 DXGI `DuplicateOutput` 失败** | 回退 GDI 导致高帧率下 CPU 偏高 | Milestone 2.1 遍历全部 Adapter/Output 匹配显示器所属 GPU，并保留 GDI 作为最终兜底 |
| **WebRTC H.264 缺 SPS/PPS 导致黑屏** | 浏览器/手机端无法首帧解码 | 已在 `mf_encoder.cpp` 缓存 SPS/PPS，并在每次 IDR 关键帧前强制补齐 Annex-B 起始码 |
| **手机浏览器非 HTTPS 禁权限** | 剪贴板/全屏/Wake Lock/Gamepad API 受限 | 服务端内置 `-tls-mode selfsigned`（局域网）和 `-tls-mode autocert`（公网域名自动申请证书） |
| **UAC / 锁屏界面 Session 隔离** | 普通权限进程抓屏黑屏、无法注入点击 | Milestone 4.1 改为 Windows Service（SYSTEM）守护活动会话桌面子进程 |
| **公网 TURN 端口与带宽被滥用** | 中继连接失败或流量被白嫖 | 使用 HMAC-SHA1 短期动态凭证；明确文档化防火墙需放行 TCP 443、TCP/UDP 3478 及 UDP 中继端口 |
| **第三方依赖膨胀与下载授权** | 破坏轻量原则或引入未授权下载 | 严守白名单依赖；引入 `libopus`、`ViGEmBus` 等任何新外部依赖前必须先获用户确认 |
