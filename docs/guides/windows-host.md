# Windows 被控端配置与无人值守教程

> 返回 [文档中心](../README.md) · 上一篇：[服务端部署与安全加固](deployment.md) · 下一篇：[客户端操控与高级功能](client-guide.md)

`plume-host.exe` 是纯 Go 编写（`CGO_ENABLED=0`）的 Windows 被控端主进程，通过 `syscall.NewLazyDLL` 加载轻量原生库 `plume-capture.dll` 完成硬件抓屏、H.264/H.265 编码与 WASAPI/Opus 系统音频采集。

---

## 一、`plume-capture.dll` 自动查找顺序

若未通过 `-dll` 显式指定路径，`plume-host.exe` 仅会加载**可执行文件同目录**下的 `<exe_dir>\plume-capture.dll`（已禁用从当前工作目录等不可信路径搜索，防止 DLL 劫持）。

建议发布部署时直接将 `plume-host.exe` 与 `plume-capture.dll` 放在同一目录（例如 `C:\Program Files\PlumeDesk\`）。

---

## 二、全部子命令与命令行参数

### 1. 服务管理子命令

| 子命令 | 说明 |
| :--- | :--- |
| `install [参数...]` | 将 `plume-host.exe` 注册为 Windows 服务 `PlumeDeskHost`（自动启动 + 崩溃恢复重启），后续参数会作为服务运行参数透传 |
| `uninstall` | 停止并卸载 `PlumeDeskHost` Windows 服务 |
| `service [参数...]` | 内部入口，供 Windows 服务控制管理器（SCM）启动 |

### 2. 全部命令行参数（共 15 个）

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-server` | `ws://127.0.0.1:8443/ws` | 信令 WebSocket 地址（`ws://` 或 `wss://`） |
| `-password` | `""` | 服务端访问密码或被控端 Token（也可通过 `-password-file` 或 `PLUME_PASSWORD` 环境变量设置，运行必须提供） |
| `-password-file` | `""` | 从文本文件读取服务端凭证（推荐 Windows 服务无人值守场景使用，配合 ACL 保护） |
| `-file-root` | `""` | 可选的文件传输沙箱根目录（限制远端浏览/上传/下载仅能访问该目录及其子目录） |
| `-disable-files` | `false` | 彻底禁用远端文件浏览与上传下载 |
| `-name` | 系统主机名 | 设备列表中显示的电脑名称 |
| `-dll` | `""` | 显式指定 `plume-capture.dll` 路径 |
| `-fps` | `60` | 默认目标帧率 |
| `-bitrate` | `4000` | 默认目标码率上限（kbps） |
| `-mode` | `office` | 初始模式：`office`（静态 0 推帧省流）\| `game`（持续稳帧低延迟） |
| `-codec` | `h264` | 默认视频编码：`h264` \| `h265` |
| `-scale` | `0` | 目标输出高度（等比缩放并偶数对齐）：`0` 为原生分辨率，常用 `1080` / `720` |
| `-monitor` | `0` | 捕获的显示器编号（`0` 为主屏） |
| `-worker` | `false` | 内部标志：由 Windows Service 拉起的会话子进程 |
| `-insecure` | `false` | 跳过 TLS 证书校验（仅限局域网 `-tls-mode selfsigned` 场景） |
| `-test-capture` | `false` | 本地冒烟模式：采集编码 3 帧视频并打印编码器/显示器/NAL 信息后退出 |
| `-test-audio` | `false` | 本地冒烟模式：初始化 WASAPI Loopback + Opus 并探测 1 秒音频后退出 |
| `-test-gamepad` | `false` | 本地冒烟模式：探测 ViGEmBus 驱动并模拟虚拟 Xbox 360 手柄插拔后退出 |

---

## 三、硬件能力自检

在正式长期运行前，建议用内置的冒烟参数确认硬件状态：

```powershell
# 1. 检测默认 H.264 采编与显示器枚举
.\build\plume-host.exe -test-capture

# 2. 检测 H.265/HEVC 硬编与 1080p 等比缩放
.\build\plume-host.exe -test-capture -codec h265 -scale 1080

# 3. 检测 WASAPI Loopback + Opus 48kHz 音频（可边播放音乐边测）
.\build\plume-host.exe -test-audio

# 4. 检测 ViGEmBus 虚拟 Xbox 360 手柄驱动
.\build\plume-host.exe -test-gamepad
```

如何判断输出正常：
- `-test-capture`：编码器名称后建议为 **`[DXGI+VP]`**（GPU 硬件缩放与 NV12 转换）或 `[DXGI]`；若显示 `[GDI]` 表示 DXGI 初始化回退（常见于低权限/受限沙箱环境）。H.264 首帧 `nals` 应含 `7, 8, 5`（SPS/PPS/IDR），H.265 首帧 `nals` 应含 `32, 33, 34, 19`（VPS/SPS/PPS/IDR）。
- `-test-audio`：正在播放声音时会打印 `audio packet 1: ... dur=20ms`；无声音时会提示 `WASAPI+Opus 初始化就绪`。
- `-test-gamepad`：若已安装 ViGEmBus 且权限正常，会打印 `ok: plug -> neutral report -> unplug succeeded`。

---

## 四、无人值守模式：Windows Service（支持锁屏与 UAC）

普通用户权限运行的 `plume-host.exe` 无法捕获 Windows 锁屏界面，也无法点击 UAC 管理员提权弹窗。安装为 Windows 系统服务即可解决这一问题。

### 1. 工作原理

- 服务名：`PlumeDeskHost`（显示名：`PlumeDesk Remote Host`），启动类型为 **自动**，并配置了崩溃自动重启恢复策略（第 1 次 5s、第 2 次 10s、后续 30s）。
- `SessionSupervisor` 以 `SYSTEM` 身份监听活动控制台会话（`WTSGetActiveConsoleSessionId`）及 `SessionChange` 事件。
- 通过复制 `SYSTEM` 令牌并设置 `TokenSessionId`（失败回退 `WTSQueryUserToken`），调用 `CreateProcessAsUserW` 拉起带 `-worker` 的工作进程；工作进程启动时调用 `SyncInputDesktop`（`OpenInputDesktop` + `SetThreadDesktop`）跟随活动输入桌面，从而支持登录前锁屏与 UAC 弹窗操作。

### 2. 安装与启动（管理员 PowerShell）

建议先将 `plume-host.exe` 与 `plume-capture.dll` 复制到固定目录（如 `C:\PlumeDesk\`），再以**管理员身份**打开 PowerShell 执行：

```powershell
# 公网正式证书示例
C:\PlumeDesk\plume-host.exe install -server wss://remote.example.com/ws -password "你的密码" -name "主力台式机"

# 启动服务
Start-Service PlumeDeskHost

# 查看服务状态
Get-Service PlumeDeskHost
```

> 若连接的是局域网自签 HTTPS 服务端，在 `install` 参数末尾加上 `-insecure`。

### 3. 修改启动参数或卸载服务

```powershell
# 卸载旧服务（会自动先停止服务）
C:\PlumeDesk\plume-host.exe uninstall

# 如需修改参数，重新执行 install 并 Start-Service
```

> 若安装后需要查看问题，请先 `Stop-Service PlumeDeskHost`，在交互式管理员 PowerShell 中直接带相同参数运行 `plume-host.exe` 观察控制台日志。

---

## 五、多显示器、分辨率缩放与编码调优

- **多显示器与 DPI 感知**：启动时自动启用 Per-Monitor DPI v2 感知，并通过 `CaptureGetMonitors` 枚举全部显示器；主控端控制抽屉可随时切换主/副屏。
- **双显卡笔记本**：`dxgi_capture.cpp` 会遍历 `IDXGIFactory1::EnumAdapters1` 与 `EnumOutputs`，在真正挂载目标显示器的 GPU Adapter 上创建 D3D11 设备并调用 `DuplicateOutput`。
- **分辨率缩放**：通过 `-scale 1080` 或 `-scale 720` 等比缩放输出（或连接后在前端控制抽屉实时切换），可在 2K/4K 屏下显著降低带宽与移动端解码负担。
- **H.265 / HEVC 编码**：被控端启动时会调用 `CaptureProbeCodec` 探测硬件 HEVC 能力并上报给服务端。使用 `-codec h265` 或在前端选择 `H.265 / HEVC` 时，关键帧体积通常显著小于 H.264；若浏览器不支持 WebRTC HEVC 解码，前端会自动无感回退至 H.264。

---

## 六、隐私屏与虚拟显示器（VDD）

### 1. 隐私屏（防窥遮蔽）

在前端控制抽屉勾选「隐私屏 (遮蔽电脑物理屏)」后，被控端会在独立线程创建一个覆盖整个虚拟桌面的点击穿透纯黑置顶窗口，并强制启用 `SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE)`——物理显示器呈纯黑，而远端视频流仍正常抓取画面。

- **系统要求**：仅在 **Windows 10 2004 及以上版本**（支持 `WDA_EXCLUDEFROMCAPTURE`）才会实际显示；不支持的系统会自动拒绝显示，避免误把远端画面也采成黑屏。
- **安全保障**：断开远控会话时会自动销毁隐私遮罩窗口，恢复物理屏显示。

### 2. 虚拟显示器（无头电脑）与比例匹配

当主机未连接物理显示器（或希望获得与手机/平板一致的长宽比）时，可配合开源的 Virtual Display Driver（如 `Virtual-Display-Driver`）使用：
- 被控端会自动探测已激活的虚拟显示驱动并在前端控制抽屉提示状态。
- 点击「匹配当前比例」会通过 `match_res` 指令将显示器切换到与当前主控浏览器窗口比例最接近的分辨率；点击「恢复原分辨率」或断开会话时会自动还原原始分辨率。

---

## 七、远程电源管理与局域网唤醒（WOL）

### 1. 远程电源管理

前端控制抽屉底部「电源管理」支持四种操作，均会弹出浏览器 `confirm` 二次确认：
- **锁屏**（`lock`）
- **睡眠**（`sleep`）
- **重启**（`restart`，自动申请 `SeShutdownPrivilege`）
- **关机**（`shutdown`，自动申请 `SeShutdownPrivilege`）

### 2. Wake-on-LAN（WOL 局域网唤醒）

被控端注册时会自动探测主网卡 MAC 地址并随 `host_register` 上报。服务端若启用了 `-config config.json`，会将离线设备及 MAC 持久化；设备关机后在前端设备列表仍会显示离线卡片，点击 **唤醒 (WOL)** 即可由服务端构造 102 字节标准 Magic Packet 并向 `255.255.255.255:9/7` 及本机各子网广播地址发送。

使用 WOL 需同时满足以下条件：
1. **主板 BIOS / UEFI**：开启 `Wake on LAN` / `Resume by PCI-E Device`（部分主板需关闭 `ErP` 省电模式）。
2. **Windows 网卡属性**：在设备管理器 → 网卡属性 →「电源管理」勾选 *允许此设备唤醒计算机*（及 *只允许幻数据包唤醒计算机*）；在「高级」选项卡开启 *魔术封包唤醒*。
3. **网络拓扑**：WOL 魔法包依赖局域网广播，**`plume-server` 需与目标 Windows 电脑处于同一局域网广播域**（如果服务端部署在公网 VPS，则无法直接跨互联网广播唤醒家庭内网 PC）。
