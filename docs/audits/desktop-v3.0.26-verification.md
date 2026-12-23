# O.R.C.A. Desktop 3.0.26 Verification

## 隔离验收

使用临时用户目录、合成会话、同名的两组模拟模型来源和本机测试网页。未读取真实账号会话、项目内容或凭据。下列检查覆盖的是客户端行为，不代表所有远程模型实时可用。

| 操作 | 验收结果 |
| --- | --- |
| 在分隔线上打开账号菜单 | 用命中测试和截图检查长账号、邮箱和模型名，菜单不被分隔线盖住，文字不越界。 |
| 新建、切换、返回、重启 | 对独立工作区和项目分别检查。纯空白页不进正式列表；输入草稿可继续，另开一页不覆盖草稿。首条消息被接受后出现在列表中。 |
| 账号和自定义 API 共享模型名 | 模型菜单与恢复使用相同的来源和模型标识。检查登录刷新、撤销授权、源缺失、恢复指定历史分支和用户主动重选。 |
| 中英文与两种布局 | 在 Modern 中文和 Classic 英文中实际点击新建、切换、选模型、发送；确认不可用时保留历史，不自动发到另一个来源。 |
| 侧边聊天与浏览器 | 检查 Markdown、安全链接和代码块；切换、关闭末页、返回概览和迟到的异步结果。 |
| 原生 Windows 窗口 | 在带正式应用清单的 WebView2 中检查首次引导、一次点击及蓝色指针出现和清除、跨站导航与中文输入、停止与接管、切换会话和收起面板。 |

## 本机复核

- 在 1860 × 1080 的 Windows 窗口复现账号菜单场景，检查侧栏边界处的文字和按钮。另测 760 宽的经典标题栏，浏览器与搜索按钮可分别点击。
- 人为延迟模式切换，在首条消息上按回车、切到另一个对话、再返回。切换期间保留文字，不进入临时队列；重新确认后只发送一次。附件加载失败、发送被拒绝或迟到的旧响应均不能清空后来输入的草稿。
- 同名模型测试使用模拟账号和模拟中转站。缺少原模型时打开已保存的分支，手选可用模型后发送，再打开该对话。原生窗口测试只收到一次合成消息；没有使用真实 API 密钥或用户工作记录。
- 桌面端重点用例随机排序重复 5 次，共 230 次通过。经典布局和现代布局专项各通过 2,996 和 4,002 条断言，长会话滚动通过 162 条断言，侧栏工作区通过 14 项交互检查。
- 根模块和桌面模块的 Go 测试、前端单测与生产编译均已通过。根模块及桌面主包通过 `go vet`；桌面模块全部子包的静态检查仍有 4 条上版已有的 Windows `unsafe.Pointer` 提示，位于 computeruse 和 webbetahost 的原生接口相关代码。本次未修改这些文件。

## Reproduction

- Run `go test ./...` in each of the root and desktop Go modules with isolated profiles.
- Generate native bindings. In desktop/frontend run `npm ci`, `npm run test:all`, `npm run build`, then run the isolated Playwright cases including `account-popover.browser.cjs` and `conversation-recovery.browser.cjs` against a loopback development server. Use synthetic data only.
- For tab controls, run `npm run test:workspace-dock -- <playwright-module> msedge`. For Windows native checks, run `scripts/test-browser-pointer.ps1 -WithUI` after building the frontend. Ordinary Go test binaries lack the compatibility manifest required by the layered pointer.
- These checks exercise client behavior and synthetic sources, not availability or credentials of any live account.

See the [build checklist](../build/desktop-v3.0.26.md) and [release notes](../releases/desktop-v3.0.26.md) for platform, signature and update limitations.
