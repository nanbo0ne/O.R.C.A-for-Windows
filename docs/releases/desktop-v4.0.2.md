# O.R.C.A. Desktop 4.0.2 · Studio

## 简体中文

- **下一句预测默认开启。** 主对话成功回复后，应用会向同一模型额外发起一次短请求，预测你接下来可能想发的指令。能否获得建议取决于模型和权限，这次请求可能增加 token 用量。
- **先填入，再决定是否发送。** 输入框为空时，建议以灰字显示。按 Tab 只填入，不发送；按 Esc 忽略，直接打字也会让建议消失。
- **与离线补全分开控制。** 预测请求不包含未发送的草稿。可在输入框的加号菜单中单独关闭“下一句预测”，继续使用离线输入补全。

GitHub 的桌面稳定版工作流会自动构建 Windows、macOS 和 Linux 版本，三者均支持下一句预测。官网仅将 Windows 下载更新至 4.0.2 稳定版，macOS、Linux 和鸿蒙电脑的下载入口仍指向 `4.0.1-preview.1`。

升级前请保存工作并备份配置。Windows 稳定版沿用 Minisign 签名和 SHA-256 校验，未使用 Authenticode 发布者签名。Windows 可能显示“未知发布者”。

## English

- **Next message prediction is on by default.** After a successful reply in the main chat, the app makes one extra short request to the same model to suggest your next instruction. Availability depends on the model and permissions. This request may increase token usage.
- **Review before sending.** Suggestions appear in gray only when the composer is empty. Tab fills in the suggestion without sending it. Press Esc to dismiss it, or start typing and it disappears.
- **Offline completion stays independent.** Prediction requests exclude unsent drafts. You can turn off next message prediction in the composer's plus menu and keep using offline completion.

The GitHub stable release workflow automatically builds the desktop app for Windows, macOS and Linux. All three support next message prediction. On the website, only Windows downloads switch to stable 4.0.2. The macOS, Linux and HarmonyOS PC links still point to `4.0.1-preview.1`.

Save your work and back up settings before updating. Windows stable builds continue to use Minisign signatures and SHA-256 checksums. They do not carry an Authenticode publisher signature, so Windows may display an “Unknown publisher” warning.
