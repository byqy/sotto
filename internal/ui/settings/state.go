package settings

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/hotkey"
	"sotto/internal/keys"
	"sotto/internal/mdict"
	"sotto/internal/translate"
	"sotto/internal/ui/shared"
	"sotto/internal/usermessage"
)

// CredentialStatus contains presence information without exposing stored values.
type CredentialStatus struct {
	Stored     []string `json:"stored"`
	Configured []string `json:"configured"`
}

// DeeplUsage is DeepL's monthly character count and limit.
type DeeplUsage struct {
	Used  int `json:"used"`
	Limit int `json:"limit"`
}

type Actions struct {
	GetSettings            func() config.Settings
	SaveSettings           func(config.Settings) error
	SaveMinimalTranslation func(bool) error
	SaveBodyFontSize       func(int) error
	SaveGlobalInstructions func(string) error
	SaveHistory            func(config.HistorySettings, int64) error
	ClearHistory           func() error
	ReadOpenAtLogin        func() bool
	SaveOpenAtLogin        func(bool) error
	Credentials            func(service string) (CredentialStatus, error)
	SaveService            func(name string, changes ServiceChanges) (ServiceSaveResult, error)
	DeleteService          func(name string) error
	TestService            func(ctx context.Context, name string) string
	OCRCredentialIssues    func() map[string]string
	SaveOCR                func(OCREdit) error
	DeleteOCR              func(string) error
	TestOCR                func(context.Context, OCREdit) error
	DiscoverMagpie         func(context.Context, int) (translate.MagpieGateway, error)
	OpenKeyPage            func(service string) error
	OpenOCRKeyPage         func(provider string) error
	DeeplUsage             func(context.Context) (DeeplUsage, error)
	SaveHotkey             func(action, accel string) error
	HotkeyErrors           func() map[string]string
	Invalidate             func()
	MDictBooks             func() []mdict.Book
	ImportMDict            func(context.Context, string) error
	RemoveMDict            func(string) error
	ExportBackup           func(context.Context, config.BackupSelection, string) (string, error)
	UndoBackup             func(context.Context, *config.BackupFile) (string, error)
	PreviousBackup         func(context.Context) (*config.BackupFile, error)
	OpenBackup             func(context.Context) (*config.BackupFile, error)
	RestoreBackup          func(context.Context, config.BackupData, config.BackupSelection) (string, error)
}

// ServiceChanges contains only edited fields. Nil options are unchanged,
// empty options restore defaults, and empty credential values remove credentials.
type ServiceChanges struct {
	Create      bool
	Name        *string
	BaseURL     *string
	Port        *string
	Model       *string
	Prompt      *config.PromptSettings
	Manual      *bool
	Credentials map[string]string
}

type ServiceSaveResult struct {
	Disabled bool
}

type serviceDraft struct {
	magpie      bool
	name        *string
	baseURL     *string
	port        *string
	model       *string
	prompt      *config.PromptSettings
	credentials map[string]credentialDraft
}

func draftValue(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

func (d serviceDraft) connectionChanged() bool {
	return d.name != nil || d.baseURL != nil || d.port != nil || d.model != nil || len(d.credentials) != 0
}

type credentialDraft struct {
	value  string
	remove bool
}

type serviceTestStatus struct {
	testing bool
	result  string
	isError bool
}

type View struct {
	mu      sync.Mutex
	actions Actions

	activeTab        Tab
	settings         config.Settings
	pendingWrites    int
	fontSaveQueued   bool
	tasks            []func()
	taskWake         chan struct{}
	taskStop         chan struct{}
	taskDone         chan struct{}
	quitWaiting      bool
	pendingToast     string
	disposed         bool
	usageGeneration  uint64
	usageCancel      context.CancelFunc
	usageLoaded      bool
	windowGeneration uint64
	windowAttached   bool
	probeCancels     map[string]context.CancelFunc
	serviceToggles   map[string]*ui.Handle
	focusService     string

	openAtLogin              *bool // Last observed system state, independent of the saved preference.
	savingOpenAtLogin        bool
	editingGlobal            bool
	globalInstructionsDraft  *string
	savingGlobalInstructions bool
	historyBusy              bool
	historyPrompt            *historyConfirmation
	mdictBooks               []mdict.Book
	mdictCancel              context.CancelFunc
	mdictError               string
	ocrEditor                *ocrEditor
	ocrIssues                map[string]string
	backupForm               *backupForm
	previousBackupLabel      string
	backupCancel             context.CancelFunc

	credentialsLoaded bool
	credentials       CredentialStatus
	credentialErrors  map[string]string
	credentialReads   map[string]bool
	magpie            magpieStatus

	selectedService string
	addingMode      bool
	addingService   string
	deletingService string
	serviceDrafts   map[string]serviceDraft
	serviceSaving   map[string]bool
	testStatuses    map[string]serviceTestStatus
	deeplUsageText  string
	deeplUsagePct   float64
	drag            settingsDragState

	hotkeyListening string
	hotkeyPending   string
	hotkeyEditor    string
	hotkeyDraft     hotkey.Shortcut
	hotkeyConflicts map[string]string
	hotkeyRecorders map[string]*ui.Handle
}

func NewView(initialTab Tab, cfg config.Settings, actions Actions) *View {
	if initialTab == "" {
		initialTab = TabGeneral
	}
	v := &View{
		actions:          actions,
		probeCancels:     make(map[string]context.CancelFunc),
		credentialErrors: make(map[string]string),
		credentialReads:  make(map[string]bool),
		serviceToggles:   make(map[string]*ui.Handle),
		activeTab:        initialTab,
		settings:         cfg.Clone(),
		taskWake:         make(chan struct{}, 1),
		taskStop:         make(chan struct{}),
		taskDone:         make(chan struct{}),
		serviceDrafts:    make(map[string]serviceDraft),
		serviceSaving:    make(map[string]bool),
		testStatuses:     make(map[string]serviceTestStatus),
		deeplUsageText:   "额度查询中…",
		hotkeyConflicts:  make(map[string]string),
		hotkeyRecorders:  make(map[string]*ui.Handle, len(settingsHotkeys)),
	}
	for _, item := range settingsHotkeys {
		v.hotkeyRecorders[item.id] = &ui.Handle{}
	}
	if initialTab == TabOCR {
		v.refreshOCRCredentialsLocked()
	}
	go v.runTaskLoop()
	if initialTab == TabServices {
		v.RefreshMDictBooks()
		v.RefreshCredentialsAsync()
	}
	return v
}

func (v *View) Dispose() {
	v.mu.Lock()
	if v.disposed {
		v.mu.Unlock()
		return
	}
	v.disposed = true
	v.cancelBackupLocked()
	v.closeOCREditorLocked()
	clear(v.serviceDrafts)
	v.resetUsageLocked()
	v.cancelMagpieLocked()
	if v.mdictCancel != nil {
		v.mdictCancel()
	}
	for _, cancel := range v.probeCancels {
		cancel()
	}
	close(v.taskStop)
	v.mu.Unlock()
}

func (v *View) invalidate() {
	if v.actions.Invalidate != nil {
		v.actions.Invalidate()
	}
}

// Submitted writes no longer need a reminder unless the write fails.
func (v *View) unsavedPagesLocked() (behavior, services bool) {
	behavior = v.globalInstructionsDraft != nil && !v.savingGlobalInstructions
	for id := range v.serviceDrafts {
		if !v.serviceSaving[id] {
			return behavior, true
		}
	}
	return behavior, false
}

func (v *View) SetActiveTab(tab Tab) {
	v.mu.Lock()
	// An external navigation request must not orphan a new service's draft.
	if tab != v.activeTab && ((v.addingMode && v.addingService != "") || (v.ocrEditor != nil && v.ocrEditor.edit.Service.ID != "")) {
		v.mu.Unlock()
		return
	}
	if tab != TabHotkeys {
		v.hotkeyListening = ""
		v.hotkeyEditor = ""
	}
	if v.activeTab == TabServices && tab != TabServices {
		v.addingMode = false
		v.addingService = ""
		v.deletingService = ""
	}
	if tab != TabOCR {
		v.closeOCREditorLocked()
	} else {
		v.refreshOCRCredentialsLocked()
	}
	v.activeTab = tab
	loadCredentials := tab == TabServices && !v.credentialsLoaded
	disposed := v.disposed
	v.mu.Unlock()
	if !disposed {
		if loadCredentials {
			v.RefreshCredentialsAsync()
		}
		if tab == TabServices {
			v.RefreshMDictBooks()
		}
		v.invalidate()
	}
}

func (v *View) ApplyExternalSettings(cfg config.Settings) {
	v.mu.Lock()
	disposed := v.disposed
	if v.pendingWrites == 0 && !disposed {
		v.setSettingsLocked(cfg)
	}
	v.mu.Unlock()
	if !disposed {
		v.invalidate()
	}
}

// A readback can apply a saved port after another pending write has finished.
func (v *View) setSettingsLocked(cfg config.Settings) {
	portChanged := v.settings.Services.MagpieOptions().Port != cfg.Services.MagpieOptions().Port
	v.settings = cfg.Clone()
	if portChanged {
		v.refreshMagpieLocked()
	}
}

func (v *View) RefreshOpenAtLogin() {
	if read := v.actions.ReadOpenAtLogin; read != nil {
		v.enqueueTask(func() {
			open := read()
			v.mu.Lock()
			v.openAtLogin = &open
			v.mu.Unlock()
			v.invalidate()
		})
	}
}

// Tasks serialize persistent mutations and their readbacks across window reopenings.
func (v *View) enqueueTaskLocked(task func()) {
	if v.disposed {
		return
	}
	v.tasks = append(v.tasks, task)
	select {
	case v.taskWake <- struct{}{}:
	default:
	}
}

func (v *View) enqueueTask(task func()) {
	v.mu.Lock()
	v.enqueueTaskLocked(task)
	v.mu.Unlock()
}

func (v *View) changeSetting(change func(*config.Settings)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	next := v.settings.Clone()
	change(&next)
	v.enqueueSaveLocked(next)
}

func (v *View) enqueueSaveLocked(next config.Settings) {
	previous := v.settings.Services
	engineChanged := next.OCR.Engine != v.settings.OCR.Engine
	snap := next.Clone()
	v.enqueueSettingsWriteLocked(next, func() error {
		if v.actions.SaveSettings == nil {
			return nil
		}
		// Ordinary settings edits must not restore an older shortcut snapshot.
		if v.actions.GetSettings != nil {
			current := v.actions.GetSettings()
			snap.Hotkeys = current.Hotkeys
			if !engineChanged {
				snap.OCR = current.OCR
			}
			// Apply only this action's enablement change. A queued service
			// save may have removed credentials and disabled another service.
			desired := snap.Services.Clone()
			for i := range desired {
				id := desired[i].ID
				if previous.IsEnabled(id) == desired[i].Enabled {
					desired[i].Enabled = current.Services.IsEnabled(id)
				}
			}
			snap.Services = current.Services.ApplyLayout(desired)
		}
		return v.actions.SaveSettings(snap)
	})
}

// AdjustBodyFontSize applies a shortcut to the latest queued size.
func (v *View) AdjustBodyFontSize(step int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	current := config.NormalizeBodyFontSize(v.settings.Appearance.BodyFontSize)
	size := max(config.MinBodyFontSize, min(config.MaxBodyFontSize, current+step))
	v.setBodyFontSizeLocked(size)
}

func (v *View) setBodyFontSize(size int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.setBodyFontSizeLocked(config.NormalizeBodyFontSize(size))
}

func (v *View) setBodyFontSizeLocked(size int) {
	next := v.settings
	if v.disposed || size == config.NormalizeBodyFontSize(next.Appearance.BodyFontSize) {
		return
	}
	next.Appearance.BodyFontSize = size
	save := v.actions.SaveBodyFontSize
	if save == nil {
		v.enqueueSaveLocked(next)
		return
	}
	// A drag or key repeat only needs one pending write behind any in-flight save.
	if v.fontSaveQueued {
		v.settings.Appearance.BodyFontSize = size
		return
	}
	v.fontSaveQueued = true
	v.enqueueSettingsWriteLocked(next, func() error {
		v.mu.Lock()
		latest := v.settings.Appearance.BodyFontSize
		v.fontSaveQueued = false
		v.mu.Unlock()
		return save(latest)
	})
}

func (v *View) editGlobalTranslationInstructions(value string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.disposed && !v.savingGlobalInstructions {
		v.globalInstructionsDraft = changedOption(value, v.settings.Translation.Instructions)
	}
}

func (v *View) saveGlobalTranslationInstructions() {
	v.mu.Lock()
	defer v.mu.Unlock()
	save := v.actions.SaveGlobalInstructions
	if v.disposed || v.savingGlobalInstructions || v.globalInstructionsDraft == nil || save == nil {
		return
	}
	value := strings.TrimSpace(*v.globalInstructionsDraft)
	v.savingGlobalInstructions = true
	v.enqueueSettingsWriteLocked(v.settings, func() error {
		err := save(value)
		v.mu.Lock()
		defer v.mu.Unlock()
		v.savingGlobalInstructions = false
		if err == nil {
			v.settings.Translation.Instructions = value
			v.globalInstructionsDraft = nil
			v.editingGlobal = false
			v.pendingToast = "全局翻译指令已保存"
		}
		return err
	})
}

func (v *View) enqueueToggleLocked(next config.Settings, enabled bool, save func(bool) error) {
	if save == nil {
		v.enqueueSaveLocked(next)
		return
	}
	v.enqueueSettingsWriteLocked(next, func() error { return save(enabled) })
}

func (v *View) enqueueOpenAtLoginLocked(enabled bool) {
	if v.disposed || v.savingOpenAtLogin {
		return
	}
	next := v.settings
	next.App.OpenAtLogin = enabled
	read, save := v.actions.ReadOpenAtLogin, v.actions.SaveOpenAtLogin
	if read == nil || save == nil {
		v.enqueueToggleLocked(next, enabled, save)
		return
	}
	v.savingOpenAtLogin = true
	v.enqueueSettingsWriteLocked(next, func() error {
		err := save(enabled)
		open := read()
		v.mu.Lock()
		v.openAtLogin = &open
		v.savingOpenAtLogin = false
		v.mu.Unlock()
		return err
	})
}

func (v *View) enqueueSettingsWriteLocked(next config.Settings, save func() error) {
	if v.disposed {
		return
	}
	v.setSettingsLocked(next)
	v.pendingWrites++
	v.enqueueTaskLocked(func() {
		err := save()
		v.mu.Lock()
		v.pendingWrites--
		if err != nil {
			v.pendingToast = usermessage.Format("保存失败", err)
		}
		if v.pendingWrites == 0 && !v.disposed && v.actions.GetSettings != nil {
			v.setSettingsLocked(v.actions.GetSettings())
		}
		disposed := v.disposed
		v.mu.Unlock()
		if !disposed {
			v.invalidate()
		}
	})
}

func (v *View) runTaskLoop() {
	defer close(v.taskDone)
	for {
		v.mu.Lock()
		for len(v.tasks) > 0 {
			// Leave the running task at the head until it finishes so
			// PrepareQuit sees all unfinished work, including the last task.
			task := v.tasks[0]
			v.mu.Unlock()
			task()
			v.mu.Lock()
			v.tasks[0] = nil
			v.tasks = v.tasks[1:]
		}
		disposed := v.disposed
		v.mu.Unlock()
		if disposed {
			return
		}
		select {
		case <-v.taskWake:
		case <-v.taskStop:
		}
	}
}

// AttachWindow starts discovery once per window. Font shortcuts can create
// the controller without opening settings.
func (v *View) AttachWindow() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.disposed || v.windowAttached {
		return
	}
	v.windowAttached = true
	v.refreshMagpieLocked()
}

// DetachWindow preserves the application's optimistic settings and writer while
// releasing transient UI state. A new native window reuses this controller.
func (v *View) DetachWindow() {
	v.mu.Lock()
	v.windowGeneration++
	v.windowAttached = false
	v.ocrIssues = nil
	v.editingGlobal = false
	v.cancelBackupLocked()
	v.closeOCREditorLocked()
	v.credentials = CredentialStatus{}
	v.credentialsLoaded = false
	clear(v.credentialErrors)
	clear(v.credentialReads)
	v.historyPrompt = nil
	v.globalInstructionsDraft = nil
	clear(v.serviceDrafts)
	v.resetUsageLocked()
	v.cancelMagpieLocked()
	v.magpie = magpieStatus{}
	v.resetServiceProbesLocked()
	v.hotkeyListening = ""
	v.hotkeyEditor = ""
	v.selectedService = ""
	v.addingMode = false
	v.addingService = ""
	v.deletingService = ""
	v.drag.clear()
	v.focusService = ""
	v.hotkeyConflicts = make(map[string]string)
	v.mu.Unlock()
}

func (v *View) resetServiceProbesLocked() {
	for name, cancel := range v.probeCancels {
		cancel()
		delete(v.probeCancels, name)
	}
	clear(v.testStatuses)
}

func (v *View) RefreshCredentialsAsync() {
	v.refreshCredentialsAsync("")
}

func (v *View) refreshCredentialsAsync(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.disposed || v.actions.Credentials == nil || v.credentialReads[name] {
		return
	}
	generation := v.windowGeneration
	v.credentialReads[name] = true
	v.enqueueTaskLocked(func() {
		v.mu.Lock()
		stale := v.disposed || generation != v.windowGeneration
		v.mu.Unlock()
		if stale {
			return
		}

		status, err := v.actions.Credentials(name)
		v.mu.Lock()
		// A reopened window may already have queued its own read for this name.
		if v.disposed || generation != v.windowGeneration {
			v.mu.Unlock()
			return
		}
		delete(v.credentialReads, name)
		v.applyCredentialStatusLocked(name, status, err)
		loadUsage := err == nil && (name == "" || name == "deepl") &&
			!v.addingMode && v.selectedService == "deepl" && slices.Contains(v.credentials.Stored, keys.DeeplKey)
		v.mu.Unlock()
		if loadUsage {
			v.loadDeeplUsageAsync()
		}
		v.invalidate()
	})
}

func (v *View) applyCredentialStatusLocked(name string, status CredentialStatus, err error) {
	if err != nil {
		v.credentialErrors[name] = usermessage.Format("读取服务状态失败", err)
		return
	}
	if name == "" {
		v.credentialsLoaded = true
		v.credentials = status
		clear(v.credentialErrors)
		return
	}

	delete(v.credentialErrors, name)
	fields := keys.ForServices(name)
	stored := slices.DeleteFunc(slices.Clone(v.credentials.Stored), func(key string) bool {
		return slices.Contains(fields, key)
	})
	for _, key := range fields {
		if slices.Contains(status.Stored, key) {
			stored = append(stored, key)
		}
	}
	configured := slices.DeleteFunc(slices.Clone(v.credentials.Configured), func(service string) bool {
		return service == name
	})
	if slices.Contains(status.Configured, name) {
		configured = append(configured, name)
	}
	v.credentials = CredentialStatus{Stored: stored, Configured: configured}
}

func (v *View) openKeyPageAsync(open func(string) error, service string) {
	v.mu.Lock()
	if v.disposed || open == nil {
		v.mu.Unlock()
		return
	}
	generation := v.windowGeneration
	v.mu.Unlock()

	// Shell startup may block; keep it independent of the UI and settings writer.
	go func() {
		if err := open(service); err != nil {
			v.mu.Lock()
			stale := v.disposed || generation != v.windowGeneration
			if !stale {
				v.pendingToast = usermessage.Format("打开控制台失败", err)
			}
			v.mu.Unlock()
			if !stale {
				v.invalidate()
			}
		}
	}()
}

// Reset on credential changes and window closure. Cancellation alone cannot
// reject a result which was already completing, so retain the generation check.
func (v *View) resetUsageLocked() {
	v.usageGeneration++
	if v.usageCancel != nil {
		v.usageCancel()
		v.usageCancel = nil
	}
	v.usageLoaded = false
	v.deeplUsageText = "额度查询中…"
	v.deeplUsagePct = 0
}

func (v *View) loadDeeplUsageAsync() {
	if v.actions.DeeplUsage == nil {
		return
	}
	v.mu.Lock()
	if v.disposed || v.activeTab != TabServices || v.addingMode || v.selectedService != "deepl" ||
		v.usageCancel != nil || v.usageLoaded || v.serviceSaving["deepl"] || v.credentialErrors["deepl"] != "" {
		v.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.usageCancel = cancel
	v.usageGeneration++
	generation := v.usageGeneration
	v.deeplUsageText = "额度查询中…"
	v.deeplUsagePct = 0
	v.mu.Unlock()
	go func() {
		defer cancel()
		usage, err := v.actions.DeeplUsage(ctx)
		v.mu.Lock()
		disposed := v.disposed || generation != v.usageGeneration
		if !disposed {
			v.usageCancel = nil
			v.usageLoaded = err == nil
			if err != nil {
				v.deeplUsageText = "额度查询失败"
			} else {
				pct := 0.0
				if usage.Limit > 0 {
					pct = min(float64(usage.Used)/float64(usage.Limit), 1.0)
				}
				v.deeplUsagePct = pct
				v.deeplUsageText = fmt.Sprintf("本月已用 %d / %d 字符", usage.Used, usage.Limit)
			}
		}
		v.mu.Unlock()
		if !disposed {
			v.invalidate()
		}
	}()
}

func credentialFieldsFor(name string) []serviceCredentialField {
	if fields, ok := serviceCredentialFields[name]; ok {
		return fields
	}
	if key := keys.OpenAIKeyFor(name); key != "" {
		return []serviceCredentialField{{name: key, label: "API Key", placeholder: "sk-…"}}
	}
	return nil
}

// Saved custom endpoints stay editable even if their key is removed externally.
func (v *View) needsServiceSetupLocked(name string) bool {
	services := v.settings.Services
	if name == "magpie" {
		// A failed refresh must leave the current editor and unsaved drafts reachable.
		if _, dirty := v.serviceDrafts[name]; dirty || v.selectedService == name {
			return false
		}
		return v.magpie.gateway.Port == 0 && !services.IsEnabled(name) &&
			services.MagpieOptions() == (config.MagpieOptions{}) && services.PromptFor(name) == (config.PromptSettings{})
	}
	if item := services.Find(name); item != nil && item.HasAccount {
		return false
	}
	if config.IsOpenAICompatibleID(name) {
		configured := services.HasCustomOpenAIOptions() || services.PromptFor("openai") != (config.PromptSettings{}) || services.IsEnabled("openai")
		if name != "openai" || configured {
			return false
		}
	}
	return v.credentialErrors[name] == "" && !v.hasServiceCredentialsLocked(name)
}

func (v *View) hasServiceCredentialsLocked(name string) bool {
	return len(credentialFieldsFor(name)) == 0 || slices.Contains(v.credentials.Configured, name)
}

// Enabled services stay in the list even when a local gateway is temporarily unavailable.
func (v *View) serviceOnLocked(name string) bool {
	return v.settings.Services.IsEnabled(name) && v.hasServiceCredentialsLocked(name)
}

type serviceReadiness struct {
	ready    bool
	checking bool
	problem  string
	// The discovered endpoint can differ from the saved automatic settings.
	model string
	port  int
}

func (v *View) serviceReadinessLocked(name string) serviceReadiness {
	if name == "magpie" {
		return v.magpie.readiness(v.settings.Services.MagpieOptions())
	}
	return serviceReadiness{ready: v.hasServiceCredentialsLocked(name)}
}

func (v *View) selectService(name string) {
	v.mu.Lock()
	if v.disposed {
		v.mu.Unlock()
		return
	}
	v.addingMode = false
	v.addingService = ""
	v.selectedService = name
	if name == "magpie" {
		v.ensureMagpieLocked()
	}
	loadUsage := name == "deepl" && slices.Contains(v.credentials.Stored, keys.DeeplKey)
	v.mu.Unlock()
	if loadUsage {
		v.loadDeeplUsageAsync()
	}
	if name == "dictionary" {
		v.RefreshMDictBooks()
	}
}

func (v *View) openAddService() {
	v.mu.Lock()
	if v.disposed {
		v.mu.Unlock()
		return
	}
	v.addingMode = true
	v.addingService = ""
	v.mu.Unlock()
}

func (v *View) startAddingService(name string) {
	v.mu.Lock()
	if v.disposed {
		v.mu.Unlock()
		return
	}
	v.addingMode = true
	v.addingService = name
	if name == "magpie" || config.IsOpenAICompatibleID(name) {
		v.ensureMagpieLocked()
	}
	v.mu.Unlock()
}

func (v *View) backFromAddService() { v.leaveAddService(true) }
func (v *View) closeAddService()    { v.leaveAddService(false) }

func (v *View) leaveAddService(back bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.serviceSaving[v.addingService] {
		return
	}
	delete(v.serviceDrafts, v.addingService)
	delete(v.testStatuses, v.addingService)
	v.addingService = ""
	v.addingMode = back
}

func (v *View) canDeleteServiceLocked(name string) bool {
	if name == "" || v.serviceSaving[name] || v.testStatuses[name].testing {
		return false
	}
	if name == "magpie" {
		return v.settings.Services.MagpieOptions() != (config.MagpieOptions{}) || v.settings.Services.PromptFor(name) != (config.PromptSettings{})
	}
	if v.settings.Services.IsOpenAICompatible(name) {
		return true
	}
	fields := credentialFieldsFor(name)
	item := v.settings.Services.Find(name)
	return len(fields) > 0 && ((item != nil && item.HasAccount) || slices.Contains(v.credentials.Configured, name) || v.hasStoredCredentialLocked(fields))
}

func (v *View) hasStoredCredentialLocked(fields []serviceCredentialField) bool {
	for _, field := range fields {
		if slices.Contains(v.credentials.Stored, field.name) {
			return true
		}
	}
	return false
}

func (v *View) promptDeleteService(name string) {
	v.mu.Lock()
	if !v.disposed && v.canDeleteServiceLocked(name) {
		v.deletingService = name
	}
	v.mu.Unlock()
}

func (v *View) canEditServiceLocked(name string) bool {
	return !v.disposed && v.activeTab == TabServices && !v.serviceSaving[name] && !v.testStatuses[name].testing
}

func (v *View) updateServiceDraftLocked(name string, draft serviceDraft) {
	if draft.prompt == nil && !draft.connectionChanged() {
		delete(v.serviceDrafts, name)
	} else {
		v.serviceDrafts[name] = draft
	}
	delete(v.testStatuses, name)
}

func changedOption(value, saved string) *string {
	if value == saved {
		return nil
	}
	return &value
}

func (v *View) editServiceName(name, value string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.canEditServiceLocked(name) || !config.IsOpenAICompatibleID(name) {
		return
	}
	saved := ""
	if opts := v.settings.Services.OpenAIOptionsFor(name); opts != nil {
		saved = opts.Name
	}
	draft := v.serviceDrafts[name]
	draft.name = changedOption(value, saved)
	v.updateServiceDraftLocked(name, draft)
}

func (v *View) editServiceBaseURL(name, value string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.canEditServiceLocked(name) || !config.IsOpenAICompatibleID(name) {
		return
	}
	saved := ""
	if opts := v.settings.Services.OpenAIOptionsFor(name); opts != nil {
		saved = opts.BaseURL
	}
	draft := v.serviceDrafts[name]
	if draft.magpie {
		draft.magpie = false
		key := keys.OpenAIKeyFor(name)
		if draft.credentials[key].value == translate.MagpieClientID {
			delete(draft.credentials, key)
		}
	}
	draft.baseURL = changedOption(value, saved)
	v.updateServiceDraftLocked(name, draft)
}

func (v *View) editServiceModel(name, value string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.canEditServiceLocked(name) {
		return
	}
	saved := ""
	if ptr := v.settings.Services.Model(name); ptr != nil {
		saved = *ptr
	} else if !config.IsOpenAICompatibleID(name) {
		return
	}
	draft := v.serviceDrafts[name]
	if draft.magpie && draft.name != nil && *draft.name == magpieName(draftValue(draft.model, "")) {
		label := magpieName(value)
		draft.name = &label
	}
	draft.model = changedOption(value, saved)
	v.updateServiceDraftLocked(name, draft)
}

func (v *View) editServicePrompt(name string, value config.PromptSettings) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.canEditServiceLocked(name) || !config.SupportsTranslationInstructions(name) {
		return
	}
	saved := v.settings.Services.PromptFor(name)
	draft := v.serviceDrafts[name]
	draft.prompt = nil
	if value != saved {
		draft.prompt = &value
	}
	v.updateServiceDraftLocked(name, draft)
}

func (v *View) editServiceExecution(name string, manual bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.canEditServiceLocked(name) {
		return
	}
	next := v.settings.Clone()
	item := next.Services.Find(name)
	if item == nil || item.Manual == manual {
		return
	}
	item.Manual = manual
	v.enqueueSettingsWriteLocked(next, func() error {
		if v.actions.SaveService == nil {
			return errors.New("无法写入服务配置")
		}
		_, err := v.actions.SaveService(name, ServiceChanges{Manual: &manual})
		return err
	})
}

func (v *View) editServiceCredential(name, field, value string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.canEditServiceLocked(name) {
		return
	}
	draft := v.serviceDrafts[name]
	if strings.TrimSpace(value) == "" {
		delete(draft.credentials, field)
	} else {
		if draft.credentials == nil {
			draft.credentials = make(map[string]credentialDraft)
		}
		draft.credentials[field] = credentialDraft{value: value}
	}
	v.updateServiceDraftLocked(name, draft)
}

func (v *View) toggleCredentialRemoval(name, field string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.canEditServiceLocked(name) {
		return
	}
	draft := v.serviceDrafts[name]
	edit := draft.credentials[field]
	edit.remove = !edit.remove
	if !edit.remove && edit.value == "" {
		delete(draft.credentials, field)
	} else {
		if draft.credentials == nil {
			draft.credentials = make(map[string]credentialDraft)
		}
		draft.credentials[field] = edit
	}
	v.updateServiceDraftLocked(name, draft)
}

func (v *View) discardService(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.serviceSaving[name] {
		delete(v.serviceDrafts, name)
		delete(v.testStatuses, name)
	}
}

// Service edits commit independently of queued preferences. Publish the saved
// options immediately while preserving pending toggles, ordering and other form edits.
func (v *View) readServiceSettingsLocked(name string, disabled bool) {
	if v.actions.GetSettings == nil {
		return
	}
	current := v.actions.GetSettings()
	if v.pendingWrites == 0 {
		v.setSettingsLocked(current)
		return
	}
	pending := v.settings
	pending.Services = current.Services.ApplyLayout(pending.Services)
	// Only this service was locked for editing. Other switches may have
	// newer values waiting behind this save in the settings queue.
	for i, item := range pending.Services {
		if item.ID != name {
			pending.Services[i].Manual = v.settings.Services.IsManual(item.ID)
		}
	}
	if disabled {
		if item := pending.Services.Find(name); item != nil {
			item.Enabled = false
		}
	}
	v.setSettingsLocked(config.Normalize(pending))
}

func (v *View) saveService(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	draft, dirty := v.serviceDrafts[name]
	if !v.canEditServiceLocked(name) || !dirty {
		return
	}
	create := v.addingService == name && config.IsOpenAICompatibleID(name) && !v.settings.Services.IsOpenAICompatible(name)
	if draft.magpie && strings.TrimSpace(draftValue(draft.model, "")) == "" {
		v.testStatuses[name] = serviceTestStatus{result: "请选择或输入模型", isError: true}
		return
	}
	if create && strings.TrimSpace(draft.credentials[keys.OpenAIKeyFor(name)].value) == "" {
		v.testStatuses[name] = serviceTestStatus{result: "请输入 API Key", isError: true}
		return
	}
	changes := ServiceChanges{
		Create: create,
		Name:   draft.name, BaseURL: draft.baseURL, Port: draft.port, Model: draft.model,
		Prompt: draft.prompt,
	}
	if len(draft.credentials) != 0 {
		changes.Credentials = make(map[string]string, len(draft.credentials))
		for field, edit := range draft.credentials {
			if edit.remove {
				changes.Credentials[field] = ""
			} else {
				changes.Credentials[field] = strings.TrimSpace(edit.value)
			}
		}
	}
	if name == "deepl" {
		v.resetUsageLocked()
	}
	v.serviceSaving[name] = true
	v.testStatuses[name] = serviceTestStatus{}
	v.enqueueTaskLocked(func() {
		var result ServiceSaveResult
		var writeErr error
		if v.actions.SaveService != nil {
			result, writeErr = v.actions.SaveService(name, changes)
		} else {
			writeErr = errors.New("无法写入服务配置")
		}
		var status CredentialStatus
		var credErr error
		readCredentials := len(changes.Credentials) != 0 && v.actions.Credentials != nil
		if changes.Create && writeErr != nil {
			readCredentials = false
		}
		if readCredentials {
			status, credErr = v.actions.Credentials(name)
		}
		v.mu.Lock()
		disposed := v.disposed
		if !disposed {
			delete(v.serviceSaving, name)
			if writeErr != nil {
				message := usermessage.Format("保存失败", writeErr)
				v.testStatuses[name] = serviceTestStatus{result: message, isError: true}
				if v.activeTab != TabServices {
					v.pendingToast = shared.ServiceDisplayName(v.settings.Services, name) + " " + message
				}
			} else {
				delete(v.serviceDrafts, name)
				v.testStatuses[name] = serviceTestStatus{result: "配置已保存"}
				if result.Disabled {
					v.pendingToast = shared.ServiceDisplayName(v.settings.Services, name) + " 已停用"
				}
			}
			if readCredentials {
				v.applyCredentialStatusLocked(name, status, credErr)
			}
			if credErr != nil && writeErr == nil {
				// The write succeeded. Keep confirmed edits visible even if
				// the keyring cannot confirm the rest of the service's status.
				stored := slices.DeleteFunc(slices.Clone(v.credentials.Stored), func(key string) bool {
					_, changed := changes.Credentials[key]
					return changed
				})
				for key, value := range changes.Credentials {
					if value != "" {
						stored = append(stored, key)
					}
				}
				v.credentials.Stored = stored
				if result.Disabled {
					v.credentials.Configured = slices.DeleteFunc(slices.Clone(v.credentials.Configured), func(service string) bool {
						return service == name
					})
				}
			}
			v.readServiceSettingsLocked(name, result.Disabled)
			if writeErr == nil && v.addingMode && v.addingService == name {
				fields := credentialFieldsFor(name)
				ready := len(fields) == 0 || (credErr == nil && slices.Contains(v.credentials.Configured, name))
				if changes.Create || ready {
					v.addingMode = false
					v.addingService = ""
					v.selectedService = name
					v.focusService = name
				} else if credErr == nil {
					v.testStatuses[name] = serviceTestStatus{result: "已保存部分凭证，请补全其余凭证"}
				}
			}
		}
		loadUsage := !disposed && credErr == nil && name == "deepl" && !v.addingMode && v.selectedService == "deepl" && slices.Contains(v.credentials.Stored, keys.DeeplKey)
		v.mu.Unlock()
		if loadUsage {
			v.loadDeeplUsageAsync()
		}
		if !disposed {
			v.invalidate()
		}
	})
}

func (v *View) deleteService(name string) {
	v.mu.Lock()
	if v.disposed || !v.canDeleteServiceLocked(name) {
		v.mu.Unlock()
		return
	}
	custom := name != "openai" && v.settings.Services.IsOpenAICompatible(name)
	if name == "deepl" {
		v.resetUsageLocked()
	}
	displayName := shared.ServiceDisplayName(v.settings.Services, name)
	v.serviceSaving[name] = true
	v.enqueueTaskLocked(func() {
		var err error
		if v.actions.DeleteService != nil {
			err = v.actions.DeleteService(name)
		} else {
			err = errors.New("无法删除服务")
		}
		v.mu.Lock()
		disposed := v.disposed
		if !disposed {
			delete(v.serviceSaving, name)
			if err != nil {
				v.pendingToast = usermessage.Format("删除失败", err)
			} else {
				delete(v.serviceDrafts, name)
				delete(v.testStatuses, name)
				v.applyCredentialStatusLocked(name, CredentialStatus{}, nil)
				v.readServiceSettingsLocked(name, true)
				if v.selectedService == name {
					v.selectedService = ""
				}
				if custom {
					delete(v.serviceToggles, name)
					delete(v.probeCancels, name)
					v.pendingToast = displayName + " 已删除"
				} else {
					v.pendingToast = displayName + " 配置已移除"
				}
			}
		}
		v.mu.Unlock()
		if !disposed {
			v.invalidate()
		}
	})
	v.mu.Unlock()
}

func (v *View) testConnection(name string) {
	v.mu.Lock()
	_, dirty := v.serviceDrafts[name]
	if !v.canEditServiceLocked(name) || dirty || v.credentialErrors[name] != "" ||
		name == "magpie" && !v.serviceReadinessLocked(name).ready {
		v.mu.Unlock()
		return
	}
	generation := v.windowGeneration
	ctx, cancel := context.WithCancel(context.Background())
	v.probeCancels[name] = cancel
	v.testStatuses[name] = serviceTestStatus{testing: true, result: "正在测试…"}
	v.mu.Unlock()
	v.invalidate()

	v.enqueueTask(func() {
		v.mu.Lock()
		disposed := v.disposed || generation != v.windowGeneration
		v.mu.Unlock()
		if disposed {
			cancel()
			return
		}
		go func() {
			defer cancel()
			networkCtx, networkCancel := context.WithTimeout(ctx, 12*time.Second)
			defer networkCancel()
			var errMsg string
			if v.actions.TestService != nil {
				errMsg = v.actions.TestService(networkCtx, name)
			}
			v.mu.Lock()
			disposed = v.disposed || generation != v.windowGeneration || ctx.Err() != nil
			if !disposed {
				if errMsg != "" {
					v.testStatuses[name] = serviceTestStatus{result: errMsg, isError: true}
				} else {
					v.testStatuses[name] = serviceTestStatus{result: "连接成功"}
				}
			}
			v.mu.Unlock()
			if !disposed {
				v.invalidate()
			}
		}()
	})
}

func sameServiceSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, s := range a {
		if !slices.Contains(b, s) {
			return false
		}
	}
	return true
}

func moveSliceItem(items []string, fromSvc, toSvc string) []string {
	from := slices.Index(items, fromSvc)
	to := slices.Index(items, toSvc)
	if from < 0 || to < 0 || from == to {
		return items
	}
	out := slices.Clone(items)
	out = slices.Delete(out, from, from+1)
	out = slices.Insert(out, to, fromSvc)
	return out
}

type settingsDragState struct {
	preview  []string
	target   string
	pointerY float32
}

func (d *settingsDragState) clear() { *d = settingsDragState{} }

func (v *View) finishDragLocked() {
	preview := v.drag.preview
	v.drag.clear()
	if len(preview) == 0 {
		return
	}

	next := v.settings
	order := next.Services.IDs()
	remaining := preview
	for index, item := range next.Services {
		service := item.ID
		if !next.Services.KnowsService(service) || !v.serviceOnLocked(service) {
			continue
		}
		// Credential reads can change the enabled rows between rendering and drop.
		if len(remaining) == 0 || !slices.Contains(preview, service) {
			return
		}
		order[index] = remaining[0]
		remaining = remaining[1:]
	}
	if len(remaining) == 0 && !slices.Equal(order, next.Services.IDs()) {
		next.Services = next.Services.Reorder(order...)
		v.enqueueSaveLocked(next)
	}
}

// Keep the native loop available while queued writes may marshal back to it.
// The quit listener must never synchronously wait for the writer on the UI thread.
func (v *View) PrepareQuit(retry func()) bool {
	v.Dispose()
	v.mu.Lock()
	defer v.mu.Unlock()
	// Canceling an idle quit would discard MyGo's pending Relaunch.
	if len(v.tasks) == 0 {
		return true
	}
	if !v.quitWaiting {
		v.quitWaiting = true
		go func() { <-v.taskDone; retry() }()
	}
	return false
}
