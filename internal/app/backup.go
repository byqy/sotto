package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"sotto/internal/config"
	"sotto/internal/hotkey"
	"sotto/internal/keys"
	"sotto/internal/ui/shared"
	"sotto/internal/usermessage"
)

const previousSettingsBackup = "settings-before-restore.sotto-backup"

var backupFileFilters = []mygo.FileFilter{{Name: "Sotto 设置备份", Extensions: []string{config.BackupExtension}}}

func backupDialogFilename(now time.Time, goos string) string {
	name := "Sotto-" + now.Format("2006-01-02-1504")
	// NSSavePanel supplies the extension from the selected content type.
	if goos == "darwin" {
		return name
	}
	return name + "." + config.BackupExtension
}

func (a *application) backupParent(ctx context.Context) *mygo.Window {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.quitting {
		return nil
	}
	return a.settingsWin
}

func (a *application) exportSettingsBackup(ctx context.Context, selection config.BackupSelection, password string) (string, error) {
	if !selection.Valid() {
		return "", usermessage.New("请选择要备份的设置")
	}
	parent := a.backupParent(ctx)
	if parent == nil {
		return "", nil
	}
	if a.cfgPath == "" {
		return "", usermessage.New("未能读取设置，请重启 Sotto 后重试")
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent: parent, Title: "保存设置备份", ButtonLabel: "保存备份",
		DefaultPath: backupDialogFilename(time.Now(), runtime.GOOS),
		Filters:     backupFileFilters, CreateDirectories: true,
	})
	if err != nil || path == "" || ctx.Err() != nil {
		return "", err
	}
	return a.saveSettingsBackup(ctx, path, selection, password)
}

// Read settings and their credentials under the same lock. File I/O and
// password derivation must not block subsequent configuration changes.
func (a *application) backupSnapshot(selection config.BackupSelection) (config.Settings, map[string]string, error) {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg := a.settings()
	if !selection.Credentials {
		return cfg, nil, nil
	}
	names := slices.Sorted(maps.Keys(keys.BackupKeysFor(cfg, selection.Sections)))
	current := a.keys.Snapshot(names)
	if err := current.Err(); err != nil {
		return config.Settings{}, nil, backupReadError(cfg, current, err)
	}
	credentials := make(map[string]string)
	for _, name := range names {
		if value := current.Get(name); value != "" {
			credentials[name] = value
		}
	}
	return cfg, credentials, nil
}

func (a *application) saveSettingsBackup(ctx context.Context, path string, selection config.BackupSelection, password string) (string, error) {
	cfg, credentials, err := a.backupSnapshot(selection)
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", nil
	}
	if err := config.SaveBackup(path, cfg, selection, credentials, password, mygo.App.Version()); err != nil {
		return "", fmt.Errorf("export settings backup: %w", err)
	}
	if !selection.Credentials {
		return "备份已保存，不含服务凭证", nil
	}
	if len(credentials) == 0 {
		return "已加密保存设置，未找到可备份的服务凭证", nil
	}
	if count := countIncompleteAccounts(cfg, selection.Sections, credentials); count > 0 {
		return fmt.Sprintf("备份已加密保存，%d 个服务需要补全凭证", count), nil
	}
	return "备份已加密保存", nil
}

func (a *application) openSettingsBackup(ctx context.Context) (*config.BackupFile, error) {
	parent := a.backupParent(ctx)
	if parent == nil {
		return nil, nil
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: parent, Title: "选择设置备份", ButtonLabel: "打开备份", Filters: backupFileFilters,
	})
	if err != nil || len(paths) == 0 || ctx.Err() != nil {
		return nil, err
	}
	return config.OpenBackup(paths[0])
}

func (a *application) previousBackup(ctx context.Context) (*config.BackupFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.cfgPath == "" {
		return nil, errSettingsReadOnly
	}
	file, err := config.OpenBackup(filepath.Join(filepath.Dir(a.cfgPath), previousSettingsBackup))
	if err != nil {
		return nil, usermessage.Explain(err, "无法读取自动备份，请重新打开设置或选择其他备份")
	}
	if file.Encrypted() {
		return nil, usermessage.New("自动备份格式无效")
	}
	return file, nil
}

type backupChoices struct {
	scope       config.BackupScope
	keepHotkeys bool
	replace     map[string]bool
}

type backupCredentialConflicts []string

func (backupCredentialConflicts) Error() string { return "备份中的服务已有本机凭证" }

func (a *application) restoreSettingsBackup(ctx context.Context, data config.BackupData, selection config.BackupSelection) (string, error) {
	if a.cfgPath == "" {
		return "", usermessage.New("未能读取设置，请重启 Sotto 后重试")
	}
	if !selection.Valid() || selection.Sections&^data.Sections != 0 {
		return "", usermessage.New("请选择备份中包含的功能")
	}
	if err := data.Validate(selection.Sections); err != nil {
		return "", err
	}
	if !selection.Credentials {
		data.Credentials = nil
	} else if len(data.Credentials) > 0 {
		// The restore pass only visits selected accounts. Validate names against
		// the whole file so an unselected section is not mistaken for an unknown key.
		allowed := keys.BackupKeysFor(data.Settings, data.Sections)
		for name, value := range data.Credentials {
			group, ok := allowed[name]
			if !ok || (selection.Sections.Has(group) && strings.TrimSpace(value) == "") {
				return "", usermessage.New("备份包含无效的服务凭证")
			}
		}
	}
	choices := backupChoices{scope: selection.Sections, keepHotkeys: selection.KeepHotkeys, replace: make(map[string]bool)}
	for ctx.Err() == nil {
		result, err := a.commitSettingsBackup(ctx, data, choices)
		var conflicts backupCredentialConflicts
		if !errors.As(err, &conflicts) {
			return result, err
		}
		parent := a.backupParent(ctx)
		if parent == nil {
			return "", nil
		}
		reply, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: parent, Type: mygo.MessageWarning, Title: "服务凭证冲突",
			Message:      "要覆盖以下服务的本机凭证吗？",
			Detail:       backupConflictPrompt(a.settings(), data.Settings, conflicts),
			Buttons:      []string{"保留本机凭证", "覆盖已有凭证", "取消恢复"},
			CancelButton: 2, DestructiveButtons: []int{1},
		})
		if err != nil || (reply.Button != 0 && reply.Button != 1) {
			return "", err
		}
		// Never apply a choice to a new conflict discovered after the dialog.
		for _, id := range conflicts {
			choices.replace[id] = reply.Button == 1
		}
	}
	return "", nil
}

func backupConflictPrompt(local, incoming config.Settings, ids []string) string {
	details := make([]string, 0, len(ids))
	for _, id := range ids {
		details = append(details, backupConflictAccount(local, incoming, id))
	}
	return strings.Join(details, "\n") + "\n\n保留本机凭证时，地址不同的服务需重新配置凭证\n覆盖后，自动备份无法找回原凭证"
}

func backupConflictAccount(local, incoming config.Settings, id string) string {
	name := shared.ServiceDisplayName(incoming.Services, id)
	var before, after string
	if service, ok := incoming.OCR.Find(id); ok {
		name = "文字识别 · " + service.DisplayName()
		old, _ := local.OCR.Find(id)
		if service.Provider == config.OCROpenAI && !old.SameEndpoint(service) {
			before, after = old.BaseURL, service.BaseURL
		}
	} else {
		if current := shared.ServiceDisplayName(local.Services, id); local.Services.KnowsService(id) && current != name {
			name = fmt.Sprintf("%s（本机为 %s）", name, current)
		}
		if s := incoming.Services.OpenAIOptionsFor(id); s != nil && endpointChanged(local.Services, *s) {
			after = s.BaseURL
			if old := local.Services.OpenAIOptionsFor(id); old != nil {
				before = old.BaseURL
			}
		}
	}
	if after == "" {
		return name
	}
	before, after = backupDisplayAddress(before), backupDisplayAddress(after)
	if before == after {
		after += "（隐藏的地址信息不同）"
	}
	return fmt.Sprintf("%s\n本机地址　%s\n备份地址　%s", name, before, after)
}

func backupDisplayAddress(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "未知"
	}
	// Custom gateways may carry credentials in userinfo or query parameters.
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

func (a *application) commitSettingsBackup(ctx context.Context, data config.BackupData, choices backupChoices) (string, error) {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	previous := a.settings()
	scope := choices.scope
	if scope == 0 || scope&^config.BackupAll != 0 || scope&^data.Sections != 0 {
		return "", usermessage.New("请选择要恢复的功能")
	}
	cfg, err := data.Apply(previous, scope)
	if err != nil {
		return "", err
	}
	if scope.Has(config.BackupPreferences) && data.HasHotkeys() {
		if choices.keepHotkeys {
			cfg.Hotkeys = previous.Hotkeys
		} else {
			// Canonicalize only imported shortcuts. Older backups may omit actions.
			cfg.Hotkeys = canonicalHotkeys(cfg.Hotkeys)
		}
	}
	creds, err := a.backupCredentials(previous, data, choices)
	if err != nil {
		return "", err
	}
	var pending []string
	if scope.Has(config.BackupServices) {
		cfg.Services, pending = restoreServices(previous.Services, cfg, creds)
	}
	notice := ""
	if scope.Has(config.BackupOCR) && data.HasOCRServices() {
		_, online := cfg.OCR.Find(cfg.OCR.Engine)
		var missing []string
		cfg.OCR, missing = restoreOCR(previous.OCR, cfg.OCR, data.HasOCREngine(), creds)
		pending = append(pending, missing...)
		if online && cfg.OCR.Engine == config.Default().OCR.Engine {
			notice = "，已改用本机文字识别"
		}
	}
	if len(creds.incomplete) > 0 {
		notice += "，" + strings.Join(creds.incomplete, "、") + " 的备份凭证不完整，已保留本机凭证"
	}
	if len(pending) > 0 {
		notice += "，请补全凭证后启用 " + strings.Join(pending, "、")
	}
	// Repeating an import must not overwrite the only recovery point.
	if reflect.DeepEqual(previous, cfg) {
		// Credential-only changes cannot be undone by a settings snapshot.
		if len(creds.writes) == 0 {
			return "本机设置未变" + notice, nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := a.writeCredentials(creds.original, creds.writes, func() error { return nil }); err != nil {
			return "", err
		}
		return "已恢复服务凭证" + notice, nil
	}
	var staged string
	err = a.commitBackupHotkeys(&cfg, previous.Hotkeys, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		staged, err = config.StagePreviousSettings(filepath.Dir(a.cfgPath), previous, mygo.App.Version())
		if err != nil {
			return usermessage.Explain(err, usermessage.Format("无法保存当前设置，已取消恢复", err))
		}
		return a.writeCredentials(creds.original, creds.writes, func() error { return a.persistSettings(cfg) })
	})
	if err != nil {
		if staged != "" {
			_ = os.Remove(staged)
		}
		return "", err
	}
	a.applySettings(cfg)
	message := "已恢复设置" + notice
	if err := os.Rename(staged, filepath.Join(filepath.Dir(a.cfgPath), previousSettingsBackup)); err != nil {
		message += "，恢复前的设置已另存为 " + filepath.Base(staged)
	}
	if mygo.App.IsReady() {
		mygo.RunOnMain(a.refreshTrayMenu)
	}
	return message, nil
}

func endpointChanged(previous config.ServiceSettings, next config.Service) bool {
	if !config.IsOpenAICompatibleID(next.ID) {
		return false
	}
	old := previous.OpenAIOptionsFor(next.ID)
	return old == nil || !sameChatEndpoint(*old, next)
}

func sameChatEndpoint(a, b config.Service) bool {
	first, err := a.OpenAIChatEndpoint()
	if err != nil {
		return false
	}
	second, err := b.OpenAIChatEndpoint()
	return err == nil && first.String() == second.String()
}

func (a *application) commitBackupHotkeys(cfg *config.Settings, previous config.HotkeySettings, persist func() error) error {
	if cfg.Hotkeys == previous {
		return persist()
	}
	a.mu.Lock()
	old := a.hotkeys
	a.mu.Unlock()
	desired := make(map[string]string, len(old))
	maps.Copy(desired, old)
	for _, action := range hotkeyActions {
		value := cfg.Hotkeys.Get(action)
		if value == previous.Get(action) {
			continue
		}
		if value == "" {
			delete(desired, action)
			continue
		}
		parsed, err := hotkey.Parse(value, runtime.GOOS)
		if err != nil {
			return usermessage.Explain(err, fmt.Sprintf("%s快捷键不适用于本机，请勾选「保留本机快捷键」后重试", hotkeyLabels[action]))
		}
		if err := checkHotkeyConflict(cfg.Hotkeys, action, parsed.String()); err != nil {
			return err
		}
		desired[action] = parsed.String()
	}
	return commitHotkeys(old, desired, func(value string) error {
		if err := a.shortcutBackend.Register(value, a.onShortcut(value)); err != nil {
			return usermessage.Explain(err, "快捷键注册失败，请勾选「保留本机快捷键」后重试")
		}
		return nil
	}, a.shortcutBackend.Unregister, persist, func(active map[string]string) {
		a.mu.Lock()
		a.hotkeys = active
		for _, action := range hotkeyActions {
			if cfg.Hotkeys.Get(action) != previous.Get(action) {
				delete(a.hotkeyErrors, action)
			}
		}
		a.mu.Unlock()
	})
}
