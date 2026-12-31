# 从源码编译与发布打包指南

> 返回 [文档中心](../README.md) · 上一篇：[客户端操控与高级功能](client-guide.md) · 下一篇：[常见问题与故障排查](troubleshooting.md)

PlumeDesk 坚持极简工具链：**不需要 Node.js / npm，不需要 Visual Studio，不需要 Android SDK**。

---

## 一、环境要求

| 工具 | 是否必需 | 用途 |
| :--- | :---: | :--- |
| **Go 1.26+** | 必需 | 编译纯 Go 服务端（`plume-server`）与被控端主进程（`plume-host.exe`） |
| **MinGW-W64 `g++`**（Windows） | 编译 DLL 必需 | 编译原生 `plume-capture.dll`（静态链接 `libgcc` / `libstdc++`） |
| **CMake + Ninja** | 可选 | 若使用 CMake 构建 DLL 或静态编译 `libopus.a` |

检查本机工具版本：

```powershell
go version
g++ --version
```

---

## 二、（可选）静态链接 `libopus.a` 启用系统声音

[host/native/build.ps1](../../host/native/build.ps1) 会自动检查仓库中是否存在以下路径：

- 静态库：`build\opus\lib\libopus.a`
- 头文件目录：`build\opus\include\`

如果存在，会自动加上 `-DPLUME_HAS_OPUS` 并静态链入 `plume-capture.dll`（运行时零外部音频 DLL 依赖）；如果不存在，会打印警告并自动降级为**无音频模式**构建，不影响视频与控制功能。

> 如需从源码自行编译 `opus`（例如 `opus-1.5.2`），使用 CMake + Ninja + MinGW 构建静态库，关闭测试/工具/DNN，并将产物安装到 `build\opus\` 即可。

---

## 三、编译原生 `plume-capture.dll`（Windows）

### 方式 1：一键脚本（推荐）

```powershell
powershell -ExecutionPolicy Bypass -File host\native\build.ps1
```

产物输出到 `build\plume-capture.dll`。脚本会自动静态链接 `libgcc` 和 `libstdc++`，并仅依赖 Windows 系统库（`d3d11`、`dxgi`、`mfplat`、`mfuuid`、`mf`、`ole32`、`oleaut32`、`uuid`、`gdi32`、`user32`）。

### 方式 2：使用 CMake

对应的构建描述位于 [host/native/CMakeLists.txt](../../host/native/CMakeLists.txt)：

```powershell
cmake -S host\native -B build\native -G Ninja
cmake --build build\native
```

---

## 四、零 CGO 编译 Go 程序

### 1. Windows 本机构建

```powershell
$env:CGO_ENABLED = '0'
go build -trimpath -ldflags="-s -w" -o build\plume-server.exe .\cmd\plume-server
go build -trimpath -ldflags="-s -w" -o build\plume-host.exe .\cmd\plume-host
```

### 2. 交叉编译 Linux 服务端

在 Windows PowerShell 中直接交叉编译：

```powershell
$env:CGO_ENABLED = '0'

# Linux amd64
$env:GOOS = 'linux'; $env:GOARCH = 'amd64'
go build -trimpath -ldflags="-s -w" -o build\plume-server-linux-amd64 .\cmd\plume-server

# Linux arm64
$env:GOOS = 'linux'; $env:GOARCH = 'arm64'
go build -trimpath -ldflags="-s -w" -o build\plume-server-linux-arm64 .\cmd\plume-server

# 恢复环境变量（避免影响后续本机编译）
Remove-Item Env:GOOS, Env:GOARCH
```

在 Linux / macOS Bash 中编译服务端：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o build/plume-server ./cmd/plume-server
```

---

## 五、一键构建全平台发布包

仓库提供了 [scripts/build-release.ps1](../../scripts/build-release.ps1)，可自动完成 DLL 构建、Windows/Linux 多架构编译、压缩打包与 SHA-256 校验文件生成：

```powershell
# 完整构建并打包（包含原生 DLL）
powershell -ExecutionPolicy Bypass -File scripts\build-release.ps1 -Version 1.0.0

# 复用已编译的 build\plume-capture.dll，仅重编 Go 并打包
powershell -ExecutionPolicy Bypass -File scripts\build-release.ps1 -Version 1.0.0 -SkipNative

# 仅编译二进制，不生成 zip 包
powershell -ExecutionPolicy Bypass -File scripts\build-release.ps1 -Version 1.0.0 -NoZip
```

打包产物位于 `build\release\`：
- `plumedesk-windows-amd64-<Version>.zip`（含 `plume-host.exe`、`plume-capture.dll`、`plume-server.exe`、`config.example.json`）
- `plumedesk-server-linux-amd64-<Version>.zip`（含 `plume-server`、`plume-server.service`、`config.example.json`）
- `plumedesk-server-linux-arm64-<Version>.zip`（含 `plume-server`、`plume-server.service`、`config.example.json`）
- `SHA256SUMS.txt`

---

## 六、运行单元测试

```powershell
go test -v ./...
```

测试覆盖：
- `proto`：信令 JSON、二进制 `input` 包与 `file` 分片协议编解码
- `internal/server`：鉴权、配置持久化、bcrypt/TOTP、登录限流、WOL 魔法包、内嵌静态资源与示例 `config.example.json` 校验
- `internal/host`：ABR 自适应码率、键位映射、Win32 结构体对齐与分辨率选择、双向文件传输（分片/背压/取消清理）、ViGEmBus 结构体与 IOCTL 常量、Session Worker 参数构造

---

## 七、目录速览

```text
plumeDesk/
├── cmd/
│   ├── plume-server/     # 服务端入口
│   └── plume-host/       # Windows 被控端入口与系统服务
├── internal/
│   ├── server/           # 信令、config、bcrypt/TOTP、限流、审计、WOL、TURN、TLS
│   └── host/             # 采编封装、音频、输入、键位、剪贴板、光标、手柄、文件传输、显示、电源、ABR
├── host/native/          # MinGW C++17 原生 DLL（DXGI/VideoProcessor/MF/WASAPI/Opus）
├── proto/                # 共享通信协议定义（JSON + 二进制）
├── web/                  # go:embed 内嵌纯原生 HTML5/CSS3/ES6 PWA 前端
├── deploy/               # config.example.json / Dockerfile / docker-compose.yml / systemd 模板
├── scripts/              # build-release.ps1 一键发布脚本
└── docs/                 # 文档中心、专题教程、架构规范与路线图
```
