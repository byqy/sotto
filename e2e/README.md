# Verification Entry Points

| Layer | Windows | macOS |
| --- | --- | --- |
| Shared logic and native UI Tester | `CGO_ENABLED=0 go test ./...` | `CGO_ENABLED=0 go test ./...` |
| Native engines / isolated system objects | Explicitly enable OCR and capture probes | Explicitly enable Vision, isolated pasteboard, and SCK probes |
| Desktop windows, focus, permissions, and multiple displays | [Windows acceptance](windows.md) | [macOS acceptance](macos.md) |

For subsystem architectures and platform integration details, see [Windows Architecture](../docs/windows.md) and [macOS Architecture](../docs/macos.md).

Tester does not create native windows; symbol loading does not prove actual selection capture or screen capture. Cross-compilation is not platform test execution. Default tests do not synthesize input, modify the general pasteboard, or capture the actual screen.

## Remote desktop selection

- Enable the selection button on both computers. Connect with Windows Remote Desktop or Windows App on macOS. Drag and double-click in a remote editor. Verify the remote button stays visible and translates the selection. On a native miss the viewer should log `fallback=skipped reason=remote_client` without sending copy. Repeat with UU Remote and Sunlogin.
- Use the explicit translation shortcut in the viewer. Check the usual copy fallback remains available when the shortcut is handled locally. Keep the viewer open in the background and repeat automatic selection in local Sublime Text. Verify the local button appears and clipboard protection still applies.
- The [client policy](../internal/selection/remote.go) matches the foreground executable or bundle ID. Check the process owning the session window when testing another client version. Browser tabs and renamed executables may be unidentified.

## SnipDo and PopClip

Build with `bun run build:extensions` on macOS or Linux. Install the matching Sotto build and open `build/extensions/Sotto.pbar` in SnipDo or `build/extensions/Sotto.popclipextz` in PopClip. Also check a custom Windows installation directory.

1. Disable Sotto's selection button, select bubble mode, and quit Sotto. Select a multiline passage with Chinese, emoji, quotes and shell punctuation, then click Sotto in the toolbar. Verify one resident instance starts and shows the selection once, without the input panel or an option to replace the original.
2. Keep Sotto running and enable bubble auto-hide. Repeat the action a few times. Check the source app keeps focus, the bubble stays visible after the toolbar closes, and a click outside dismisses it. Check that the input hotkey still opens a focused editor.
3. Switch to minimal mode and select `--settings`. Verify the overlay translates the literal text without opening Settings. Submit another selection while translation is in progress and check that the earlier request cannot overwrite it.
4. Send 18,001 non-whitespace characters through `--translate-stdin` in each mode. Check for the size warning and no partial translation. Confirm the clipboard is unchanged and an ordinary relaunch does not replay the request.
5. Quit Sotto, then pipe 1 MiB of ASCII text to `Sotto --translate-stdin`. Verify that the writer finishes without a broken pipe, Sotto shows the size warning, and the app stays running. Wait for the writer only.
6. Start Sotto from SnipDo or PopClip, dismiss the result, then open Sotto from Start or Launchpad. Verify the same process opens a focused input panel and the tray and hotkeys work. Type a draft and launch again. The draft must remain visible. Repeat in reverse order, starting from the desktop shortcut or Finder and selecting text with the extension. Check that the original process handles the selection and only one tray or menu bar icon remains.

## Native selection fallback

- With clipboard protection enabled and disabled, try text containing emoji and CJK in a standard Windows Edit control and in a macOS editor. Check the translation and clipboard. On a native fallback hit, logs show `edit hit=range` or `ax hit=range` and no clipboard transaction. Check read-only fields and verify password fields expose no text.
- In Sublime Text, drag and double-click to select text. Confirm the button still appears when only simulated copy works. Repeat in minimal mode and with the explicit shortcut. Confirm a changed selection cannot replace unrelated text.

## Idle resource acceptance

Repeat on Windows and macOS using the same settings and the [default idle deadlines](../docs/resource-lifecycle.md#idle-release). Sample the same process at startup, after feature use, shortly after the idle deadline, and again a few minutes later without new input. On Windows record private working set and commit size for the main process and any OCR workers; see the [OCR comparison guide](../resources/windows/ocr/README.md#windows-memory-and-latency-comparisons). On macOS record the Activity Monitor memory footprint.

- Enable the offline dictionary and look up an English word. Look up an unlisted English word before the first deadline, wait past the renewed dictionary deadline measured from that miss, then look up the original word again and compare the pronunciation and definitions. The [dictionary regression test](../internal/translate/dictionarydata/index_test.go) checks expiry and index rebuild directly.
- Import two MDX files matching the same headword. Scroll over a long entry with a mouse wheel or touchpad and continue past its copy button into the next card without moving the pointer. Check that a short entry fits its text and that an image loaded after layout expands the card. Follow an entry link, then go back and check the reading position. Switch to the second card, pin and hide the bubble, then restore it. Check the selected book reopens and that collapsing it releases its preview. Move one MDX and use **重新定位** in Settings to restore it in the same position.
- Enable the selection button. Show it, hide it, and wait for its deadline. Select new text and click the button. Verify the pointer placement and the translated selection. Repeat with the button visible across the previous deadline.
- Dismiss the unpinned translation bubble. Translate again before its deadline and verify that the bubble stays visible across the previous deadline. Dismiss it again, wait past the deadline, and verify that the next translation can create a new bubble.
- Play an utterance longer than the speech idle interval. Let it finish, wait a little past the deadline, and play another. Check for uninterrupted playback and correct voice selection after restart.

## Settings Backup and Restore

On both platforms, use a disposable OS account with test credentials and a temporary history database.

- Upgrade from v0.3.11 with recording off, unlimited retention, a cleared shortcut and a custom service. Restart twice and verify the preferences and service order survive in one `settings.json`.
- Save the default selection without a password and verify that it excludes credentials. Enable **包含服务凭证**, check that short or mismatched passwords block export, then confirm a valid password. Check that the dialog adds the extension once and the file hides settings and credentials. Repeat with no saved credentials and verify that settings remain encrypted.
- Reopen the encrypted file after restart and in another disposable account. Verify that a wrong password keeps settings hidden and the original password opens the preview. Repeat with a v1 password-protected file. Verify that export leaves the clipboard and credential store unchanged.
- Export only **翻译服务**. Check that the file excludes global preferences, hotkeys and OCR credentials. Restore it twice with matching local credentials. Verify the service order and models return without a credential prompt, and preferences and OCR stay unchanged.
- Change preferences after that restore. Open **恢复此备份** and check that all three sections are available, with no credentials. Restore just the service list and verify the later preferences survive. Then repeat with all sections selected and confirm the snapshot replaces subsequent edits.
- Check that **保留本机快捷键** starts unchecked on the same platform and checked across Windows and macOS. On registration failure, keep local shortcuts and retry the remaining preferences.
- Restore a legacy v0.4.0 backup. Check that OCR is absent from the selection and the online engine stays active. Verify startup and history preferences remain local, even with shorter retention in the file.
- Restore translation and OCR services with **恢复服务凭证** unchecked. Verify missing credentials can be added under **待配置** and OCR falls back to a local engine. Repeat with the switch enabled and verify the selected online OCR engine resumes after restart.
- Verify the preview names automatic translation hosts and the online OCR destination. Deselect each section and check its warning disappears. Check that replacing lists drops local-only configurations but leaves their credentials in the system store.
- Restore a file with several conflicting credentials. Check that a single prompt lists all conflicts and shows changed addresses, including different proxy paths on the same host. Cancel and verify nothing changed. Retry keeping local credentials, then replacing them. Verify each key stays paired with its destination and a partial account cannot overwrite a complete account.
- Restore a different OpenAI endpoint twice while keeping the local key. Restart and check that the imported endpoint never uses that key. A fresh install’s unused template must not redirect an existing credential. Restoring an identical credential should require no overwrite prompt.
- Replace lists containing custom translation and OCR endpoints, restart, and restore the automatic snapshot. Verify removed custom endpoints return with their settings and require fresh credentials when their previous address cannot be verified. Confirm the same behavior when opening the snapshot through the ordinary file picker. Matching local accounts should still work.
- On Windows, keep a disposable custom service key in the OS vault but remove the corresponding settings from the test profile. Restore the settings-only backup twice. Confirm one pending service remains after restarting, and testing it never sends the old key to the imported address.

## Translation History

Run the SQLite acceptance cases and the native UI Tester on the host. The tests use temporary history databases and a fake clipboard.

```bash
CGO_ENABLED=0 go test ./internal/history ./internal/ui/history ./internal/ui/settings ./internal/app -run '^TestHistory' -count=5
```

On macOS, use the SQLite library from a production bundle to verify its actual load and database operations separately from window behavior.

```bash
CGO_ENABLED=0 bun run build:mac -skip-dmg -skip-notarize
MYGO_NATIVE_SQLITECORE="$PWD/build/darwin-arm64/Sotto.app/Contents/Resources/libSqlitecore.dylib" \
  CGO_ENABLED=0 go test ./internal/history -count=1 -v
```

On Windows, verify the architecture-specific package includes `Sqlitecore.dll` beside `Sotto.exe`. With that package on an interactive Windows desktop, check history creation and readback after restart.

- In an external editor, translate at least two entries. Open **翻译历史** from the tray/menu bar and a global shortcut; press the shortcut again while open to confirm it closes and returns focus. Verify the panel shortcut likewise closes a visible transient input panel (without closing pinned, selection, or OCR bubbles).
- Dismiss all Sotto windows after recording a translation. With Sotto in the tray, check that its process still has `sotto.db` open using Process Explorer on Windows or `lsof` on macOS. Reopen history and copy the saved result. Disable recording and confirm earlier entries remain accessible.
- Type a search quickly and press Enter before the filter settles: it must not copy a result from the previous query. Search for a phrase found only in a later provider's translation, clear search via its `×` button, use Up/Down to select an original, and press Enter. Verify history closes, focus returns to the editor, and pasting yields the first stored provider's complete translation (including newlines).
- Look up **water** with **有道查词与翻译**. In the same app session, speak the source with the system voice, play the British and American recordings in quick succession, then speak the source again. Verify each switch starts the selected playback and stops the previous one. On Windows, `SOTTO_TEST_SAPI=1` enables the corresponding native `TestSAPIIntegration` check with a silent MP3. Compare **复制词条** with the text copied from history, including both transcriptions and bilingual examples. Disconnect the network and use history to speak the headword with the system voice. Check the offline dictionary’s single speaker button as well.
- Open history across multiple displays (including displays left/above primary and mixed scales) to confirm placement and saved-bounds preservation. Check the borderless search bar at the top: drag blank space around search to move, resize from edges, and close via the `×` button without changing the clipboard.
- Verify outside click and app-switching dismiss history without copying, while clicking search, **换源翻译**, or the clear-history confirmation keeps it open. With a Chinese IME, confirm Up/Down/Enter during composition do not copy or close, while Escape after composition closes without copying. Double-click an original, copy the original (`复制原文`), copy per-provider results, copy English naming chips (`aB`/`AB`/`a_b`/`A_B`/`a-b`), and collapse/expand result titles; confirm the window stays open and shows toast/checkmark feedback.
- Verify **换源翻译** lists enabled services missing a result for their current mode in order, offers **词典** for single English words with the bundled dictionary, and also for single-line entries up to 100 characters with an imported dictionary (including phrases and non-English headwords), and hides once all eligible services have results. Verify **重译** updates only that service, disabled services remain copyable, switching entries keeps retry feedback scoped, offline retry stays layout-stable without button/icon flicker, and closing mid-request still saves when recording is on.
- Dismiss a normal input bubble immediately after a completed translation appears. Reopen history and verify the completed result is saved; closing before completion must not record partial text.
- Restart the packaged app to verify persistence, provider order, pagination counts, turning off recording without losing existing rows, retention-shortening confirmation, single/full deletion, and quitting from tray/menu bar while open. On macOS, confirm no Dock icon or Space jump; on Windows, confirm foreground focus returns to the editor.

## Tray Click Actions

- Set **点击托盘图标** to the input panel and then to history. For each, verify that the first left-click opens the window, the second closes it, and the third reopens it. The corresponding shortcut should still toggle the window.
- On Windows, repeat with the **托盘菜单** action. Verify that left-click closes the menu whether it was opened by left-click or right-click. The next left-click opens it again. Check all three actions with the icon on the taskbar and in the notification-area overflow.
- With the pointer over the icon, switch away from the window via keyboard, then immediately left-click the icon. It should reopen on the first click. Repeat after opening and dismissing the tray context menu (right-click on Windows; right-click or Control-click on macOS).

## Clearing Global Shortcuts

On Windows and macOS, assign an available combination to a shortcut. Verify another application cannot register it as an exclusive global shortcut while Sotto holds it. Click **清除** in **设置 → 快捷键** and verify the row shows **未绑定**. While Sotto is still running, register the same combination in the other application and confirm it receives the shortcut. Restart Sotto with the other application still holding it. Verify the row stays unbound without a registration error. Release the combination in the other application and rebind it in Sotto.

Clear the selection shortcut and verify the tray or menu-bar hint shows **快捷键未绑定**. With **划词后显示翻译按钮** enabled, select text with the mouse and use the button to translate.

## Settings Navigation and Drafts

- At the minimum window size, scroll **翻译行为**, switch to **文本处理**, and return. Check that each page keeps its position. Use Tab and Space on a switch, then click its label and verify each interaction toggles it once.
- Edit global instructions and a service without saving, then close Settings. Verify the window closes without a prompt and reopens with only saved values. Repeat after submitting a save and check that the write completes.
- Edit two services, start adding another, press Esc and verify the new form closes immediately. Verify the other drafts survive. Switch tabs without a dialog, check the “未保存” hint and return to the same service. Verify the edits survive, then quit from the tray with the drafts still open and verify the process exits.
- Enter more than five lines in both instruction editors. Check that the text scrolls inside each field and the variable buttons stay in place.Switch between **翻译行为** and **翻译服务** and verify each editor retains its own draft.

## Settings Window on Multiple Displays

- Minimize Settings on one display, then open it from the tray/menu bar on another. A normally sized window should fit the second display on the first click. A window that was maximized before minimizing should stay maximized; opening a full-screen Settings window should not resize it.
- Leave the pointer on another display and use the keyboard to open **启用翻译源** in history or **配置翻译服务** in a translation bubble. A normally sized Settings window should open on the source window's display, even when reusing a window already open elsewhere. Maximized and full-screen Settings windows should stay on their current display.

## AI service modes

- Enable a general chat service alongside an ordinary translation service. Switch among **翻译**, **润色**, **总结** and **自定义**, edit each prompt, save and reopen. Check that switching back restores each prompt. Insert variables at a selection and at the caret. Verify an empty custom prompt blocks saving.
- Select a formatted document longer than 1,800 characters. Check that the translation follows cleanup settings, the summary covers the full input, and the polish card preserves the original language. Check speech, copy and replacement on a completed polish card. Summaries should have no replacement action.
- Run the same input and language direction again after changing the service mode. Search for each result in history, copy both and retry the original task. Confirm the other result and the configured mode survive. Check minimal mode skips the non-translation service.
- Round-trip these settings through a settings-only backup and an encrypted backup with disposable credentials. Verify the service retains its selected mode and each prompt.

## Minimal Translation Mode

On each desktop platform, verify the following for **简约翻译模式**.

- Switch modes from the tray menu, **翻译行为** settings, and the configured shortcut. Reopen the menu to verify its checkmark after each switch. The same tray item should show a filled speech bubble in bubble mode and an outlined bubble in minimal mode. On light and dark Windows taskbars, check for a white S in the filled blue bubble and a blue S on a translucent white fill in the outlined bubble. Both icons should be transparent outside the bubble. On macOS, verify both follow the menu bar tint. Hover to confirm the mode name, then restart in minimal mode and verify the outlined icon appears immediately.
- With the mode off and another app focused, enable it using `⌥F` on macOS or `Ctrl+Alt+F` on Windows. Verify focus stays in the source app and the **翻译行为** settings switch shows the mode is on. Restart Sotto while the mode is on and verify it is still enabled. Use the shortcut to turn it off. Check that switching in either direction by shortcut or tray menu shows no status popup. Record a custom binding in Shortcuts and verify it takes effect.
- With **简约浮层自动隐藏** off (the default), keep two translations open from different selections, including a request that completes after the next selection. Drag and scroll each independently. The first presentation leaves focus in the source app, a right-click closes its own result, and Escape closes the focused result.
- Enable **简约浮层自动隐藏** in **翻译行为** settings and restart Sotto. Verify the switch is still on. Show a long result, drag it, and scroll inside it. It should stay open. Click another app's window and verify the result closes. Repeat using the keyboard to switch apps with the result visible.
- With auto-hide on and a result visible, select different text using the keyboard. Press the selection translation shortcut and verify the old result closes immediately. For a slow request, enable history recording and translate text that is new to history. While the first request is still loading, open the manual input panel using its shortcut. Verify the old result stays closed and the canceled text has no history entry. Repeat using the selection translation shortcut on different text to interrupt the slow request.
- With auto-hide on, start a screenshot while a result is visible. Verify the result closes when the screenshot starts and stays closed after you press Escape to cancel the selection. Repeat while a translation is still loading and verify its result never appears afterward.
- With auto-hide on and then off, trigger selection translation without selecting text in an external editor. Verify the error appears in the translation overlay near the pointer.
- With a slow service, verify the loading dots appear after a short delay and the same window shows the result. Close a loading window and verify no result appears for that request. With Reduce Motion enabled, the loading dots stay still.
- With a streaming service, verify the first translated text replaces the waiting state and more text arrives in the same window. Scroll back while it is generating and verify the reading position is preserved. Close another streaming result and verify its late updates do not reopen it.
- Translate a long paragraph. Verify the 320-DIP width limit and six-line viewport, then scroll to the end without a visible scrollbar. Check the display edge, mixed scaling and, on macOS, a full-screen Space.
- On macOS with auto-hide off, switch apps within the same Space and verify results remain, then switch Spaces or put the display to sleep and verify old results have closed and pending translations do not reappear.
- With auto-hide off, capture a region previously covered by a translation. Existing results should be absent from the screenshot and restored after submitting or canceling the capture. Move a result or scroll it before starting the capture so its restored position and scroll offset can be checked.
- Verify the selected service follows saved service order. With auto-hide off, keep a completed overlay and a streaming overlay visible, then disable the mode. Both should stay in place, the stream should finish in its original overlay, and the next selection should open a full bubble. Repeat using **翻译行为** settings. Toggle while selecting a screenshot region and verify that submitting it still uses the mode in effect when the snip started. Confirm the manual-input shortcut still opens the full panel, and quit from the tray with multiple results visible.

On an interactive Windows desktop, the native first-frame regression test opens a short translation near the bottom of the work area and checks that the card appears with input enabled and without taking focus.

```powershell
$env:SOTTO_DESKTOP = "1"
$env:CGO_ENABLED = "0"
go test ./internal/ui/overlay -run '^TestOverlayAppearsNearWorkAreaBottom$' -v
Remove-Item Env:SOTTO_DESKTOP
```

Regular Windows CI runs noninteractive tests, ONNX runtime/model preflight, repeated WinRT worker requests, e2e vet, and DPI initialization checks on x64. It builds both Windows architectures without installers and checks that each package contains the executable and OCR assets. Regular macOS CI runs noninteractive tests, native image conversion, Vision recognition, and isolated pasteboard tests. It builds and verifies an ad-hoc signed app and DMG and checks that Windows OCR assets are excluded. Full desktop acceptance requires an interactive session, the appropriate permissions, and hardware.

For POSIX shell examples on Windows, set each variable separately in PowerShell with `$env:NAME = "value"` before running the command.
