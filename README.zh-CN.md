[English](README.md) | **简体中文** | [日本語](README.ja.md) | [한국어](README.ko.md)

# PlumeDesk

轻量、低延迟、可自建的远程桌面工具，提供 **Windows PC 客户端 + Android 客户端 + 浏览器 Web/PWA** 三端统一体验，专注于 **「PC / 安卓 / 浏览器 → Windows 电脑」** 的流畅远控，兼顾 **高帧率游戏串流** 与 **省流量日常办公**。

> **新版特性**：
> - **零配置一键部署**：根目录 `docker compose up -d` 直接启动，首次自动生成 `config.json` 与随机密钥；默认初始密码为 `mypassword`（仅存 bcrypt 哈希），客户端登录后强制重设密码并可扫码开启 **2FA（TOTP + 8 组恢复码）**。
> - **单色线条机械风共享前端（明暗双模）**：Vue 3 + Vite + TypeScript 一套代码同时嵌入 PC 客户端（Wails v2 主控+被控一体）、Android 客户端（Kotlin 原生壳）与服务端内嵌 Web/PWA。
> - **自动更新与 GitHub CI/CD**：推送 `main` 分支与 `v*` Tag 自动触发 [release.yml](.github/workflows/release.yml) 构建全端压缩包、APK、`SHA256SUMS.txt` 与 `update-manifest.json`，客户端默认开启**国内下载加速**并自动校验更新。

![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-111113?logo=go&logoColor=white)
![Windows PC](https://img.shields.io/badge/PC%20Client-Wails%20v2-111113)
![Android](https://img.shields.io/badge/Android-Kotlin%20WebView-111113)
![Docker](https://img.shields.io/badge/Deploy-docker%20compose%20up-111113)

---

## 为什么选择 PlumeDesk？

大多数自建远控方案需要搭配数据库、Nginx、Coturn、Node.js 构建环境或体积庞大的多媒体运行库。**PlumeDesk** 坚持极简轻量原则：

- **纯 Go 单二进制服务端（`plume-server`）**：`CGO_ENABLED=0` 编译，内置 WebSocket 信令、`pion/turn/v4`（UDP + TCP STUN/TURN 中继）、自签 / `autocert` HTTPS 以及通过 `go:embed` 内嵌的 Web/PWA 前端，**无需 MySQL / Redis / Nginx / Coturn**。
- **零 CGO Windows 被控端（`plume-host.exe` + `plume-capture.dll`）**：纯 Go 主进程通过 `syscall.NewLazyDLL` 调用静态链接的 MinGW C++17 原生 DLL，无需打包 FFmpeg（可选静态链入 `libopus`）。
- **零构建 Web/PWA 主控端**：纯原生 HTML5 / CSS3 / ES6 Modules，PC 与手机浏览器共用一套界面，**零 Node.js / npm 依赖**。

---

## 核心特性

| 分类 | 核心能力 |
| :--- | :--- |
| **低延迟音视频串流** | 多显卡 DXGI Desktop Duplication + GPU `ID3D11VideoProcessor` 硬件缩放/NV12 转换（GDI 自动兜底）；Media Foundation **H.264** 与可选 **H.265/HEVC** 硬编（NVENC / AMF / QSV 优先，软编回退，强补 SPS/PPS/VPS）；RTP `playout-delay=0`；**办公省流**（静态 0 kbps）/ **游戏低延迟** 双模切换；AIMD 弱网自适应码率（**ABR**）；**WASAPI Loopback + Opus 48kHz** 系统音频；14 种远端光标形态同步 |
| **跨端操控与游戏增强** | PC 绝对坐标（自动黑边换算）与 **Pointer Lock 锁视角**；手机 PWA **触控板 / 直触** 手势与 Wake Lock 屏幕常亮；手机端 **虚拟手柄与键位自定义编辑器**（多指滑屏视角、宏组合键、多方案与 JSON 导入导出）；物理手柄透传（**Gamepad API → 纯 Go ViGEmBus** 虚拟 Xbox 360 手柄，最多 4 槽位） |
| **办公生产力与无人值守** | 独立 `file` DataChannel 双向分片文件传输（目录/盘符浏览、拖拽上传、背压流控、SHA-256 校验）；剪贴板自动双向同步（防回环）；**Windows Service（`PlumeDeskHost`）** 守护活动会话，支持 **锁屏与 UAC 管理员弹窗**；**隐私屏**（Win10 2004+ `WDA_EXCLUDEFROMCAPTURE`）；虚拟显示器（VDD）探测与按比例匹配分辨率；远程电源控制（锁屏/睡眠/重启/关机）与 **WOL 局域网唤醒** |
| **安全加固与运维** | 单文件 `config.json` 原子持久化与离线设备记忆；**bcrypt** 密码哈希（`-hash-password`）；纯 Go **RFC 6238 TOTP 动态口令 2FA**（`-gen-totp`）；按 IP 登录失败限流与临时封禁；结构化 JSONL 审计日志（`-audit-log`）；内置 `selfsigned` / `autocert` HTTPS；短期 HMAC-SHA1 TURN 凭证 |

---

## 系统架构

```text
                    ┌──────────────────────────────────────────┐
                    │   plume-server (纯 Go 单二进制)          │
                    │  - 鉴权 (bcrypt / TOTP / 登录限流)       │
                    │  - WebSocket 信令房间 (/ws)              │
                    │  - 内嵌 pion/turn/v4 (UDP + TCP 中继)    │
                    │  - selfsigned / autocert HTTPS           │
                    │  - go:embed 内嵌 Web / PWA 静态资源      │
                    └────────────────────┬─────────────────────┘
                                         │ WSS / WS (仅信令与在线状态)
              ┌──────────────────────────┴──────────────────────────┐
              ▼                                                     ▼
┌──────────────────────────────────────────┐      ┌──────────────────────────────────────────┐
│   plume-host (Windows 被控端)            │      │   主控端 (PC / 手机浏览器 Web / PWA)     │
│  [Go 主进程, CGO_ENABLED=0]              │      │  [纯原生 HTML5 / CSS3 / ES6, 零构建]     │
│   - pion/webrtc/v4 + PLI/IDR & ABR       │◄════►│   - H.264 / H.265 硬件解码               │
│   - RTP playout-delay=0                  │ P2P  │   - input DataChannel (不可靠二进制帧)   │
│   - SendInput / ViGEmBus / 剪贴板        │  或  │   - ctrl DataChannel (可靠 JSON 控制)    │
│   - Windows Service (SYSTEM 会话守护)    │ TURN │   - file DataChannel (16KB 分片传输)     │
│  [plume-capture.dll (MinGW C++17)]       │      └──────────────────────────────────────────┘
│   - DXGI + VideoProcessor (GDI 兜底)     │
│   - MF H.264 / HEVC + WASAPI Opus 48kHz  │
└──────────────────────────────────────────┘
```

---

## 5 分钟快速开始

### 1. 本机快速体验（Windows PowerShell）

```powershell
# 启动服务端（未传密码时会自动生成一次性随机临时密码并打印至日志）
.\build\plume-server.exe -listen :8443 -password mypass

# 另开终端，自检采编与系统音频
.\build\plume-host.exe -test-capture
.\build\plume-host.exe -test-audio

# 启动 Windows 被控端连接本机服务端
.\build\plume-host.exe -server ws://127.0.0.1:8443/ws -password mypass
```

浏览器打开 `http://127.0.0.1:8443`，输入密码 `mypass` 即可点击设备卡片开始远控。

### 2. 局域网 HTTPS（推荐手机浏览器与 PWA 使用）

手机浏览器需要 HTTPS 安全上下文才能正常使用剪贴板同步、全屏、Wake Lock 与 Gamepad API。

```powershell
# 启用内置自签 ECDSA P-256 证书（自动包含本机局域网 IP SAN）
.\build\plume-server.exe -listen :8443 -tls-mode selfsigned -password mypass

# 被控端连接时添加 -insecure 跳过自签证书校验
.\build\plume-host.exe -server wss://<本机局域网IP>:8443/ws -password mypass -insecure
```

手机访问 `https://<本机局域网IP>:8443`，信任证书警告后即可“添加到主屏幕”获得全屏 PWA 体验。

### 3. 公网 VPS 一条命令部署（Autocert HTTPS + 内嵌 TURN）

```bash
./plume-server \
  -listen :443 \
  -tls-mode autocert \
  -domain remote.example.com \
  -password "请替换为强密码" \
  -turn-public-ip <VPS公网IP> \
  -turn-port 3478
```

#### 防火墙需放行端口

| 端口 / 协议 | 用途 |
| :--- | :--- |
| `TCP 443`（或自定义 `-listen`） | HTTPS 页面、`/ws` 信令、`/api/server-info`、`/healthz` |
| `TCP/UDP 3478`（或自定义 `-turn-port`） | 内嵌 STUN / TURN 服务 |
| `UDP 动态端口范围` | WebRTC TURN 媒体中继流量 |

> **Docker 与 systemd**：仓库 `deploy/` 目录已提供开箱即用的 `Dockerfile`、`docker-compose.yml`（`network_mode: host` 适配 TURN UDP）、`plume-server.service` 与 `config.example.json`。

---

## 常用命令行参数速查

### `plume-server`

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-config` | `""` | JSON 配置文件路径（命令行参数优先覆盖文件） |
| `-listen` | `:8443` | HTTP/HTTPS 监听地址 |
| `-password` | `""` | 访问密码（也可通过 `PLUME_PASSWORD` 环境变量设置，均为空时启动自动生成随机临时密码并打印日志） |
| `-password-hash` | `""` | bcrypt 密码哈希（优先级高于明文密码） |
| `-host-token` | `""` | 可选的被控端专用凭证（也可通过 `PLUME_HOST_TOKEN` 设置，与主控密码隔离） |
| `-host-token-hash` | `""` | 可选的被控端专用凭证 bcrypt 哈希（优先级高于 `-host-token`） |
| `-totp-secret` | `""` | 可选的 RFC 6238 Base32 TOTP 密钥（开启 2FA） |
| `-tls-mode` | `off` | `off` \| `selfsigned` \| `autocert` |
| `-domain` | `""` | `autocert` 模式必填域名 |
| `-turn-public-ip` | `""` | 填写公网 IP 以启用内嵌 TURN 中继 |
| `-turn-port` | `3478` | 内嵌 STUN/TURN 的 UDP+TCP 端口 |
| `-audit-log` | `""` | 结构化 JSONL 审计日志输出路径 |
| `-hash-password` | `""` | 工具命令：生成指定密码的 bcrypt 哈希并退出 |
| `-gen-totp` | `false` | 工具命令：生成随机 TOTP 密钥与 `otpauth://` URI 并退出 |

### `plume-host.exe`

| 子命令 / 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `install [参数...]` | - | 安装 `PlumeDeskHost` Windows 系统服务（需管理员权限） |
| `uninstall` | - | 停止并卸载 `PlumeDeskHost` 系统服务 |
| `-server` | `ws://127.0.0.1:8443/ws` | 信令 WebSocket 地址（`ws://` 或 `wss://`） |
| `-password` | `""` | 服务端访问密码或被控端 Token（支持 `-password-file` 或 `PLUME_PASSWORD` 环境变量，必填） |
| `-password-file` | `""` | 从文件读取服务端凭证（避免在命令行/服务配置暴露明文） |
| `-file-root` | `""` | 可选的文件传输沙箱根目录（为空时不限制） |
| `-disable-files` | `false` | 禁用远端文件浏览与上传下载 |
| `-name` | 主机名 | 设备列表中显示的电脑名称 |
| `-mode` | `office` | 初始模式：`office`（办公省流）\| `game`（游戏稳帧） |
| `-codec` | `h264` | 默认视频编码：`h264` \| `h265` |
| `-scale` | `0` | 输出目标高度（`0` 原生、`1080`、`720`） |
| `-monitor` | `0` | 捕获的显示器编号（`0` 为主屏） |
| `-fps` / `-bitrate` | `60` / `4000` | 默认目标帧率与码率上限（kbps） |
| `-insecure` | `false` | 跳过 TLS 证书校验（局域网自签 HTTPS） |
| `-test-capture` / `-test-audio` / `-test-gamepad` | `false` | 本地采编 / 音频 / 手柄冒烟自检 |

---

## 从源码编译与一键打包

环境要求：**Go 1.26+** 与 **MinGW-W64 `g++`**（如需 WASAPI 音频支持，需提前将静态 `libopus.a` 置于 `build/opus/`）。

```powershell
# 1. 编译原生采编 DLL（产物：build\plume-capture.dll）
powershell -ExecutionPolicy Bypass -File host\native\build.ps1

# 2. 零 CGO 编译服务端与被控端
$env:CGO_ENABLED = '0'
go build -o build\plume-server.exe .\cmd\plume-server
go build -o build\plume-host.exe .\cmd\plume-host

# 3. 运行全量单元测试
go test -v ./...

# 一键构建全平台发布包（windows/amd64、linux/amd64、linux/arm64）与 SHA256SUMS.txt
powershell -ExecutionPolicy Bypass -File scripts\build-release.ps1 -Version 1.0.0
```

---

## 文档与教程导航

- [文档中心总览](docs/README.md)
- [快速上手指南](docs/guides/quickstart.md) — 本机体验、局域网 HTTPS 与界面导览
- [服务端部署与安全加固](docs/guides/deployment.md) — VPS / `systemd` / Docker、`config.json`、bcrypt、TOTP 与审计日志
- [Windows 被控端与无人值守](docs/guides/windows-host.md) — 系统服务、锁屏/UAC、多屏缩放、隐私屏与 WOL
- [客户端操控与高级功能](docs/guides/client-guide.md) — PWA、触控手势、虚拟键位编辑器、手柄透传、文件传输与剪贴板
- [从源码编译与发布打包](docs/guides/building.md) — 工具链、`libopus` 静态链接、交叉编译与一键打包
- [常见问题与故障排查](docs/guides/troubleshooting.md) — `[GDI]` 回退、打洞失败、声音/手柄/HEVC/2FA 排障
- [系统架构与协议规范](docs/ARCHITECTURE.md)
- [开发计划与路线图](docs/ROADMAP.md)
