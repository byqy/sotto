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
	undo             bool
	data             config.BackupData
	translationHosts string
	available        config.BackupScope
	credentialGroups config.BackupScope
	selection        config.BackupSelection
	savedOnly        bool
	password         string
	passwordStep     bool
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
			label = "本机加密"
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
							available:        config.BackupAll,
							credentialGroups: config.BackupKeyGroups,
							selection:        config.BackupSelection{Sections: config.BackupAll},
						}
					}
				})
				p.button(c.Key("restore"), "从备份恢复", false, v.openBackup)
			})
		})
		if previous != "" && v.actions.UndoBackup != nil {
			renderSettingRow(c, p, "恢复前的自动备份", previous, false, func() {
				p.button(c.Key("previous"), "还原自动备份", false, func() { v.openBackupWith(v.actions.PreviousBackup, true) })
			})
		}
	})
}

func (v *View) runBackupLocked(job func(context.Context) (*backupForm, string, error), errorSummary string, restoring config.BackupSelection) {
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
		// A failed rollback may also change credentials and the undo snapshot.
		refresh := restoring.Sections != 0 && (err != nil || message != "")
		refreshServices := false
		if refresh && err == nil && restoring.Sections.Has(config.BackupPreferences) && !restoring.KeepHotkeys {
			clear(v.hotkeyConflicts)
		}
		if refresh && restoring.Sections.Has(config.BackupOCR) {
			v.ocrIssues = nil
			if v.activeTab == TabOCR {
				v.refreshOCRCredentialsLocked()
			}
		}
		if refresh && restoring.Sections.Has(config.BackupServices) {
			v.credentialsLoaded = false
			v.credentials = CredentialStatus{}
			clear(v.credentialErrors)
			v.resetServiceProbesLocked()
			v.resetUsageLocked()
			// The dialog lives on the General page, but a restore can finish
			// after the user returns to the Services page.
			refreshServices = v.activeTab == TabServices
		}
		if err != nil {
			v.pendingToast = usermessage.Format(errorSummary, err)
		} else if message != "" {
			v.pendingToast = message
		}
		v.mu.Unlock()
		if refreshServices {
			v.RefreshCredentialsAsync()
		}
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
	{config.BackupPreferences, "应用偏好", "通用设置、翻译行为、文本处理和快捷键"},
	{config.BackupServices, "翻译服务", "服务配置、模型、提示词和排序"},
	{config.BackupOCR, "文字识别", "识别引擎和在线服务配置"},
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
		if undo {
			return &backupForm{file: file, undo: true, selection: config.BackupSelection{Sections: config.BackupAll}}, "", nil
		}
		f := &backupForm{file: file}
		if !file.Encrypted() {
			return f.unlock("")
		}
		return f, "", nil
	}, "无法读取备份", config.BackupSelection{})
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
	f.available = data.Sections
	if len(data.Credentials) > 0 {
		f.credentialGroups = keys.BackupKeysFor(data.Settings, data.Sections).Present(data.Credentials)
	}
	f.selection = data.DefaultRestore(f.file.Platform, runtime.GOOS)
	return f, "", nil
}

// The preview precedes conflict resolution. List possible automatic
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
	if global && scope.Has(config.BackupPreferences) {
		dirty = append(dirty, "应用偏好")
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
	unlock := restore && !f.undo && f.data.Sections == 0
	showPassword := unlock || f.passwordStep
	configurePassword := !restore && !showPassword && f.selection.Credentials
	title, action := "备份设置", "保存备份"
	if f.undo {
		title, action = "还原自动备份", "确认还原"
	} else if unlock {
		title, action = "解锁备份", "继续"
	} else if restore {
		title, action = "从备份恢复", "恢复设置"
	} else if f.passwordStep {
		title = "设置备份密码"
	} else if configurePassword {
		action = "设置密码"
	}
	closeForm := func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.backupForm == f {
			v.backupForm = nil
		}
	}
	renderServiceDialog(c.Key(title), p, title, false, closeForm, func(_, maxH float32) {
		ui.Text(c, title).FontSize(16).FontWeight(600).TextColor(p.fg)
		var valid, submitted bool
		ui.Scroll(c.Key("backup-scroll")).FillWidth().MaxHeight(maxH - 132).Children(func() {
			ui.Column(c).FillWidth().Gap(9).Children(func() {
				if f.undo {
					settingsDescription(c, "将还原 "+f.file.CreatedAt.Local().Format("2006-01-02 15:04")+" 的应用偏好、翻译服务、文字识别设置及相关凭证", p.muted)
					settingsDescription(c, "此后新增的服务及凭证将被删除，其他更改也会被覆盖，此操作无法撤销", p.warning)
					valid = true
				} else if showPassword {
					valid, submitted = f.renderPassword(c, p, unlock)
				} else {
					valid = v.renderBackupOptions(c, p, f)
				}
			})
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Spacer(c)
			if f.passwordStep {
				p.button(c.Key("back"), "返回", false, func() { f.passwordStep = false })
			} else {
				p.button(c.Key("cancel"), "取消", false, closeForm)
			}
			confirm := func() {
				if configurePassword {
					f.passwordStep = true
					return
				}
				v.submitBackup(f, unlock)
			}
			p.saveButton(c.Key("confirm"), action, false, !valid, confirm)
			if submitted && valid {
				confirm()
			}
		})
	})
}

func (f *backupForm) renderPassword(c *ui.Context, p settingsPalette, unlock bool) (valid, submitted bool) {
	if !unlock {
		settingsDescription(c, "请设置密码以加密整份备份，恢复时需输入此密码", p.muted)
	}
	password := settingsTextInput(c.Key("password"), &f.password).Label("备份密码").Placeholder("备份密码").Password().FillWidth().AutoFocus()
	if unlock {
		return f.password != "", password.Submitted()
	}
	repeat := settingsTextInput(c.Key("repeat"), &f.repeat).Label("确认密码").Placeholder("确认密码").Password().FillWidth()
	if f.repeat != "" && f.password != f.repeat {
		settingsDescription(c, "两次输入的密码不一致", p.warning)
		return false, false
	}
	settingsDescription(c, fmt.Sprintf("密码至少 %d 个字符，忘记密码将无法恢复此备份", config.BackupPasswordMin), p.muted)
	valid = f.password == f.repeat && config.ValidBackupPassword(f.password)
	return valid, password.Submitted() || repeat.Submitted()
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
			if f.available != g.scope {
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
	backupCheckbox(c.Key("saved-only"), &f.savedOnly, "仅备份已保存的设置，忽略「"+dirty+"」的草稿")
	return f.selection.Valid() && f.savedOnly
}

// MyGo sizes the box and check stroke from the theme's spacing unit.
func backupCheckbox(c *ui.Context, checked *bool, label string) ui.Element {
	base := c.Theme()
	compact := *base
	compact.Spacing = 3.5
	c.SetTheme(&compact)
	defer c.SetTheme(base)
	return ui.Checkbox(c, checked, label).Gap(8).MinHeight(20)
}

func (f *backupForm) renderSections(c *ui.Context, p settingsPalette) {
	restore := f.file != nil
	sel := &f.selection
	verb := "备份"
	if restore {
		verb = "恢复"
	}
	ui.Column(c.Key("groups")).FillWidth().Radius(9).Background(p.card).Border(1, p.border).Padding(4, 14).Children(func() {
		first := true
		for _, g := range backupGroups {
			if !f.available.Has(g.scope) {
				continue
			}
			if !first {
				ui.Box(c).FillWidth().Height(1).Background(p.border)
			}
			first = false
			on := sel.Sections.Has(g.scope)
			ui.Row(c.Key(g.name)).FillWidth().AlignItems(ui.Center).Gap(12).Padding(8, 0).Children(func() {
				if backupCheckbox(c.Key("group"), &on, g.name).Width(94).Shrink(0).Label(verb + g.name).Changed() {
					sel.Sections ^= g.scope
				}
				help := g.help
				if restore && g.scope == config.BackupOCR && !f.data.HasOCRServices() {
					help = "仅恢复引擎选择"
				} else if restore && g.scope.Has(config.BackupKeyGroups) && !f.credentialGroups.Has(g.scope) {
					help = "不含服务凭证"
				}
				settingsDescription(c, help, p.muted).Grow(1).MinWidth(0)
			})
		}
	})
	if restore && sel.Sections.Has(config.BackupPreferences) && f.data.HasHotkeys() {
		backupCheckbox(c.Key("keep-hotkeys"), &sel.KeepHotkeys, "保留本机快捷键")
	}
	available := sel.Sections.Has(f.credentialGroups)
	if !available {
		sel.Credentials = false
	}
	if !restore {
		backupCheckbox(c.Key("credentials"), &sel.Credentials, "包含服务凭证").Disabled(!available)
		if sel.Credentials {
			settingsDescription(c, "下一步设置密码，加密整份备份", p.muted)
			settingsDescription(c, "恢复时需要输入此密码", p.muted)
		} else {
			if available {
				settingsDescription(c, "恢复时，若备份缺少必要凭证，将保留该服务在本机的完整配置", p.muted)
			}
			settingsDescription(c, "备份不会加密，分享前请检查是否含有敏感信息", p.muted)
		}
		return
	}
	if sel.Sections.Has(config.BackupServices) || (sel.Sections.Has(config.BackupOCR) && f.data.HasOCRServices()) {
		settingsDescription(c, "同一服务优先采用完整配置，冲突时由你决定是否覆盖本机配置", p.muted)
		if available {
			settingsDescription(c, "备份中的凭证会随对应服务一起导入", p.muted)
		}
	}
	if sel.Sections.Has(config.BackupServices) && f.translationHosts != "" {
		settingsDescription(c, "恢复后，自动翻译可能将原文发送至 "+f.translationHosts, p.warning)
	}
	if sel.Sections.Has(config.BackupOCR) && f.data.HasOCREngine() {
		ocr := f.data.Settings.OCR
		if service, ok := ocr.Find(ocr.Engine); ok {
			target := service.DisplayName()
			if service.Provider == config.OCROpenAI {
				target, _ = ocrServiceHint(service)
			}
			settingsDescription(c, "若恢复后使用「"+target+"」，截图识字和截图翻译会将图片发送给该服务", p.warning)
		}
	}
	settingsDescription(c, "恢复前会在本机加密备份当前设置和服务凭证，自动备份只保留最近一份", p.muted)
}

func (v *View) submitBackup(f *backupForm, unlock bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.backupForm != f {
		return
	}
	var password string
	if unlock || f.selection.Credentials {
		password = f.password
	}
	f.password, f.repeat = "", ""
	v.backupForm = nil
	if unlock {
		v.runBackupLocked(func(context.Context) (*backupForm, string, error) { return f.unlock(password) }, "无法解锁备份", config.BackupSelection{})
		return
	}
	selection := f.selection
	restore := f.file != nil
	var restoring config.BackupSelection
	failure := "无法保存备份"
	if restore {
		restoring = selection
		restoring.KeepHotkeys = !f.undo && (selection.KeepHotkeys || !f.data.HasHotkeys())
		failure = "无法恢复设置"
		if f.undo {
			failure = "无法还原自动备份"
		}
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
		if f.undo {
			msg, err = v.actions.UndoBackup(ctx, f.file)
		} else if restore {
			msg, err = v.actions.RestoreBackup(ctx, f.data, selection)
		} else {
			msg, err = v.actions.ExportBackup(ctx, selection, password)
		}
		if err != nil {
			return f, "", err
		}
		return nil, msg, nil
	}, failure, restoring)
}
