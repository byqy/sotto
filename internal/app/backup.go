package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"sotto/internal/config"
	"sotto/internal/hotkey"
	"sotto/internal/keys"
	"sotto/internal/ui/settings"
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
	if !selection.Valid() || (selection.Credentials != 0) != (password != "") {
		return "", usermessage.New("请检查备份范围和密码")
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
	a.configWriteMu.Lock()
	cfg := a.settings()
	var credentials map[string]string
	groups := keys.BackupKeysFor(cfg, selection.Credentials)
	if password != "" {
		names := slices.Sorted(maps.Keys(groups))
		current := a.keys.Snapshot(names)
		if readErr := current.Err(names...); readErr != nil {
			err = backupReadError(cfg, config.Settings{}, current, readErr)
		}
		credentials = make(map[string]string)
		for _, name := range names {
			if value := current.Get(name); value != "" {
				credentials[name] = value
			}
		}
	}
	a.configWriteMu.Unlock()
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", nil
	}
	if err := config.SaveBackup(path, cfg, selection.Sections, credentials, password, mygo.App.Version()); err != nil {
		return "", fmt.Errorf("export settings backup: %w", err)
	}
	if password == "" {
		return "备份已保存，不含服务凭证", nil
	}
	if count := incompleteAccounts(cfg, selection.Credentials, credentials); count > 0 {
		return fmt.Sprintf("备份已加密保存，%d 个服务的凭证不完整，恢复后可能需要补全", count), nil
	}
	present := groups.Present(credentials)
	switch selection.Credentials &^ present {
	case config.BackupServices:
		return "备份已加密保存，未找到翻译服务凭证", nil
	case config.BackupOCR:
		return "备份已加密保存，未找到文字识别凭证", nil
	case config.BackupKeyGroups:
		return "备份已加密保存，未找到任何服务凭证", nil
	}
	return "备份和所选服务凭证已加密保存", nil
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
	file, err := config.OpenPreviousBackup(filepath.Join(filepath.Dir(a.cfgPath), previousSettingsBackup), a.settings().OCR)
	if err != nil {
		return nil, usermessage.Explain(err, "无法读取自动备份，请重新打开设置或选择其他备份")
	}
	if file.Encrypted() {
		return nil, usermessage.New("自动备份格式无效")
	}
	return file, nil
}

type backupChoices struct {
	scope           config.BackupScope
	replaceServices bool
	replace         map[string]bool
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
	cfg := data.Settings
	allowed := keys.BackupKeysFor(cfg, data.Sections)
	credentials := make(map[string]string)
	for name, value := range data.Credentials {
		group, ok := allowed[name]
		if selection.Credentials == 0 || (ok && !selection.Credentials.Has(group)) {
			continue
		}
		if !ok || strings.TrimSpace(value) == "" {
			return "", usermessage.New("备份包含无效的服务凭证")
		}
		credentials[name] = value
	}
	data.Credentials = credentials
	choices := backupChoices{scope: selection.Sections, replaceServices: selection.ReplaceServices, replace: make(map[string]bool)}
	for ctx.Err() == nil {
		result, err := a.commitSettingsBackup(ctx, data, choices)
		var conflicts backupCredentialConflicts
		if !errors.As(err, &conflicts) {
			return result, err
		}
		for _, id := range conflicts {
			parent := a.backupParent(ctx)
			if parent == nil {
				return "", nil
			}
			name, detail := backupConflictPrompt(a.settings(), cfg, id)
			reply, err := mygo.Dialog.Message(mygo.MessageOptions{
				Parent: parent, Type: mygo.MessageWarning, Title: "服务凭证冲突",
				Message:      "要覆盖「" + name + "」的本机凭证吗？",
				Detail:       detail,
				Buttons:      []string{"保留本机凭证", "覆盖已有凭证", "取消恢复"},
				CancelButton: 2, DestructiveButtons: []int{1},
			})
			if err != nil || (reply.Button != 0 && reply.Button != 1) {
				return "", err
			}
			choices.replace[id] = reply.Button == 1
		}
	}
	return "", nil
}

func backupConflictPrompt(local, incoming config.Settings, id string) (string, string) {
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
	const warning = "原凭证无法从自动备份中找回。"
	if after == "" {
		return name, "保留将继续使用本机凭证，覆盖将改用备份中的整组凭证。" + warning
	}
	before, after = backupDisplayAddress(before), backupDisplayAddress(after)
	if before == after {
		after += "（隐藏的地址信息不同）"
	}
	return name, fmt.Sprintf("本机地址　%s\n备份地址　%s\n\n保留本机凭证时，导入的服务需单独配置凭证。覆盖将改用备份中的地址和凭证，%s", before, after, warning)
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
	if scope.Has(config.BackupHotkeys) {
		data.Settings.Hotkeys = canonicalHotkeys(data.Settings.Hotkeys)
	}
	cfg := data.Apply(previous, scope)
	creds, err := a.backupCredentials(previous, data, choices)
	if err != nil {
		return "", err
	}
	var pending []string
	if scope.Has(config.BackupServices) {
		cfg.Services, pending = restoreServices(previous.Services, cfg, creds, choices.replaceServices)
	}
	notice := ""
	if scope.Has(config.BackupOCR) && data.HasOCRServices() {
		var missing []string
		cfg.OCR, missing = restoreOCR(previous.OCR, data, creds, choices.replaceServices)
		pending = append(pending, missing...)
		requested := previous.OCR
		if data.HasOCREngine() {
			requested = data.Settings.OCR
		}
		if _, online := requested.Find(requested.Engine); online && cfg.OCR.Engine == config.Default().OCR.Engine {
			notice = "，已改用本机文字识别"
		}
	}
	if scope.Has(config.BackupOCR) && data.HasOCREngine() && !data.HasOCRServices() && strings.HasPrefix(cfg.OCR.Engine, "ocr-") {
		target, exists := previous.OCR.Find(cfg.OCR.Engine)
		shown, _ := data.Settings.OCR.Find(cfg.OCR.Engine)
		if !exists || target != shown {
			return "", usermessage.New("原文字识别服务已更改或移除，请重新选择引擎")
		}
		if _, err := a.ocrCredentials(ctx, settings.OCREdit{Service: target}); err != nil {
			return "", err
		}
	}
	// Repeating an import must not overwrite the user's only undo point.
	undo := scope.Undo(previous, cfg)
	if len(creds.incomplete) > 0 {
		notice += "，" + strings.Join(creds.incomplete, "、") + " 的备份凭证不完整，已保留本机凭证"
	}
	if len(pending) > 0 {
		notice += "，请补全凭证后启用 " + strings.Join(pending, "、")
	}
	if undo.Sections == 0 {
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
	var snapshot [32]byte
	err = a.commitBackupHotkeys(&cfg, previous.Hotkeys, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		staged, snapshot, err = undo.StagePreviousSettings(filepath.Dir(a.cfgPath), mygo.App.Version())
		if err != nil {
			return usermessage.Explain(err, usermessage.Format("无法保存当前设置，已取消恢复", err))
		}
		creds.rememberBindings(snapshot, previous, cfg, undo.Sections)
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
			return usermessage.Explain(err, fmt.Sprintf("%s快捷键不适用于本机，请取消勾选「快捷键」后重试", hotkeyLabels[action]))
		}
		if err := checkHotkeyConflict(cfg.Hotkeys, action, parsed.String()); err != nil {
			return err
		}
		desired[action] = parsed.String()
	}
	return commitHotkeys(old, desired, func(value string) error {
		if err := a.shortcutBackend.Register(value, a.onShortcut(value)); err != nil {
			return usermessage.Explain(err, "快捷键注册失败，请取消勾选「快捷键」后重试")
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
