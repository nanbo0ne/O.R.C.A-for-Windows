# O.R.C.A. Desktop 3.0.20

## English

This update repairs WhaleStack browser sign-in:

- Accept the service's `verify` and `verifyUrl` fields. Reject conflicting values, malformed responses and approval URLs outside the exact `https://login.aichat.diy/desktop` endpoint. Require one nonempty `code` query matching the response code, with no other parameters. Credentials, explicit ports, encoded paths and fragments are refused.
- Reopen the browser through the backend's validated current login instead of navigating an unchecked frontend link.
- Cancel in-flight start/poll/model requests and guard the final account write. Duplicate clicks, repeated polls and stale completions cannot replace the current login. Service errors, cancellation, timeout and network failures have distinct messages.
- Retain the existing Modern and Classic layouts.
- On a fresh installation, signing in makes the local relay usable in the empty conversation. Existing configured models and conversations are not transferred to the relay.
- Local sign-out drops this device's credential, not the account on other devices. Late catalog responses cannot restore an old login; model labels and context limits follow the current catalog.

The [verification record](../audits/desktop-v3.0.20-verification.md) distinguishes synthetic tests, real Windows client/relay observations, and release gates.

Downloads use detached Minisign signatures. The Windows packages have no Authenticode publisher signature, and the macOS package has no Apple Developer ID notarization.

## 简体中文

本次更新修复鲸栈浏览器登录：

- 同时兼容 `verify` 与 `verifyUrl`；授权链接必须仅含一个非空 `code`，且与响应正文一致。拒绝未知参数、重复参数、冲突字段、不完整响应以及唯一 HTTPS 鲸栈 `/desktop` 地址以外的授权链接，也拒绝用户信息、显式端口、编码路径和片段。
- 手动重新打开通过后端验证当前登录，不直接跳转前端收到的链接。
- 取消会中断请求，最终写入账号前再次核对归属；重复点击、重复轮询与迟到响应不能覆盖当前登录。服务响应异常、取消、超时及网络错误分别提示。
- 保留现有 Modern / Classic 布局。
- 全新安装跳过 API Key 后，登录即可在空白对话使用账号下的本地模型；不会把已有聊天或已配置的模型切到新供应商。
- “仅退出此设备”不注销其他设备。之前发起的目录刷新不会写回旧账号；模型名称和上下文信息随当前目录刷新。

自动测试、真实 Windows 客户端及中转实测、正式发布门槛分别记在[验收记录](../audits/desktop-v3.0.20-verification.md)。

下载提供独立的 Minisign 完整性签名。Windows 包没有 Authenticode 发布者签名，macOS 包未做 Apple Developer ID 公证。
