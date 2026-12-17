package settings

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/keys"
	"sotto/internal/usermessage"
)

type backupForm struct {
	file             *config.BackupFile
	data             config.BackupData
	translationHosts string
	available        config.BackupSelection
	selection        config.BackupSelection
	savedOnly        bool
	undo             bool
	password         string
	repeat           string
}

func (v *View) cancelBackupLocked() {
	if v.backupCancel != nil {
		v.backupCancel()
		v.backupCancel = nil
	}
	v.backupForm = nil
}

// Validate the snapshot off the UI thread. Reopen it on click in case it changed.
func (v *View) RefreshPreviousBackup() {
	read := v.actions.PreviousBackup
	if read == nil {
		return
	}
	v.enqueueTask(func() {
		file, err := read(context.Background())
		label := ""
		if err == nil && file != nil {
			label = "不含服务凭证"
			if !file.CreatedAt.IsZero() {
				label = file.CreatedAt.Local().Format("2006-01-02 15:04") + " · " + label
			}
		}
		v.mu.Lock()
		v.previousBackupLabel = label
		v.mu.Unlock()
		v.invalidate()
	})
}

func (v *View) renderBackupSettings(c *ui.Context, p settingsPalette) {
	if v.actions.ExportBackup == nil || v.actions.OpenBackup == nil || v.actions.RestoreBackup == nil {
		return
	}
	v.mu.Lock()
	previous := v.previousBackupLabel
	v.mu.Unlock()
	renderSettingsSection(c, p, "设置备份", "", func() {
		renderSettingRow(c, p, "备份与恢复", "备份偏好、服务配置和快捷键，不含翻译历史和本地词典", false, func() {
			ui.Row(c).Gap(8).Children(func() {
				p.button(c.Key("export"), "备份设置", false, func() {
					v.mu.Lock()
					defer v.mu.Unlock()
					if !v.disposed && v.backupCancel == nil {
						v.backupForm = &backupForm{
							available: config.BackupSelection{Sections: config.BackupAll, Credentials: config.BackupKeyGroups},
							selection: config.BackupSelection{Sections: config.BackupAll},
						}
					}
				})
				p.button(c.Key("restore"), "从备份恢复", false, v.openBackup)
			})
		})
		if previous != "" {
			renderSettingRow(c, p, "恢复前的自动备份", previous, false, func() {
				p.button(c.Key("previous"), "恢复此备份", false, func() { v.openBackupWith(v.actions.PreviousBackup, true) })
			})
		}
	})
}

func (v *View) runBackupLocked(job func(context.Context) (*backupForm, string, error), errorSummary string, restoring config.BackupScope) {
	if v.disposed || v.backupCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.backupCancel = cancel
	v.enqueueTaskLocked(func() {
		defer cancel()
		if ctx.Err() != nil {
			return
		}
		form, message, err := job(ctx)
		v.mu.Lock()
		if ctx.Err() != nil {
			v.mu.Unlock()
			return
		}
		v.backupCancel = nil
		v.backupForm = form
		refresh := restoring != 0 && err == nil && message != ""
		if refresh && restoring.Has(config.BackupHotkeys) {
			clear(v.hotkeyConflicts)
		}
		if refresh && restoring.Has(config.BackupOCR) {
			v.ocrIssues = nil
		}
		if refresh && restoring.Has(config.BackupServices) {
			v.credentialsLoaded = false
			v.credentials = CredentialStatus{}
			clear(v.credentialErrors)
			v.resetServiceProbesLocked()
			v.resetUsageLocked()
		}
		if err != nil {
			v.pendingToast = usermessage.Format(errorSummary, err)
		} else if message != "" {
			v.pendingToast = message
		}
		v.mu.Unlock()
		if refresh {
			v.RefreshPreviousBackup()
		}
		v.invalidate()
	})
}

var backupGroups = []struct {
	scope      config.BackupScope
	name, help string
}{
	{config.BackupGeneral, "通用", "主题、托盘操作、自动检查更新"},
	{config.BackupBehavior, "翻译行为", "目标语言、全局指令、字号、气泡与划词"},
	{config.BackupServices, "翻译服务", "服务配置、提示词、顺序与执行方式"},
	{config.BackupOCR, "文字识别", "本机引擎与在线识别服务"},
	{config.BackupHotkeys, "快捷键", "翻译面板、划词、截图等快捷键"},
	{config.BackupText, "文本处理", "翻译前处理、命名与复制格式"},
}

func (v *View) openBackup() { v.openBackupWith(v.actions.OpenBackup, false) }

func (v *View) openBackupWith(open func(context.Context) (*config.BackupFile, error), undo bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.runBackupLocked(func(ctx context.Context) (*backupForm, string, error) {
		file, err := open(ctx)
		if err != nil || file == nil || ctx.Err() != nil {
			return nil, "", err
		}
		f := &backupForm{file: file, undo: undo}
		if file.Encrypted() {
			return f, "", nil
		}
		return f.unlock("")
	}, "无法读取备份", 0)
}

func (f *backupForm) unlock(password string) (*backupForm, string, error) {
	data, err := f.file.Decode(password)
	if errors.Is(err, config.ErrBackupUnlock) {
		return f, "", err
	}
	if err != nil {
		return nil, "", err
	}
	f.data = data
	if data.Sections.Has(config.BackupServices) {
		f.translationHosts = backupTranslationHosts(data.Settings.Services)
	}
	f.available.Sections = data.Sections
	f.available.Credentials = keys.BackupKeysFor(data.Settings, data.Sections).Present(data.Credentials)
	f.selection = f.available
	f.selection.Sections = data.Sections.DefaultRestore(f.file.Platform, runtime.GOOS)
	f.selection.ReplaceServices = f.undo
	return f, "", nil
}

// A preview can precede credential decisions. List possible automatic
// destinations once, without exposing gateway paths or query parameters.
func backupTranslationHosts(services config.ServiceSettings) string {
	seen := make(map[string]bool)
	var hosts []string
	for _, s := range services {
		if !s.Enabled || s.Manual || !config.IsOpenAICompatibleID(s.ID) || (s.ID == "openai" && officialOpenAIEndpoint(s.BaseURL)) {
			continue
		}
		u, err := s.OpenAIEndpoint()
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Host)
		if !seen[host] {
			hosts = append(hosts, host)
			seen[host] = true
		}
	}
	return strings.Join(hosts, "、")
}

func (v *View) backupDraftsLocked(scope config.BackupScope) string {
	global, services := v.unsavedPagesLocked()
	var dirty []string
	if global && scope.Has(config.BackupBehavior) {
		dirty = append(dirty, "翻译行为")
	}
	if services && scope.Has(config.BackupServices) {
		dirty = append(dirty, "翻译服务")
	}
	if v.ocrEditor != nil && v.ocrEditor.edit.Service.ID != "" && scope.Has(config.BackupOCR) {
		dirty = append(dirty, "文字识别")
	}
	return strings.Join(dirty, "、")
}

func (v *View) renderBackupForm(c *ui.Context, p settingsPalette) {
	v.mu.Lock()
	f := v.backupForm
	v.mu.Unlock()
	if f == nil {
		return
	}
	restore := f.file != nil
	unlock := restore && f.data.Sections == 0
	title, action := "备份设置", "保存备份"
	if unlock {
		title, action = "解锁备份", "继续"
	} else if restore {
		title, action = "从备份恢复", "恢复设置"
	}
	closeForm := func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.backupForm == f {
			v.backupForm = nil
		}
	}
	renderServiceDialog(c.Key(title), p, title, false, closeForm, func(_, maxH float32) {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).Grow(1).FontSize(16).FontWeight(600).TextColor(p.fg)
			if !unlock {
				label, next := "全选", f.available.Sections
				if f.selection.Sections == next {
					label, next = "取消全选", 0
				}
				p.button(c.Key("all"), label, false, func() { f.selectSections(next) })
			}
		})
		disabled := false
		ui.Scroll(c.Key("backup-scroll")).FillWidth().MaxHeight(maxH - 132).Children(func() {
			ui.Column(c).FillWidth().Gap(9).Children(func() {
				if !unlock {
					disabled = !v.renderBackupOptions(c, p, f)
				}
				if unlock || (!restore && f.selection.Credentials != 0) {
					disabled = !f.renderPassword(c, p, unlock) || disabled
				}
			})
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Spacer(c)
			p.button(c.Key("cancel"), "取消", false, closeForm)
			p.saveButton(c.Key("confirm"), action, false, disabled, func() { v.submitBackup(f, unlock) })
		})
	})
}

func (f *backupForm) renderPassword(c *ui.Context, p settingsPalette, unlock bool) bool {
	settingsTextInput(c.Key("password"), &f.password).Label("备份密码").Placeholder("备份密码").Password().FillWidth()
	if unlock {
		return f.password != ""
	}
	settingsTextInput(c.Key("repeat"), &f.repeat).Label("确认密码").Placeholder("确认密码").Password().FillWidth()
	help := fmt.Sprintf("密码至少 %d 个字符，忘记密码后无法找回", config.BackupPasswordMin)
	if f.repeat != "" && f.password != f.repeat {
		help = "两次输入的密码不一致"
	}
	settingsDescription(c, help, p.muted)
	return config.ValidBackupPassword(f.password) && f.password == f.repeat
}

func (v *View) renderBackupOptions(c *ui.Context, p settingsPalette, f *backupForm) bool {
	if f.file != nil {
		platform := "Windows"
		if f.file.Platform == "darwin" {
			platform = "macOS"
		}
		source := []string{platform}
		if f.file.AppVersion != "" {
			source = append(source, "Sotto "+f.file.AppVersion)
		}
		if !f.file.CreatedAt.IsZero() {
			source = append(source, f.file.CreatedAt.Local().Format("2006-01-02 15:04"))
		}
		settingsDescription(c, strings.Join(source, " · "), p.muted)
	}
	f.renderSections(c, p)
	for _, g := range backupGroups {
		if err := f.data.Validate(g.scope); err != nil && f.selection.Sections.Has(g.scope) {
			message := usermessage.Format(g.name, err)
			if f.available.Sections != g.scope {
				message += "，可取消勾选后恢复其他设置"
			}
			settingsDescription(c, message, p.warning)
			return false
		}
	}
	v.mu.Lock()
	dirty := v.backupDraftsLocked(f.selection.Sections)
	v.mu.Unlock()
	if dirty == "" {
		return f.selection.Valid()
	}
	if f.file != nil {
		settingsDescription(c, "请先保存或放弃「"+dirty+"」的修改，或取消勾选对应功能", p.warning)
		return false
	}
	ui.Checkbox(c.Key("saved-only"), &f.savedOnly, "仅备份已保存的设置，忽略「"+dirty+"」的草稿")
	return f.selection.Valid() && f.savedOnly
}

func (f *backupForm) selectSections(scope config.BackupScope) {
	if !f.undo && (f.selection.Sections ^ scope).Has(config.BackupKeyGroups) {
		f.selection.ReplaceServices = false
	}
	f.selection.Sections = scope
	f.selection.Credentials &= scope
	f.clearUnusedPassword()
}

func (f *backupForm) clearUnusedPassword() {
	if f.selection.Credentials == 0 {
		f.password, f.repeat = "", ""
	}
}

func (f *backupForm) renderSections(c *ui.Context, p settingsPalette) {
	restore := f.file != nil
	sel := &f.selection
	verb := "备份"
	if restore {
		verb = "恢复"
	}
	ui.Column(c.Key("groups")).FillWidth().Radius(9).Background(p.card).Border(1, p.border).Padding(6, 12).Children(func() {
		for _, g := range backupGroups {
			if !f.available.Sections.Has(g.scope) {
				continue
			}
			on := sel.Sections.Has(g.scope)
			ui.Row(c.Key(g.name)).FillWidth().AlignItems(ui.Center).Gap(8).Padding(5, 0).Children(func() {
				if ui.Checkbox(c.Key("group"), &on, g.name).Label(verb + g.name).Changed() {
					f.selectSections(sel.Sections ^ g.scope)
				}
				help := g.help
				if restore && g.scope.Has(config.BackupKeyGroups) && !f.available.Credentials.Has(g.scope) {
					help = "不含服务凭证"
				}
				if restore && g.scope == config.BackupOCR && !f.data.HasOCRServices() {
					help = "仅恢复引擎选择"
				}
				if restore && g.scope == config.BackupHotkeys && f.file.Platform != runtime.GOOS {
					help = "跨系统恢复，建议保留本机快捷键"
				}
				settingsDescription(c, help, p.muted).Grow(1).MinWidth(0).TextAlign(ui.End)
			})
			if on && f.available.Credentials.Has(g.scope) {
				include := sel.Credentials.Has(g.scope)
				label := "同时备份" + g.name + "凭证"
				if restore {
					label = "使用备份中的" + g.name + "凭证"
				}
				ui.Row(c.Key(g.name+"凭证")).FillWidth().Padding(0, 0, 5, 23).Children(func() {
					if ui.Checkbox(c, &include, label).Changed() {
						sel.Credentials ^= g.scope
						f.clearUnusedPassword()
					}
				})
			}
		}
	})
	if !restore {
		settingsDescription(c, "不含翻译历史、本地词典、开机自启和历史记录设置。", p.muted)
		if sel.Credentials == 0 && sel.Sections.Has(config.BackupBehavior|config.BackupKeyGroups) {
			settingsDescription(c, "文件未加密，分享前请检查服务地址和提示词等私密内容。", p.muted)
		}
		return
	}
	translation := sel.Sections.Has(config.BackupServices)
	ocrList := sel.Sections.Has(config.BackupOCR) && f.data.HasOCRServices()
	if translation || ocrList {
		label := "替换翻译服务列表"
		if translation && ocrList {
			label = "替换翻译服务和文字识别服务列表"
		} else if ocrList {
			label = "替换文字识别服务列表"
		}
		ui.Checkbox(c.Key("replace"), &sel.ReplaceServices, label)
		if sel.ReplaceServices {
			help := "移除本机独有的服务配置，保留系统密钥环中的凭证。"
			if f.undo {
				help = "回退会移除备份后新增的服务配置，相关凭证仍保留在系统密钥环中。"
			}
			settingsDescription(c, help, p.warning)
		} else {
			settingsDescription(c, "保留本机独有的服务", p.muted)
		}
		if translation && f.translationHosts != "" {
			settingsDescription(c, "恢复后，自动翻译可能将原文发送至 "+f.translationHosts, p.warning)
		}
	}
	if sel.Sections.Has(config.BackupOCR) && f.data.HasOCREngine() {
		ocr := f.data.Settings.OCR
		if service, ok := ocr.Find(ocr.Engine); ok {
			target := service.DisplayName()
			if service.Provider == config.OCROpenAI {
				target, _ = ocrServiceHint(service)
			}
			settingsDescription(c, "凭证齐全时将恢复使用「"+target+"」，后续框选的图片会发送给该服务。", p.warning)
		}
	}
	settingsDescription(c, "恢复前会自动备份更改的设置，不含服务凭证。", p.muted)
}

func (v *View) submitBackup(f *backupForm, unlock bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.backupForm != f {
		return
	}
	password := f.password
	f.password, f.repeat = "", ""
	v.backupForm = nil
	if unlock {
		v.runBackupLocked(func(context.Context) (*backupForm, string, error) { return f.unlock(password) }, "无法解锁备份", 0)
		return
	}
	selection := f.selection
	restore := f.file != nil
	scope := config.BackupScope(0)
	failure := "无法保存备份"
	if restore {
		scope = selection.Sections
		failure = "无法恢复设置"
	}
	v.runBackupLocked(func(ctx context.Context) (*backupForm, string, error) {
		// Recheck after queued writes; a failed save may have left a draft.
		v.mu.Lock()
		dirty := v.backupDraftsLocked(selection.Sections)
		v.mu.Unlock()
		if dirty != "" && (restore || !f.savedOnly) {
			return f, "", usermessage.New("请先处理「" + dirty + "」的未保存修改")
		}
		var msg string
		var err error
		if restore {
			msg, err = v.actions.RestoreBackup(ctx, f.data, selection)
		} else {
			msg, err = v.actions.ExportBackup(ctx, selection, password)
		}
		if err != nil {
			return f, "", err
		}
		return nil, msg, nil
	}, failure, scope)
}
