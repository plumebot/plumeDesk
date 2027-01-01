# 服务端部署与安全加固教程

> 返回 [文档中心](../README.md) · 上一篇：[快速上手指南](quickstart.md) · 下一篇：[Windows 被控端与无人值守](windows-host.md)

`plume-server` 是纯 Go 单二进制（`CGO_ENABLED=0`），内置 WebSocket 信令、`pion/turn/v4`（UDP + TCP STUN/TURN 中继）、自签 / `autocert` HTTPS 以及内嵌的 Web/PWA 前端资源。本指南覆盖完整参数、三种生产部署方式与安全加固实践。

---

## 一、`plume-server` 完整参数与 HTTP 端点

### 1. 命令行参数表

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-config` | `""` | JSON 配置文件路径。**命令行显式传入的参数会覆盖配置文件对应字段** |
| `-listen` | `:8443` | HTTP/HTTPS 监听地址（例如 `:443`、`:8443` 或 `127.0.0.1:8443`） |
| `-password` | `""` | 访问密码（也可通过环境变量 `PLUME_PASSWORD` 提供；与 `-password-hash` 都为空时启动自动生成一次性随机密码并打印日志） |
| `-password-hash` | `""` | bcrypt 密码哈希（设置后**优先于**明文 `-password`） |
| `-host-token` | `""` | 可选的被控端专用凭证（也可通过 `PLUME_HOST_TOKEN` 提供，推荐在开启 TOTP 时配置以隔离凭证） |
| `-host-token-hash` | `""` | 可选的被控端专用凭证 bcrypt 哈希（设置后**优先于** `-host-token`） |
| `-totp-secret` | `""` | 可选的 RFC 6238 Base32 TOTP 密钥；设置后客户端登录必须校验 6 位动态口令 |
| `-audit-log` | `""` | 可选的审计日志文件路径（按 JSONL 追加写入，权限 `0600`） |
| `-tls-mode` | `off` | TLS 模式：`off`（纯 HTTP）\| `selfsigned`（内存自签 ECDSA P-256）\| `autocert`（Let's Encrypt 自动证书） |
| `-domain` | `""` | `-tls-mode autocert` 模式必填域名 |
| `-cert-dir` | `./certs` | `autocert` 证书缓存目录 |
| `-turn-port` | `3478` | 内嵌 STUN/TURN 服务监听端口（同时监听 UDP + TCP） |
| `-turn-public-ip` | `""` | 服务器公网 IP。留空时不启用内嵌 TURN 中继；填写后自动启用 |
| `-turn-secret` | 随机生成 | TURN 短期 HMAC-SHA1 凭证签名密钥（留空时每次启动随机生成 16 字节 hex） |
| `-hash-password` | `""` | **工具参数**：打印指定明文密码的 bcrypt 哈希后立即退出 |
| `-gen-totp` | `false` | **工具参数**：生成随机 160-bit Base32 TOTP 密钥与 `otpauth://` URI 后立即退出 |

### 2. HTTP / WebSocket 端点

| 路径 | 方法 | 说明 |
| :--- | :--- | :--- |
| `/` | `GET` | 内嵌 Web/PWA 静态页面与资源（含 `sw.js`、`manifest.json`） |
| `/ws` | `GET` (WebSocket) | Host 与 Client 共用的信令通道，首帧必须发送 `auth` |
| `/api/server-info` | `GET` | 返回 `{"totp_required": true/false}`，前端据此决定是否显示验证码输入框 |
| `/healthz` | `GET` | 健康检查端点，返回 `{"ok":true}` |

---

## 二、防火墙与端口放行清单

| 端口 / 协议 | 是否必需 | 用途 |
| :--- | :---: | :--- |
| `TCP 443`（或自定义 `-listen`） | 必需 | HTTPS 页面、`/ws` 信令、`/api/server-info`、`/healthz`；`autocert` TLS-ALPN-01 证书签发亦使用 443 |
| `TCP/UDP 3478`（或 `-turn-port`） | 公网推荐 | 内嵌 STUN / TURN 服务信令与分配端口 |
| `UDP 动态端口范围` | 公网推荐 | TURN 中继实际转发的音视频媒体包（建议云服务器安全组放行 UDP 高位端口或按需配置） |

> 在对称型 NAT 或跨运营商移动网络下，仅靠 P2P 往往无法直连，务必配置 `-turn-public-ip` 并放行对应 UDP 端口。

---

## 三、部署方式

### 方式 1：Linux 公网 VPS 直接运行（最快）

将发布包中的 `plume-server` 上传至服务器并赋予执行权限：

```bash
chmod +x ./plume-server
./plume-server \
  -listen :443 \
  -tls-mode autocert \
  -domain remote.example.com \
  -cert-dir /var/lib/plumedesk/certs \
  -password "请替换为强密码" \
  -turn-public-ip <VPS公网IP> \
  -turn-port 3478
```

验证服务状态：

```bash
curl -k https://remote.example.com/healthz
# 预期返回：{"ok":true}
```

### 方式 2：Linux `systemd` 后台常驻（推荐生产环境）

仓库已提供 [plume-server.service](../../deploy/plume-server.service) 与 [config.example.json](../../deploy/config.example.json)。

```bash
# 1. 安装二进制与配置目录（并建立 plumedesk 快捷软链）
sudo install -m 0755 ./plume-server /usr/local/bin/plume-server
sudo ln -sf /usr/local/bin/plume-server /usr/local/bin/plumedesk
sudo mkdir -p /etc/plumedesk /var/lib/plumedesk/certs /var/log/plumedesk

# 2. 复制并编辑配置文件
sudo cp deploy/config.example.json /etc/plumedesk/config.json
sudo chmod 0600 /etc/plumedesk/config.json
sudo nano /etc/plumedesk/config.json

# 3. 安装并启动 systemd 服务
sudo cp deploy/plume-server.service /etc/systemd/system/plume-server.service
sudo systemctl daemon-reload
sudo systemctl enable --now plume-server

# 4. 查看运行状态与实时日志
sudo systemctl status plume-server
sudo journalctl -u plume-server -f
```

#### CLI 一键更新服务端（默认开启国内加速）

安装 `plumedesk` 软链后，可直接使用 `plumedesk update` 一键拉取最新服务端、校验 SHA-256、原子替换二进制并自动重启 `systemd` 服务（也可以用 `plume-server update`）：

```bash
# 默认从稳定版一键更新（自动依次尝试国内加速源，失败回退直连 GitHub）
sudo plumedesk update

# 仅检查是否有新版本，不执行下载替换
plumedesk update -check

# 更新到 main 分支最新构建
sudo plumedesk update -channel main

# 关闭国内加速，直接连接 GitHub
sudo plumedesk update -no-cn

# 使用自定义 HTTPS 加速前缀
sudo plumedesk update -mirror https://gh-proxy.com/

# 查看当前服务端版本
plumedesk version
```

> 若通过 `plume-server` 首次执行更新，程序会在同目录自动尝试创建 `plumedesk -> plume-server` 软链。Docker 容器环境执行更新后需重启容器（如 `docker restart plume-server`）使新版本生效。

`plume-server.service` 内置了以下关键配置：
- `AmbientCapabilities=CAP_NET_BIND_SERVICE` 与 `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`：支持监听低端口 `443`。
- `NoNewPrivileges=true`：禁止提权。
- `LimitNOFILE=65536`：避免高并发 WebSocket/TURN 文件描述符耗尽。
- `Restart=always`（`RestartSec=3`）：异常退出后自动拉起。

### 方式 3：Docker / Docker Compose 部署

仓库提供了 [Dockerfile](../../deploy/Dockerfile)（多阶段零 CGO 构建，运行时仅 `alpine:3.21` + `ca-certificates` + `tzdata`）和 [docker-compose.yml](../../deploy/docker-compose.yml)。

> **为何使用 `network_mode: host`？**  
> TURN 中继会在运行时动态分配 UDP 端口，桥接模式需要映射海量端口且容易破坏公网源地址判断。使用 `network_mode: host` 可直接复用宿主机网络栈，避免中继失败。

#### 关键注意事项：对齐 `config.json` 与容器挂载路径

`deploy/docker-compose.yml` 的挂载如下：

```yaml
volumes:
  - ./config.json:/data/config.json
  - ./certs:/data/certs
  - ./logs:/var/log/plumedesk
```

请注意：[deploy/config.example.json](../../deploy/config.example.json) 中的默认 `cert_dir` 为 `/var/lib/plumedesk/certs`（面向宿主机 `systemd`），在 Docker Compose 中请改为 `/data/certs`，这样证书才能持久化到宿主机 `./certs` 目录！

```bash
cd deploy
cp config.example.json config.json
mkdir -p certs logs
# 编辑 config.json：设置 password_hash / domain / turn_public_ip / turn_secret
# 并将 cert_dir 修改为 "/data/certs"
docker compose up -d --build
docker compose logs -f
```

---

## 四、`config.json` 配置详解

对照 [internal/server/config.go](../../internal/server/config.go) 与 [deploy/config.example.json](../../deploy/config.example.json)：

```json
{
  "listen": ":443",
  "password": "",
  "password_hash": "$2a$10$...",
  "host_token": "",
  "host_token_hash": "",
  "allowed_origins": [],
  "totp_secret": "",
  "tls_mode": "autocert",
  "domain": "remote.example.com",
  "cert_dir": "/var/lib/plumedesk/certs",
  "turn_port": 3478,
  "turn_public_ip": "203.0.113.10",
  "turn_secret": "替换为长随机字符串",
  "audit_log": "/var/log/plumedesk/audit.jsonl",
  "rate_limit": {
    "max_failures": 5,
    "ban_seconds": 300
  },
  "devices": []
}
```

| 字段 | 说明 |
| :--- | :--- |
| `password_hash` | 推荐使用 `-hash-password` 生成的 bcrypt 哈希；非空时忽略 `password` |
| `host_token_hash` | 可选的被控端专用凭证 bcrypt 哈希；配置后被控端必须使用该凭证，与主控登录密码隔离 |
| `allowed_origins` | 可选的 WebSocket 允许跨域来源白名单（默认仅放行同源与无 `Origin` 的原生被控端） |
| `totp_secret` | 可选 Base32 密钥；非空时对 **Client 角色** 启用 2FA（带防重放与全局限流保护） |
| `rate_limit.max_failures` | 同一来源 IP 允许的连续鉴权失败次数（默认 `5`） |
| `rate_limit.ban_seconds` | 达到上限后的临时封禁时长（秒，默认 `300`） |
| `devices` | **自动维护字段**：每当被控端注册或变更信息时，服务端会以临时文件 + `rename` 原子回写此数组（保留离线设备的 `device_id`、`device_name`、`mac_address`、`last_seen` 等信息），用于展示离线列表与发起 Wake-on-LAN |

> **优先级规则**：若同时使用 `-config` 与命令行参数，只有**命令行显式传入**的 flag 会覆盖配置文件中的对应值；未传入的 flag 仍采用配置文件的值。

---

## 五、生产安全加固实战

### 1. 使用 bcrypt 哈希替代明文密码

```bash
./plume-server -hash-password "你的强密码"
```

将终端输出的 `$2a$10$...` 填入 `config.json` 的 `password_hash` 字段，并清空 `password` 字段。

### 2. 开启 RFC 6238 TOTP 动态口令（2FA）

```bash
./plume-server -gen-totp
```

终端会输出：

```text
totp_secret: JBSWY3DPEHPK3PXP...
otpauth_uri: otpauth://totp/PlumeDesk:admin?algorithm=SHA1&digits=6&issuer=PlumeDesk&period=30&secret=...
```

1. 将 `totp_secret` 填入 `config.json` 的 `totp_secret` 字段（或通过 `-totp-secret` 传入）。
2. 将 `otpauth_uri` 生成二维码或手动输入 Base32 密钥，导入 Google Authenticator / Microsoft Authenticator / Bitwarden 等验证器 App。
3. 重启服务端后，Web 登录页会自动调用 `/api/server-info`，检测到 `totp_required: true` 后显示 **动态验证码 (TOTP)** 输入框，验证支持 `±30s` 时钟偏移容忍。
4. 启用 TOTP 后，前端会自动关闭使用一次性口令时的无感 WebSocket 自动重连，避免旧口令反复重试触发登录封禁。

### 3. 固定 TURN 签名密钥

在 `config.json` 中将 `turn_secret` 设为随机长字符串（例如 Linux 下用 `openssl rand -hex 24` 生成），避免每次重启导致已有会话凭证失效。

### 4. 开启结构化 JSONL 审计日志

通过 `-audit-log /var/log/plumedesk/audit.jsonl`（或 `config.json` 中的 `audit_log`）启用落盘，文件权限自动设为 `0600`。每行记录符合 `AuditEvent` 结构：

| 字段 | 说明 |
| :--- | :--- |
| `time` | RFC3339 时间戳 |
| `event` | 审计事件名（覆盖鉴权成功/失败/限流、设备注册、会话起止、WOL 操作等） |
| `ip` | 来源 IP 地址 |
| `role` | `host` 或 `client` |
| `device_id` | 关联设备 ID |
| `session_id` | 关联远控会话 ID |
| `duration_sec` | 会话持续时长（秒，会话结束事件） |
| `detail` | 附加说明或失败原因 |

> 当未指定 `-audit-log` 时，审计事件仍会以 `[audit] {...}` 前缀输出到标准错误日志（可通过 `journalctl -u plume-server` 或 `docker compose logs` 查看）。
