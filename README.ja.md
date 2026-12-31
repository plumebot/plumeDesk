[English](README.md) | [简体中文](README.zh-CN.md) | **日本語** | [한국어](README.ko.md)

# PlumeDesk

**PC / スマートフォンのブラウザ（Web / PWA）から Windows PC** を快適に操作できる、軽量・低遅延・セルフホスト型リモートデスクトップツールです。**高フレームレートのゲーム配信**と**省帯域の日常オフィス作業**の両方に対応し、外部ランタイム依存なしで動作します。

![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)
![Windows Host](https://img.shields.io/badge/Host-Windows%2010%2F11-0078D6?logo=windows&logoColor=white)
![Web / PWA](https://img.shields.io/badge/Client-Web%20%2F%20PWA-4CAF50)
![Zero CGO](https://img.shields.io/badge/CGO-Disabled-orange)
![WebRTC](https://img.shields.io/badge/Transport-WebRTC%20%2B%20TURN-333333)

---

## PlumeDesk の特長

一般的なセルフホスト型リモートデスクトップは、データベース、Nginx、Coturn、Node.js ビルド環境、あるいは巨大なコーデックライブラリを必要とします。**PlumeDesk** は徹底したシンプルさと軽量さを追求しています。

- **単一バイナリのサーバー（`plume-server`）**：純粋な Go（`CGO_ENABLED=0`）で構築され、WebSocket シグナリング、組み込み `pion/turn/v4` STUN/TURN リレー（UDP + TCP）、自己署名 / `autocert` HTTPS、そして `go:embed` で埋め込まれた Web/PWA フロントエンドをすべて内包。**MySQL / Redis / Nginx / Coturn は不要です。**
- **ゼロ CGO の Windows ホスト（`plume-host.exe` + `plume-capture.dll`）**：純粋な Go のメインプロセスから、`syscall.NewLazyDLL` 経由で静的リンクされた軽量 MinGW C++17 DLL を読み込みます（FFmpeg 不要、`libopus` の静的リンクは任意）。
- **ビルド不要の Web/PWA クライアント**：素の HTML5 / CSS3 / ES6 Modules のみで構成され、PC とスマホのブラウザで共通 UI を利用可能。**Node.js / npm は不要です。**

---

## 主な機能

| カテゴリ | 機能一覧 |
| :--- | :--- |
| **低遅延の映像・音声** | マルチ GPU 対応 DXGI Desktop Duplication + GPU `ID3D11VideoProcessor` スケーリング/NV12 変換（GDI 自動フォールバック付き）；Media Foundation **H.264** および任意の **H.265/HEVC** ハードウェアエンコード（NVENC / AMF / QSV 優先、ソフトウェアフォールバック、SPS/PPS/VPS 補完）；RTP `playout-delay=0`；**オフィス省帯域**（静止時 0 kbps）/ **ゲーム低遅延** モード切替；AIMD 適応ビットレート制御（**ABR**）；**WASAPI Loopback + Opus 48kHz** システム音声；14 種類のリモートカーソル形状同期 |
| **マルチデバイス操作とゲーム機能** | PC 絶対座標（レターボックス自動補正）および **Pointer Lock 視点ロック**；スマホ PWA **トラックパッド / 直接タッチ** ジェスチャー・Wake Lock；カスタマイズ可能なスマホ **仮想ゲームパッド & キー配置エディタ**（マルチタッチ視点操作、マクロ、プロファイル、JSON 入出力）；物理コントローラーパススルー（**Gamepad API → 純 Go ViGEmBus** 仮想 Xbox 360 最大 4 台） |
| **生産性と無人アクセス** | 専用 `file` DataChannel による双方向チャンクファイル転送（フォルダ一覧、ドラッグ＆ドロップ送信、バックプレッシャー制御、SHA-256 検証）；ループ防止付きクリップボード自動双方向同期；**Windows サービス（`PlumeDeskHost`）** によるセッション監視（**ロック画面・UAC ダイアログ**対応）；**プライバシー画面**（Win10 2004+ `WDA_EXCLUDEFROMCAPTURE`）；仮想ディスプレイ（VDD）検出とアスペクト比解像度マッチング；リモート電源操作（ロック/スリープ/再起動/シャットダウン）および **Wake-on-LAN（WOL）** |
| **セキュリティ強化と運用** | 単一ファイル `config.json` によるアトミック保存と既知デバイス記録；**bcrypt** パスワードハッシュ（`-hash-password`）；純 Go **RFC 6238 TOTP 2FA**（`-gen-totp`）；IP 単位のログイン試行制限と一時ブロック；構造化 JSONL 監査ログ（`-audit-log`）；組み込み `selfsigned` / `autocert` HTTPS；短寿命 HMAC-SHA1 TURN 認証情報 |

---

## システム構成

```text
                    ┌──────────────────────────────────────────┐
                    │   plume-server (単一 Go バイナリ)        │
                    │  - 認証 (bcrypt / TOTP / レート制限)     │
                    │  - WebSocket シグナリング (/ws)          │
                    │  - 組み込み pion/turn/v4 (UDP + TCP)     │
                    │  - selfsigned / autocert HTTPS           │
                    │  - go:embed Web / PWA 静的アセット       │
                    └────────────────────┬─────────────────────┘
                                         │ WSS / WS (シグナリングのみ)
              ┌──────────────────────────┴──────────────────────────┐
              ▼                                                     ▼
┌──────────────────────────────────────────┐      ┌──────────────────────────────────────────┐
│   plume-host (Windows ホスト)            │      │   コントローラー (PC / スマホ Web・PWA)  │
│  [Go, CGO_ENABLED=0]                     │      │  [Vanilla HTML5 / CSS3 / ES6, ビルド不要]│
│   - pion/webrtc/v4 + PLI/IDR & ABR       │◄════►│   - H.264 / H.265 ハードウェアデコード   │
│   - RTP playout-delay=0                  │ P2P  │   - input DataChannel (非信頼バイナリ)   │
│   - SendInput / ViGEmBus / Clipboard     │  or  │   - ctrl DataChannel (信頼性 JSON)       │
│   - Windows サービス (SYSTEM 監視)       │ TURN │   - file DataChannel (16KB チャンク転送) │
│  [plume-capture.dll (MinGW C++17)]       │      └──────────────────────────────────────────┘
│   - DXGI + VideoProcessor (GDI 代替)     │
│   - MF H.264 / HEVC + WASAPI Opus 48kHz  │
└──────────────────────────────────────────┘
```

---

## クイックスタート

### 1. ローカル単体テスト（Windows PowerShell）

```powershell
# シグナリングサーバー起動（-password 省略時の既定値は "plume"）
.\build\plume-server.exe -listen :8443 -password mypass

# 別ターミナルでキャプチャ・音声の動作確認
.\build\plume-host.exe -test-capture
.\build\plume-host.exe -test-audio

# Windows ホストを起動してローカルサーバーへ接続
.\build\plume-host.exe -server ws://127.0.0.1:8443/ws -password mypass
```

ブラウザで `http://127.0.0.1:8443` を開き、`mypass` でログインしてデバイスカードをクリックします。

### 2. LAN 内 HTTPS（スマートフォン・PWA 推奨）

モバイルブラウザでクリップボード同期・全画面・Wake Lock・Gamepad API を利用するには HTTPS が必要です。

```powershell
# LAN IP の SAN を含む自己署名 ECDSA P-256 証明書を自動生成して起動
.\build\plume-server.exe -listen :8443 -tls-mode selfsigned -password mypass

# ホスト側は -insecure で自己署名証明書の検証をスキップ
.\build\plume-host.exe -server wss://<LAN_IP>:8443/ws -password mypass -insecure
```

スマホで `https://<LAN_IP>:8443` にアクセスして証明書を許可し、「ホーム画面に追加」から全画面 PWA として利用できます。

### 3. パブリック VPS でのワンコマンド起動（Autocert HTTPS + 組み込み TURN）

```bash
./plume-server \
  -listen :443 \
  -tls-mode autocert \
  -domain remote.example.com \
  -password "強力なパスワードに変更" \
  -turn-public-ip <VPSのパブリックIP> \
  -turn-port 3478
```

#### ファイアウォールで開放するポート

| ポート / プロトコル | 用途 |
| :--- | :--- |
| `TCP 443`（または指定した `-listen`） | HTTPS Web UI、`/ws` シグナリング、`/api/server-info`、`/healthz` |
| `TCP/UDP 3478`（または `-turn-port`） | 組み込み STUN / TURN サーバー |
| `UDP 動的ポート範囲` | WebRTC TURN リレーメディア通信 |

> **Docker / systemd**：`deploy/` ディレクトリに `Dockerfile`、`docker-compose.yml`（TURN UDP 向けの `network_mode: host`）、`plume-server.service`、`config.example.json` を同梱しています。

---

## 主なコマンドライン引数

### `plume-server`

| オプション | 既定値 | 説明 |
| :--- | :--- | :--- |
| `-config` | `""` | JSON 設定ファイルパス（CLI 引数が優先） |
| `-listen` | `:8443` | HTTP/HTTPS 待受アドレス |
| `-password` | `""` | アクセスパスワード（`PLUME_PASSWORD` 環境変数対応、未指定時 `plume`） |
| `-password-hash` | `""` | bcrypt パスワードハッシュ（平文パスワードより優先） |
| `-totp-secret` | `""` | 2FA 用の RFC 6238 Base32 TOTP シークレット |
| `-tls-mode` | `off` | `off` \| `selfsigned` \| `autocert` |
| `-domain` | `""` | `autocert` モードで必須のドメイン名 |
| `-turn-public-ip` | `""` | 組み込み TURN リレーを有効にするパブリック IP |
| `-turn-port` | `3478` | 組み込み STUN/TURN の UDP+TCP ポート |
| `-audit-log` | `""` | 構造化 JSONL 監査ログの出力先パス |
| `-hash-password` | `""` | ユーティリティ：bcrypt ハッシュを出力して終了 |
| `-gen-totp` | `false` | ユーティリティ：TOTP シークレットと `otpauth://` URI を生成して終了 |

### `plume-host.exe`

| サブコマンド / オプション | 既定値 | 説明 |
| :--- | :--- | :--- |
| `install [引数...]` | - | `PlumeDeskHost` Windows サービスを登録（管理者権限が必要） |
| `uninstall` | - | `PlumeDeskHost` サービスを停止・削除 |
| `-server` | `ws://127.0.0.1:8443/ws` | シグナリング WebSocket URL |
| `-password` | `""` | サーバーアクセスパスワード（`PLUME_PASSWORD` 対応） |
| `-name` | ホスト名 | デバイス一覧に表示される名前 |
| `-mode` | `office` | 初期モード：`office` \| `game` |
| `-codec` | `h264` | 既定の映像コーデック：`h264` \| `h265` |
| `-scale` | `0` | 出力高さ（`0` 原寸、`1080`、`720`） |
| `-monitor` | `0` | キャプチャ対象モニター番号（`0` = プライマリ） |
| `-fps` / `-bitrate` | `60` / `4000` | 既定 FPS および最大ビットレート（kbps） |
| `-insecure` | `false` | LAN 自己署名 HTTPS 証明書の検証をスキップ |
| `-test-capture` / `-test-audio` / `-test-gamepad` | `false` | ローカル動作確認テスト |

---

## ソースからのビルド

必要な環境：**Go 1.26+** および **MinGW-W64 `g++`**（WASAPI 音声を使う場合は `build/opus/` に静的 `libopus.a` を配置）。

```powershell
# 1. ネイティブ DLL をビルド（出力：build\plume-capture.dll）
powershell -ExecutionPolicy Bypass -File host\native\build.ps1

# 2. ゼロ CGO で Go バイナリをビルド
$env:CGO_ENABLED = '0'
go build -o build\plume-server.exe .\cmd\plume-server
go build -o build\plume-host.exe .\cmd\plume-host

# 3. ユニットテスト実行
go test -v ./...

# 全プラットフォーム向けリリースアーカイブ（SHA256SUMS.txt 付き）を一括生成
powershell -ExecutionPolicy Bypass -File scripts\build-release.ps1 -Version 1.0.0
```

---

## ドキュメント

詳細なガイドと仕様書（現在は簡体字中国語版）：

- [ドキュメント一覧](docs/README.md)
- [クイックスタートガイド](docs/guides/quickstart.md)
- [サーバー構築とセキュリティ強化](docs/guides/deployment.md)
- [Windows ホストと無人サービス運用](docs/guides/windows-host.md)
- [クライアント操作と高度な機能](docs/guides/client-guide.md)
- [ソースからのビルドとパッケージング](docs/guides/building.md)
- [トラブルシューティング FAQ](docs/guides/troubleshooting.md)
- [システムアーキテクチャとプロトコル仕様](docs/ARCHITECTURE.md)
- [開発ロードマップ](docs/ROADMAP.md)
