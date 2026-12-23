# O.R.C.A. Desktop 3.0.26

## 简体中文

- 新建会话后直接切走，不再留下空白的正式对话。已输入但未发送的内容可从“新建会话”中的“继续草稿”找回。独立工作区和项目均在首条消息被接受后显示对话。
- 修复账号模型和自定义 API 并存时，打开旧对话可能出现模型找不到的问题。按原来源恢复，不跨来源自动切换。同一模型暂时不可用时，可先查看已保存的对话，再选择模型或检查来源设置。
- 修复分隔线盖住账号菜单、长邮箱溢出和部分窄窗口布局问题。侧边聊天支持加粗、列表和代码块。
- 关闭最后一个网页时，鼠标和键盘行为保持一致。切换对话时保留各自的页签状态，避免后台网页抢占面板。

升级前请保存进行中的工作。请核对 Minisign 签名和 SHA-256 校验和。Windows 安装包未使用 Authenticode 发布者签名，系统可能显示“未知发布者”；macOS 包未做 Apple 公证。

## English

- Opening a conversation without sending no longer creates a blank sidebar entry. Resume unsent drafts from the new conversation menu. The first accepted message lists the conversation in both independent and project workspaces.
- Fixed a model lookup failure when a signed-in account and a custom API coexist. Saved conversations stay with their original provider. If the model is unavailable, read the saved history and choose a model or review the source settings.
- Fixed dividers covering the account menu, overflowing addresses and narrow window layout issues. Side chat renders Markdown, including bold text, lists and code blocks.
- Closing the last browser tab now behaves consistently with either the mouse or keyboard. Switching conversations restores their respective tabs without a background page taking over.

Save active work before updating. Verify Minisign signatures and SHA-256 checksums. Windows packages lack Authenticode publisher signatures and may show an unknown publisher warning. macOS packages are not Apple notarized.
