# PlumeDesk 文档中心

欢迎查阅 **PlumeDesk** 文档。这里集中汇总多语言 README、实战教程以及架构与路线图规范。

---

## 一、多语言 README

- [English README](../README.md)
- [简体中文 README](../README.zh-CN.md)
- [日本語 README](../README.ja.md)
- [한국어 README](../README.ko.md)

---

## 二、实战教程

按「入门 → 部署 → 被控端 → 客户端 → 编译 → 排障」顺序阅读：

| 教程 | 适用人群与主要内容 |
| :--- | :--- |
| [快速上手指南](guides/quickstart.md) | 首次体验者：角色说明、单机 1 分钟跑通、局域网自签 HTTPS 手机连电脑与界面导览 |
| [服务端部署与安全加固](guides/deployment.md) | 运维 / 自建用户：`plume-server` 全参数表、VPS 直跑、`systemd`、Docker Compose、`config.json`、`bcrypt` 哈希、TOTP 2FA、登录限流与审计日志 |
| [Windows 被控端与无人值守](guides/windows-host.md) | 被控端配置者：`plume-host.exe` 全参数、硬件自检命令、Windows Service 安装守护（锁屏 / UAC）、多屏缩放、隐私屏、虚拟显示器与 WOL |
| [客户端操控与高级功能](guides/client-guide.md) | 日常使用者：PWA 安装、设备分组/备注、PC 锁视角、手机触控手势、虚拟键位编辑器、物理手柄透传、系统音频、ABR、剪贴板与文件传输 |
| [从源码编译与发布打包](guides/building.md) | 开发者：工具链要求、`libopus.a` 静态链接、原生 DLL 构建、零 CGO 交叉编译、`build-release.ps1` 一键打包与单元测试 |
| [常见问题与故障排查](guides/troubleshooting.md) | 遇到异常时：`[GDI]` 回退、跨网 WebRTC/TURN 连接失败、非 HTTPS 权限限制、无声、手柄不可用、锁屏/UAC、HEVC 回退、2FA 限流与隐私屏问题 |

---

## 三、架构与规划文档

| 文档 | 内容说明 |
| :--- | :--- |
| [系统架构与协议规范](ARCHITECTURE.md) | 系统拓扑、真实目录映射、WebSocket 信令 JSON、`input`/`ctrl`/`file` DataChannel 协议、Native C ABI 与低延迟机制 |
| [性能优化深度解析与实施方案](PERFORMANCE_OPTIMIZATION.md) | 全链路 10 项性能瓶颈剖析（采编 Zero-Copy、办公延迟陷阱、ABR/GOP、Overlay 合成、文件传输与 TURN）、分阶段改造方案与量化验收矩阵 |
| [开发计划与路线图](ROADMAP.md) | Milestone 1 ~ 5 完成记录、实测基线数据、可选桌面壳规划与关键技术风险规避 |
