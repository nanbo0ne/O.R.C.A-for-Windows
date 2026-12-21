# O.R.C.A. Desktop 3.0.24

## 简体中文

- 右侧色条长度表示上下文占用，分色按最近一次主请求中各类内容的估算占比显示。系统提示词为橙色，工具定义为紫色，推理为蓝色，回复正文为蓝青色，用户输入为绿色，工具调用和结果为玫红色。缺失的历史数据不再以累计用量代替。会话累计用量仍可从底部查看。
- 聊天附件和图片工具使用实时模型能力。支持视觉的同一主模型可以直接接收获准的本地图片，图片仅附在下一次请求。不同目标仍需校验并授权；不支持视觉的模型不会因此获得识图能力。
- 改进中英文工具搜索与调用引导，区分按文件名、按内容搜索和命令执行。

## English

- Context segments estimate the composition of the latest main request, not lifetime usage. The bottom token details retain session totals.
- Attachments and image tools use current model capabilities. Eligible models receive approved view_image inputs directly on the next request, without storing the image in conversation history.
- Improved bilingual tool discovery and guidance for choosing file, search and command tools.

Windows packages do not have an Authenticode publisher signature. macOS packages are not Apple Developer ID notarized. Verify the release checksums and Minisign signatures.
