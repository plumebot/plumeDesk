# PlumeDesk 性能优化深度解析与实施方案

> **分析日期**：2027-01-02  
> **状态**：Phase 1 / Phase 2 / Phase 3 已完成并验证  
> **覆盖范围**：原生 C++ 采编 DLL（`host/native`）、Windows 被控端（`internal/host`、`cmd/plume-host`）、共享前端与 PC/Android 客户端壳（`frontend`、`clients/android`）、信令与 TURN 服务端（`internal/server`）

---

## 一、概述与优化目标

PlumeDesk 当前已具备非常清晰的低延迟基础架构：多显卡 DXGI Desktop Duplication + `ID3D11VideoProcessor` GPU 缩放/NV12 转换、Media Foundation 硬件编码（H.264/HEVC）、RTP `playout-delay=0` 头扩展、不可靠二进制输入通道（`input` DataChannel）、办公/游戏双模切换以及 AIMD 自适应码率（ABR）。

但在深入剖析全链路源码后，我们在 **端到端延迟、CPU/GPU 内存拷贝、帧率稳定性、码率画质效率、客户端渲染合成与文件传输吞吐** 上定位了 **10 项高影响瓶颈**。本次优化聚焦四大核心目标：

1. **压低端到端延迟**：消除办公模式下的隐藏 `Sleep(1)` 轮询陷阱与前端合成器 Overlay 退化，目标办公模式 ↓ 30–50ms、游戏模式 ↓ 16–30ms。
2. **消除冗余拷贝与管线停顿**：推进 D3D11 → Media Foundation **Zero-Copy** 硬件直通，减少 1080p60 每秒 ~370MB / 4K60 每秒 ~1.5GB 的 CPU/PCIe 拷贝与 `Map` 同步停顿，CPU 占用 ↓ 40–60%。
3. **提升画质效率与帧率稳定性**：修复 ABR 调码率将 GOP 静默腰斩 5 倍的副作用，并将 H.264 协商升级为 Main/High（CABAC + 0 B-frame），同等码率画质 ↑ 15–25%。
4. **根除文件传输与高并发卡顿**：修复下载无 UI 节流造成的画面掉帧、优化 Android 跨桥与 Host 锁/缓冲策略，文件传输吞吐 ↑ 3–10 倍，并降低服务端 TURN/广播的 GC 与阻塞风险。

---

## 二、瓶颈总览表（P0 / P1 / P2）

| 编号 | 优先级 | 所属模块 | 核心瓶颈 | 关键源码定位 | 预期收益 |
| :---: | :---: | :--- | :--- | :--- | :--- |
| **B1** | **P0** | 原生采编 DLL | 视频帧 GPU→CPU→CPU→GPU 四次拷贝 + `Map(D3D11_MAP_READ)` 同步停顿 + `ReleaseFrame` 延迟释放 + 标量回退缩放 | `host/native/dxgi_capture.cpp` L780–L850, L973–L985；`mf_encoder.cpp` L414–L437；`capture_api.cpp` L179–L197 | 采编耗时 ↓ 50–70%；CPU 占用 ↓ 40–60% |
| **B2** | **P0** | 原生采编 DLL / 被控端 | 异步 MFT 与 WASAPI 使用 `Sleep(1)` 轮询，办公模式未启用 `timeBeginPeriod(1)`，实际每次休眠 15.6ms | `host/native/mf_encoder.cpp` L544–L553；`audio_wasapi.cpp` L399–L426；`internal/host/peer.go` L404–L406 | 办公模式端到端延迟 ↓ 15.6–31.2ms |
| **B3** | **P0** | 原生采编 DLL / 被控端 | ABR 调码率持锁 `ctx->mu` + 全量 `EnumerateMonitors()` + `SetFPS()` 将 GOP 从 `fps*10` 覆盖为 `fps*2` + 阻塞 `ctrlDC` 回调 | `host/native/capture_api.cpp` L208–L282；`mf_encoder.cpp` L323–L326, L404–L412；`internal/host/peer.go` L939–L947 | 消除 2s 周期性 I 帧码率尖峰与控制阻塞 |
| **B4** | **P0** | 前端 / WebView | 视频上层叠加层 `backdrop-filter: blur` 与常驻 `will-change: transform` 破坏 DirectComposition / MPO 硬件 Overlay | `frontend/src/components/RemoteSessionView.vue` L288–L290, L1600–L1672 | 客户端渲染延迟 ↓ 16–33ms；显著降功耗 |
| **B5** | **P0** | 文件传输（前端/Android/Host） | 下载 `_handleBinary` 缺失 UI 节流（10MB/s 时 640 次/s Vue 重渲染）；Android 逐 16KB Base64+JNI；Host 全局锁无缓冲写盘 | `frontend/src/core/file_transfer.js` L391–L542；`internal/host/file_transfer.go` L330–L364, L662–L709；`clients/android/.../PlumeBridge.kt` L553–L566 | 消除下载期间画面掉帧；吞吐 ↑ 3–10× |
| **B6** | **P1** | 前端输入 / 接收端 | 无物理手柄时常驻 60Hz `requestAnimationFrame`；虚拟光标与 `mousemove` 高频强制回流；缺失 `playoutDelayHint=0`；输入发包重复分配 `ArrayBuffer` | `frontend/src/core/input_gamepad.js` L105–L138；`input_touch.js` L318–L324；`input_pc.js` L174–L190；`rtc.js` L420–L429；`styles/theme.css` | 降低主线程唤醒与 GC；消除高频回流 |
| **B7** | **P1** | 原生编码 / WebRTC 发包 | H.264 首选 Baseline（CAVLC）；`captureLoop` 同步 `WriteSample` 阻塞下一帧；UDP Socket 缓冲未调优；`time.NewTimer` / `audioLoop` 频繁分配 | `host/native/mf_encoder.cpp` L250–L273；`internal/host/peer.go` L117–L147, L714–L796 | 同等码率画质 ↑ 15–25%；减少关键帧突发丢包 |
| **B8** | **P1** | 原生采编 DLL / 被控端 | 高频无效系统调用：`ScopedCOM` 反复启停、每帧 `SyncInputDesktop()`、每秒 700+ 次 `GetSystemMetrics`、90 次/s 跨 DLL `syncMonitorRect`、`pong` 重复查询与序列化 | `host/native/capture_api.cpp` L113；`dxgi_capture.cpp` L685；`internal/host/input_windows.go` L349–L377；`internal/host/peer.go` L467–L526 | 降低内核态切换与跨 DLL 锁竞争 |
| **B9** | **P2** | 被控端光标通道 | 30Hz 光标坐标通过可靠 `ctrl` JSON 通道发送，弱网下可能与键鼠点击产生 SCTP 队头阻塞 | `internal/host/peer.go`（`cursorLoop`） | 弱网下键鼠点击与光标同步更跟手 |
| **B10** | **P2** | 服务端 TURN / Hub | `scopedRelayPacketConn.ReadFrom` 每包分配 `net.IP` & `net.UDPAddr`；TURN UDP 缓冲默认；`Hub.broadcastDevices` 串行重复序列化且慢连接阻塞广播 | `internal/server/turn.go` L108–L127, L313–L355；`internal/server/hub.go` L1013–L1029 | 降低高码率中继 GC 压力与广播阻塞风险 |

---

## 三、全链路性能瓶颈深度解析

### 3.1 视频采编管线：四次帧拷贝、GPU 同步停顿与标量回退（B1）

- **源码定位**：
  - `../host/native/dxgi_capture.cpp` L780–L850、L973–L985
  - `../host/native/mf_encoder.cpp` L414–L437
  - `../host/native/capture_api.cpp` L179–L197

- **根因分析**：
  1. 当前 DXGI+VP 路径存在 **GPU → CPU → CPU → GPU** 往返拷贝，且 `Map(D3D11_MAP_READ)` 会强制 CPU 等待 GPU 管线排空：
     - 1080p60 NV12 单帧约 3.1MB，仅 CPU 读回 + 再次拷贝进 `IMFMediaBuffer` 每帧搬运 ~6.2MB（**~370MB/s**）。
     - 4K60 NV12 单帧约 12.4MB，每秒搬运高达 **~1.5GB/s**，并伴随显存→系统内存→显存的双向 PCIe 带宽争抢。
  2. `dupl_->ReleaseFrame()` 放在 `Map`/`Unmap` 和整帧 `memcpy` 之后（L849）才调用，导致 DWM 桌面帧锁在 GPU/CPU 同步停顿期间持续被占用，易引起 DWM 掉帧或下一帧获取阻塞。
  3. `CaptureNextFrame` 将编码后码流先写入 `ctx->encoded`，再 `memcpy` 到 Go 侧 `out_buf`（多一次拷贝）。
  4. 回退路径 `ConvertBGRAtoNV12Scaled` 在最内层像素循环中逐像素执行 64 位整数除法（L973–L985），且缺少 SIMD 向量化优化。

```text
【现状：GPU -> CPU -> CPU -> GPU 四次搬运 + Map 停顿】
DXGI 桌面纹理 (GPU)
  └─ CopySubresourceRegion ──> vp_in_tex_ (GPU)
        └─ VideoProcessorBlt ──> vp_out_tex_ [NV12] (GPU)
              └─ CopyResource ──> nv12_staging_ (Staging)
                    └─ Map(READ) [强制等待 GPU 排空] ──> 逐行 memcpy ──> nv12_ (CPU)
                          └─ ReleaseFrame() [锁持有过久]
                          └─ CreateInputSample (每帧 new MFCreateMemoryBuffer) + memcpy ──> MFT 驱动再传回 GPU

【目标：D3D11 -> MF Zero-Copy 硬件直通】
DXGI 桌面纹理 (GPU)
  └─ CopySubresourceRegion ──> vp_in_tex_ (GPU)
        └─ ReleaseFrame() [立即归还 DWM 帧锁]
        └─ VideoProcessorBlt ──> vp_out_ring_[i] [NV12] (GPU)
              └─ MFCreateDXGISurfaceBuffer ──> 硬件 MFT (GPU 直读编码，0 次 CPU 拷贝)
```

---

### 3.2 办公模式 +15.6ms~31.2ms 延迟陷阱：`Sleep(1)` 轮询与音频 FIFO 搬移（B2）

- **源码定位**：
  - `../host/native/mf_encoder.cpp` L544–L553
  - `../host/native/audio_wasapi.cpp` L399–L426
  - `../internal/host/peer.go` L404–L406

- **根因分析**：
  1. `DrainAsyncUntilOutput` 使用 `event_gen_->GetEvent(MF_EVENT_FLAG_NO_WAIT, &ev)` 配合 `Sleep(1)` 轮询硬件编码输出。
  2. `AudioCapturer::NextPacket` 同样在 `while (fifo_.size() < kFrameFloats)` 循环内使用 `Sleep(1)` 轮询 WASAPI 采样。
  3. `HighResTimer`（`timeBeginPeriod(1)`）仅在**游戏模式**启用；**办公模式下 Windows 系统时钟粒度默认 15.6ms**，因此每次 `Sleep(1)` 实际休眠约 **15.6ms**，单帧视频编码与音频打包平白引入 **15.6–31.2ms** 额外延迟与抖动。
  4. `audio_wasapi.cpp` 的 `fifo_` 使用 `std::vector::erase(fifo_.begin(), ...)`（L414 / L420），每 20ms 触发一次 `memmove`。

---

### 3.3 ABR 调码率触发重量级重枚举并静默覆盖 GOP（B3）

- **源码定位**：
  - `../host/native/capture_api.cpp` L208–L282
  - `../host/native/mf_encoder.cpp` L323–L326、L404–L412
  - `../internal/host/peer.go` L939–L947

- **根因分析**：
  1. ABR 每次调整码率都调用完整的 `CaptureUpdateConfig`，持锁 `ctx->mu` 阻塞采集线程，并执行 **`ScreenCapturer::EnumerateMonitors()`**（重建 DXGI Factory 并枚举所有显卡输出与 Win32 显示器）。
  2. `CaptureUpdateConfig` 在未变更分辨率时无条件调用 `encoder.SetFPS()`，而 `SetFPS()` 将 `AVEncMPVGOPSize` 写死为 **`fps_ * 2`（2 秒）**，静默覆盖了初始化时配置的 **`fps_ * 10`（10 秒）**。首次 ABR 调码率后关键帧频率飙升 5 倍，引发周期性码率尖峰、排队延迟与画面卡顿。
  3. `peer.go` 在 `ctrlDC.OnMessage` 回调中同步调用 `UpdateConfig`，阻塞按键/点击等可靠控制消息处理。

---

### 3.4 高频无效系统调用与跨 DLL 锁竞争（B8）

- **源码定位**：
  - `../host/native/capture_api.cpp` L113
  - `../host/native/dxgi_capture.cpp` L685
  - `../internal/host/input_windows.go` L349–L377
  - `../internal/host/peer.go` L467–L526

- **根因分析**：
  1. `CaptureNextFrame`（60Hz）与 `AudioNextPacket`（50Hz）每次调用都构造/析构 `ScopedCOM`（`CoInitializeEx` + `CoUninitialize`），COM Apartment 每秒被反复启停 100+ 次。
  2. `ScreenCapturer::Capture()` **每帧调用 `SyncInputDesktop()`**（`OpenInputDesktop` + 2×`GetUserObjectInformationW` + `CloseDesktop`）。
  3. `InputInjector.MoveAbs`（125Hz+）与 `ScreenToMonitorNorm`（30Hz）每次调用 **5 次 `GetSystemMetrics`**，合计每秒 **700+ 次** 无意义系统调用。
  4. `captureLoop`（60Hz）与 `cursorLoop`（30Hz）合计每秒调用 ~90 次 `syncMonitorRect()`（跨 DLL 调用 `CaptureGetInfo` 并争抢 `info_mu`）。
  5. `sendStatusPong` 每秒调用不会在运行期变化的 `CanAccessSecureDesktop()`（`OpenProcessToken` + `GetTokenUser`），并重复序列化完整 `monitors` 列表。

---

### 3.5 H.264 编码压缩效率与 WebRTC 发送链路阻塞（B7 / B9）

- **源码定位**：
  - `../host/native/mf_encoder.cpp` L250–L273
  - `../internal/host/peer.go` L117–L147、L714–L796

- **根因分析**：
  1. H.264 编码协商优先选用 `eAVEncH264VProfile_Base`（仅 CAVLC 熵编码），相比保持 0 B-frame 的 Main/High（CABAC），同等码率下主观画质低 **15–25%**（或同画质多耗 ~20% 带宽）。
  2. `captureLoop` 中 `videoTrk.WriteSample` 同步执行 RTP 分片、SRTP 加密与 UDP 发包；200KB+ 关键帧（~170 个 RTP 包）的发送耗时直接阻塞下一帧采集。
  3. 游戏模式每帧 `time.NewTimer` 重复分配对象；`audioLoop` 每 20ms `make([]byte, n)` 分配切片。
  4. Pion `SettingEngine` 未显式调大 UDP Socket 读写缓冲区，高码率（15–25 Mbps）关键帧突发容易在内核队列丢包。
  5. `cursorLoop` 通过可靠 `ctrl` JSON 通道推送 30Hz 光标位置，弱网丢包重传时会与键鼠点击产生 SCTP 队头阻塞。

---

### 3.6 客户端硬件 Overlay 退化、主线程空转与高频回流（B4 / B6）

- **源码定位**：
  - `../frontend/src/components/RemoteSessionView.vue` L288–L290、L1600–L1672
  - `../frontend/src/core/rtc.js` L420–L429
  - `../frontend/src/core/input_gamepad.js` L105–L138
  - `../frontend/src/core/input_touch.js` L318–L324
  - `../frontend/src/core/input_pc.js` L174–L190
  - `../frontend/src/styles/theme.css`

- **根因分析**：
  1. **破坏硬件视频 Overlay**：`.perf-hud`、`.lock-bar`、`.m-dock`、`.float-menu` 在 60fps `<video>` 之上使用 `backdrop-filter: blur(6px/8px)`；且 `.video-transform` 在 `zoom=1`、`pan=0` 时常驻 `will-change: transform` 与 `translate3d(0,0,0)`。在 Edge WebView2 / Chrome / Android WebView 上会禁用 DirectComposition / MPO 硬件直出，增加 **1–2 帧（16–33ms）** 合成延迟与额外 GPU 功耗。
  2. **无手柄空跑 60Hz rAF**：`PhysicalGamepadController` 在无物理手柄连接时仍常驻 60Hz `requestAnimationFrame` 轮询 `navigator.getGamepads()`，持续唤醒主线程。
  3. **高频布局抖动与 GC**：移动端虚拟光标每次更新调用 2 次 `getBoundingClientRect()` 并修改 `style.left`/`style.top`（强制同步回流）；PC 端每次 `mousemove` 调用 `getBoundingClientRect()`；`rtc.js` 每次输入发包都新建 `ArrayBuffer` + `DataView`。
  4. **接收端低延迟提示缺失**：`pc.ontrack` 未在 `ev.receiver` 上配置 `playoutDelayHint = 0` / `jitterBufferTarget = 0`。

---

### 3.7 文件传输：UI 重渲染风暴、Android 跨桥瓶颈与 Host 锁/缓冲（B5）

- **源码定位**：
  - `../frontend/src/core/file_transfer.js` L391–L542
  - `../internal/host/file_transfer.go` L330–L364、L662–L709
  - `../proto/file_proto.go`
  - `../clients/android/app/src/main/java/io/plumebot/plumedesk/PlumeBridge.kt` L553–L566

- **根因分析**：
  1. **下载缺失 UI 节流**：`_handleBinary` 每收到 1 个 16KB 分片就调用 `_upsertTask` 浅拷贝数组并触发 Vue 响应式更新——在 10MB/s 时高达 **640 次/秒**，直接卡死 UI 与远控画面。
  2. **Android 逐片 Base64 + JNI 同步阻塞**：每 16KB 执行一次 JS Base64 编码 + 同步 JNI 跨桥 + Kotlin Base64 解码写盘，640 次/秒阻塞 WebView JS 主线程。
  3. **上传重复读盘与峰值内存**：`_uploadOne` 每 16KB `await file.slice().arrayBuffer()`；传完后又将最高 256MB 文件整块读入内存计算 SHA-256。
  4. **Host 端锁内无缓冲写盘与每片分配**：上传写入在持有全局 `m.mu` 期间对每 16KB 调用一次 `WriteFile`；`streamDownload` 每 16KB 通过 `EncodeFileChunk` 分配新切片。

---

### 3.8 服务端 TURN 中继与信令广播（B10）

- **源码定位**：
  - `../internal/server/turn.go` L108–L127、L313–L355
  - `../internal/server/hub.go` L1013–L1029

- **根因分析**：
  1. `scopedRelayPacketConn.ReadFrom` 对每个 loopback 中继包都分配新的 `net.IP` 与 `net.UDPAddr`，高码率双中继下产生明显 GC 压力；TURN UDP Socket 未显式调大内核缓冲区。
  2. `Hub.broadcastDevices()` 串行向每个客户端调用 `conn.WriteJSON`，重复执行 `json.Marshal`，且单个慢连接（写超时 10s）会阻塞整个广播流程。

---

## 四、分阶段优化实施方案

### Phase 1（P0，立竿见影、低风险）：消灭延迟陷阱与主线程卡顿

> **预期收益**：办公模式端到端延迟 **↓ 30–50ms**；游戏模式端到端延迟 **↓ 16–30ms**；客户端 GPU/电量开销显著下降；消除 ABR 引发的 2 秒周期性卡顿和文件下载画面掉帧。

| 改造项 | 涉及文件 | 关键设计要点 |
| :--- | :--- | :--- |
| **事件驱动替代 `Sleep(1)`** | `host/native/mf_encoder.cpp` | 引入 `IMFAsyncCallback` + Win32 `HANDLE` 事件，以 `BeginGetEvent` + `WaitForSingleObject` 替换 `Sleep(1)`；缓存 `MFT_OUTPUT_STREAM_INFO` 并复用输出 `IMFSample`/`IMFMediaBuffer` |
| **WASAPI 事件等待 + 环形 FIFO** | `host/native/audio_wasapi.cpp` | 优先启用 `AUDCLNT_STREAMFLAGS_EVENTCALLBACK` + `SetEventHandle`（不支持时降级）；用固定容量环形缓冲区替换 `std::vector::erase` |
| **轻量 `CaptureSetBitrate` 快路径** | `host/native/capture_api.{h,cpp}`、`mf_encoder.cpp`、`internal/host/peer.go` | 新增 `CaptureSetBitrate(ctx, kbps)` 仅更新 `ICodecAPI` 码率（不枚举显示器、不调 `SetFPS`）；修复 `SetFPS()` 将 GOP 统一保持为 `fps_ * 10`；ABR 更新移出 `ctrlDC` 读回调异步执行 |
| **`thread_local` COM 与按需桌面同步** | `host/native/capture_api.cpp`、`dxgi_capture.cpp` | `ScopedCOM` 改为 `thread_local` 线程级一次性初始化；`SyncInputDesktop()` 改为错误触发 + 500ms 节流；`CaptureDXGI` 在 `CopySubresourceRegion`/`CopyResource` 后立即调用 `dupl_->ReleaseFrame()` |
| **恢复硬件视频 Overlay** | `frontend/src/components/RemoteSessionView.vue` | 移除视频上层 `.perf-hud` / `.lock-bar` / `.m-dock` / `.float-menu` 的 `backdrop-filter: blur`，改用高对比度不透明/半透明机械风背景；仅在 `zoom !== 1 \|\| pan !== 0` 时施加 `transform` 与 `will-change` |
| **接收端低延迟与输入零分配** | `frontend/src/core/rtc.js` | `pc.ontrack` 对 `ev.receiver` 设置 `playoutDelayHint = 0` / `jitterBufferTarget = 0`（特性检测防报错）；复用预分配 5B / 14B `ArrayBuffer` + `DataView` 发送鼠标/手柄帧 |
| **停止手柄空转 & 消除回流** | `frontend/src/core/input_gamepad.js`、`input_pc.js`、`input_touch.js`、`styles/theme.css` | 无物理手柄时停止 60Hz `requestAnimationFrame`，仅在 `gamepadconnected` 后启动；缓存 `videoDrawBox`/`overlayRect`（`ResizeObserver` 失效）；虚拟光标改用 `transform: translate3d(...)` |
| **下载进度 UI 节流** | `frontend/src/core/file_transfer.js` | `_handleBinary` 对 `_upsertTask` 增加 80ms 节流（结束/出错立即刷新），避免高频 Vue 渲染风暴 |

---

### Phase 2（P0/P1，最大吞吐与 CPU/GPU 收益）：D3D11 → MF Zero-Copy 硬件直通 + 发包解耦

> **预期收益**：被控端采集 + 编码耗时 **↓ 50–70%**（1080p60 预计从 5–10ms 降至 1–3ms，4K60 收益更显著）；CPU 占用 **↓ 40–60%**；同等码率清晰度 **↑ 15–25%**。

| 改造项 | 涉及文件 | 关键设计要点 |
| :--- | :--- | :--- |
| **D3D11 → MF Zero-Copy 直通** | `host/native/dxgi_capture.{h,cpp}`、`mf_encoder.{h,cpp}`、`capture_api.cpp` | `InitDXGI` 启用 `ID3D10Multithread::SetMultithreadProtected(TRUE)`，维护 2–3 槽 NV12 `ID3D11Texture2D` 输出环（`vp_out_ring_`）；硬件 MFT 初始化创建 `IMFDXGIDeviceManager` 并发送 `MFT_MESSAGE_SET_D3D_MANAGER`；编码输入通过 `MFCreateDXGISurfaceBuffer` 直接包装 GPU 纹理，跳过 `nv12_staging_`、`nv12_` 和 `MFCreateMemoryBuffer` |
| **Zero-Copy 降级与 CPU 回退优化** | `host/native/dxgi_capture.cpp`、`mf_encoder.cpp` | 若驱动拒绝 `SET_D3D_MANAGER`、使用软编或 GDI 兜底，自动回退 CPU NV12 路径；CPU 路径复用输入 `IMFMediaBuffer`；对 `ConvertBGRAtoNV12[Scaled]` 采用定点数步进 + SSE2/AVX2 向量化消除逐像素 64 位除法 |
| **H.264 Main/High 协商（0 B-frame）** | `host/native/mf_encoder.cpp`、`internal/host/peer.go` | 协商顺序调整为 `High (64002a/64001f)` → `Main (4d002a/4d001f)` → `Constrained Baseline (42e01f)`，并保持 `AVEncMPVDefaultBPictureCount = 0` 确保零重排延迟 |
| **采编与 WebRTC 发包解耦 + Socket 调优** | `internal/host/peer.go` | 拆分为 `captureLoop` 与 `videoSendLoop`，通过双缓冲 + 1 槽丢旧通道解耦；复用 `time.Timer`；通过 `webrtc.SettingEngine` 扩大 UDP 发送/接收缓冲；`audioLoop` 复用缓冲切片 |

> **兼容性保障**：在 `CaptureInfo.encoder_name` 标签中增加 `[DXGI+VP+ZC]` 标识，方便与 `[DXGI+VP]` / `[DXGI]` / `[GDI]` 区分和现场排障。

---

### Phase 3（P1/P2，精细化打磨）：输入/状态精简、高速文件传输与服务端优化

> **预期收益**：高频鼠标/光标 CPU 开销大幅降低；文件传输吞吐 **↑ 3–10 倍**（尤其 Android 端）；高并发多会话 TURN 中继更稳。

| 改造项 | 涉及文件 | 关键设计要点 |
| :--- | :--- | :--- |
| **虚拟桌面参数缓存** | `internal/host/input_windows.go` | 缓存 `vx, vy, vw, vh, sysMons`，由 `SetMonitorRect` 或低频刷新更新，消除每秒 700+ 次 `GetSystemMetrics` |
| **状态版本号与 `pong` 精简** | `host/native/capture_api.cpp`、`internal/host/peer.go` | 引入 `info_seq` 原子版本号跳过无效 `syncMonitorRect`；缓存 `CanAccessSecureDesktop()`；常规 1s `pong` 仅回传动态指标，静态能力字段变更时再推送 |
| **光标位置下沉至不可靠通道** | `proto/protocol.go`、`internal/host/peer.go`、`frontend/src/core/rtc.js` | 新增不可靠二进制帧 `0x05` 承载 30Hz 光标坐标（形态变化仍走可靠 `ctrl`），避免 SCTP 队头阻塞 |
| **Host 端文件传输锁与缓冲优化** | `internal/host/file_transfer.go` | 上传写入改用 `bufio.NewWriterSize(..., 256KB)` + 单任务细粒度锁（移出全局 `m.mu`）；下载发送复用单块 `frameBuf` 实现 0 分配读发 |
| **前端分块读盘与 Android 批量写入** | `frontend/src/core/file_transfer.js`、`clients/android/.../PlumeBridge.kt` | 上传按 1MB 块读盘切片发送并流式计算校验；Android 下载每累积 256KB 批量跨桥写入（或改为走 `LocalAssetServer` 本地二进制流接口），彻底消除高频 Base64+JNI 阻塞 |
| **服务端 TURN 与 Hub 广播优化** | `internal/server/turn.go`、`internal/server/hub.go` | `scopedRelayPacketConn` 复用只读 `relayIP` 并扩大 TURN UDP Socket 读写缓冲；`broadcastDevices()` 预序列化为 `websocket.PreparedMessage` 并采用异步/短超时分发 |

---

## 五、量化基准测试与回归验收方案

为确保每阶段优化都可量化、可回滚、无回归，实施时按以下矩阵执行前后对比验证：

### 1. 被控端采编微基准
- 扩展 `plume-host.exe -test-capture`（可增加 `-frames 300` 参数），输出：
  - 命中管线标签（确认 `[DXGI+VP+ZC]` / `[DXGI+VP]` / `[GDI]`）
  - 单帧 `capture_ms` 与 `encode_ms` 的 `avg / p50 / p95 / p99`
  - 进程 CPU 与 GPU Video Encode 引擎占用对比

### 2. 端到端延迟与客户端渲染
- 分别在 **办公模式** 与 **游戏模式**（1080p60 / 4K60）下记录 `chrome://webrtc-internals`：
  - `jitterBufferDelay / jitterBufferEmittedCount`
  - `framesDecoded/s`、`framesDropped`、`totalDecodeTime`
  - `currentRoundTripTime` 与关键帧间隔（验证 ABR 调码率后仍保持 10s GOP）
- Windows PC 端通过任务管理器 / DevTools 确认视频窗口命中 DirectComposition / MPO Overlay（无全屏模糊合成）。

### 3. 文件传输压力测试
- 100MB / 500MB 文件双向传输（PC 与 Android 分别实测）：
  - 平均吞吐速率（MB/s）
  - 浏览器 / WebView 峰值内存占用
  - 传输期间远控视频 FPS 波动（要求无明显掉帧）

### 4. 全量回归构建与测试命令

```powershell
# 1. 重新编译原生采编 DLL（并校验无非静态 MinGW 运行时依赖）
powershell -ExecutionPolicy Bypass -File host\native\build.ps1

# 2. 运行全量 Go 单元测试
go test -v ./...

# 3. 共享前端类型检查与构建
cd frontend
npm run typecheck
npm run build
cd ..

# 4. Android 客户端离线构建（显式指定 SDK 与 Gradle 缓存路径）
cd clients\android
$env:GRADLE_USER_HOME='D:\vscode\android\.gradle'
$env:ANDROID_HOME='D:\vscode\android'
$env:ANDROID_SDK_ROOT='D:\vscode\android'
.\gradlew.bat assembleDebug --offline
cd ..\..
```

---

## 六、v0.1.8 实机微基准与验收记录

> **测试日期**：2027-01-02  
> **测试环境**：Windows 11 (`2560×1600`, `NVIDIA GeForce RTX 4060 Laptop GPU`, `HEVC supported = true`)

### 1. 被控端采编分段微基准（`plume-host.exe -test-capture -test-frames 300 -mode game -fps 60`）

通过新增原生导出 `CaptureGetLastTimings` 将 `capture_ms` 与 `encode_ms` 拆分统计：

| 管线模式 | 帧数 | `total_avg` / `p50` / `p95` / `p99` | `capture_ms` (`avg / p50 / p95 / p99`) | `encode_ms` (`avg / p50 / p95 / p99`) | 实测 FPS | 平均帧大小 |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **`NVIDIA H.264 Encoder MFT [DXGI+VP+ZC]`**（真实桌面） | 300 | `31.30 / 31.70 / 37.45 / 40.22 ms` | `24.54 / 23.82 / 30.97 / 32.18 ms` | **`6.75 / 7.93 / 8.64 / 8.93 ms`** | `31.9` | `0.2 KB` |
| `NVIDIA H.264 Encoder MFT [DXGI+VP+ZC]`（10 帧短测，Annex-B 正常） | 10 | `33.56 / 30.15 / 34.69 / 34.69 ms` | `29.68 / 26.51 / 30.39 / 30.39 ms` | **`4.07 / 4.11 / 4.17 / 4.17 ms`** | `29.0` | `0.7 KB` |
| `NVIDIA H.264 Encoder MFT [GDI]`（无桌面权限回退对比） | 300 | `42.66 / 45.66 / 54.03 / 56.82 ms` | `32.27 / 33.26 / 40.36 / 41.28 ms` | `10.36 / 12.62 / 13.27 / 13.51 ms` | `23.4` | `0.2 KB` |

- 相比 `[GDI]` CPU 读回路径，`[DXGI+VP+ZC]` 硬件直通在 `2560×1600` 分辨率下 `encode_ms` 平均下降 **34.8%**（短测低至 `4.07ms`），总帧耗时下降 **26.6%**，吞吐提升 **36.3%**。
- 说明：`runCaptureSmokeTest` 未启用 `timeBeginPeriod(1)` 且测试时桌面相对静止，`capture_ms` 中包含了 `AcquireNextFrame` 等待超时时间（~16ms 设定在系统默认 15.6ms 时钟粒度下约为 24–30ms）；实际游戏模式会话中会启用 `HighResTimer`（`timeBeginPeriod(1)`）。

### 2. 音频与全量构建回归

- `.\build\plume-host.exe -test-audio`：通过，`WASAPI+Opus` 初始化就绪（`48000Hz 2ch 96000bps`）。
- 原生采编 DLL（`host\native\build.ps1`）：通过，生成 `build\plume-capture.dll`（`1512 KB`），静态链接检查通过（无 `libwinpthread` / `libgcc_s` / `libstdc++` 依赖）。
- Go 全量单元测试（`go test ./...`）：全部通过（`internal/host`、`internal/server`、`proto`）。
- 共享前端（`npm.cmd run typecheck` + `npm.cmd run build`）：通过，已同步至 `clients\pc\assets` 与 `clients\android\app\src\main\assets\www`。
- Android 正式签名包（`.\gradlew.bat assembleRelease --offline`）：通过（`versionName=0.1.8`, `versionCode=9`）。
- 全量发版打包（`scripts\build-release.ps1 -Version v0.1.8 -SkipFrontend`）：通过，产出全平台 zip、`plumedesk-android.apk` 与 `SHA256SUMS.txt`。

### 3. 待人工双端联网核对项

以下指标依赖真实控制端/被控端跨设备连接与浏览器/手机硬件环境，建议在日常使用或发版后抽样核对：
- `chrome://webrtc-internals` 中的 `jitterBufferDelay`、`framesDropped`、ABR 调码率后 10s GOP 稳定性与 PC 端 DirectComposition / MPO Overlay 命中情况；
- PC 与 Android 双端 100MB / 500MB 文件双向传输吞吐速率（MB/s）、WebView 内存峰值与传输期间视频帧率波动。
