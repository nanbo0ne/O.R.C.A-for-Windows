# Changelog

## Desktop 4.0.5 / 桌面版 4.0.5

- [Browser agent / 浏览器代理](docs/releases/desktop-v4.0.5.md)：模型回复因输出长度上限被截断时，有限提高输出额度并重试，不重复执行已完成的操作。视觉任务按需请求截图，保留敏感信息保护和操作审批，错误提示更清楚。
- [Build / 构建](docs/build/desktop-v4.0.5.md) · [Verification / 验收](docs/audits/desktop-v4.0.5-verification.md)

## Desktop 4.0.4 / 桌面版 4.0.4

- [Layout and archived chats / 窗口与归档对话](docs/releases/desktop-v4.0.4.md)：Windows 默认窗口更宽，历史移到顶部，归档入口移到设置。预测灰字采用 36% 不透明度，按 Tab 仅填入。
- [Build / 构建](docs/build/desktop-v4.0.4.md) · [Verification / 验收](docs/audits/desktop-v4.0.4-verification.md)

## Desktop 4.0.3 / 桌面版 4.0.3

- [下一句预测 / Next message prediction](docs/releases/desktop-v4.0.3.md)：开关移至“设置 → 通用”，保留已有偏好。改进快速回复、模型信息延迟及慢速网关下的预测。Tab 仅填入，不会发送。
- Moved prediction to Settings → General without resetting preferences. Handle fast replies, delayed model metadata and slower gateways. Tab still inserts without sending.
- [Build / 构建](docs/build/desktop-v4.0.3.md) · [Verification / 验收](docs/audits/desktop-v4.0.3-verification.md)

## Desktop 4.0.2 / 桌面版 4.0.2

- [下一句预测 / Next message prediction](docs/releases/desktop-v4.0.2.md)：默认开启。主对话成功回复后，同一模型可在空白输入框中提供灰字建议。Tab 只填入，不发送；Esc 或直接打字可忽略。
- After a successful reply in the main chat, the same model can suggest your next message. Press Tab to fill the empty composer without sending, or dismiss the suggestion with Esc or by typing.
- 额外短请求可能增加 token 用量，不传未发送的草稿。可在加号菜单关闭预测。移除离线短语补全。 / The extra short request may use more tokens and excludes unsent drafts. Disable prediction in the plus menu. Offline phrase completion has been removed.
- [Build / 构建](docs/build/desktop-v4.0.2.md) · [Verification / 验收](docs/audits/desktop-v4.0.2-verification.md)

## Desktop 4.0.1 / 桌面版 4.0.1

- [Windows 紧凑布局 A / Compact layout A for Windows](docs/releases/desktop-v4.0.1.md)：保留正文字号，工具和菜单快速缩放开合，支持减少动态效果。悬停查看上下文用量，点击将条形加厚至两倍并展开明细。
- Windows keeps the body text size, adds quick scale transitions for tools and menus, and respects reduced motion. Hover over the context bar for a usage tip or click to double its thickness and show the breakdown.
- [Build / 构建](docs/build/desktop-v4.0.1.md) · [Verification / 验收](docs/audits/desktop-v4.0.1-verification.md)

## Desktop 4.0.0 / 桌面版 4.0.0

- [O.R.C.A. Studio](docs/releases/desktop-v4.0.0.md): 后台任务与自动续跑、模型接入、工具调度和离线补全 / Background commands, model setup, tool execution and offline completion.
- [Build / 构建](docs/build/desktop-v4.0.0.md) · [Verification / 验收](docs/audits/desktop-v4.0.0-verification.md)

## Desktop 3.0.26 / 桌面版 3.0.26

- [草稿、模型来源与界面修复 / Drafts, model sources and UI fixes](docs/releases/desktop-v3.0.26.md): first-message indexing, history recovery, account menu, side chat and browser tabs.
- [Build / 构建](docs/build/desktop-v3.0.26.md) · [Verification / 验收](docs/audits/desktop-v3.0.26-verification.md)

## Desktop 3.0.25 / 桌面版 3.0.25

- [工作方式重构 / Rebuilt agent workflow](docs/releases/desktop-v3.0.25.md): task context, tool selection, command sessions, retained output and verified progress.
- [Build / 构建](docs/build/desktop-v3.0.25.md) · [Verification / 验收](docs/audits/desktop-v3.0.25-verification.md)

## Desktop 3.0.24 / 桌面版 3.0.24

- [Release notes / 发布说明](docs/releases/desktop-v3.0.24.md): live vision capabilities, direct image input, context sources and tool selection.
- [Build / 构建](docs/build/desktop-v3.0.24.md) · [Verification / 验收](docs/audits/desktop-v3.0.24-verification.md)

## Desktop 3.0.23 / 桌面版 3.0.23

- [Release notes / 发布说明](docs/releases/desktop-v3.0.23.md): interactive tools, recoverable workflows, per-conversation browser control and last-turn metrics.
- [Build / 构建](docs/build/desktop-v3.0.23.md) · [Verification / 验收](docs/audits/desktop-v3.0.23-verification.md)

## Desktop 3.0.21 / 桌面版 3.0.21

- WhaleStack browser sign-in accepts `verify` and `verifyUrl`, rejects conflicting or unsafe approval URLs, and only opens the exact HTTPS login origin's `/desktop` endpoint.
- Cancellation, duplicate clicks and late responses are guarded in both the UI and backend; manual reopen uses the same backend URL policy. Modern / Classic layouts are retained.
- 鲸栈浏览器登录兼容两种授权地址字段，拒绝冲突或非法地址；取消、重复点击、迟到响应增加前后端归属检查，手动重新打开使用同一后端校验。
- Candidate preparation only; verification evidence is recorded separately and does not imply a published release or a real-account test.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.21.md) · [Build / 构建](docs/build/desktop-v3.0.21.md) · [Verification / 验收](docs/audits/desktop-v3.0.21-verification.md)

## Desktop 3.0.19 / 桌面版 3.0.19

- 右侧改成带标签页的侧边坞：侧边对话、文件、改动列表、浏览器页面各占一个标签，可同时打开多个；坞与概览互斥，坞收起后概览自动回来。
- The right-hand panel is now a tabbed side dock: side conversation, files, changed files and browser pages each get a tab, several can stay open at once, and the dock and the overview exclude each other.
- 浏览器不再因为页面一直在变（计时器、广告、动画）就把每个动作判为过期：过期只看被操作的那个元素，页面自己在后台变化不再卡住操作。
- The browser no longer fails every action on pages that keep changing; staleness is judged on the element being acted on, so a page that moves on in the background does not block anything.
- 补齐真实页面需要的动作：悬停、双击、清空输入框、等待选择器或文字出现、通过文件框上传、按键与组合键。
- Actions a real page needs are now available: hover, double-click, clear, wait for a selector or text, upload through a file input, and key presses with modifiers.
- 观察可以进入开放的 shadow root 和同源 frame；JavaScript 对话框自动应答并记为事件。
- Observation reaches into open shadow roots and same-origin frames, and JavaScript dialogs are answered automatically and recorded as events.
- 修复切换模型/模式/思考强度后浏览器工具从工具表里消失（`unknown tool "browser_task"`）的问题。
- Fix the browser tools disappearing from the tool list (`unknown tool "browser_task"`) after switching model, mode or effort.
- 已用 the-internet.herokuapp.com 的十五个场景验证浏览器宿主。
- The browser host is verified against fifteen scenarios on the-internet.herokuapp.com.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.19.md) · [Build / 构建](docs/build/desktop-v3.0.19.md) · [Verification / 验收](docs/audits/desktop-v3.0.19-verification.md)

## Desktop 3.0.18 / 桌面版 3.0.18

- 模型选择器显示本地部署当前实际加载的模型名；中转站保留固定调用名 `lens-main`，显示名、上下文与视觉支持从网关实时读取，换权重后无需重新登录或换 Key。
- The model picker names the model the local deployment is actually running; the relay keeps the stable call name `lens-main` while display name, context and vision come from the gateway, so a weight swap needs no new key and no re-sign-in.
- 沿用 3.0.17 的浏览器权限跟随、浏览器授权登录、账号胶囊与渲染延后改进。
- Browser permission following the selector, browser-authorization sign-in, the account capsule and deferred rendering carry over from 3.0.17.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.18.md) · [Build / 构建](docs/build/desktop-v3.0.18.md) · [Verification / 验收](docs/audits/desktop-v3.0.18-verification.md)

## Desktop 3.0.17 / 桌面版 3.0.17

- 浏览器动作跟随窗口下方的权限选择器：选完全访问即免逐次确认，其他模式仍逐步批准。
- Browser actions follow the permission selector: full access runs without per-action prompts, other modes still ask.
- 鲸栈登录改为默认浏览器授权，密码不经过桌面进程；账号胶囊改为醒目的蓝色控件。
- WhaleStack sign-in runs in the default browser, so the password never reaches the app; the account capsule is now a visible blue control.
- 模型列表在启动时和按需刷新，本地部署换模型后所有选择器同步更新；刷新失败保留上次结果。
- The model list refreshes at launch and on demand, so a swapped local model reaches every picker; a failed refresh keeps the last list.
- 设置、历史、自动化、工具库面板改为首次打开才加载，窗口隐藏时后台轮询降频。
- Settings, history, automation and tool-library panels load on first open, and polling slows while the window is hidden.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.17.md) · [Build / 构建](docs/build/desktop-v3.0.17.md) · [Verification / 验收](docs/audits/desktop-v3.0.17-verification.md)

## Desktop 3.0.16 / 桌面版 3.0.16

- 内置浏览器操控进入正式版：模型可以打开页面、点击和输入，每一步动作执行前都要用户批准。
- Bring browser control to the official build: the model can open pages, click, and type, and every action waits for approval before it runs.
- 新增「用鲸栈账号登录」：在设置中登录鲸栈账号即可自动获得中转模型访问权限，无需手动填写 Base URL 与 API Key。
- Add WhaleStack account sign-in: the app registers the relay provider and its models automatically, with no Base URL or API key to type in.
- 中转 Key 由登录服务按账号派生，重新登录复用同一把 Key；失败原因直接显示在卡片内。
- The relay key is derived per account and reused on later sign-ins; failures are reported inline.
- 修复 Linux 沙箱测试，使发布门禁在 Linux runner 上可以通过。
- Fix the Linux sandbox tests so the release gate passes on Linux runners.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.16.md) · [Build / 构建](docs/build/desktop-v3.0.16.md) · [Verification / 验收](docs/audits/desktop-v3.0.16-verification.md)

## Desktop 3.0.15 / 桌面版 3.0.15

- 新增「用鲸栈账号登录」：在设置中登录鲸栈账号即可自动获得中转模型访问权限，无需手动填写 Base URL 与 API Key。
- Add WhaleStack account sign-in: the app registers the relay provider and its models automatically, with no Base URL or API key to type in.
- 中转 Key 由登录服务按账号派生，重新登录复用同一把 Key；失败原因直接显示在卡片内。
- The relay key is derived per account and reused on later sign-ins; failures are reported inline.
- 修复 Linux 沙箱测试，使发布门禁在 Linux runner 上可以通过。
- Fix the Linux sandbox tests so the release gate passes on Linux runners.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.15.md) · [Build / 构建](docs/build/desktop-v3.0.15.md) · [Verification / 验收](docs/audits/desktop-v3.0.15-verification.md)

## Desktop 3.0.13 / 桌面版 3.0.13

- 会话整理后仍可查看完整聊天记录，上下文用量显示更准确。
- Keep the full readable conversation after context is condensed, and improve context-usage reporting.
- 新增实时工作进度概览；仅显示应用实际观察到的活动。
- Add a live work overview that shows only activity observed by the app.
- 改进引导提示、图片和文件处理、粘贴体验，以及小屏权限窗口。
- Improve guidance, image and file handling, pasting, and permission dialogs on smaller windows.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.13.md) · [Build / 构建](docs/build/desktop-v3.0.13.md) · [Verification pending / 验收待补](docs/audits/desktop-v3.0.13-verification.md)

## Desktop 3.0.12 / 桌面版 3.0.12

- 修复结束检查误报：已恢复动作及被拒绝的清单更新不再错误中止回合；未完成待办保持原样，真正失败仍受检查约束。
- Fix false end-of-turn failures from recovered actions or rejected checklist updates without marking unfinished work complete.
- 修复 SSE 结束后等待、取消资源释放和慢消费者阻塞；按实际接收字节判断网络空闲，避免重放已收到内容。
- Bound stream backpressure, release completed requests, and track network activity by received bytes without replaying partial responses.
- [Release notes / 发布说明](docs/releases/desktop-v3.0.12.md) · [Source reuse / 源码复用](docs/SOURCE_REUSE.md)
- [Verification / 验收](docs/audits/desktop-v3.0.12-verification.md)

## Desktop 3.0.11 / 桌面版 3.0.11

- Fix `/compact` compatibility for local and third-party OpenAI-compatible models with model-preserving, bounded fallbacks and history-safe failure handling. Do not classify an explicit `404 model_not_found` as a reasoning-effort error.
- 修复本地及第三方 OpenAI-compatible 模型的 `/compact` 兼容性，增加保持模型不变的有界回退和失败保护；明确的 `404 model_not_found` 不再误判为思考强度错误。
- Move processing state into the Composer row, make Enter send and Shift+Enter insert a newline, de-duplicate image paste, and focus the Composer from its blank surface.
- 处理中状态回到底部 Composer 控制行，Enter 发送、Shift+Enter 换行，修复图片重复粘贴并扩大输入框可点击区域。
- Coalesce new-session loading and discard stale model/balance results during Controller replacement.
- 合并新会话加载请求，并在 Controller 切换时丢弃旧模型和余额结果。
- [Release notes / 发布说明](docs/releases/desktop-v3.0.11.md)
- [Verification / 验收](docs/audits/desktop-v3.0.11-verification.md)

## Desktop 3.0.10 / 桌面版 3.0.10

- Keep Stop available while a next-turn draft exists, preserve drafts during pending-submit cancellation, and retain running state when a cancel request fails.
- 有下一轮草稿时仍保留停止按钮；取消待发送内容不覆盖草稿，停止请求失败也不会误报为空闲。
- Fix effort persistence and request behavior, preserve supported higher effort levels, and prevent stale completion events from stopping the next turn. Running tabs reconcile backend status every 500ms; early terminal errors retain their original message.
- 修复思考强度保存与请求生效，保留接入明确支持的较高强度，阻止迟到完成事件结束新回合；运行中的标签每 500 毫秒核对后端状态，启动前失败保留原始错误。
- Retain the standard Windows installer restored in 3.0.9 and the Modern / Classic layouts. Enter queues the next draft while the mouse action remains Stop.
- 沿用 3.0.9 已恢复的标准 Windows 安装器和 Modern / Classic 布局；Enter 可提交下一轮草稿，鼠标主按钮始终用于停止。
- [Release notes / 发布说明](docs/releases/desktop-v3.0.10.md)
- [Verification / 验收](docs/audits/desktop-v3.0.10-verification.md)

## Desktop 3.0.9 / 桌面版 3.0.9

- Windows: restore the standard NSIS / MUI2 wizard and replace PowerShell process detection with a native Go helper. Continue immediately when no target is running and files are replaceable; allow up to 5 seconds for graceful exit, then terminate only confirmed target remnants.
- Windows：恢复标准 NSIS / MUI2 向导，用原生 Go 检查替代 PowerShell 进程检测。无目标进程且文件可替换时立即继续；正常退出最多等待 5 秒，再仅结束已确认目标残留。
- The new shutdown channel saves drafts, attachments, and sessions before exit. Distinguish external file locks, write permissions, and detection failures; keep skipped files prohibited. Forced termination of older unresponsive versions cannot guarantee saving unsaved content.
- 新版退出通道在退出前保存草稿、附件与会话；区分外部文件占用、写入权限和检测失败，继续禁止跳过文件。强制结束无响应旧版本不能保证保存尚未落盘的内容。
- [Release notes / 发布说明](docs/releases/desktop-v3.0.9.md)
- [Verification / 验收](docs/audits/desktop-v3.0.9-verification.md)

## Desktop 3.0.8 / 桌面版 3.0.8

- Modern: center the turn rail and Composer, keep controls on one row with effort before model, and give progress text its own space. Refine neutral buttons and keyboard menus; fix narrow approval sizing and restored-history navigation.
- Modern：修复输入区过宽、控件拥挤、权限入口隐藏和历史定位偏移，统一轻量选择器与运行按钮；Classic 保持不变。
- [Release notes / 发布说明](docs/releases/desktop-v3.0.8.md)
- [Verification / 验收](docs/audits/desktop-v3.0.8-verification.md)

## Desktop 3.0.7 / 桌面版 3.0.7

- Windows: detect 64-bit background processes, close target runtimes before replacement,
  fail closed on unknown process paths or locked files, and disable skipped files.
- Windows：修复后台进程检测与自动关闭，无法确认安全写入时阻止安装，禁止跳过文件。
- [Release notes / 发布说明](docs/releases/desktop-v3.0.7.md)
- [Verification / 验收](docs/audits/desktop-v3.0.7-verification.md)

All notable changes to the Go line (O.R.C.A 1.0+) are recorded here. The legacy
`0.x` TypeScript history lives on the [`v1`](https://github.com/nanbo0ne/O.R.C.A-for-Windows/tree/v1)
branch.

## Desktop 3.0.6 / 桌面版 3.0.6 (Unreleased / 未发布)

### 简体中文

- 修正 Modern 回合导航留白与紧凑导航条，不重设计布局，Classic 保持不变。
- 合并连续工具摘要，保留真实阶段文本及顺序，不替换为通用状态或吞掉中间回复。
- 修正自定义供应商显示 OpenAI-compatible 却保存字母排序首位 Anthropic 类型的问题；后端规范化 Agent 端点，对协议不匹配给出明确的配置修正提示。
- Windows 升级验收基线更新为已发布 3.0.5；3.0.6 验收待补充，不重复 3.0.5 已完成的官方模型迁移。托管本地 AI 与 Computer Use 继续禁用。

### English

- Correct the Modern navigation gutter and compact turn rail, without a layout redesign or changes to Classic.
- Merge consecutive tool summaries while retaining actual stage text and order, without generic replacements or lost intermediate replies.
- Correct custom-provider selection that displayed OpenAI-compatible but saved the alphabetically first Anthropic registration; normalize backend Agent endpoints and provide actionable protocol-mismatch errors.
- Advance Windows upgrade acceptance to the published 3.0.5 baseline. 3.0.6 acceptance remains pending; completed 3.0.5 official-model migration is not repeated. Managed local AI and Computer Use remain disabled.

[Release notes / 发布说明](docs/releases/desktop-v3.0.6.md) · [Pending verification / 待补充验收](docs/audits/desktop-v3.0.6-verification.md).

## [1.0.0] — 2026-06-03

First stable release — a **ground-up rewrite in Go**. Not an upgrade of the `0.x`
TypeScript line; a new codebase that becomes the default (`main-v2`).

### Highlights

- **Go kernel**: a single static binary (CGO-free), cross-compiled for
  darwin/linux/windows on amd64 + arm64. Distributed via npm (the package wraps
  the native binary), Homebrew (`nanbo0ne/O.R.C.A-for-Windows` tap), and release archives;
  no Node runtime needed to run it.
- **Agent core**: the loop, built-in tools (read/write/edit/multi_edit/glob/grep/
  ls/bash/web_fetch/todo_write), permission gate, sandboxed bash, and the
  DeepSeek prefix-cache–oriented design.
- **Subagents**: `task` plus explore/research/review/security_review skill agents.
- **Skills & hooks**: Claude-Code-style skills (`internal/skill`) and hooks
  (`internal/hook`), symlink-aware and slash-integrated.
- **MCP client**: connect external servers over stdio / Streamable HTTP; reads
  `[[plugins]]` and a Claude-Code `.mcp.json`.
- **Code intelligence via CodeGraph**: a tree-sitter symbol/call graph
  (`codegraph_*` tools) replaces embedding semantic search — no embedding service
  or API cost. Fetched into a local cache on first use (or `deepseek-orca codegraph
  install`) and indexed in the background, so installs and startup stay fast.
- **Plan mode** with evidence-backed step sign-off (`complete_step`).
- **Memory**: `DEEPSEEK_ORCA.md` hierarchy + auto-memory, folded into the cache-stable
  prefix.
- **ACP** (`deepseek-orca acp`) and an HTTP/SSE server frontend; desktop app (Wails).

### Fixed

- **File encoding support restored** — GBK/GB18030 (and other non-UTF-8) files
  can now be read, edited, and grepped correctly. The v2 rewrite had dropped
  v1's encoding detection; files in CJK Windows charsets were silently misread
  or rejected as binary. The read/edit/write round-trip now preserves the
  original file encoding. (#2637)

### Notes

- Versions: the legacy TypeScript line stays in `0.x`; the Go line starts at
  `1.0.0`. See [docs/MIGRATING.md](docs/MIGRATING.md).
- Release archives ship a bare binary; CodeGraph is fetched on first use. Windows
  support for the fetched runtime is unverified — install `codegraph` on PATH if
  the auto-fetch doesn't resolve there.

[1.0.0]: https://github.com/nanbo0ne/O.R.C.A-for-Windows/releases/tag/v1.0.0
