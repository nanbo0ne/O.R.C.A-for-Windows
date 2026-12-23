# O.R.C.A. Desktop 3.0.25

## 简体中文

本次重构了助手和编程模式的工作方式。你仍然可以从原来的对话继续，独立的 ORCA Agent 保留跨会话协调职责。

- 按当前角色、每轮任务和工具结果分层组装请求。恢复或切换时，旧角色的系统指令不会覆盖新角色。
- 有明确路径就优先读文件，查找位置和搜索正文分别使用对应工具。常用工具直接可见，专用工具按需查找。Windows 命令优先使用 PowerShell。
- 对重复的机械操作给出批处理引导；长命令可以等待原进程。缩略输出可按引用查找仍保留的内容，减少为看结果而重新运行命令。
- 同一轮内，助手会拦截可识别的重复解压命令，减少覆盖已编辑文件的风险。这项检查不覆盖任意脚本。
- 核对任务进度时区分已启动、已完成、未取完和失败。工具授权、图片发送校验和不同会话的边界继续生效。
- 连续多轮所有工具请求都被拒绝时，助手会停止尝试，并说明需要什么权限。你可以补充指示或调整授权后继续。

建议在手中的任务保存后再升级。请核对下载文件的 Minisign 签名和 SHA-256。本版 Windows 安装包没有 Authenticode 发布者签名，macOS 包未做 Apple 公证。

## English

This update rebuilds how Assistant and Coding work. Existing conversations remain available and the dedicated ORCA Agent continues to coordinate across conversations.

- Requests separate the active role from turn-specific inputs and tool results. Resuming or switching modes refreshes the system instructions.
- Named files can be read directly. Path discovery and content search use distinct tools. Specialist tools are discoverable on demand. Windows commands default to PowerShell.
- Repeated mechanical work can be batched. Continue waiting for a command in its original session or retrieve retained output by reference instead of re-running it for another preview.
- The agent blocks recognized duplicate extraction commands within the same turn to reduce accidental overwrites. This check does not cover arbitrary scripts.
- Progress checks distinguish a started command from a finished one, a partial result or a failure. Tool permissions, image checks and conversation boundaries still apply.
- When every tool request is denied for several rounds in a row, the agent stops trying and is asked to explain the missing permission. You can then give new instructions or adjust access.

Save active work before upgrading. Verify the Minisign signatures and SHA-256 checksums. Windows packages do not have Authenticode publisher signatures; macOS packages are not Apple notarized.
