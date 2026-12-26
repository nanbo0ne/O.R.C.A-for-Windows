# O.R.C.A. Desktop 4.0.0 · Studio

## 简体中文

- **后台任务。** 指定耗时命令在后台执行后，等待这批命令时无需模型反复查询。命令完成、失败或超时后，仍有效的原会话可自动继续。可查看输出、取消自动继续或停止进程。运行期间请保持应用与电脑开启。
- **模型接入。** 在「设置 → 模型 → 接入」登录鲸栈，或添加自己的 API。搜索并勾选模型，手填未列出的 ID，调整顺序后保存。快速接入仅验证指定模型的工具调用和结果回传，可能产生少量费用。手动保存不代表验证通过。
- **工具和长对话。** 按实际可用工具组织指引，改进批处理、命令回执、长输出回读、上下文整理和记忆隔离。主控对话保留独立权限边界。
- **离线输入补全。** Tab 采纳灰字，Esc 忽略。未发送的草稿不会为了补全而上传。可从输入框加号菜单关闭。

升级前请保存工作并备份配置。正式版沿用原安装和数据目录，不自动导入独立预览版的数据。请核对 Minisign 签名与 SHA-256。Windows 未使用 Authenticode 发布者签名，可能显示“未知发布者”；macOS 包未做 Apple 公证。

## English

- **Background commands.** Explicitly background long commands to wait without polling the model. Completion, failure or timeout can resume the original conversation if it is still eligible. Inspect output, cancel follow-up or stop the process. Keep the app and computer running.
- **Model setup.** In Settings → Models, sign in or add an API. Search and select models, add missing IDs and reorder before saving. Quick setup checks tool calling and result handling for the chosen test model only; a small charge may apply. Manual saving does not test availability.
- **Tools and long conversations.** Instructions reflect available tools. Improved batching, command receipts, long output retrieval, context management and memory isolation. The control conversation retains its own permissions.
- **Offline completion.** Tab accepts a suggestion and Esc dismisses it. Drafts are not uploaded for completion. Disable it from the composer's plus menu.

Save work and back up settings before updating. Stable retains existing installation and data paths; it does not import portable preview data automatically. Verify Minisign signatures and SHA-256. Windows builds have no Authenticode publisher signature and may show an unknown publisher warning. macOS builds are not notarized.
