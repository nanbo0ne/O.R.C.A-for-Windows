# O.R.C.A. Studio 4.0.1 Preview 1

**这是实验性预览，不是稳定版。macOS、Linux 和 HarmonyOS 电脑均未经真机实测，可能存在安装、启动、界面及工具兼容问题。请先备份配置和会话，用独立系统用户和非敏感样例试用。** 本次不替换 Windows 4.0.0，不推送稳定通道更新。

## HarmonyOS 电脑 · 原生开发预览

这是独立的 ArkTS / ArkUI 客户端，目标设备为 2in1，兼容 SDK 5.1.0（API 18）。**不是手机应用，不是完整桌面 Agent，也不是可双击安装的商店版。**

- `O.R.C.A-HarmonyOS-PC-unsigned.hap`：未签名的 release 构建，供开发者检查。需要与包名匹配的证书、签名和相应设备授权，不能直接安装。
- `O.R.C.A-HarmonyOS-PC.zip`：完整 DevEco Studio 工程。解压后打开含 build-profile.json5 的目录，安装对应 SDK 并同步依赖。使用自己的开发者身份设置可用的 bundleName、调试签名和测试设备，重新构建 entry 并运行。不需要向项目提供密钥或证书。
- 填写可信的 HTTPS 网关（兼容 OpenAI Chat Completions），按需输入 API Key，读取模型列表或手动填写模型 ID。支持多轮文本对话、取消请求和失败后恢复草稿。会话及密钥不持久保存。
- 可从系统选择器选择一份不超过 256 KiB 的 UTF-8 文本。提问时，支持工具调用的模型可检索该文档，**命中的片段会发往所选网关**。只读，最多 4 轮工具调用。暂不支持终端、全盘访问、电脑控制、账号同步或 Windows 内嵌浏览器。

## macOS · 通用版

`O.R.C.A-macos-universal.dmg` 同时包含 Intel x86_64 和 Apple Silicon arm64，要求 macOS 12 或更新版本。打开磁盘映像，将 O.R.C.A 拖到「应用程序」。本包未经 Apple Developer ID 签名和公证，系统可能阻止运行。遇到安全提示请先停止安装，不建议关闭系统保护。

## Linux · x64 和 ARM64

用 `uname -m` 查看架构：x86_64 选 amd64，aarch64 选 arm64。需要图形桌面、GTK 3、WebKitGTK 4.1 和兼容的系统库。x64 在 Ubuntu 22.04 构建，ARM64 在 Ubuntu 24.04 构建；较旧系统可能不兼容。

- Debian / Ubuntu：使用对应的 DEB，例如 `sudo apt install ./O.R.C.A-linux-amd64.deb`，安装后在应用菜单或终端用 `orca-studio` 启动。包名为 `orca-agent`，不替换屏幕阅读器命令 `orca`。
- TAR.GZ：解压到单独目录，确认依赖后以普通用户运行 `./Orca`，不包含系统运行库。

macOS 和 Linux 采用桌面客户端及 Agent 内核。Windows 专用的内嵌浏览器控制不在本次支持范围，网页可用系统浏览器打开。两平台预览均不自动升级。请不要在生产服务器上试装。

## 核验和反馈

将所选文件的 SHA-256 与 `SHA256SUMS.txt` 中的同名条目对照。macOS 可用 `shasum -a 256 文件名`，Linux 可用 `sha256sum 文件名`。DMG、DEB 和 TAR.GZ 另附项目 Minisign 签名，不能代替操作系统的应用签名。鸿蒙 HAP 和工程只有 SHA-256 校验。

反馈时请附系统版本、CPU 架构、文件名、复现步骤和脱敏后的错误提示，不要附 API Key、证书或私人会话。
