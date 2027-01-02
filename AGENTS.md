# PlumeDesk 仓库协作规范

## GitHub Release 更新说明规范

每次发布或提交新版本 GitHub Release（例如推送 `v*` 标签或执行发版）时，**必须**同步编写并提交完整的中文更新说明（参考 `v0.1.2` 的 Release 格式），禁止只保留 GitHub 自动生成的 `**Full Changelog**: ...` 一行链接。

### 内容与格式要求
1. 必须基于实际 `git log` / `git diff`（对比上一个版本标签到当前版本标签的真实变更）撰写，避免编造未实现的功能或数据。
2. 使用以下结构：
   - 顶层标题：`## 更新内容`
   - 按功能模块或修复主题分组使用 `### <主题名称>`
   - 每条使用简洁的 `- **关键点**：具体说明` 列表项，涵盖核心改动、涉及端/模块、重要配置或协议变化
   - 若涉及多端同步升级、服务重装、签名/权限变化或兼容性提示，增加 `### 升级注意事项`
   - 末尾保留对比链接：
     ```markdown
     **完整变更对比**：https://github.com/plumebot/plumeDesk/compare/<上一版本标签>...<当前版本标签>

     **Full Changelog**: https://github.com/plumebot/plumeDesk/compare/<上一版本标签>...<当前版本标签>
     ```
     （首个版本使用 `https://github.com/plumebot/plumeDesk/commits/<标签>`。）

### 执行提醒
- 当前 `.github/workflows/release.yml` 使用 `softprops/action-gh-release@v2` 的 `generate_release_notes: true`，默认只会写入 `**Full Changelog**` 链接。
- 因此在 Release 由 GitHub Actions 发布后（或手动创建时），必须通过 `gh release edit <tag> --notes-file <临时文件>` 将中文更新说明更新到对应的 GitHub Release，并在确认成功后清理临时文件。
- 不要在未获用户确认的情况下随意清理或覆盖 `main-latest` 预发布说明之外的历史已写好说明。
