# O.R.C.A. Desktop 3.0.25 Verification

## 本次验证

Windows 本机在独立配置和临时目录中测试。使用自造文件、小型文本压缩包和本地模型，不使用真实会话或用户材料。这里的数字是发布前回归记录，不代表所有模型、硬件或任务的成功率。

| 项目 | 验证结果 |
| --- | --- |
| 源码快照 | 从拟发布清单导出后重跑：核心 60 个、桌面 12 个含测试的 Go 包通过。前端重新生成绑定，按锁文件安装，47 个前端测试文件及生产构建通过。另经 Go 静态检查、Linux x64 和 macOS ARM64 核心测试程序交叉编译。 |
| 角色与升级 | 17 项覆盖独立主对话、助手、编程模式、旧分支兼容与保存冲突的检查，各重复 5 次通过。另测长命令等待、过大输出取回、重复操作保护与图片授权。 |
| 本机工具任务 | 文件校对、数据处理、配置和代码修改、指定命令与压缩包，共 24 题。同一套题跑两轮，完成 23/24 和 24/24，无工具错误或额外受阻调用的完成数为 22/24 和 24/24。每轮 12 项文件写入均读回核对。 |
| 只给目标的任务 | 按交付和格式要求完成 7/8，4/8 同时没有额外受阻操作或工具错误。另 1 题给出了正确的定稿行，但多写了解释。4 个文件交付均写后读回。 |
| 无工具控制 | 两轮均答对 5/6，没有调用工具。两次都把每人买两张票的算术题算错。 |
| 补充检查 | 压力题 4/4，涵盖长时间无输出、1 万行跨段查找、多文件引用和文件内指令隔离。没有指定命令的两道小型双包任务分别重测 4 次，7/8 文件匹配，3/8 同时满足文件、命令回执和答复要求。 |
| 页面与通道 | 检查会话工作区、长消息布局与官网中英文主要页面。干净快照本地构建自报 v3.0.25、stable。正式包还须通过平台构建、Minisign 和 SHA-256 复核。 |

### 如何理解结果

- 使用同一份约 35B 参数的量化模型，单槽，24,576 token 上下文，温度 0，每次输出上限 4,096 token。每题最多 12 次请求。使用编程模式的实际控制器和工具注册表，文件、命令及网络访问限于合成环境。
- 核对最终回复、文件来源、交付内容、原件保护、进程结束和要求的写后读回。两轮均核对调用、结果与后续请求的对应关系。两轮是重复试验，不是 48 个独立样本。
- 首轮有一次写入任务的内容及读回正确，但最终多附了说明，不符合只回复文件名的要求，计为未通过。第一轮有两题额外尝试展示文件，被隔离策略拦截，计入严格分扣分。没有用重试覆盖失败。目标文件已给出时仍可能出现多余的查找或命令尝试；精确输出格式需核对。
- 自主解压属于补充检查。测试器限制在自造工作区内，只放行限定的命令和文件操作。两题分别涉及按版本合并与按词表翻译、去重与合计。原指引前四次文件匹配 3/4，完整通过 0/4。另四次只增加拒绝原因记录，文件匹配 4/4，完整通过 3/4。一次受限操作被反复拒绝，另一次交付后继续检查至请求上限；其余三次未通过是回复多出解释或标记。原件没有被覆盖。不能把受限环境中的尝试数等同于实际启动的进程数。
- 临时目录中运行真实 PowerShell 解压，编辑文件，再改写命令尝试强制解压，确认保留已编辑内容。后台 Bash 失败后可重试，运行中和已成功的提取有重复保护。此机制针对可识别的直接命令，不能保证任意脚本不重复写入。
- 模拟缓存回归不能推算实际计费。本轮语言模型未加载视觉投影，不把图片授权测试当作手写识别、原图覆字或大规模翻译的端到端验证。没有测试所有插件、服务商或跨设备环境。

## Scope

The release checks use disposable fixtures, isolated profiles and a local model.
A completed task must meet the requested answer and file requirements, not
merely return a successful tool status. Repeating the same tasks checks
consistency; it does not establish statistical equivalence or a general success
rate. A correctly written file with an overlong final response counted as a
failure. In two supplementary archive tasks without prescribed commands,
files matched in seven out of eight attempts; only three also met all response
and receipt requirements. Retries after a restricted operation and unnecessary
checks can still occur. The tests do not establish visual OCR or large-scale translation quality.

For installation and platform signing limitations see the [release notes](../releases/desktop-v3.0.25.md).
