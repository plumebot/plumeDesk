[English](README.md) | [简体中文](README.zh-CN.md) | [日本語](README.ja.md) | **한국어**

# PlumeDesk

**PC / 모바일 브라우저(Web / PWA)에서 Windows PC**를 제어할 수 있는 경량·저지연·셀프 호스팅 원격 데스크톱 도구입니다. **고주사율 게임 스트리밍**과 **대역폭 절약형 일상 업무**를 모두 지원하며, 별도의 외부 런타임 의존성 없이 동작합니다.

![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)
![Windows Host](https://img.shields.io/badge/Host-Windows%2010%2F11-0078D6?logo=windows&logoColor=white)
![Web / PWA](https://img.shields.io/badge/Client-Web%20%2F%20PWA-4CAF50)
![Zero CGO](https://img.shields.io/badge/CGO-Disabled-orange)
![WebRTC](https://img.shields.io/badge/Transport-WebRTC%20%2B%20TURN-333333)

---

## 왜 PlumeDesk인가요?

대부분의 셀프 호스팅 원격 데스크톱은 데이터베이스, Nginx, Coturn, Node.js 빌드 도구 또는 무거운 멀티미디어 라이브러리를 요구합니다. **PlumeDesk**는 극단적인 간결함을 지향합니다.

- **단일 바이너리 서버(`plume-server`)**: 순수 Go(`CGO_ENABLED=0`)로 작성되어 WebSocket 시그널링, 내장 `pion/turn/v4` STUN/TURN 릴레이(UDP + TCP), 자체 서명 / `autocert` HTTPS, 그리고 `go:embed`로 내장된 Web/PWA 프런트엔드를 하나로 묶었습니다. **MySQL / Redis / Nginx / Coturn이 필요 없습니다.**
- **제로 CGO Windows 호스트(`plume-host.exe` + `plume-capture.dll`)**: 순수 Go 메인 프로세스가 `syscall.NewLazyDLL`을 통해 정적 링크된 초경량 MinGW C++17 DLL을 로드합니다(FFmpeg 불필요, `libopus` 정적 링크 선택 지원).
- **빌드 없는 Web/PWA 클라이언트**: 순수 HTML5 / CSS3 / ES6 Modules 기반으로 PC와 모바일 브라우저가 하나의 UI를 공유합니다. **Node.js / npm이 필요 없습니다.**

---

## 주요 기능

| 분류 | 지원 기능 |
| :--- | :--- |
| **저지연 비디오·오디오** | 멀티 GPU DXGI Desktop Duplication + GPU `ID3D11VideoProcessor` 스케일링/NV12 변환(GDI 자동 폴백); Media Foundation **H.264** 및 선택형 **H.265/HEVC** 하드웨어 인코딩(NVENC / AMF / QSV 우선, 소프트웨어 폴백, SPS/PPS/VPS 보강); RTP `playout-delay=0`; **오피스 절약**(정적 화면 0 kbps) / **게임 저지연** 모드 전환; AIMD 적응형 비트레이트(**ABR**); **WASAPI Loopback + Opus 48kHz** 시스템 오디오; 14종 원격 커서 형태 동기화 |
| **크로스 디바이스 제어 및 게임** | PC 절대 좌표(레터박스 자동 보정) 및 **Pointer Lock 시점 고정**; 모바일 PWA **트랙패드 / 직접 터치** 제스처와 Wake Lock; 커스터마이즈 가능한 모바일 **가상 게임패드 및 키 배치 편집기**(멀티터치 시점 이동, 매크로, 프로필, JSON 가져오기/내보내기); 물리 게임패드 패스스루(**Gamepad API → 순수 Go ViGEmBus** 가상 Xbox 360 최대 4슬롯) |
| **생산성 및 무인 제어** | 독립 `file` DataChannel 기반 양방향 청크 파일 전송(폴더 탐색, 드래그 앤 드롭 업로드, 백프레셔 흐름 제어, SHA-256 검증); 루프 방지 양방향 클립보드 자동 동기화; **Windows 서비스(`PlumeDeskHost`)** 세션 감시(**잠금 화면 및 UAC** 지원); **프라이버시 화면**(Win10 2004+ `WDA_EXCLUDEFROMCAPTURE`); 가상 디스플레이(VDD) 감지 및 비율 맞춤 해상도 전환; 원격 전원 제어(잠금/절전/재시작/종료) 및 **Wake-on-LAN(WOL)** |
| **보안 강화 및 운영** | 단일 파일 `config.json` 원자적 저장 및 오프라인 장치 정보 유지; **bcrypt** 비밀번호 해싱(`-hash-password`); 순수 Go **RFC 6238 TOTP 2FA**(`-gen-totp`); IP별 로그인 실패 제한 및 임시 차단; 구조화 JSONL 감사 로그(`-audit-log`); 내장 `selfsigned` / `autocert` HTTPS; 단기 HMAC-SHA1 TURN 자격 증명 |

---

## 시스템 아키텍처

```text
                    ┌──────────────────────────────────────────┐
                    │   plume-server (단일 Go 바이너리)        │
                    │  - 인증 (bcrypt / TOTP / 속도 제한)      │
                    │  - WebSocket 시그널링 (/ws)              │
                    │  - 내장 pion/turn/v4 (UDP + TCP 릴레이)  │
                    │  - selfsigned / autocert HTTPS           │
                    │  - go:embed Web / PWA 정적 리소스        │
                    └────────────────────┬─────────────────────┘
                                         │ WSS / WS (시그널링 전용)
              ┌──────────────────────────┴──────────────────────────┐
              ▼                                                     ▼
┌──────────────────────────────────────────┐      ┌──────────────────────────────────────────┐
│   plume-host (Windows 호스트)            │      │   컨트롤러 (PC / 모바일 Web·PWA)         │
│  [Go, CGO_ENABLED=0]                     │      │  [Vanilla HTML5 / CSS3 / ES6, 무빌드]    │
│   - pion/webrtc/v4 + PLI/IDR & ABR       │◄════►│   - H.264 / H.265 하드웨어 디코딩        │
│   - RTP playout-delay=0                  │ P2P  │   - input DataChannel (비신뢰 바이너리)  │
│   - SendInput / ViGEmBus / 클립보드      │ 또는 │   - ctrl DataChannel (신뢰성 JSON)       │
│   - Windows 서비스 (SYSTEM 세션 감시)    │ TURN │   - file DataChannel (16KB 청크 전송)    │
│  [plume-capture.dll (MinGW C++17)]       │      └──────────────────────────────────────────┘
│   - DXGI + VideoProcessor (GDI 폴백)     │
│   - MF H.264 / HEVC + WASAPI Opus 48kHz  │
└──────────────────────────────────────────┘
```

---

## 빠른 시작

### 1. 로컬 단일 PC 테스트 (Windows PowerShell)

```powershell
# 서버 실행 (-password 생략 시 기본 비밀번호는 "plume")
.\build\plume-server.exe -listen :8443 -password mypass

# 새 터미널에서 캡처 및 오디오 자가 진단
.\build\plume-host.exe -test-capture
.\build\plume-host.exe -test-audio

# Windows 호스트 실행 및 로컬 서버 연결
.\build\plume-host.exe -server ws://127.0.0.1:8443/ws -password mypass
```

브라우저에서 `http://127.0.0.1:8443`을 열고 `mypass`로 로그인한 뒤 PC 카드를 클릭합니다.

### 2. LAN HTTPS (모바일 브라우저 및 PWA 권장)

모바일 브라우저에서 클립보드 동기화, 전체 화면, Wake Lock, Gamepad API를 사용하려면 HTTPS가 필요합니다.

```powershell
# LAN IP SAN이 포함된 자체 서명 ECDSA P-256 인증서 자동 생성
.\build\plume-server.exe -listen :8443 -tls-mode selfsigned -password mypass

# 호스트는 -insecure 옵션으로 자체 서명 인증서 검증 생략
.\build\plume-host.exe -server wss://<LAN_IP>:8443/ws -password mypass -insecure
```

모바일에서 `https://<LAN_IP>:8443`에 접속해 인증서 경고를 허용한 뒤 "홈 화면에 추가"하면 전체 화면 PWA로 사용할 수 있습니다.

### 3. 공인 VPS 원커맨드 배포 (Autocert HTTPS + 내장 TURN)

```bash
./plume-server \
  -listen :443 \
  -tls-mode autocert \
  -domain remote.example.com \
  -password "강력한_비밀번호로_변경" \
  -turn-public-ip <VPS_공인_IP> \
  -turn-port 3478
```

#### 방화벽 허용 포트

| 포트 / 프로토콜 | 용도 |
| :--- | :--- |
| `TCP 443` (또는 지정한 `-listen`) | HTTPS 웹 UI, `/ws` 시그널링, `/api/server-info`, `/healthz` |
| `TCP/UDP 3478` (또는 `-turn-port`) | 내장 STUN / TURN 서버 |
| `UDP 동적 포트 범위` | WebRTC TURN 릴레이 미디어 트래픽 |

> **Docker / systemd**: `deploy/` 디렉터리에 `Dockerfile`, `docker-compose.yml`(TURN UDP 대응 `network_mode: host`), `plume-server.service`, `config.example.json` 템플릿이 준비되어 있습니다.

---

## 주요 명령줄 옵션

### `plume-server`

| 옵션 | 기본값 | 설명 |
| :--- | :--- | :--- |
| `-config` | `""` | JSON 설정 파일 경로 (CLI 옵션이 파일 값을 덮어씀) |
| `-listen` | `:8443` | HTTP/HTTPS 수신 주소 |
| `-password` | `""` | 접속 비밀번호 (`PLUME_PASSWORD` 환경 변수 지원, 미설정 시 `plume`) |
| `-password-hash` | `""` | bcrypt 비밀번호 해시 (평문 비밀번호보다 우선) |
| `-totp-secret` | `""` | 2FA용 RFC 6238 Base32 TOTP 비밀 키 |
| `-tls-mode` | `off` | `off` \| `selfsigned` \| `autocert` |
| `-domain` | `""` | `autocert` 모드 필수 도메인 |
| `-turn-public-ip` | `""` | 내장 TURN 릴레이를 활성화할 공인 IP |
| `-turn-port` | `3478` | 내장 STUN/TURN UDP+TCP 포트 |
| `-audit-log` | `""` | 구조화 JSONL 감사 로그 파일 경로 |
| `-hash-password` | `""` | 유틸리티: bcrypt 해시를 출력하고 종료 |
| `-gen-totp` | `false` | 유틸리티: TOTP 비밀 키 및 `otpauth://` URI 생성 후 종료 |

### `plume-host.exe`

| 하위 명령 / 옵션 | 기본값 | 설명 |
| :--- | :--- | :--- |
| `install [옵션...]` | - | `PlumeDeskHost` Windows 서비스 설치 (관리자 권한 필요) |
| `uninstall` | - | `PlumeDeskHost` 서비스 중지 및 제거 |
| `-server` | `ws://127.0.0.1:8443/ws` | 시그널링 WebSocket URL |
| `-password` | `""` | 서버 접속 비밀번호 (`PLUME_PASSWORD` 지원) |
| `-name` | 호스트명 | 장치 목록에 표시할 이름 |
| `-mode` | `office` | 초기 모드: `office` \| `game` |
| `-codec` | `h264` | 기본 비디오 코덱: `h264` \| `h265` |
| `-scale` | `0` | 출력 세로 해상도 (`0` 원본, `1080`, `720`) |
| `-monitor` | `0` | 캡처할 모니터 번호 (`0` = 주 모니터) |
| `-fps` / `-bitrate` | `60` / `4000` | 기본 목표 FPS 및 비트레이트(kbps) |
| `-insecure` | `false` | LAN 자체 서명 HTTPS 인증서 검증 건너뛰기 |
| `-test-capture` / `-test-audio` / `-test-gamepad` | `false` | 로컬 캡처 / 오디오 / 게임패드 스모크 테스트 |

---

## 소스에서 빌드하기

필수 도구: **Go 1.26+** 및 **MinGW-W64 `g++`** (WASAPI 오디오 지원 시 `build/opus/`에 정적 `libopus.a` 배치).

```powershell
# 1. 네이티브 DLL 빌드 (결과물: build\plume-capture.dll)
powershell -ExecutionPolicy Bypass -File host\native\build.ps1

# 2. 제로 CGO Go 바이너리 빌드
$env:CGO_ENABLED = '0'
go build -o build\plume-server.exe .\cmd\plume-server
go build -o build\plume-host.exe .\cmd\plume-host

# 3. 단위 테스트 실행
go test -v ./...

# 전체 플랫폼 릴리스 아카이브(SHA256SUMS.txt 포함) 일괄 생성
powershell -ExecutionPolicy Bypass -File scripts\build-release.ps1 -Version 1.0.0
```

---

## 문서 및 가이드

상세 가이드 및 명세서 (현재 간체 중국어 제공):

- [문서 허브](docs/README.md)
- [빠른 시작 가이드](docs/guides/quickstart.md)
- [서버 배포 및 보안 강화](docs/guides/deployment.md)
- [Windows 호스트 및 무인 서비스](docs/guides/windows-host.md)
- [클라이언트 제어 및 고급 기능](docs/guides/client-guide.md)
- [소스 빌드 및 릴리스 패키징](docs/guides/building.md)
- [문제 해결 FAQ](docs/guides/troubleshooting.md)
- [시스템 아키텍처 및 프로토콜 명세](docs/ARCHITECTURE.md)
- [개발 로드맵](docs/ROADMAP.md)
