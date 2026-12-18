package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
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

// Keep the legacy name so an upgrade replaces the old settings-only snapshot
// on the next restore instead of leaving it beside the new encrypted one.
const previousSettingsBackup = "settings-before-restore.sotto-backup"
const undoKeyName = "settings-undo-key"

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
	// Only expose authenticated snapshots. Keep decrypted credentials out of the view.
	file, _, err := a.loadPreviousBackup(ctx)
	return file, err
}

func (a *application) loadPreviousBackup(ctx context.Context) (*config.BackupFile, config.BackupData, error) {
	if err := ctx.Err(); err != nil {
		return nil, config.BackupData{}, err
	}
	if a.cfgPath == "" {
		return nil, config.BackupData{}, errSettingsReadOnly
	}
	file, err := config.OpenUndo(filepath.Join(filepath.Dir(a.cfgPath), previousSettingsBackup))
	if err != nil {
		return nil, config.BackupData{}, usermessage.Explain(err, "无法读取自动备份，请重新打开设置或选择其他备份")
	}
	key, err := a.undoKey(false)
	if err != nil {
		return nil, config.BackupData{}, err
	}
	defer clear(key)
	data, err := file.DecodeUndo(key)
	if err != nil {
		return nil, config.BackupData{}, usermessage.Explain(err, "无法解密本机自动备份")
	}
	return file, data, nil
}

type serviceConflicts struct {
	ids     []string
	local   config.Settings
	stored  keys.Snapshot
	replace bool
}

func (serviceConflicts) Error() string { return "备份与本机服务冲突" }

func (a *application) restoreSettingsBackup(ctx context.Context, data config.BackupData, selection config.BackupSelection) (string, error) {
	if a.cfgPath == "" {
		return "", usermessage.New("未能读取设置，请重启 Sotto 后重试")
	}
	if scope := selection.Sections; scope == 0 || scope&^config.BackupAll != 0 || scope&^data.Sections != 0 {
		return "", usermessage.New("请选择备份中包含的功能")
	}
	if err := data.Validate(selection.Sections); err != nil {
		return "", err
	}
	if selection.Sections.Has(config.BackupKeyGroups) && len(data.Credentials) > 0 {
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
	result, err := a.commitSettingsBackup(ctx, data, selection, nil)
	var conflicts serviceConflicts
	if !errors.As(err, &conflicts) {
		return result, err
	}
	parent := a.backupParent(ctx)
	if parent == nil {
		return "", nil
	}
	reply, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent: parent, Type: mygo.MessageWarning, Title: "服务冲突",
		Message:      "要用备份中的服务覆盖以下本机服务吗？",
		Detail:       backupConflictPrompt(conflicts.local, data.Settings, conflicts.ids),
		Buttons:      []string{"保留本机", "覆盖服务", "取消恢复"},
		CancelButton: 2, DestructiveButtons: []int{1},
	})
	if err != nil || (reply.Button != 0 && reply.Button != 1) {
		return "", err
	}
	conflicts.replace = reply.Button == 1
	return a.commitSettingsBackup(ctx, data, selection, &conflicts)
}

func backupConflictPrompt(local, incoming config.Settings, ids []string) string {
	details := make([]string, 0, len(ids))
	for _, id := range ids {
		details = append(details, backupConflictAccount(local, incoming, id))
	}
	return strings.Join(details, "\n") + "\n\n你的选择适用于以上所有服务。覆盖会替换本机配置和凭证，备份中缺少的对应凭证将从本机清除。\n\n可用「还原自动备份」撤销本次恢复"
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

func (a *application) commitSettingsBackup(ctx context.Context, data config.BackupData, selection config.BackupSelection, confirmed *serviceConflicts) (string, error) {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	previous := a.settings()
	scope := selection.Sections
	cfg, err := data.Apply(previous, scope)
	if err != nil {
		return "", err
	}
	if scope.Has(config.BackupPreferences) && data.HasHotkeys() {
		if selection.KeepHotkeys {
			cfg.Hotkeys = previous.Hotkeys
		} else {
			// Canonicalize only imported shortcuts. Older backups may omit actions.
			cfg.Hotkeys = canonicalHotkeys(cfg.Hotkeys)
		}
	}
	// Include newly introduced IDs so undo can restore detached credentials
	// or delete credentials which did not exist before this import.
	names := keys.BackupKeysFor(previous, config.BackupAll)
	maps.Copy(names, keys.BackupKeysFor(cfg, scope))
	original := a.keys.Snapshot(slices.Sorted(maps.Keys(names)))
	if err := original.Err(); err != nil {
		return "", usermessage.Explain(err, "无法读取服务凭证，已取消恢复")
	}
	// The native prompt runs outside configWriteMu. Do not overwrite edits
	// made while the user was deciding, even if the service IDs still match.
	if confirmed != nil {
		if !reflect.DeepEqual(confirmed.local, previous) {
			return "", usermessage.New("本机设置已更改，请重新恢复")
		}
		for name := range names {
			if confirmed.stored.Get(name) != original.Get(name) {
				return "", usermessage.New("本机凭证已更改，请重新恢复")
			}
		}
	}
	merge := serviceMerge{local: original, incoming: data.Credentials, confirmed: confirmed, writes: make(map[string]string)}
	if scope.Has(config.BackupServices) {
		cfg.Services = merge.translations(previous, cfg)
	}
	if scope.Has(config.BackupOCR) && data.HasOCRServices() {
		cfg.OCR = merge.ocr(previous.OCR, cfg.OCR, data.HasOCREngine())
	}
	if len(merge.conflicts) > 0 {
		return "", serviceConflicts{ids: merge.conflicts, local: previous, stored: original}
	}
	if reflect.DeepEqual(previous, cfg) && len(merge.writes) == 0 {
		return "本机设置未变", nil
	}
	values := make(map[string]string, len(names))
	for name := range names {
		values[name] = original.Get(name)
	}
	err = a.commitBackupHotkeys(&cfg, previous.Hotkeys, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		key, err := a.undoKey(true)
		if err != nil {
			return err
		}
		defer clear(key)
		path := filepath.Join(filepath.Dir(a.cfgPath), previousSettingsBackup)
		revert, err := config.SaveUndo(path, previous, values, key, mygo.App.Version())
		if err != nil {
			return usermessage.Explain(err, usermessage.Format("无法保存自动备份", err))
		}
		if err = ctx.Err(); err == nil {
			err = a.writeCredentials(original, merge.writes, func() error { return a.persistSettings(cfg) })
		}
		if err == nil {
			return nil
		}
		// A partial rollback may leave the only copy of a replaced key in this snapshot.
		if errors.Is(err, errCredentialRollback) {
			return usermessage.Explain(err, "部分凭证未能还原，已保留本次自动备份，请在系统凭证库可用后还原自动备份")
		}
		if rollbackErr := revert(); rollbackErr != nil {
			return fmt.Errorf("%w (restore prior undo: %w)", err, rollbackErr)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	a.publishRestoredSettings(cfg)
	msg := "已恢复设置"
	if merge.added > 0 {
		msg += fmt.Sprintf("，新增 %d 个服务", merge.added)
	}
	if merge.replaced > 0 {
		msg += fmt.Sprintf("，覆盖 %d 个服务", merge.replaced)
	}
	if len(merge.pending) > 0 {
		msg += "，待配置：" + strings.Join(merge.pending, "、")
	}
	return msg, nil
}

func (a *application) publishRestoredSettings(cfg config.Settings) {
	a.applySettings(cfg)
	if mygo.App.IsReady() {
		mygo.RunOnMain(a.refreshTrayMenu)
	}
}

func (a *application) undoKey(create bool) ([]byte, error) {
	stored := a.keys.Snapshot([]string{undoKeyName})
	if err := stored.Err(); err != nil {
		return nil, usermessage.Explain(err, "无法读取自动备份密钥")
	}
	key, err := base64.StdEncoding.DecodeString(stored.Get(undoKeyName))
	if err == nil && len(key) == 32 {
		return key, nil
	}
	if !create {
		return nil, usermessage.New("本机自动备份密钥不可用")
	}
	// A malformed local key cannot decrypt any snapshot. Replace it while
	// creating a new one so restores are not blocked permanently.
	key = make([]byte, 32)
	rand.Read(key)
	if err := a.keys.Set(undoKeyName, base64.StdEncoding.EncodeToString(key)); err != nil {
		return nil, usermessage.Explain(err, "无法保存自动备份密钥，已取消恢复")
	}
	return key, nil
}

func (a *application) undoSettingsBackup(ctx context.Context, preview *config.BackupFile) (string, error) {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	file, data, err := a.loadPreviousBackup(ctx)
	if err != nil {
		return "", err
	}
	if preview == nil || !bytes.Equal(file.Ciphertext, preview.Ciphertext) {
		return "", usermessage.New("自动备份已更改，请重新确认")
	}
	previous := a.settings()
	cfg, err := data.Apply(previous, config.BackupAll)
	if err != nil {
		return "", err
	}
	// Remove credentials of services added after the snapshot. An explicit
	// snapshot entry takes precedence, including a previously detached key.
	writes := make(map[string]string, len(data.Credentials))
	retained := keys.BackupKeysFor(cfg, config.BackupAll)
	for name := range keys.BackupKeysFor(previous, config.BackupAll) {
		if _, ok := retained[name]; !ok {
			writes[name] = ""
		}
	}
	maps.Copy(writes, data.Credentials)
	current := a.keys.Snapshot(slices.Sorted(maps.Keys(writes)))
	if err := current.Err(); err != nil {
		return "", usermessage.Explain(err, "无法读取服务凭证，已取消还原")
	}
	err = a.commitBackupHotkeys(&cfg, previous.Hotkeys, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return a.writeCredentials(current, writes, func() error { return a.persistSettings(cfg) })
	})
	if err != nil {
		return "", err
	}
	a.publishRestoredSettings(cfg)
	if err := os.Remove(filepath.Join(filepath.Dir(a.cfgPath), previousSettingsBackup)); err != nil {
		return "已还原设置，但未能删除自动备份", nil
	}
	return "已还原自动备份", nil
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
			return usermessage.Explain(err, fmt.Sprintf("%s快捷键不适用于本机", hotkeyLabels[action]))
		}
		if err := checkHotkeyConflict(cfg.Hotkeys, action, parsed.String()); err != nil {
			return err
		}
		desired[action] = parsed.String()
	}
	return commitHotkeys(old, desired, func(value string) error {
		if err := a.shortcutBackend.Register(value, a.onShortcut(value)); err != nil {
			return usermessage.Explain(err, "快捷键注册失败，请检查快捷键是否被其他应用占用")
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
