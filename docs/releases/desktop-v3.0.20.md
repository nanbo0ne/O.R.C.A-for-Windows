# O.R.C.A. Desktop 3.0.20

## English

Candidate preparation; not published. This release repairs WhaleStack browser sign-in:

- Accept the service's `verify` and `verifyUrl` fields. Reject conflicting values, malformed responses and approval URLs outside the exact `https://login.aichat.diy/desktop` endpoint. Require one nonempty `code` query matching the response code, with no other parameters. Credentials, explicit ports, encoded paths and fragments are refused.
- Reopen the browser through the backend's validated current login instead of navigating an unchecked frontend link.
- Cancel in-flight start/poll/model requests and guard the final account write. Duplicate clicks, repeated polls and stale completions cannot replace the current login. Service errors, cancellation, timeout and network failures have distinct messages.
- Retain the existing Modern and Classic layouts.

The [verification record](../audits/desktop-v3.0.20-verification.md) tracks completed checks, pending acceptance and limitations. These notes do not claim real-account, installed-app, cross-platform or publication acceptance.

The publisher must verify final artifact hashes, platform signatures and update metadata. Do not treat Minisign integrity as Windows Authenticode or macOS notarization. Historical 3.0.19 downloads remain linked until an authorized publication.

## 简体中文

3.0.20 为候选准备，尚未发布。本次修复鲸栈浏览器登录：

- 同时兼容 `verify` 与 `verifyUrl`；授权链接必须仅含一个非空 `code`，且与响应正文一致。拒绝未知参数、重复参数、冲突字段、不完整响应以及唯一 HTTPS 鲸栈 `/desktop` 地址以外的授权链接，也拒绝用户信息、显式端口、编码路径和片段。
- 手动重新打开通过后端验证当前登录，不直接跳转前端收到的链接。
- 取消会中断请求，最终写入账号前再次核对归属；重复点击、重复轮询与迟到响应不能覆盖当前登录。服务响应异常、取消、超时及网络错误分别提示。
- 保留现有 Modern / Classic 布局。

已完成项目、待验收项和限制分别记在[验收记录](../audits/desktop-v3.0.20-verification.md)，不预称真实账号、已安装客户端、跨平台或发布验收通过。

发布负责人仍须核对最终产物哈希、平台签名与更新元数据。Minisign 完整性校验不等于 Authenticode 或 macOS 公证。授权发布前，历史下载入口继续指向 3.0.19。
