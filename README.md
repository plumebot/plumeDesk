**English** | [简体中文](README.zh-CN.md) | [日本語](README.ja.md) | [한국어](README.ko.md)

# PlumeDesk

A lightweight, low-latency, self-hosted remote desktop solution for controlling **Windows PCs** from any **PC or mobile browser (Web / PWA)**. Designed for both smooth **gaming** and bandwidth-saving **daily office work**, with zero external runtime dependencies.

![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)
![Windows Host](https://img.shields.io/badge/Host-Windows%2010%2F11-0078D6?logo=windows&logoColor=white)
![Web / PWA](https://img.shields.io/badge/Client-Web%20%2F%20PWA-4CAF50)
![Zero CGO](https://img.shields.io/badge/CGO-Disabled-orange)
![WebRTC](https://img.shields.io/badge/Transport-WebRTC%20%2B%20TURN-333333)

---

## Why PlumeDesk?

Most self-hosted remote desktop stacks require databases, reverse proxies, Coturn, Node.js toolchains, or heavy runtime DLL bundles. **PlumeDesk** takes the opposite approach:

- **Single-binary server (`plume-server`)**: Pure Go (`CGO_ENABLED=0`) bundling WebSocket signaling, an embedded `pion/turn/v4` STUN/TURN relay (UDP + TCP), self-signed / ACME `autocert` HTTPS, and the Web/PWA frontend via `go:embed`. No MySQL, Redis, Nginx, or Coturn needed.
- **Zero-CGO Windows host (`plume-host.exe` + `plume-capture.dll`)**: Pure Go main process loading a tiny statically linked MinGW C++17 DLL via `syscall.NewLazyDLL` (no FFmpeg bundle, optional statically linked `libopus`).
- **Zero-build Web/PWA client**: Pure HTML5, CSS3, and ES6 Modules shared across desktop and mobile browsers—no Node.js or npm required.

---

## Key Features

| Category | Capabilities |
| :--- | :--- |
| **Low-Latency Video & Audio** | Multi-GPU DXGI Desktop Duplication + `ID3D11VideoProcessor` GPU scaling/NV12 conversion (with automatic GDI fallback); Media Foundation **H.264** & optional **H.265/HEVC** hardware encoding (NVENC / AMF / QSV, with software fallback & SPS/PPS/VPS injection); RTP `playout-delay=0`; **Office** (0 kbps idle) vs. **Game** (high FPS) modes; AIMD adaptive bitrate (**ABR**); **WASAPI Loopback + Opus 48 kHz** system audio; 14-shape remote cursor sync |
| **Cross-Device Input & Gaming** | PC absolute coordinates (letterbox-aware) & **Pointer Lock** relative mouse for FPS/3D games; mobile PWA **Trackpad** / **Direct Touch** gestures & Wake Lock; customizable mobile **Virtual Gamepad & Keymap Editor** (multi-touch camera look, macros, profiles, JSON import/export); physical controller passthrough (**Gamepad API → pure-Go ViGEmBus** virtual Xbox 360 controllers, up to 4 slots) |
| **Productivity & Unattended Access** | Dedicated `file` DataChannel for bidirectional chunked file transfer (directory browser, drag-and-drop upload, backpressure flow control, SHA-256 verification); automatic bidirectional clipboard sync with loop prevention; **Windows Service (`PlumeDeskHost`)** session supervisor supporting **lock screen & UAC**; **Privacy Screen** (Win10 2004+ `WDA_EXCLUDEFROMCAPTURE`); virtual display (VDD) detection & aspect-ratio resolution matching; remote power actions (`lock` / `sleep` / `restart` / `shutdown`) & **Wake-on-LAN (WOL)** |
| **Security & Operations** | Optional single-file `config.json` with atomic persistence & known-device storage; **bcrypt** password hashing (`-hash-password`); pure-Go **RFC 6238 TOTP 2FA** (`-gen-totp`); per-IP login rate limiting & temporary ban; structured JSONL audit logs (`-audit-log`); built-in `selfsigned` / `autocert` HTTPS; short-lived HMAC-SHA1 TURN credentials |

---

## Architecture

```text
                    ┌──────────────────────────────────────────┐
                    │   plume-server (Single Go binary)        │
                    │  - Auth (bcrypt / TOTP / rate limit)     │
                    │  - WebSocket signaling (/ws)             │
                    │  - Embedded pion/turn/v4 (UDP + TCP)     │
                    │  - selfsigned / autocert HTTPS           │
                    │  - go:embed Web / PWA static assets      │
                    └────────────────────┬─────────────────────┘
                                         │ WSS / WS (Signaling only)
              ┌──────────────────────────┴──────────────────────────┐
              ▼                                                     ▼
┌──────────────────────────────────────────┐      ┌──────────────────────────────────────────┐
│   plume-host (Windows Host)              │      │   Controller (PC / Mobile Web & PWA)     │
│  [Go, CGO_ENABLED=0]                     │      │  [Vanilla HTML5 / CSS3 / ES6, No Build]  │
│   - pion/webrtc/v4 + PLI/IDR & ABR       │◄════►│   - H.264 / H.265 hardware decode        │
│   - RTP playout-delay=0                  │ P2P  │   - input DataChannel (unreliable binary)│
│   - SendInput / ViGEmBus / Clipboard     │  or  │   - ctrl DataChannel (reliable JSON)     │
│   - Windows Service (SYSTEM supervisor)  │ TURN │   - file DataChannel (16KB chunked)      │
│  [plume-capture.dll (MinGW C++17)]       │      └──────────────────────────────────────────┘
│   - DXGI + VideoProcessor (GDI fallback) │
│   - MF H.264 / HEVC + WASAPI Opus 48kHz  │
└──────────────────────────────────────────┘
```

---

## Quick Start

### 1. Local Single-Machine Test (Windows PowerShell)

```powershell
# Start signaling server (default password is "plume" if omitted)
.\build\plume-server.exe -listen :8443 -password mypass

# In another terminal, verify capture & audio locally
.\build\plume-host.exe -test-capture
.\build\plume-host.exe -test-audio

# Start Windows host and connect to local server
.\build\plume-host.exe -server ws://127.0.0.1:8443/ws -password mypass
```

Open `http://127.0.0.1:8443` in your browser, sign in with `mypass`, and click your PC card.

### 2. LAN HTTPS (Recommended for Mobile Phones & PWA)

Mobile browsers require HTTPS for clipboard sync, fullscreen, Wake Lock, and the Gamepad API.

```powershell
# Start server with auto-generated self-signed ECDSA P-256 certificate (includes LAN IP SAN)
.\build\plume-server.exe -listen :8443 -tls-mode selfsigned -password mypass

# Connect host (skip self-signed cert verification with -insecure)
.\build\plume-host.exe -server wss://<LAN_IP>:8443/ws -password mypass -insecure
```

Open `https://<LAN_IP>:8443` on your phone, accept the certificate warning, and add it to your Home Screen as a PWA.

### 3. Public VPS Deployment (Autocert HTTPS + Embedded TURN)

```bash
./plume-server \
  -listen :443 \
  -tls-mode autocert \
  -domain remote.example.com \
  -password "CHANGE_TO_STRONG_PASSWORD" \
  -turn-public-ip <VPS_PUBLIC_IP> \
  -turn-port 3478
```

#### Firewall Ports

| Port / Protocol | Purpose |
| :--- | :--- |
| `TCP 443` (or custom `-listen`) | HTTPS Web UI, `/ws` signaling, `/api/server-info`, `/healthz` |
| `TCP/UDP 3478` (custom `-turn-port`) | Embedded STUN / TURN server |
| `UDP ephemeral range` | WebRTC TURN relay media packets |

> **Docker & systemd**: Ready-to-use templates are available in `deploy/` (`Dockerfile`, `docker-compose.yml` using `network_mode: host`, `plume-server.service`, and `config.example.json`).

---

## Common CLI Flags

### `plume-server`

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-config` | `""` | Path to JSON config file (CLI flags override file values) |
| `-listen` | `:8443` | HTTP/HTTPS listen address |
| `-password` | `""` | Access password (or `PLUME_PASSWORD` env; auto-generates a random temporary password if empty) |
| `-password-hash` | `""` | Bcrypt password hash (overrides plaintext `-password`) |
| `-host-token` | `""` | Optional separate token for host agents (or `PLUME_HOST_TOKEN` env) |
| `-host-token-hash` | `""` | Optional bcrypt hash for host agent token (overrides `-host-token`) |
| `-totp-secret` | `""` | Optional RFC 6238 Base32 TOTP secret for 2FA |
| `-tls-mode` | `off` | `off` \| `selfsigned` \| `autocert` |
| `-domain` | `""` | Domain name required for `-tls-mode autocert` |
| `-turn-public-ip` | `""` | Public IP to enable embedded TURN relay |
| `-turn-port` | `3478` | Embedded STUN/TURN UDP+TCP port |
| `-audit-log` | `""` | Optional path to append structured JSONL audit logs |
| `-hash-password` | `""` | Utility: print bcrypt hash for a password and exit |
| `-gen-totp` | `false` | Utility: generate a TOTP secret & `otpauth://` URI and exit |

### `plume-host.exe`

| Command / Flag | Default | Description |
| :--- | :--- | :--- |
| `install [flags...]` | - | Install `PlumeDeskHost` Windows Service (run as Administrator) |
| `uninstall` | - | Stop and remove the `PlumeDeskHost` Windows Service |
| `-server` | `ws://127.0.0.1:8443/ws` | Signaling WebSocket URL (`ws://` or `wss://`) |
| `-password` | `""` | Server access password or host token (required; supports `-password-file` or `PLUME_PASSWORD` env) |
| `-password-file` | `""` | Path to file containing server access password or host token |
| `-file-root` | `""` | Optional directory root to sandbox remote file transfers |
| `-disable-files` | `false` | Disable remote file browsing and transfers |
| `-name` | hostname | Display name shown in the device list |
| `-mode` | `office` | Initial mode: `office` \| `game` |
| `-codec` | `h264` | Default video codec: `h264` \| `h265` |
| `-scale` | `0` | Target output height (`0` = native, `1080`, `720`) |
| `-monitor` | `0` | Monitor index (`0` = primary) |
| `-fps` / `-bitrate` | `60` / `4000` | Default target FPS and bitrate (kbps) |
| `-insecure` | `false` | Skip TLS verification for self-signed LAN certificates |
| `-test-capture` / `-test-audio` / `-test-gamepad` | `false` | Local diagnostic smoke tests |

---

## Building from Source

Requirements: **Go 1.26+** and **MinGW-W64 `g++`** (optional: CMake/Ninja + `libopus.a` in `build/opus/` for WASAPI system audio).

```powershell
# 1. Build native capture DLL (output: build\plume-capture.dll)
powershell -ExecutionPolicy Bypass -File host\native\build.ps1

# 2. Build zero-CGO Go binaries
$env:CGO_ENABLED = '0'
go build -o build\plume-server.exe .\cmd\plume-server
go build -o build\plume-host.exe .\cmd\plume-host

# 3. Run unit tests
go test -v ./...

# Or package all platforms (windows/amd64, linux/amd64, linux/arm64) + SHA256SUMS.txt
powershell -ExecutionPolicy Bypass -File scripts\build-release.ps1 -Version 1.0.0
```

---

## Documentation

Full guides and specifications (currently in Simplified Chinese):

- [Documentation Index](docs/README.md)
- [Quick Start Guide](docs/guides/quickstart.md)
- [Server Deployment & Security Hardening](docs/guides/deployment.md)
- [Windows Host & Unattended Service](docs/guides/windows-host.md)
- [Client Controls & Advanced Features](docs/guides/client-guide.md)
- [Building from Source & Packaging](docs/guides/building.md)
- [Troubleshooting FAQ](docs/guides/troubleshooting.md)
- [System Architecture & Protocol Spec](docs/ARCHITECTURE.md)
- [Development Roadmap](docs/ROADMAP.md)
