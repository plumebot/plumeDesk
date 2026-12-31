# 常见问题与故障排查手册

> 返回 [文档中心](../README.md) · 上一篇：[从源码编译与发布打包](building.md)

遇到异常时，先按以下现象快速定位原因并处理。

---

## 1. `-test-capture` 显示 `[GDI]` 而非 `[DXGI+VP]`

**现象**：日志输出类似 `NVIDIA H.264 Encoder MFT [GDI]`，高帧率时 CPU 占用偏高。

**可能原因与处理**：
- **运行权限受限 / 沙箱 / 远程桌面会话中执行**：低完整性级别或非物理桌面会话会导致 `DuplicateOutput` 返回 `0x80070005 (E_ACCESSDENIED)` 并自动回退 GDI。请在**正常桌面权限**的 PowerShell 中复测 `.\build\plume-host.exe -test-capture`。
- **双显卡笔记本**：PlumeDesk 已遍历全部 Adapter/Output 匹配显示器所在 GPU，若仍失败请更新集显与独显驱动后重试。
- **GDI 兜底说明**：即使在 `[GDI]` 模式下仍可正常硬编出流，用于确保极端环境下不断联。

---

## 2. 一直卡在“正在建立低延迟 WebRTC 连接...”或跨网无法连接

**排查清单**：
1. **确认 TURN 已启用**：公网部署时 `plume-server` 必须传入 `-turn-public-ip <VPS公网IP>`（或在 `config.json` 中设置 `turn_public_ip`）。
2. **检查云防火墙 / 安全组**：需同时放行 `TCP 443`（或 `-listen`）、`TCP/UDP 3478`（或 `-turn-port`）以及 TURN 中继使用的 UDP 动态端口范围。
3. **Docker 部署模式**：确保 `docker-compose.yml` 使用了 `network_mode: host`，桥接模式会阻断 TURN 动态 UDP 端口分配。
4. **查看传输路径**：若偶发连接后又断开，可观察服务端日志与浏览器开发者工具 Console 中 ICE 候选状态。

---

## 3. 手机浏览器无法使用剪贴板、全屏、Wake Lock 或手柄 API

**原因**：现代浏览器将上述 API 限制在 **安全上下文（HTTPS 或 `localhost`）** 内，使用 `http://<局域网IP>:8443` 会被静默禁用。

**处理**：
- 局域网使用：服务端加 `-tls-mode selfsigned`，被控端加 `-insecure`，手机访问 `https://<局域网IP>:8443` 并信任证书警告。
- 公网使用：配置域名并使用 `-tls-mode autocert` 申请受信任证书。

---

## 4. 刚连上没有声音，或被控端声音完全无法采集

**排查步骤**：
1. **浏览器自动播放策略**：先点击远控画面或顶部 HUD 的 `🔊` 静音切换按钮，确认按钮未处于静音状态且控制抽屉音量大于 `0%`。
2. **验证被控端音频链路**：在被控电脑播放声音并运行 `.\build\plume-host.exe -test-audio`，确认是否有 `audio packet` 输出。
3. **检查编译时是否包含 Opus**：若自行编译的 `plume-capture.dll` 未在编译前放置 `build\opus\lib\libopus.a`，`build.ps1` 会构建出无音频支持版本。

---

## 5. 物理手柄无法识别或控制抽屉显示“未检测到”

**排查步骤**：
1. **主控端**：确认页面为 **HTTPS**，且连接手柄后**至少按下手柄上的任意一个按键**（浏览器 Gamepad API 需要按键激活后才开始上报设备）。
2. **被控端**：运行 `.\build\plume-host.exe -test-gamepad`。
   - 若提示 `ViGEmBus driver not detected`：请在目标 Windows 电脑安装 ViGEmBus 驱动。
   - 若受限权限环境报 `Access is denied`：请在正常桌面权限或管理员权限下运行。
3. **控制抽屉开关**：确认勾选了「物理手柄透传」。

---

## 6. 无法捕获或点击锁屏界面、UAC 管理员弹窗

**原因**：普通用户权限启动的 `plume-host.exe` 无法跨越 Windows Session 隔离访问安全桌面（Winlogon / UAC）。

**处理**：以**管理员身份**打开 PowerShell，将 `plume-host.exe` 安装为系统服务：

```powershell
C:\PlumeDesk\plume-host.exe install -server wss://你的域名/ws -password "你的密码"
Start-Service PlumeDeskHost
```

详见 [Windows 被控端与无人值守](windows-host.md#四无人值守模式windows-service支持锁屏与-uac)。

---

## 7. 选择 H.265 / HEVC 后自动回退到 H.264

**原因**：以下任一条件不满足时会自动安全回退 H.264：
- 被控端显卡驱动不支持 Media Foundation 硬件 HEVC 编码（可运行 `.\build\plume-host.exe -test-capture -codec h265` 检查 `HEVC (H.265) encoder supported` 输出）。
- 主控端浏览器或设备不支持 WebRTC H.265 解码，在 SDP Answer 协商阶段拒绝了 HEVC。

---

## 8. 登录提示限流封禁，或 TOTP 动态验证码一直校验失败

- **TOTP 校验失败**：
  - 确认服务器与手机系统时间均已自动校准（服务端允许 `±30s` 时钟偏移）。
  - 确认 `config.json` 中填入的是 Base32 密钥且没有误填整条 `otpauth://` URI。
  - 若开启了 TOTP，请勿依赖自动重连提交旧验证码（前端已自动拦截）。
- **触发登录限流封禁**：
  - 默认连续失败 5 次封禁 300 秒（可在 `config.json` 的 `rate_limit.max_failures` 和 `rate_limit.ban_seconds` 调整）。
  - 等待封禁到期，或检查服务端日志 `[audit]` 中的来源 IP 与失败原因后重启服务端清空内存限流状态。

---

## 9. 隐私屏勾选后无效或提示不支持

**原因**：隐私屏依赖 Windows 的 `SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE)`，仅在 **Windows 10 2004 及以上版本** 生效。为了避免旧系统把远端推流画面也遮成黑屏，PlumeDesk 在检测到系统不支持时会安全放弃显示遮罩窗口。

---

## 10. `plume-host.exe` 提示找不到 `plume-capture.dll`

请确认 `plume-capture.dll` 位于 `plume-host.exe` 同目录（或 `.\build\` 目录），或启动时显式指定 `-dll C:\路径\plume-capture.dll`。
