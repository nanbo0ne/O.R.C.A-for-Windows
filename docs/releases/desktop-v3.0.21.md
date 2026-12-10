# O.R.C.A. Desktop 3.0.21

## English

This update fixes how the built-in browser sees pages and how local providers are saved:

- Ordinary pages are no longer forced through vision just because the first screen has no controls. A screenshot is attached only when the document has no interactive elements, no readable text and nothing to scroll, or when a canvas is the whole page.
- A coordinate click is accepted only when the model actually received the screenshot in that turn; otherwise the current observation's element id is used.
- Page screenshots are captured as PNG so gateways that count images exactly (bounded PNG only) accept them, instead of retrying until the turn deadline.
- A rejected action or key payload is returned to the model once with the allowed values, so a single malformed guess no longer fails the task.
- After scrolling, the hit test retries and falls back to an in-page point check, so scrolling then typing no longer reports a false covered target.
- The dedicated vision-model selector, capability probing and the vision settings panel are removed; every chat model is treated as image-capable.
- Saving a local provider keeps the "no API key required" choice.

Downloads use detached Minisign signatures. The Windows packages have no Authenticode publisher signature, and the macOS package has no Apple Developer ID notarization.

## 简体中文

本次更新修复内置浏览器取图与本地供应商保存：

- 普通页面不再因为首屏没有控件而被强制走视觉；只有页面既无可交互元素、无正文、也不可滚动，或整页只有 canvas 时才附带截图。
- 只有本轮模型确实收到截图时，坐标点击才被接受；否则使用当前观察里的元素 id。
- 页面截图改为 PNG，使按精确 PNG 计数图片的网关能够接受，而不再反复重试直到本轮超时。
- 非法动作或按键会带着合法取值回喂给模型一次，不再因为一次猜错就让任务失败。
- 滚动后命中测试会重试并回退到页面内取点校验，滚动后再输入不再误报目标被遮挡。
- 移除视觉专用模型选择、能力探测与视觉设置面板；所有对话模型都按支持图片处理。
- 保存本地供应商时保留“无需 API Key”选项。

下载提供独立的 Minisign 完整性签名。Windows 包没有 Authenticode 发布者签名，macOS 包未做 Apple Developer ID 公证。
