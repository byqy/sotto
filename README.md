<p align="center">
  <img src="resources/icons/app/app-icon.png" width="88" height="88" alt="Sotto logo">
</p>

<h1 align="center">Sotto</h1>

<p align="center">
  <strong>划词、截图、多引擎同屏对比——为 Windows 与 macOS 打造的轻量桌面翻译助手</strong>
</p>

<p align="center">
  <strong>简体中文</strong> · <a href="README_EN.md">English</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Platform-Windows%2010%2B%20%7C%20macOS%2014%2B-blue" alt="Platform">
  <img src="https://img.shields.io/badge/Pure%20Go-Native%20UI-00ADD8" alt="Pure Go Native">
  <img src="https://img.shields.io/badge/Privacy-Zero%20Telemetry-success" alt="Zero Telemetry">
  <img src="https://img.shields.io/badge/License-GPL--3.0-lightgrey" alt="License">
</p>

<p align="center">
  无感划词 · 本地离线 OCR · 多引擎流式对比 · 简约无打扰浮窗 · 开发者命名转换
</p>

<p align="center">
  <img src="docs/images/modes-preview.png" width="100%" alt="Sotto 气泡模式与简约翻译模式预览">
</p>

## 核心亮点

### 1. 双重形态：深度对照，或安静阅读
- 完整气泡模式：同时查看多个服务的流式结果，也可按需执行单个服务，支持折叠、重试、固定气泡、朗读和一键用译文替换选中文本。
- 简约翻译模式：划词或截图直接在目标旁浮现纯译文浮窗，支持多个结果独立并存、自由拖拽与平滑滚动，阅读外文文档或对照数据时零干扰；输入快捷键随时仍可呼出完整气泡。

### 2. 为代码与高频读写打磨的细节
- 截图识字：框选屏幕区域即可提取文字，默认在本机识别，直接在气泡中校对、复制，全程无需调用翻译服务。
- 一键生成变量名：英文释义可直接复制为 `camelCase`、`PascalCase`、`snake_case`、`CONSTANT_CASE`、`kebab-case` 五种编程命名格式。
- 智能文本预处理：在「设置 → 文本处理」中按需开启自动拆分驼峰/下划线标识符、剥离代码注释与 Markdown 符号、自动合并 PDF/文档断行，告别手动整理文本。
- 按原文或译文搜索本地历史，方向键选中记录，回车复制首条译文，也支持朗读和换源翻译。

### 3. 原生轻量，隐私从不妥协
- 纯 Go 原生界面：全栈 `CGO_ENABLED=0` 构建，无需捆绑浏览器运行时，仅在查看导入的 MDict 词条时按需调用系统 WebView（Windows 为 WebView2）；macOS 无 Dock 图标、菜单栏常驻，译文浮窗默认不抢占当前窗口焦点，失焦即收。
- 无感划词，守护剪贴板：优先通过系统无障碍接口（Windows UIA / macOS AX）直接读取选中文本，尽最大可能保持原剪贴板内容完整；也可开启「划词时保护剪贴板」，在无法完整备份时跳过模拟复制。
- 截图 OCR 默认在本机运行，macOS 使用 Apple Vision，Windows 使用内置的 PP-OCR。若 PP-OCR 启动失败，会自动切换到 Windows OCR，也可在「设置 → 文字识别」中直接选择 Windows OCR。
- 可在「设置 → 文字识别」中添加 OpenAI 兼容视觉模型、百度 OCR、腾讯云 OCR 或火山引擎 OCR，凭证与翻译服务分开保存。
- 测试在线识别服务时仅发送内置示例图。启用后，截图识字和截图翻译会将框选的图片发送给该服务，可能产生费用。
- 内置离线英汉词典可秒查单英文词的音标与释义，也支持在「设置 → 翻译服务 → 词典」导入本地 MDX/MDD 词典，离线展示原版排版与配套音频。
- 零遥测与系统级密钥托管：无任何埋点上报，所有 API 密钥均加密存储在 Windows 凭据管理器或 macOS 钥匙串中。

<p align="center">
  <img src="docs/images/dictionary-history-preview.png" width="100%" alt="Sotto 词典查词与本地翻译历史预览">
</p>

## 翻译引擎与能力

可在「设置」中一键开关任意引擎、拖拽排序卡片，或配置自定义大模型接口：

| 分类 | 支持服务 | 亮点说明 |
| :--- | :--- | :--- |
| 免密钥 · 即装即用 | 离线词典、有道查词与翻译、Bilibili (Index)、Google 翻译、Magpie | 离线词典（内置 + 导入 MDX/MDD）免网可查，在线查词支持英/美音发音与双语例句；Magpie 可自动发现本地网关模型与路由 |
| AI 大模型 | OpenAI 兼容接口、硅基流动 (SiliconFlow)、智谱 AI (Zhipu) | 支持流式输出、自定义 Base URL / 模型名与自定义翻译指令（可全局配置或按服务覆盖），轻松接入 DeepSeek、Qwen、GLM 等 |
| 专业机翻 API | DeepL (Free / Pro)、火山引擎、百度翻译、腾讯云 TMT、网易有道、微软 Azure | 按需填写自有密钥，稳定高速对照 |

### 自动翻译，按需总结

在「设置 → 翻译服务」中，新服务默认自动执行，你可以保留 Google 翻译的默认设置，把一个 AI 服务设为「总结」并关闭「自动执行」。划词后先看译文，需要摘要时再点击完整气泡里对应卡片上的「执行」。

简约模式只使用第一个可用的自动翻译服务，跳过手动执行的服务、离线词典和非翻译模式。

### AI 处理模式与提示词

支持的 AI 服务可分别选择**翻译**（默认）、**润色**、**总结**或**自定义**。润色会保留原文语言，总结默认使用原文语言，也可以在补充指令中指定输出语言。

自定义模式可使用内置模板，也可以直接写提示词，例如 `将以下内容从 {{source}} 翻译成 {{target}}，保留代码块：{{text}}`。

`{{source}}` 代表源语言（自动检测时为 `auto`），`{{target}}` 代表目标语言，`{{text}}` 代表原文。省略 `{{text}}` 时，Sotto 会自动在提示词末尾附上原文。

> 润色、总结和自定义模式会发送完整原文。提示词会随设置备份，请勿写入密钥。

## 快捷键与上手

每个全局快捷键都可以在「设置 → 快捷键」中单独设置或清除，「截图识字」默认未绑定，首次使用前需自行设置。

| 功能 | Windows 默认 | macOS 默认 | 作用 |
| :--- | :--- | :--- | :--- |
| 翻译面板 | `Ctrl + Alt + A` | `⌥ Option + A` | 呼出 / 关闭输入气泡，`Enter` 翻译、`Shift + Enter` 换行 |
| 截图翻译 | `Ctrl + Alt + S` | `⌥ Option + S` | 框选屏幕任意区域，识别文字并即时翻译 |
| 划词翻译 | `Ctrl + Alt + D` | `⌥ Option + D` | 直接读取当前选中的文本，在光标旁弹出结果 |
| 截图识字 | 未绑定 | 未绑定 | 框选后按 `Enter` 复制并关闭气泡，点击「复制原文」则保留气泡 |
| 简约翻译模式 | `Ctrl + Alt + F` | `⌥ Option + F` | 在“完整气泡”与“纯译文浮窗”间切换后续划词/截图的呈现形态 |
| 翻译历史 | `Ctrl + Alt + H` | `⌥ Option + H` | 打开 / 关闭「翻译历史」，支持检索、复制和换源翻译 |

- 划词按钮：可在设置中开启「划词后显示翻译按钮」，鼠标选中文字后点击选区旁按钮直接翻译。
- 气泡窗口：失焦自动收起，点击右上角图钉可钉住常驻；按 `Esc` 关闭。
- 简约浮窗：按住任意位置拖拽，长文内部滚动，按 `Esc` 或鼠标右键关闭，也可在设置中开启失焦自动隐藏。

### SnipDo / PopClip 划词翻译

1. 从 [发布页](https://github.com/doyuli/sotto/releases/latest) 下载 SnipDo（Windows）的 `Sotto.pbar` 或 PopClip（macOS）的 `Sotto.popclipextz`，双击安装并启用。
2. 选中文字，点击工具栏中的 **Sotto**，应用会自动启动并按当前设置显示气泡或简约浮窗。扩展不支持替换原文。

若按钮重叠，可在「设置 → 翻译行为」中关闭「划词后显示翻译按钮」。

## 设置备份与恢复

在「设置 → 通用 → 设置备份」中点击「备份设置」，默认选中通用、翻译行为、翻译服务、文字识别、快捷键和文本处理，可按需取消勾选。

点击「从备份恢复」并打开 `.sotto-backup` 文件后，还可以只恢复其中一部分。

- **服务凭证**默认不导出，可分别勾选翻译服务和文字识别的凭证，用一个密码加密整个文件。
- **分享普通备份**前，请检查文件中的服务地址和提示词等私密内容。
- **恢复服务**时默认保留本机独有的服务，也可以勾选「替换所选服务列表」来移除这些服务。
- **凭证冲突**时可为每个服务选择保留或覆盖本机凭证。若服务地址不匹配，Sotto 不会将本机密钥发送到新地址。
- **翻译服务**缺少凭证时，可在「翻译服务 → 待配置」中补全。
- **文字识别**会在凭证齐全时自动启用备份中选用的在线服务，缺少凭证时保留服务配置，暂用本机识别。
- **跨系统恢复**时默认不选快捷键，翻译历史、本地词典、开机自启和历史记录设置始终留在本机。

Sotto 只保留一个回退点，如需**回退**，请在同一页面点击「恢复此备份」。自动备份不含凭证，无法找回被覆盖的密钥。

- 偏好和快捷键只回退上次恢复时改动的项目。
- 翻译服务列表整体回退，文字识别引擎和对应的服务列表一起回退。

Sotto 支持读取旧版的普通和加密备份，按功能导出的备份需用支持此功能的版本打开。

## 下载与安装

前往 [GitHub Releases](https://github.com/doyuli/sotto/releases/latest) 下载对应安装包：

| 系统 | 架构 | 安装包 |
| :--- | :--- | :--- |
| Windows 10 / 11 | x64 (`x86_64`) | `sotto-setup-<version>-amd64.exe` |
| Windows 10 / 11 | ARM64 (`arm64`) | `sotto-setup-<version>-arm64.exe` |
| macOS 14+ | Apple Silicon (`arm64`) | `sotto-<version>-arm64.dmg` |

<details>
<summary>macOS 首次启动指引（权限与安全性放行）</summary>

1. 安全性放行：当前 macOS 安装包采用 ad-hoc 签名，若拖入 `Applications` 后首次打开时被拦截，请前往「系统设置 → 隐私与安全性」点击“仍要打开”（详见 [Apple 官方说明](https://support.apple.com/zh-cn/102445)）。
2. 系统权限：划词翻译需要「辅助功能 (Accessibility)」权限；截图 OCR 需要「屏幕录制 (Screen Recording)」权限。

</details>

## 本地开发与构建

需要 [Go](https://go.dev/) >= 1.27.3 与 [Bun](https://bun.sh/)：

```bash
bun install                 # 安装 MyGo CLI 工具链
bun run dev                 # 启动热重载桌面开发环境
CGO_ENABLED=0 go test ./... # 运行单元测试与 UI 回归用例
bunx mygo vet .             # 检查 MyGo 原生组件与生命周期规范
```

<details>
<summary>发布构建与端到端测试</summary>

```bash
bun run build:win   # 构建 Windows x64 / arm64 可执行文件、OCR 资源与 NSIS 安装包
bun run build:mac   # 构建 Apple Silicon .app 与 DMG（需在 macOS 下运行）
bun run build:extensions  # 打包两个划词扩展到 build/extensions（需要 sh 和 zip）
```

- 单独构建 Windows 单架构可使用 `bun run build:win:x64` 或 `bun run build:win:arm64`（附加 `-skip-installer` 可跳过安装包生成）；macOS 本地验证可用 `bun run build:mac -skip-dmg -skip-notarize`。
- 平台原生探针与桌面端到端验收请参阅 [e2e/README.md](e2e/README.md)。
- 其他工具可用 `--translate-stdin` 调用 Sotto，写入 UTF-8 文本（最多 18,000 个字符）后关闭标准输入，无需等待进程退出。

</details>

---

## 致谢

- [Easydict](https://github.com/tisfeng/Easydict)：为 Sotto 的设计交互与多服务对比体验提供了灵感与范式。
- [Mygo](https://mygo.egoist.dev/)：提供了轻量优雅的 Go 桌面 UI 应用框架支持。
- [LINUX DO](https://linux.do/)：社区为 Sotto 提供了支持。

---

## 开源许可

GPL-3.0-only，详见 [LICENSE](LICENSE)。
