# Product

## Platform

Windows 10/11 (amd64 and arm64) and macOS 14+ on Apple silicon (arm64). Both platforms are supported release targets.

## Stack

Both desktop apps use a pure-Go backend (`CGO_ENABLED=0`) and MyGo for native screenshot selection, translation bubbles, settings, and updates. Expanded MDict entries show their original layout in a system WebView when visible, with WebView2 on Windows. If the preview fails, the card shows the native text definition.

On macOS, `purego` and `purego/objc` bridge Accessibility selection with a guarded pasteboard
fallback, ScreenCaptureKit capture, Vision OCR, and system speech. Sotto runs
as an accessory app without a Dock icon. Nonactivating panels
appear in the current full-screen Space. Background translation results never
activate the app.

## Platform capabilities

| Capability | Windows | macOS |
| --- | --- | --- |
| Selection | UIA, guarded simulated copy | Accessibility, guarded simulated copy |
| Clipboard | Format snapshots and exclusion markers | Per-item snapshots and version-checked automatic restoration |
| Capture / OCR | GDI; PP-OCR with WinRT fallback | ScreenCaptureKit; Vision |
| Speech | SAPI | AVFoundation |
| Credentials | Credential Manager | Keychain |
| Default shortcuts | Ctrl+Alt+A/S/D/F/H | Option+A/S/D/F/H |
| Permissions | System access policies | Accessibility and screen recording |

Explicitly saved shortcuts remain unchanged, including earlier Alt+A/S/D combinations. Missing values use platform defaults; defaults are not inferred from saved values for migration.

Passive Mac results do not request focus. Explicit input/settings/screenshot actions request keyboard focus without activating the app. Application switches honor auto-hide; workspace changes end transient work and hide fixed bubbles while preserving their independent jobs for explicit restoration. Native focus and multi-display regression checks are documented in `e2e/macos.md`.

## Users

Chinese-first Windows and macOS users who translate while working in another app: selected text, a screen region (OCR), or text typed directly into the bubble. They compare several translation services at once and often need code-friendly identifier forms.

## Product Purpose

Sotto puts an always-available translation bubble beside the current task. A hotkey reads the selection or screenshot, the bubble sends the text to automatic services, and results stream in side by side. Manual services stay in the same order as compact cards until the user runs them. Success is a translation the user can read and copy without leaving the app they were in.

## Positioning

A local Windows and macOS utility that combines selection capture, OCR, and multi-provider translation in one transient bubble, including copy formats for camelCase, PascalCase, snake_case, CONSTANT_CASE, and kebab-case.

## Operating Context

- The global shortcuts use `Ctrl+Alt` on Windows and `⌥` on Mac. The default keys are `A` for typed input, `S` for OCR, `D` for selection, `F` to toggle Minimal Translation Mode, and `H` for Translation History.
- The bubble opens near the selection or screen region, hides on blur, and can be pinned.
- Settings live in a separate window; API keys live in the OS keyring, never in settings JSON.
- `Enter` translates; `Shift+Enter` inserts a newline.
- Theme follows the operating system by default. General settings can force light or dark appearance.

## Capabilities and Constraints

- Services: Bilibili IndexTranslate, SiliconFlow, Zhipu, DeepL, any OpenAI-compatible endpoint, Baidu, Volcengine, Tencent Cloud, Youdao, Youdao Dictionary & Translation, Microsoft Azure, Google (keyless gtx), and Offline Dictionary. Youdao Dictionary & Translation and Offline Dictionary use the dictionary card for English word lookups.
- OpenAI, SiliconFlow, and Zhipu support custom models with independent API keys. Defaults: `gpt-4o-mini`, `tencent/Hunyuan-MT-7B`, and `glm-4.7-flash`, respectively. Blank models restore defaults; pricing follows the provider. Connection tests require successfully saved settings.
- Selection translation preserves the clipboard when possible. Optional clipboard protection skips simulated copy when a full backup cannot be prepared. By default Sotto can still translate the selection, and the selected text may remain on the clipboard.
- Offline OCR defaults to PP-OCR with WinRT fallback on Windows and Apple Vision on macOS. Windows users can select Windows OCR directly in Settings → 文字识别. Screen OCR and both screenshot translation modes use the engine selected when capture starts. See the [runtime resource lifecycle](docs/resource-lifecycle.md) for engine retention and release.
- Optional online OCR supports multiple OpenAI-compatible vision endpoints and one configuration each for Baidu, Tencent Cloud and Volcengine. Testing uses a bundled sample. Selecting a service takes effect immediately for both screenshot actions. Restore previews the online destination and falls back to the local default if the selected service cannot be used.
- Screen snip: Sotto takes display snapshots before opening native selection overlays. OCR uses the selected pixels from the same snapshot shown in the preview. Interaction and visual tokens follow `DESIGN.md`.
- Window presentation: The translation bubble is frameless, fixed-width, skips the taskbar, and sizes dynamically to content within display bounds. Full lifecycle and state contracts follow `docs/translation-state.md`.
- General chat services can translate, polish, summarize, or run a custom prompt per service instance. Long translations are chunked and merged. Other modes use the full original input. Results stream into individual cards.
- English results expose the five naming styles as copy actions.
- Hard technical constraints: Windows and macOS, pure Go, `CGO_ENABLED=0`, pinned MyGo desktop/UI APIs and a project-owned purego macOS bridge, whitelisted dependencies.

## Brand Commitments

- Name: Sotto. UI copy is Chinese.
- Reusable brand system: a quiet, compact Windows surface with a neutral surface ladder, one blue accent, system sans type, 12–14 px corners, and a single speech-bubble S mark. The full specification lives in `DESIGN.md`.
- No country/flag icons in language selection.
- No third-party translation-platform logos in the bubble.
- No "open in browser" affordance in the bubble.

## Evidence on Hand

- `DESIGN.md` — reusable brand and bubble design tokens.
- `docs/translation-state.md` — window state, concurrency, and presentation lifecycle.
- `docs/hotkeys.md` — key combination parsing, registration transactions, and limitations.
- `docs/windows.md` — Windows Win32/COM architecture, UIA, clipboard exclusions, and GDI capture.
- `docs/macos.md` — macOS purego architecture, framework bridges, and window policies.
- `docs/resource-lifecycle.md` — idle deadlines, per-request ownership, and shutdown cleanup.
- `resources/windows/ocr/README.md` — Windows PP-OCR runtime assets, routing, and benchmarks.
- Running implementation: `internal/ui/bubble/view.go`, `internal/ui/settings/view.go`, `internal/ui/bubble/manager.go`.

## Product Principles

1. The result is the interface: translation text and copy actions outrank chrome.
2. Comparison is the feature: cards share one grammar so services are scanned, not deciphered.
3. Stay out of the way: open fast, hide on blur, never steal more attention than the task.
4. Local and private by default: keys stay in the OS keyring; no telemetry.
5. Keyboard first: translation and settings controls support keyboard access; service ordering uses pointer drag.

## Accessibility & Inclusion

- Maintain WCAG AA contrast in both themes, including muted action icons.
- Visible keyboard focus on every control.
- Respect the system’s reduced-motion preference; motion only communicates state.
- Chinese and English text must remain readable at 12–15 px in a compact desktop panel.
