# 快速上手指南

> 返回 [文档中心](../README.md) · 下一步：[服务端部署与安全加固](deployment.md)

本指南带你用最短时间跑通 **PlumeDesk**，涵盖单机本地体验与局域网手机/PC 远程控制两个常见场景。

---

## 一、三个角色速览

PlumeDesk 由三个轻量组件组成：

| 组件 | 运行位置 | 作用 |
| :--- | :--- | :--- |
| `plume-server` | 本机 / 家庭服务器 / 公网 VPS | 单二进制服务端，负责密码鉴权、WebSocket 信令、内嵌 STUN/TURN 中继与 Web/PWA 页面托管 |
| `plume-host.exe` + `plume-capture.dll` | 被控 Windows 电脑 | 采集画面与系统声音，硬件编码并通过 WebRTC 推送，接收键鼠/手柄/文件/电源指令 |
| 浏览器 / PWA | 主控 PC 或手机 | 直接打开服务端地址即可远控，无需安装客户端软件 |

> **文件放置提示**：`plume-host.exe` 与 `plume-capture.dll` 放在同一目录即可自动加载。详细查找顺序见 [Windows 被控端与无人值守](windows-host.md)。

---

## 二、场景 A：单机本地 1 分钟跑通

适合初次编译或下载后快速验证链路是否正常。

### 1. 启动服务端（Windows PowerShell）

```powershell
.\build\plume-server.exe -listen :8443 -password mypass
```

看到类似日志即启动成功：

```text
[server] listening on http://:8443 (TLS off)
```

> 若省略 `-password` 且未设置环境变量 `PLUME_PASSWORD`，服务端会回退使用默认密码 `plume`（仅建议本机测试使用）。

### 2. 本地自检采编与音频（可选，推荐）

另开一个 PowerShell 窗口执行：

```powershell
# 抓屏并编码 3 帧视频，输出编码器名称与 NAL 信息
.\build\plume-host.exe -test-capture

# 检测 WASAPI Loopback + Opus 48kHz 音频采集是否就绪
.\build\plume-host.exe -test-audio
```

预期会看到类似 `NVIDIA H.264 Encoder MFT`（或 AMD/Intel 硬件编码器/软编）以及 `frame 1 (h264): ... keyframe=true, annexb=true` 的输出。

### 3. 启动 Windows 被控端

```powershell
.\build\plume-host.exe -server ws://127.0.0.1:8443/ws -password mypass
```

看到 `[host] authenticated as ...` 即注册成功。

### 4. 打开浏览器连接

访问 `http://127.0.0.1:8443` → 输入密码 `mypass` → 在设备列表中点击你的电脑卡片即可看到远程画面。

---

## 三、场景 B：同一局域网用手机或另一台 PC 控制 Windows

手机浏览器在 **非 HTTPS** 页面下会禁用剪贴板读写、全屏、Wake Lock（屏幕常亮）与 Gamepad API，因此局域网联机强烈建议开启内置自签 HTTPS。

### 1. 查看被控 Windows 的局域网 IP

```powershell
ipconfig
```

记录正在使用的无线或有线网卡 IPv4 地址（例如 `192.168.1.50`）。

### 2. 使用自签 HTTPS 启动服务端

```powershell
.\build\plume-server.exe -listen :8443 -tls-mode selfsigned -password mypass
```

`selfsigned` 模式会在内存中自动生成包含本机局域网 IP SAN 的 ECDSA P-256 证书，无需手动配置 OpenSSL。

### 3. 启动被控端并连接

```powershell
.\build\plume-host.exe -server wss://192.168.1.50:8443/ws -password mypass -insecure
```

> `-insecure` 用于跳过自签证书校验；如果你使用公网域名与 `autocert` 正式证书，**请勿**添加 `-insecure`。

### 4. 放行 Windows 防火墙（若其他设备无法访问）

首次启动 `plume-server.exe` 时若弹窗询问防火墙权限，请勾选「专用网络」并允许。若仍无法连接，可在管理员 PowerShell 中放行 TCP 8443：

```powershell
New-NetFirewallRule -DisplayName "PlumeDesk Server" -Direction Inbound -Protocol TCP -LocalPort 8443 -Action Allow
```

### 5. 手机浏览器访问

在手机 Chrome / Safari 打开 `https://192.168.1.50:8443`：
1. 浏览器提示“您的连接不是私密连接 / 证书不受信任”时，点击 **高级 → 继续前往**。
2. 输入密码 `mypass` 登录。
3. 在设备列表中点击电脑卡片开始远控。
4. 推荐点击浏览器菜单 **添加到主屏幕**，以后即可像原生 App 一样全屏横屏启动。

---

## 四、界面导览

成功进入远控后，界面包含四个主要区域：

1. **登录页**：输入服务端访问密码；若服务端启用了 TOTP 二步验证，会自动显示 6 位动态验证码输入框。
2. **设备列表页**：展示所有在线与历史记忆的离线设备，支持备注、分组筛选（持久化在浏览器本地）与离线设备 WOL 唤醒。
3. **顶部 HUD 状态胶囊**：实时显示：
   - 网络健康状态圆点（绿 / 黄 / 红）
   - 连接路径（`P2P` / `Relay`）
   - RTT 延迟（`ms`）、帧率（`fps`）、实时码率（`Mbps`）、丢包率（`%`）
   - 一键静音按钮 `🔊` 与控制抽屉开关 `⚙`
4. **右侧控制抽屉**：按分组提供场景模式切换（办公省流 / 游戏低延迟）、帧率/显示器/分辨率缩放/编码器切换、ABR 与隐私屏、触控方式与虚拟手柄/物理手柄设置、快捷按键与文字发送、音量控制、剪贴板自动同步、双向文件传输以及电源管理。

---

## 下一步

- 需要外网随时访问与安全加固：阅读 [服务端部署与安全加固](deployment.md)
- 需要开机自启、远程操作锁屏与 UAC 弹窗：阅读 [Windows 被控端与无人值守](windows-host.md)
- 想了解触控手势、虚拟键位编辑、物理手柄透传与文件传输：阅读 [客户端操控与高级功能](client-guide.md)
