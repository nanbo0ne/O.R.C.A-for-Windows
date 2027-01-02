# O.R.C.A. Desktop 4.0.5 · Studio

## 简体中文

- 浏览器子任务单次输出上限从 1,200 提至 24,576 tokens。遇到长度截断时，可安全重发的模型请求最多重试两次，上限依次为 32,768 和 49,152。服务端仍可能另有限制。
- 若模型声明了可用的较低思考档位，每次重试降一档。主对话设置不变，不重放已完成的浏览器操作，也不自动重发已绑定网页会话的请求。
- 读取网页文字时无需例行截图。判断页面布局、颜色等视觉信息时，代理会按需请求截图。敏感信息保护和操作审批仍然生效。
- Windows 上长网页的文字摘录跟随滚动和查找位置，修复部分附件下载在审批前被误判为导航失败的问题。
- 如果重试后回复仍被截断，错误提示会说明原因，并建议下一步可以怎么做。

升级前请保存工作。Windows 包使用 Minisign 签名与 SHA-256 校验，未使用 Authenticode，可能显示“未知发布者”。官网仅更新 Windows 稳定版，其他平台保留原预览入口。

## English

- The browser subtask output allowance increases from 1,200 to 24,576 tokens. On length truncation, eligible requests can retry twice at 32,768 and 49,152 tokens. Server limits still apply.
- Each retry steps down one supported reasoning level when available. Main chat settings are unchanged. No completed actions are replayed and bound web conversations are not resubmitted.
- Reading page text does not require a routine screenshot. The agent requests one when a task needs visual details such as layout or color. Sensitive data protections and action approvals still apply.
- On Windows, long-page excerpts follow scrolling and find results. Attachment downloads are less likely to be mistaken for navigation failures before approval.
- If the response is still cut short after retries, the error message explains why and suggests a next step.

Save your work before upgrading. Windows packages use Minisign signatures and SHA-256 checksums, not Authenticode. Windows may show an unknown publisher warning. Only Windows stable links change on the website. Other platforms keep their existing previews.
