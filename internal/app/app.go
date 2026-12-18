package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/design"
	"sotto/internal/history"
	"sotto/internal/hotkey"
	"sotto/internal/keys"
	"sotto/internal/langdetect"
	"sotto/internal/mdict"
	"sotto/internal/naming"
	"sotto/internal/platform"
	"sotto/internal/selection"
	"sotto/internal/speech"
	"sotto/internal/translate"
	"sotto/internal/ui/bubble"
	"sotto/internal/ui/overlay"
	"sotto/internal/ui/settings"
	"sotto/internal/ui/snip"
	"sotto/internal/usermessage"
)

// application is the app's state: the settings, the credential store,
// the bubble windows and the settings window. Its mutex guards the
// fields and is never held across a call that waits for the main thread.
type application struct {
	cfgPath       string // Empty when startup could not load the user settings.
	configWriteMu sync.Mutex

	mu              sync.Mutex
	cfg             config.Settings
	hotkeys         map[string]string // action → the accelerator in force
	hotkeyErrors    map[string]string
	shortcutBackend hotkey.Backend
	entry           entryGate
	settingsWin     *mygo.Window
	settingsView    *settings.View
	history         *history.Store
	historyCtx      context.Context
	stopHistory     context.CancelFunc
	historyWin      *mygo.Window         // main thread only
	focusHistory    func(mygo.Rectangle) // main thread only
	refreshHistory  func()               // main thread only
	dismissHistory  func()               // main thread only
	quitting        bool

	bubbles         *bubble.Manager
	speaker         *speech.Speaker
	mdict           *mdict.Library
	overlays        overlay.Manager
	minimalJobs     map[int64]*minimalJob // main thread only
	snip            *snip.Manager
	selectionButton selectionButton

	tray            *mygo.Tray      // main thread only
	trayMenuOpen    bool            // main thread only, while Windows tracks a left-click popup
	lastTrayDismiss trayAutoDismiss // main thread only
	keys            credentialStore
}

type trayAutoDismiss struct {
	kind  string
	press selection.PrimaryPress
}

func newApplication() *application {
	return &application{keys: keys.Store{}, snip: &snip.Manager{}}
}

// isQuitting reports whether a quit is under way. The bubbles' OnClose
// handlers let their close through then: mygo's quit sequence closes
// every window and aborts as soon as one prevents its close, so a bubble
// hiding instead of closing would keep the app from ever exiting.
func (a *application) isQuitting() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.quitting
}

// Return a writable path only after loading the user's own settings succeeds.
func loadUserSettings(dir string, pathErr error) (config.Settings, string, bool, error) {
	if pathErr != nil {
		return config.Default(), "", false, fmt.Errorf("locate user settings: %w", pathErr)
	}
	path := filepath.Join(dir, "settings.json")
	cfg, reset, err := config.LoadWithStatus(path)
	if err != nil {
		return cfg, "", false, err
	}
	return cfg, path, reset, nil
}

// ready assembles the app on the main thread once MyGo is up.
func (a *application) ready() {
	dir, pathErr := mygo.App.Path(mygo.PathUserData)
	if pathErr == nil {
		library, err := mdict.OpenLibrary(filepath.Join(dir, "mdict-paths.json"))
		if err == nil {
			err = mygo.Protocol.Handle(mdict.Scheme, library)
		}
		if err != nil {
			log.Printf("initialize MDict: %v", err)
		} else {
			a.mdict = library
			mygo.App.OnQuit(func() {
				mygo.Protocol.Unhandle(mdict.Scheme)
				library.Close()
			})
		}
	}
	cfg, path, reset, err := loadUserSettings(dir, pathErr)
	a.cfgPath = path
	if err != nil {
		log.Printf("settings: %v", err)
		a.notify("Sotto", usermessage.Format("无法加载设置", err))
	} else if reset {
		a.notify("设置文件损坏", "原文件已保存为 settings.json.bak，已恢复默认设置并暂停历史记录，可在「通用」中从备份恢复")
	}
	cfg.Hotkeys = canonicalHotkeys(cfg.Hotkeys)
	a.cfg = cfg
	mygo.Theme.SetSource(mygo.ThemeSource(cfg.Appearance.Theme))
	a.startHistory(cfg.History)

	updater.SetAutomaticChecks(cfg.App.AutoUpdate)
	if a.cfgPath != "" {
		if err := mygo.App.SetOpenAtLogin(cfg.App.OpenAtLogin); err != nil {
			log.Printf("set open at login: %v", err)
		}
	}
	// A tray app: the last window closing hides to the tray, it does not
	// quit. Without a listener mygo quits; with one it keeps running.
	mygo.App.OnWindowAllClosed(func() {})
	// Mark the quit so the bubbles' OnClose handlers let it close them
	// (OnBeforeQuit runs before the quit sequence closes the windows).
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		a.mu.Lock()
		a.quitting = true
		sv := a.settingsView
		a.mu.Unlock()
		a.entry.cancel()
		a.selectionButton.dismiss()
		a.stopMinimalJobs()
		a.snip.HideStale()
		if sv != nil && !sv.PrepareQuit(mygo.App.Quit) {
			e.PreventDefault()
		}
	})
	a.speaker = speech.New()
	mygo.App.OnQuit(a.speaker.Close)
	a.bubbles = bubble.NewManager(a.isQuitting, bubble.Actions{
		Speak:               a.speaker.Speak,
		PlayAudio:           a.speaker.PlayAudio,
		Run:                 a.runTranslation,
		Settings:            a.settings,
		StartOCR:            a.startEntry,
		OpenSettings:        a.showSettings,
		OpenServiceSettings: a.showServiceSettings,
		AdjustBodyFontSize:  a.adjustBodyFontSize,
		OnInputAutoHide:     func(press selection.PrimaryPress) { a.recordTrayAutoDismiss(config.TrayActionPanel, press) },
		ReplacementFeedback: a.overlays.ShowStatus,
	})
	mygo.Screen.OnDisplaysChanged(a.bubbles.RefreshDisplays)
	a.overlays.AdjustBodyFontSize = a.adjustBodyFontSize
	a.overlays.SetBodyFontSize(cfg.Appearance.BodyFontSize)
	a.overlays.SetAutoHide(cfg.Translation.Minimal.AutoHide)
	mygo.Screen.OnDisplaysChanged(a.overlays.RefreshDisplays)
	a.snip.IsQuitting = a.isQuitting
	a.snip.Done = a.snipDone
	a.snip.Failed = a.snipFailed
	a.snip.SuspendResults = a.overlays.Suspend
	a.shortcutBackend = hotkey.NewBackend()
	a.snip.RegisterEscape = a.shortcutBackend.RegisterEscape
	mygo.Screen.OnDisplaysChanged(a.snip.RefreshDisplays)
	a.readyPlatform()
	mygo.App.OnQuit(a.shortcutBackend.Close)
	if err := a.applyHotkeys(cfg.Hotkeys); err != nil {
		a.notify("Sotto", err.Error())
	}
	a.setUpTray()
	a.updateSelectionButton()
	mygo.App.OnQuit(a.selectionButton.shutdown)
	mygo.Screen.OnDisplaysChanged(a.selectionButton.dismiss)
	a.mu.Lock()
	log.Printf("ready: hotkeys in force: %v", a.hotkeys)
	a.mu.Unlock()
}

// settings returns a copy of the current settings.
func (a *application) settings() config.Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

// Ordinary form saves must not overwrite preferences committed independently.
func (a *application) updateSettings(s config.Settings) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()

	current := a.settings()
	s.Translation.DisplayMode = current.Translation.DisplayMode
	s.Translation.Instructions = current.Translation.Instructions
	s.App.OpenAtLogin = current.App.OpenAtLogin
	s.History = current.History
	requested, online := s.OCR.Find(s.OCR.Engine)
	actual, _ := current.OCR.Find(s.OCR.Engine)
	if requested != actual {
		return usermessage.New("文字识别服务已更改，请重新选择")
	}
	// A settings-only restore may have imported the endpoint without its keys.
	if online && s.OCR.Engine != current.OCR.Engine {
		if _, err := a.ocrCredentials(context.Background(), settings.OCREdit{Service: actual}); err != nil {
			return err
		}
	}
	s.OCR.Services = current.OCR.Services
	s.Hotkeys = current.Hotkeys
	s.Appearance.BodyFontSize = current.Appearance.BodyFontSize
	// The ordinary form owns the service list. Editors save their options separately.
	s.Services = current.Services.ApplyLayout(s.Services)
	return a.saveSettings(config.Normalize(s))
}

func (a *application) setMinimalTranslation(enabled bool) error {
	_, err := a.updateMinimalTranslation(func(bool) bool { return enabled })
	return err
}

func (a *application) updateMinimalTranslation(update func(bool) bool) (bool, error) {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()

	cfg := a.settings()
	previous := cfg.Translation.IsMinimal()
	cfg.Translation.SetMinimal(update(previous))
	if cfg.Translation.IsMinimal() == previous {
		return previous, nil
	}
	if err := a.saveSettings(cfg); err != nil {
		return previous, err
	}
	return cfg.Translation.IsMinimal(), nil
}

// saveSettings commits settings while the caller holds configWriteMu.
func (a *application) saveSettings(s config.Settings) error {
	if err := a.persistSettings(s); err != nil {
		return err
	}
	a.applySettings(s)
	return nil
}

var errSettingsReadOnly = usermessage.New("本次启动未能加载设置，请解决文件问题后重启 Sotto")

func (a *application) persistSettings(s config.Settings) error {
	if a.cfgPath == "" {
		return errSettingsReadOnly
	}
	if err := config.Save(a.cfgPath, s); err != nil {
		log.Printf("save settings: %v", err)
		return fmt.Errorf("save settings: %w", err)
	}
	return nil
}

// applySettings publishes committed preferences to the updater and open views.
func (a *application) applySettings(s config.Settings) {
	a.mu.Lock()
	old := a.cfg
	a.cfg = s
	a.mu.Unlock()

	if s.App.AutoUpdate != old.App.AutoUpdate {
		updater.SetAutomaticChecks(s.App.AutoUpdate)
	}
	if s.Appearance.Theme != old.Appearance.Theme && mygo.App.IsReady() {
		mygo.Theme.SetSource(mygo.ThemeSource(s.Appearance.Theme))
	}
	if s.Translation.Bubble.AutoHide != old.Translation.Bubble.AutoHide {
		a.bubbles.SetAutoHide(s.Translation.Bubble.AutoHide)
	}
	if s.Translation.Minimal.AutoHide != old.Translation.Minimal.AutoHide && mygo.App.IsReady() {
		mygo.RunOnMain(func() { a.overlays.SetAutoHide(s.Translation.Minimal.AutoHide) })
	}
	if s.Appearance.BodyFontSize != old.Appearance.BodyFontSize && mygo.App.IsReady() {
		mygo.RunOnMain(func() { a.overlays.SetBodyFontSize(s.Appearance.BodyFontSize) })
	}
	if s.Translation.IsMinimal() != old.Translation.IsMinimal() && mygo.App.IsReady() {
		mygo.RunOnMain(a.refreshTrayMode)
	}
	if s.Selection.ShowButton != old.Selection.ShowButton && mygo.App.IsReady() {
		mygo.RunOnMain(a.updateSelectionButton)
	}
	// Publish only after registration and persistence have succeeded.
	a.broadcastSettings(a.settings())
}

// broadcastSettings tells open native bubbles and the settings window the new settings.
func (a *application) broadcastSettings(s config.Settings) {
	a.bubbles.ApplySettings(s)
	a.mu.Lock()
	sv := a.settingsView
	a.mu.Unlock()
	if sv != nil {
		sv.ApplyExternalSettings(s)
	}
}

func (a *application) startEntry(action string) {
	a.startEntryWithSelection(action, nil)
}

// The selection button and external tools already have the text. Reuse
// the hotkey's entry task without reading the foreground app a second time.
func (a *application) startEntryWithSelection(action string, grab func(context.Context) (selection.Selection, error)) {
	if a.isQuitting() {
		return
	}
	a.selectionButton.dismiss()
	a.clearTrayAutoDismiss()
	// Preserve the active input page before begin revokes its entry ownership.
	if action == "panel" && a.bubbles.FocusVisibleInput() {
		return
	}
	// A mode switch applies to the next entry, even while this one is acquiring input.
	task := a.beginEntry(action)
	if action == "selection" || task.minimal {
		task.cursor = mygo.Screen.CursorScreenPoint()
	}
	if action != "selection" {
		log.Printf("entry: start id=%d action=%s", task.ID(), action)
	}
	switch action {
	case "panel":
		a.snip.Hide()
		a.bubbles.HideTransient()
		go a.bubbles.ShowTask(a.settings(), "input", "", nil, bubble.TaskStatus{}, task.Valid, nil)
	case "selection":
		if grab == nil {
			cfg := a.settings()
			grab = selection.Prepare(cfg.Hotkeys.Selection, cfg.Selection.ProtectClipboard)
		}
		a.snip.Hide()
		a.bubbles.HideTransient()
		go a.grabSelection(task, grab)
	case "ocr", bubble.TriggerOCRText:
		a.snip.HideStale()
		a.bubbles.HideTransient()
		a.startScreenshot(task)
	}
}

// startDeferredSelection runs a click-time guarded copy off the UI thread. The
// button is dismissed before the read; a failed or empty fallback is discarded
// quietly because the click found nothing worth translating. On success the
// already-read text is fed into the normal selection entry.
func (a *application) startDeferredSelection(pending *confirmedButtonSelection) {
	a.startDeferredSelectionWith(pending, mygo.RunOnMain, a.startEntryWithSelection)
}

// startDeferredSelectionWith is startDeferredSelection with the UI-thread hop
// and the entry start injectable, so the Replacement hand-off can be tested.
func (a *application) startDeferredSelectionWith(
	pending *confirmedButtonSelection,
	runOnMain func(func()),
	startEntry func(string, func(context.Context) (selection.Selection, error)),
) {
	b := &a.selectionButton
	b.dismiss()
	a.clearTrayAutoDismiss()
	if a.isQuitting() {
		pending.release()
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), selectionReadTimeout)
		defer cancel()
		cfg := a.settings()
		if !cfg.Translation.IsMinimal() {
			ctx = selection.WithReplacement(ctx)
		}
		sel, err := pending.grab(ctx)
		if err != nil || selectionText(sel.Text) == "" {
			sel.Replacement.Close()
			log.Printf("selection: deferred grab discarded err=%v", err)
			return
		}
		handedOff := false
		runOnMain(func() {
			if a.isQuitting() {
				return
			}
			// The grab below takes ownership of sel.Replacement: grabSelection
			// moves it into the result bubble's status for paste-back. Neither
			// clear nor close it here; release it only when the hand-off fails.
			handedOff = true
			startEntry("selection", func(context.Context) (selection.Selection, error) {
				return sel, nil
			})
		})
		// RunOnMain can drop the invocation after the UI loop has stopped, and
		// the closure returns early on quit. In both cases ownership never left
		// this goroutine, so release the captured replacement target here.
		if !handedOff {
			sel.Replacement.Close()
		}
	}()
}

func (a *application) beginEntry(action string) *entryTask {
	cfg := a.settings()
	if cfg.Translation.Minimal.AutoHide {
		a.stopMinimalJobs()
	}
	task := a.entry.begin(action != "panel" && action != bubble.TriggerOCRText && cfg.Translation.IsMinimal())
	task.ocrText = action == bubble.TriggerOCRText
	task.ocr = cfg.OCR
	return task
}

const selectionReadTimeout = 5 * time.Second

func selectionText(text string) string {
	// Selection text is not OCR: preserve tabs, paragraph spacing and joiners.
	text = strings.TrimPrefix(text, "\ufeff")
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return strings.ReplaceAll(text, "\r\n", "\n")
}

func (a *application) grabSelection(task *entryTask, grab func(context.Context) (selection.Selection, error)) {
	ctx, cancel := context.WithTimeout(task.Context(), selectionReadTimeout)
	defer cancel()
	if !task.minimal {
		ctx = selection.WithReplacement(ctx)
	}
	started := time.Now()
	sel, err := grab(selection.WithEntry(ctx, task.ID()))
	defer func() { sel.Replacement.Close() }()
	valid := task.Valid()
	elapsed := time.Since(started).Round(time.Millisecond)
	if !valid {
		log.Printf("selection: entry=%d discarded elapsed=%s", task.ID(), elapsed)
		return
	}
	if err != nil {
		log.Printf("selection: entry=%d failed elapsed=%s err=%v", task.ID(), elapsed, err)
	} else {
		log.Printf("selection: entry=%d via=%s replacement=%t elapsed=%s", task.ID(), sel.Via, sel.Replacement != nil, elapsed)
	}
	cfg := a.settings()
	text, status := selectionContent(sel, err, task.minimal, cfg.Services)
	source := task.selectionSource(sel)
	if task.minimal {
		if text == "" {
			a.showMinimalEntryError(task, source, status.Message)
		} else {
			mygo.RunOnMain(func() {
				a.startMinimalJob(task, source, func(ctx context.Context, progress func(string)) translate.Result {
					return a.minimalTranslation(ctx, text, progress)
				})
			})
		}
		return
	}
	if text != "" {
		status.Replacement, sel.Replacement = sel.Replacement, nil
		if status.Replacement != nil {
			status.ReplacementContext = task.Context()
		}
	}
	anchor := &bubble.Anchor{X: source.X + source.Width, Y: source.Y + source.Height}
	shown := a.bubbles.ShowTask(cfg, "selection", text, anchor, status, task.Valid, nil)
	if shown.Win != nil && text != "" && task.Valid() {
		a.runTranslation(shown.Win, bubble.RunReq{ReqID: shown.ReqID, SessionID: shown.ReqID, Revision: 0, Source: "selection", Text: text})
	}
}

// A restore warning can accompany usable text in the full bubble.
func selectionContent(sel selection.Selection, err error, minimal bool, services config.ServiceSettings) (text string, status bubble.TaskStatus) {
	text = selectionText(sel.Text)
	if minimal || !usesOriginalText(services, "") {
		text = strings.TrimSpace(text)
	}
	if err == nil && text == "" {
		err = selection.ErrNoSelection
	}
	if err == nil {
		err = translate.ValidateInput(text)
	}
	if err != nil {
		status = selectionFeedback(err, minimal)
	}
	// SnipDo returns focus to the source app when its action exits. Taking
	// focus here could immediately dismiss the result on that transition.
	status.KeepSourceFocus = sel.Via == "stdin"
	if status.Message != "" {
		text = ""
	}
	if sel.ClipboardNotRestored && !minimal {
		// Keep the reason translation stopped alongside the clipboard notice.
		if status.Message != "" {
			status.Message += "\n"
		}
		status.Message += "剪贴板未能完整还原，粘贴时请留意内容"
	}
	return text, status
}

func selectionFeedback(err error, minimal bool) bubble.TaskStatus {
	if message := platform.PermissionMessage(err); message != "" {
		return bubble.TaskStatus{Phase: "error", Message: message}
	}
	switch {
	case errors.Is(err, translate.ErrInputLimit):
		return bubble.TaskStatus{Phase: "error", Message: translate.UserMessage(err)}
	case errors.Is(err, selection.ErrClipboardCopySkipped):
		return bubble.TaskStatus{Phase: bubble.PhaseScreenshotRetry, Message: "为保留剪贴板内容，已跳过本次划词"}
	case errors.Is(err, selection.ErrSelfWindow):
		return bubble.TaskStatus{Phase: "error", Message: "请先在其他应用中选中文字"}
	case errors.Is(err, selection.ErrShortcutHeld):
		return bubble.TaskStatus{Phase: "error", Message: "请松开快捷键和鼠标按键后重试"}
	case errors.Is(err, selection.ErrNoSelection):
		return bubble.TaskStatus{Phase: "error", Message: "请先选中文字再试"}
	case errors.Is(err, selection.ErrProtectedSelection):
		return bubble.TaskStatus{Phase: "error", Message: selection.ErrProtectedSelection.Error()}
	case errors.Is(err, selection.ErrSourceChanged), errors.Is(err, context.Canceled):
		return bubble.TaskStatus{Phase: "error", Message: "读取选中的文字时被中断，请重试"}
	case errors.Is(err, context.DeadlineExceeded):
		return bubble.TaskStatus{Phase: bubble.PhaseScreenshotRetry, Message: "读取选中文字超时，请重试"}
	default:
		if minimal {
			return bubble.TaskStatus{Phase: bubble.PhaseScreenshotRetry, Message: "未能读取选中的文字，可以试试截图翻译"}
		}
		return bubble.TaskStatus{Phase: bubble.PhaseScreenshotRetry, Message: "未能读取选中的文字"}
	}
}

func (a *application) trayOptions() mygo.TrayOptions {
	return platform.TrayOptions(a.settings().Translation.IsMinimal())
}

const trayMenuOnDemand = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

func (a *application) setUpTray() {
	opts := a.trayOptions()
	if !trayMenuOnDemand {
		opts.Menu = a.trayMenu()
	}
	tray, err := mygo.NewTray(opts)
	if err != nil {
		log.Printf("no tray icon: %v", err)
		return
	}
	a.tray = tray
	tray.OnClick(a.onTrayClick)
	if trayMenuOnDemand {
		tray.OnRightClick(a.popUpTrayMenu)
	} else {
		tray.OnRightClick(a.clearTrayAutoDismiss)
	}
}

func (a *application) onTrayClick() {
	if a.isQuitting() {
		return
	}
	switch a.settings().App.TrayClickAction {
	case config.TrayActionOcr:
		a.startEntry("ocr")
	case config.TrayActionHistory:
		if a.consumeTrayAutoDismiss(config.TrayActionHistory) {
			return
		}
		a.toggleHistory()
	case config.TrayActionSettings:
		a.showSettings(nil)
	case config.TrayActionMenu:
		if a.consumeTrayAutoDismiss(config.TrayActionMenu) {
			return
		}
		a.popUpTrayMenu()
	default:
		if a.consumeTrayAutoDismiss(config.TrayActionPanel) {
			return
		}
		a.togglePanel()
	}
}

const trayAutoDismissWindow = 800 * time.Millisecond

func (a *application) recordTrayAutoDismiss(kind string, press selection.PrimaryPress) {
	if press.At.IsZero() || a.settings().App.TrayClickAction != kind {
		return
	}
	a.lastTrayDismiss = trayAutoDismiss{kind: kind, press: press}
}

func (a *application) clearTrayAutoDismiss() {
	a.lastTrayDismiss = trayAutoDismiss{}
	clearTrayPress()
}

// consumeTrayAutoDismiss reports whether the active tray action's window was
// just dismissed on mouse-down over the tray icon, preventing mouse-up from
// flashing it back open instead of toggling it closed.
func (a *application) consumeTrayAutoDismiss(kind string) bool {
	return a.consumeTrayAutoDismissAt(kind, time.Now(), a.trayClickBounds)
}

func (a *application) consumeTrayAutoDismissAt(kind string, now time.Time, trayBounds func() mygo.Rectangle) bool {
	d := a.lastTrayDismiss
	a.clearTrayAutoDismiss()
	if d.kind != kind || now.Sub(d.press.At) > trayAutoDismissWindow {
		return false
	}
	bounds := trayBounds()
	point := d.press.Point
	return point.X >= bounds.X && point.X < bounds.X+bounds.Width &&
		point.Y >= bounds.Y && point.Y < bounds.Y+bounds.Height
}

func (a *application) popUpTrayMenu() {
	a.clearTrayAutoDismiss()
	if a.tray == nil || a.isQuitting() {
		return
	}
	a.showTrayMenu()
}

func (a *application) trackTrayMenu() {
	if trayMenuOnDemand {
		// MyGo's popup reads the installed menu. Keep it installed only for
		// the explicit popup so the platform cannot open another automatically.
		a.tray.SetMenu(a.trayMenu())
		defer a.tray.SetMenu(nil)
	}
	a.tray.PopUpMenu()
}

func (a *application) toggleTrayMenu(show, closeMenu func()) {
	// The native popup runs a nested message loop, which can dispatch the
	// next tray click before PopUpMenu returns.
	if a.trayMenuOpen {
		closeMenu()
		return
	}
	a.trayMenuOpen = true
	defer func() { a.trayMenuOpen = false }()
	show()
}

func (a *application) refreshTrayMode() {
	if a.tray == nil {
		return
	}
	opts := a.trayOptions()
	if err := a.tray.SetIcon(opts.Icon, opts.IconIsTemplate); err != nil {
		log.Printf("update tray icon: %v", err)
	}
	a.tray.SetToolTip(opts.ToolTip)
	a.refreshTrayMenu()
}

// refreshTrayMenu publishes current mode, shortcut and window state.
func (a *application) refreshTrayMenu() {
	if trayMenuOnDemand {
		return
	}
	mygo.RunOnMain(func() {
		if a.tray != nil {
			a.tray.SetMenu(a.trayMenu())
		}
	})
}

func (a *application) trayMenu() *mygo.Menu {
	items := append(a.trayTranslationItems(), mygo.Separator(), &mygo.MenuItem{
		Label: "设置", Click: func(*mygo.MenuItem, *mygo.Window) { a.showSettings(nil) },
	})
	items = append(items, a.platformMenuItems()...)
	items = append(items, updater.MenuItem(), mygo.Separator(), &mygo.MenuItem{Label: "退出 Sotto", Role: mygo.RoleQuit})
	return mygo.NewMenu(items)
}

func (a *application) trayTranslationItems() []*mygo.MenuItem {
	a.mu.Lock()
	panelKey, ocrKey, selectionKey := a.hotkeys["panel"], a.hotkeys["ocr"], a.hotkeys["selection"]
	selectionConfigured := a.cfg.Hotkeys.Selection != ""
	modeKey, minimal := a.hotkeys["minimalTranslation"], a.cfg.Translation.IsMinimal()
	historyKey := a.hotkeys["history"]
	a.mu.Unlock()

	// Hint at the shortcut without taking focus from the source application.
	selectionHint := &mygo.MenuItem{ID: "selection", Label: hotkeyLabels["selection"], Accelerator: selectionKey, Disabled: true}
	if !selectionConfigured {
		selectionHint.Label += "（快捷键未绑定）"
	} else if selectionKey == "" {
		selectionHint.Label += "（快捷键未生效）"
	}

	return []*mygo.MenuItem{
		{Label: hotkeyLabels["panel"], Accelerator: panelKey, Click: func(*mygo.MenuItem, *mygo.Window) {
			a.startEntry("panel")
		}},
		{Label: hotkeyLabels["ocr"], Accelerator: ocrKey, Click: func(*mygo.MenuItem, *mygo.Window) {
			a.startEntry("ocr")
		}},
		selectionHint,
		{ID: "history", Label: hotkeyLabels["history"], Accelerator: historyKey, Click: func(*mygo.MenuItem, *mygo.Window) {
			a.showHistory()
		}},
		mygo.Separator(),
		{ID: "minimalTranslation", Label: hotkeyLabels["minimalTranslation"], Accelerator: modeKey,
			Type: mygo.MenuItemCheckbox, Checked: minimal, Click: func(*mygo.MenuItem, *mygo.Window) {
				go a.toggleMinimalTranslation()
			}},
	}
}

func (a *application) setOpenAtLogin(open bool) error {
	return a.commitOpenAtLogin(open, mygo.App.SetOpenAtLogin)
}

func (a *application) commitOpenAtLogin(open bool, setLoginItem func(bool) error) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()

	cfg := a.settings()
	if cfg.App.OpenAtLogin != open {
		cfg.App.OpenAtLogin = open
		if err := a.saveSettings(cfg); err != nil {
			return err
		}
	}
	// Windows can change the startup entry independently of our settings.
	if err := setLoginItem(open); err != nil {
		return usermessage.Explain(fmt.Errorf("set open at login: %w", err), "请在系统设置中检查 Sotto 的启动项")
	}
	return nil
}

const settingsMinWidth, settingsMinHeight = 820, 560

func (a *application) showSettings(source *mygo.Window) {
	a.showSettingsWindow(source, "")
}

func (a *application) showServiceSettings(source *mygo.Window) {
	a.showSettingsWindow(source, settings.TabServices)
}

// showSettingsWindow runs on the main thread and follows the source display.
// An empty tab preserves the current page when the window is already open.
func (a *application) showSettingsWindow(source *mygo.Window, tab settings.Tab) {
	if a.isQuitting() {
		return
	}
	a.clearTrayAutoDismiss()
	var work mygo.Rectangle
	if source != nil {
		work = mygo.Screen.DisplayMatching(source.Bounds()).WorkArea
	} else {
		work = mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
	}
	a.mu.Lock()
	win := a.settingsWin
	a.mu.Unlock()
	sv := a.settingsController()
	if tab == "" && win == nil {
		tab = settings.TabGeneral
	}
	if tab != "" {
		sv.SetActiveTab(tab)
	}
	sv.RefreshOpenAtLogin()
	sv.RefreshPreviousBackup()
	if win != nil {
		presentSettingsWindow(win, work)
		return
	}
	sv.AttachWindow()
	w := mygo.NewWindow(platform.SettingsWindow(mygo.WindowOptions{
		Title:           "Sotto 设置",
		Content:         ui.View(sv.Render),
		Width:           980,
		Height:          700,
		MinWidth:        settingsMinWidth,
		MinHeight:       settingsMinHeight,
		Hidden:          true,
		StateKey:        "settings",
		BackgroundColor: design.AppPanelBackground,
	}))
	a.mu.Lock()
	a.settingsWin = w
	a.mu.Unlock()
	platform.ConfigureSettingsWindowZOrder(w)
	w.OnFocus(func() {
		sv.RefreshOpenAtLogin()
		sv.RefreshMDictBooks()
	})
	w.OnBlur(sv.CancelHotkeyRecording)
	w.OnClosed(func() {
		sv.DetachWindow()
		a.mu.Lock()
		if a.settingsWin == w {
			a.settingsWin = nil
		}
		a.mu.Unlock()
	})
	presentSettingsWindow(w, work)
}

type workAreaWindow interface {
	IsMinimized() bool
	IsMaximized() bool
	IsFullScreen() bool
	Bounds() mygo.Rectangle
	SetMinimumSize(width, height int)
	SetBounds(mygo.Rectangle)
}

func presentSettingsWindow(w interface {
	workAreaWindow
	Restore()
	Show()
	IsFocused() bool
	Focus()
}, work mygo.Rectangle) {
	// Read the restored frame, not the iconic bounds, on the first reopen.
	if w.IsMinimized() {
		w.Restore()
	}
	fitWindowToWorkArea(w, work, settingsMinWidth, settingsMinHeight)
	w.Show()
	// MyGo's background development mode can show the window without focusing it.
	if !w.IsFocused() {
		w.Focus()
	}
}

func fitWindowToWorkArea(w workAreaWindow, work mygo.Rectangle, minWidth, minHeight int) {
	if work.Width <= 0 || work.Height <= 0 {
		return
	}
	// Preserve Windows iconic (-32000), maximized (+frame border), and fullscreen bounds.
	if w.IsMinimized() || w.IsMaximized() || w.IsFullScreen() {
		return
	}
	bounds := w.Bounds()
	w.SetMinimumSize(min(minWidth, work.Width), min(minHeight, work.Height))
	if next := windowBoundsForWorkArea(bounds, work, minWidth, minHeight); next != bounds {
		w.SetBounds(next)
	}
}

func windowBoundsForWorkArea(bounds, work mygo.Rectangle, minWidth, minHeight int) mygo.Rectangle {
	if work.Width <= 0 || work.Height <= 0 {
		return bounds
	}
	width := min(max(bounds.Width, minWidth), work.Width)
	height := min(max(bounds.Height, minHeight), work.Height)
	// Keep a dragged position when the saved window fits the invocation display.
	if width == bounds.Width && height == bounds.Height &&
		bounds.X >= work.X && bounds.X+bounds.Width <= work.X+work.Width &&
		bounds.Y >= work.Y && bounds.Y+bounds.Height <= work.Y+work.Height {
		return bounds
	}
	return mygo.Rectangle{
		X: work.X + (work.Width-width)/2, Y: work.Y + (work.Height-height)/2,
		Width: width, Height: height,
	}
}

func (a *application) adjustBodyFontSize(step int) {
	if !a.isQuitting() {
		a.settingsController().AdjustBodyFontSize(step)
	}
}

func (a *application) setBodyFontSize(size int) error {
	a.configWriteMu.Lock()
	cfg := a.settings()
	if cfg.Appearance.BodyFontSize == size {
		a.configWriteMu.Unlock()
		return nil
	}
	cfg.Appearance.BodyFontSize = size
	err := a.saveSettings(cfg)
	a.configWriteMu.Unlock()
	if err != nil && mygo.App.IsReady() {
		a.mu.Lock()
		hidden := a.settingsWin == nil && !a.quitting
		a.mu.Unlock()
		if hidden {
			a.notify("Sotto", usermessage.Format("无法保存正文字号", err))
		}
	}
	return err
}

// The settings writer outlives its window and also serves focused font shortcuts.
func (a *application) settingsController() *settings.View {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.settingsView != nil {
		return a.settingsView
	}
	svc := ConfigSvc{a}
	actions := settings.Actions{
		GetSettings:            svc.Get,
		SaveSettings:           svc.Set,
		SaveMinimalTranslation: a.setMinimalTranslation,
		SaveBodyFontSize:       a.setBodyFontSize,
		SaveGlobalInstructions: svc.SaveGlobalTranslationInstructions,
		SaveHistory:            a.updateHistorySettings,
		ClearHistory:           a.clearHistory,
		ReadOpenAtLogin:        mygo.App.OpenAtLogin,
		SaveOpenAtLogin:        a.setOpenAtLogin,
		Credentials:            svc.Credentials,
		SaveService:            svc.SaveService,
		SaveOCR:                a.saveOCR,
		DeleteOCR:              a.deleteOCR,
		TestOCR:                a.testOCR,
		DeleteService:          svc.DeleteService,
		TestService:            svc.TestService,
		DiscoverMagpie:         translate.DiscoverMagpie,
		OpenKeyPage:            svc.OpenKeyPage,
		OpenOCRKeyPage:         svc.OpenOCRKeyPage,
		DeeplUsage:             svc.DeeplUsage,
		SaveHotkey:             a.updateHotkey,
		HotkeyErrors:           a.shortcutErrors,
		ExportBackup:           a.exportSettingsBackup,
		OpenBackup:             a.openSettingsBackup,
		PreviousBackup:         a.previousBackup,
		RestoreBackup:          a.restoreSettingsBackup,
		Invalidate: func() {
			a.mu.Lock()
			w := a.settingsWin
			a.mu.Unlock()
			if w != nil {
				w.Invalidate()
			}
		},
	}
	if a.mdict != nil {
		actions.MDictBooks = a.mdict.BooksWithStatus
		actions.ImportMDict = a.importMDict
		actions.RemoveMDict = a.mdict.Remove
	}
	a.settingsView = settings.NewView(settings.TabGeneral, a.cfg, actions)
	return a.settingsView
}

// runTranslation resolves the languages, fans the request out to the
// services and pushes every result to win.
func (a *application) runTranslation(win *mygo.Window, req bubble.RunReq) {
	if req.ReqID == "" {
		req.ReqID = bubble.NewRequestID()
	}
	cfg := a.settings()

	request, inputErr := prepareServiceRequest(req.Text, req.SourceLang, req.TargetLang, cfg, req.Service)
	if inputErr == nil {
		// Resolve the actual request before publishing metadata or starting I/O.
		req.SourceLang, req.TargetLang = request.SourceLang, request.TargetLang
	}
	request.PreviewMDict = true
	ctx, accepted := a.bubbles.StartRun(win, req)
	if !accepted {
		return
	}
	if inputErr != nil {
		defer a.bubbles.FinishRun(win, req.ReqID)
		message := translate.UserMessage(inputErr)
		if req.Service == "" {
			a.bubbles.PushMeta(win, bubble.RunMetaMsg{ReqID: req.ReqID, InputError: message}, "")
		} else {
			a.bubbles.PushResult(win, bubble.TranslationUpdateMsg{ReqID: req.ReqID, Service: req.Service, Err: message})
		}
		return
	}
	record := a.beginHistory(request, cfg.Services)
	var writes sync.WaitGroup
	defer record.Done()
	defer writes.Wait() // release the request only after its accepted writes finish
	defer a.bubbles.FinishRun(win, req.ReqID)

	credentials, err := a.translationCredentials(ctx, &cfg, req.Service)
	if err != nil {
		return
	}
	meta := bubble.RunMetaMsg{ReqID: req.ReqID, SourceLang: request.SourceLang, TargetLang: request.TargetLang}
	meta.Services, meta.Manual = cfg.Services.RunIDs(req.Service)
	// Publish idle cards and unavailable retries even when there is no work to start.
	if !a.bubbles.PushMeta(win, meta, req.Service) || len(meta.Services) == 0 {
		return
	}
	emit := a.bubbleResultHandler(ctx, record, &writes, req.ReqID, func(msg bubble.TranslationUpdateMsg) bool {
		return a.bubbles.PushResult(win, msg)
	})
	translate.Run(ctx, cfg, credentials, a.mdict, request, emit)
}

func (a *application) bubbleResultHandler(ctx context.Context, record *history.Request, writes *sync.WaitGroup, reqID string, push func(bubble.TranslationUpdateMsg) bool) func(translate.Result) {
	return func(res translate.Result) {
		if ctx.Err() != nil {
			return
		}
		accepted := push(bubble.TranslationUpdateMsg{
			ReqID: reqID, Service: res.Service, Mode: res.Mode, Text: res.Text, DetectedLang: res.DetectedLang,
			Err: res.Err, Streaming: res.Streaming, Dictionary: res.Dictionary, MDict: res.MDict,
		})
		if accepted && record != nil {
			text, kind := completedHistoryResult(res)
			if text == "" {
				return
			}
			task := history.Task{Provider: res.Service, Mode: res.Mode}
			// Once accepted, dismissing the bubble no longer owns the history write.
			writes.Go(func() { a.writeHistoryResult(context.WithoutCancel(ctx), record, task, text, kind) })
		}
	}
}

func usesOriginalText(services config.ServiceSettings, only string) bool {
	for _, service := range services {
		if !service.Enabled || (only != "" && only != service.ID) {
			continue
		}
		if service.Prompt.Mode != config.Translate && config.SupportsTranslationInstructions(service.ID) {
			return true
		}
	}
	return false
}

// Cleanup errors belong to translation cards. Other tasks can still use the original.
func prepareServiceRequest(text, source, target string, cfg config.Settings, only string) (translate.Request, error) {
	request, err := prepareTranslationRequest(text, source, target, cfg)
	request.OnlyService = only
	if err == nil || request.Original == "" || !usesOriginalText(cfg.Services, only) {
		return request, err
	}
	request.TranslationErr = err
	return request, nil
}

func prepareTranslationRequest(original, source, target string, cfg config.Settings) (translate.Request, error) {
	if err := translate.ValidateInput(original); err != nil {
		return translate.Request{}, err
	}
	if strings.TrimSpace(original) == "" {
		return translate.Request{}, translate.ErrEmptySource
	}
	text := strings.TrimSpace(translate.PrepareSource(original, cfg.Translation.Input))
	script, dominant := langdetect.Detect(cmp.Or(text, original))
	request := translate.Request{
		Original: original, SourceLang: cmp.Or(source, "auto"),
		TargetLang: resolveTarget(dominant, target, cfg.Translation.TargetLanguage),
	}
	if text == "" {
		return request, translate.ErrEmptySource
	}
	// Identifiers translate better as words: getUserInfo goes to the
	// services as "get User Info".
	if cfg.Translation.Input.SplitIdentifiers && script == "latin" && naming.DetectStyle(text) != naming.None {
		text = strings.Join(naming.SplitWords(text), " ")
	}
	if err := translate.ValidateInput(text); err != nil {
		return request, err
	}
	request.Text = text
	return request, nil
}

func resolveTarget(dominant, requested, configured string) string {
	if requested == "" {
		requested = configured
		// A saved default can flip away from the source. An explicit choice always wins.
		if requested == dominant || (dominant == "zh" && requested == "zh-HANS") {
			requested = "auto"
		}
	}
	if requested != "auto" {
		return requested
	}
	if dominant == "zh" {
		return "en"
	}
	return "zh-HANS"
}

func (a *application) notify(title, body string) {
	if err := mygo.NewNotification(mygo.NotificationOptions{Title: title, Body: body}).Show(); err != nil {
		log.Printf("notification: %v", err)
	}
}
