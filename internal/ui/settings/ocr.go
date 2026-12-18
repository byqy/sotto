package settings

import (
	"context"
	"maps"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/translate"
	"sotto/internal/ui/shared"
	"sotto/internal/usermessage"
)

// OCREdit carries only freshly typed credentials. Saved values stay in the keyring.
type OCREdit struct {
	Service        config.OCRService
	Access, Secret string
}

type ocrEditor struct {
	magpie   bool
	edit     OCREdit
	saving   bool
	deleting bool
	probe    context.Context
	cancel   context.CancelFunc
	result   string
	failed   bool
}

func (e *ocrEditor) stopProbe() {
	if e.cancel != nil {
		e.cancel()
		e.probe, e.cancel = nil, nil
	}
}

func (v *View) closeOCREditorLocked() {
	if v.ocrEditor != nil {
		v.ocrEditor.stopProbe()
	}
	v.ocrEditor = nil
}

func (v *View) editOCR(s config.OCRService) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closeOCREditorLocked()
	v.ocrEditor = &ocrEditor{edit: OCREdit{Service: s}}
	if _, exists := v.settings.OCR.Find(s.ID); !exists && s.Provider == config.OCROpenAI {
		v.ensureMagpieLocked()
	}
}

func (v *View) refreshOCRCredentialsLocked() {
	read := v.actions.OCRCredentialIssues
	if read == nil {
		return
	}
	generation := v.windowGeneration
	// Keep the last result while refreshing. Engine changes always recheck
	// credentials against the current endpoint on the settings writer.
	v.enqueueTaskLocked(func() {
		issues := read()
		v.mu.Lock()
		if v.disposed || generation != v.windowGeneration || v.activeTab != TabOCR {
			v.mu.Unlock()
			return
		}
		v.ocrIssues = issues
		v.mu.Unlock()
		v.invalidate()
	})
}

func (v *View) renderOCR(c *ui.Context, p settingsPalette, goos string) {
	v.mu.Lock()
	cfg := v.settings.OCR
	issues := v.ocrIssues
	loading := issues == nil && v.actions.OCRCredentialIssues != nil
	v.mu.Unlock()
	renderSettingsHeading(c, p, "文字识别", "截图识字和截图翻译共用同一引擎，切换后立即生效", settingsPageTitleSize)
	selected := cfg.Engine
	option := func(id, name, detail string, available bool, edit func()) {
		active := cfg.Engine == id
		choose := func() {
			if available && !active {
				v.changeSetting(func(next *config.Settings) { next.OCR.Engine = id })
			}
		}
		row := ui.Row(c.Key(id)).FillWidth().AlignItems(ui.Center).Gap(12).Padding(0, 16, 0, 0)
		weight, titleColor := 500, p.fg
		if active {
			row.Background(p.selectedRow)
			weight, titleColor = 600, p.accentText
		} else if available && row.Hovered() {
			row.Background(p.rowHover)
		}
		row.Children(func() {
			// The edit action has a separate hit target so inspecting a service never enables it.
			target := ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Padding(10, 0, 10, 16).Gap(10)
			if available {
				target.Cursor(ui.CursorPointer).OnClick(choose)
			}
			target.Children(func() {
				if available {
					ui.Radio(c, &selected, id, "").Label("使用 " + name).Cursor(ui.CursorPointer).OnClick(choose)
				}
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					title := ui.Text(c, name).FontSize(13).FontWeight(weight).TextColor(titleColor).SingleLine().Ellipsis("…")
					if title.Truncated() {
						title.Tooltip(name)
					}
					sub := ui.Text(c, detail).FontSize(12).LineHeight(1.5).TextColor(p.muted).SingleLine().Ellipsis("…")
					if sub.Truncated() {
						sub.Tooltip(detail)
					}
				})
			})
			if edit != nil {
				p.button(c.Key("edit"), "编辑", false, edit).Label("编辑 " + name)
			} else if !available {
				ui.Text(c, "不可用").FontSize(12).TextColor(p.muted)
			}
		})
	}
	renderSettingsSection(c, p, "本机识别", "图片仅在本机处理", func() {
		ui.RadioGroup(c, func() {
			if goos == "darwin" {
				option(config.EngineVision, "Apple Vision", "使用 macOS 内置的文字识别功能", true, nil)
				return
			}
			option(config.EnginePPOCR, "PP-OCR v6 Small（推荐）", "支持中文、英文、日文等，启动失败时使用 Windows OCR", true, nil)
			ui.Box(c).FillWidth().Height(1).Background(p.border)
			option(config.EngineWinRT, "Windows OCR", "使用系统已安装的 OCR 语言包", true, nil)
		}).FillWidth().Gap(0).Label("本机识别")
	})
	ui.Column(c).FillWidth().Gap(settingsSectionGap).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).Children(func() {
				renderSettingsHeading(c, p, "在线识别", "框选的图片会发送给所选服务，可能产生费用", settingsSectionTitleSize)
			})
			p.button(c.Key("add-ocr"), "＋ 添加服务", false, func() { v.editOCR(config.OCRService{}) }).Label("添加在线识别服务")
		})
		renderSettingsCard(c, p, func() {
			if len(cfg.Services) == 0 {
				settingsDescription(c, "支持 OpenAI 兼容视觉模型、百度 OCR、腾讯云 OCR 和火山引擎 OCR", p.muted).Padding(12, 16)
				return
			}
			// Keep cloud radios outside the local arrow-key group so navigating
			// local engines cannot accidentally switch to uploading screenshots.
			for i, s := range cfg.Services {
				if i > 0 {
					ui.Box(c).FillWidth().Height(1).Background(p.border)
				}
				if !s.Supported() {
					option(s.ID, s.DisplayName(), "当前版本不支持此识别服务", false, nil)
					continue
				}
				summary, _ := ocrServiceHint(s)
				issue := issues[s.ID]
				if err := s.Validate(); err != nil {
					issue = usermessage.Format("配置不完整", err)
				} else if loading && !s.LocalEndpoint() {
					issue = "正在检查凭证…"
				}
				if issue != "" {
					summary = issue + " · " + summary
				}
				option(s.ID, s.DisplayName(), summary, issue == "", func() { v.editOCR(s) })
			}
		})
	})
}

func ocrServiceHint(s config.OCRService) (summary, action string) {
	switch s.Provider {
	case config.OCRBaidu:
		return "通用文字识别（标准含位置版）", ""
	case config.OCRTencent:
		return "通用印刷体识别", "GeneralBasicOCR"
	case config.OCRVolcengine:
		return "通用文字识别", "OCRNormal"
	default:
		if u, err := url.Parse(s.BaseURL); err == nil && u.Host != "" {
			return s.Model + " · " + u.Host, ""
		}
		return s.Model, ""
	}
}

func (v *View) renderOCRDialog(c *ui.Context, p settingsPalette) {
	v.mu.Lock()
	editor, cfg, magpie := v.ocrEditor, v.settings.OCR, v.magpie
	var draft ocrEditor
	if editor != nil {
		draft = *editor
	}
	v.mu.Unlock()
	if editor == nil {
		return
	}
	closeDialog := func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.ocrEditor == editor && !editor.saving {
			v.closeOCREditorLocked()
		}
	}
	s := draft.edit.Service
	old, exists := cfg.Find(s.ID)
	if draft.deleting && exists {
		v.renderOCRDeletion(c, p, old, editor)
		return
	}
	title := "添加在线识别服务"
	if exists {
		title = "编辑 " + old.DisplayName()
	} else if s.ID != "" {
		title = "添加 " + (config.OCRService{Provider: s.Provider}).DisplayName()
	}
	renderServiceDialog(c.Key("ocr-dialog"), p, title, s.ID == "", closeDialog, func(panelW, maxH float32) {
		if s.ID == "" {
			v.renderOCRCatalog(c, p, cfg, panelW, maxH, closeDialog)
			return
		}
		var back func()
		if !exists {
			back = func() { v.editOCR(config.OCRService{}) }
		}
		busy := draft.saving
		renderServiceFormHeader(c, p, title, busy, back, closeDialog)
		// Keep the sample notice and actions in view even when fields scroll.
		scrollH := maxH - 178
		ui.Scroll(c.Key("ocr-fields:" + s.ID)).FillWidth().MaxHeight(max(float32(100), scrollH)).Children(func() {
			ui.Column(c).FillWidth().Padding(2, 12, 2, 2).Gap(10).Children(func() {
				v.renderOCRFields(c, p, old, editor, draft, magpie)
			})
		})
		ui.Box(c).FillWidth().Height(1).Background(p.divider)
		message, color := "测试仅发送内置示例图，可能产生费用。凭证保存在系统密钥环中。", p.muted
		if draft.result != "" {
			message, color = draft.result, p.success
			if draft.failed {
				color = p.error
			}
		}
		settingsDescription(c, message, color).SingleLine().Ellipsis("…").Tooltip(message)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			if exists {
				p.button(c, "删除服务", busy, func() { v.confirmOCRDeletion(editor, true) })
			}
			ui.Spacer(c)
			p.button(c, "取消", busy, closeDialog)
			label := "测试识别"
			if draft.cancel != nil {
				label = "测试中…"
			}
			p.button(c, label, busy || draft.cancel != nil, func() { v.testOCR(editor) })
			p.saveButton(c, "保存配置", busy, false, func() { v.writeOCR(editor, false) })
		})
	})
}

func (v *View) renderOCRCatalog(c *ui.Context, p settingsPalette, cfg config.OCRSettings, panelW, maxH float32, closeDialog func()) {
	renderCatalogHeader(c, p, "添加在线识别服务", "识别凭证与翻译服务分开保存，添加后可在列表中选择使用", closeDialog)
	renderServiceCatalog(c, p, panelW, maxH, closeDialog, func() {
		renderCompatibleCard(c, p, "OpenAI 兼容视觉模型", "添加 OpenAI 兼容视觉模型", "支持 Chat Completions 图片输入，可连接本机模型", func() {
			v.editOCR(config.NewOCRService(config.OCROpenAI))
		})
	}, func(cols int) {
		var available []config.OCRService
		for _, provider := range []string{config.OCRBaidu, config.OCRTencent, config.OCRVolcengine} {
			item := config.NewOCRService(provider)
			if _, exists := cfg.Find(item.ID); !exists {
				available = append(available, item)
			}
		}
		if len(available) == 0 {
			settingsDescription(c, "内置识别服务均已配置", p.muted)
			return
		}
		ui.Grid(c).FillWidth().Columns(min(cols, len(available))).Gap(8).Children(func() {
			for _, item := range available {
				title := item.DisplayName()
				access, secret := ocrCredentialLabels(item.Provider)
				hint := access + " 和 " + secret
				if item.Provider == config.OCRVolcengine {
					hint = "Access Key（AK / SK）"
				}
				renderCatalogTile(c.Key(item.ID), p, title, "添加 "+title, hint, func() { v.editOCR(item) })
			}
		})
	})
}

func ocrCredentialLabels(provider string) (string, string) {
	switch provider {
	case config.OCRBaidu:
		return "API Key", "Secret Key"
	case config.OCRTencent:
		return "SecretId", "SecretKey"
	case config.OCRVolcengine:
		return "Access Key ID", "Secret Access Key"
	default:
		return "", "API Key"
	}
}

func (e *ocrEditor) useMagpie(gateway translate.MagpieGateway) {
	s := &e.edit.Service
	s.BaseURL = gateway.CompatibleURL()
	if !e.magpie {
		e.magpie = true
		e.edit.Secret = translate.MagpieClientID
		s.Name, s.Model = magpieDefaults(gateway, s.Name, s.Model)
	}
}

func (v *View) renderOCRFields(c *ui.Context, p settingsPalette, old config.OCRService, editor *ocrEditor, draft ocrEditor, magpie magpieStatus) {
	s, busy, exists := draft.edit.Service, draft.saving, old.ID != ""
	update := func(change func(*OCREdit)) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if editor != v.ocrEditor || editor.saving {
			return
		}
		editor.stopProbe()
		editor.result = ""
		change(&editor.edit)
	}
	access, secret := ocrCredentialLabels(s.Provider)
	showConsole := s.Provider != config.OCROpenAI || officialOpenAIEndpoint(s.BaseURL)
	normalized := draft.edit.normalized().Service
	endpointChanged := exists && !old.SameEndpoint(normalized)
	local := s.Provider == config.OCROpenAI && normalized.LocalEndpoint()
	field := func(f serviceEditorField, set func(*OCREdit, string)) {
		v.renderServiceField(c.Key(f.label), p, s.ID, f, busy, func(value string) {
			update(func(e *OCREdit) { set(e, value) })
		})
	}
	credential := func(label, value string, set func(*OCREdit, string)) {
		f := serviceEditorField{label: label, credential: label, optional: local, value: value}
		switch {
		case exists && !endpointChanged:
			f.placeholder = "已保存凭证时可留空沿用"
		case local:
			f.placeholder = "仅在本机服务需要认证时填写"
		default:
			f.placeholder = "请输入 " + label
		}
		if showConsole && (access == "" || label == access) {
			f.link = consoleCaption
			f.onLink = func() { v.openKeyPageAsync(v.actions.OpenOCRKeyPage, s.Provider) }
		}
		field(f, set)
	}
	if s.Provider == config.OCROpenAI {
		field(serviceEditorField{label: "服务名称", optional: true, placeholder: "默认显示服务类型", value: s.Name}, func(e *OCREdit, x string) { e.Service.Name = x })
		base := serviceEditorField{label: "Base URL", placeholder: config.DefaultOpenAIBaseURL, value: s.BaseURL}
		if !exists && (draft.magpie || draft.edit.Secret == "") {
			v.magpieLink(&base, magpie, draft.magpie, func() {
				update(func(*OCREdit) { editor.useMagpie(magpie.gateway) })
			})
		}
		field(base, func(e *OCREdit, value string) {
			if editor.magpie && e.Secret == translate.MagpieClientID {
				e.Secret = ""
			}
			editor.magpie = false
			e.Service.BaseURL = value
		})
		modelField := serviceEditorField{label: "视觉模型", placeholder: "支持图片输入的模型 ID", value: s.Model}
		if draft.magpie {
			modelField.models = magpie.modelsFor(s.BaseURL)
			modelField.inlineHint = "请选择支持图片输入的模型"
		}
		field(modelField, func(e *OCREdit, value string) {
			if editor.magpie && e.Service.Name == magpieName(e.Service.Model) {
				e.Service.Name = magpieName(value)
			}
			e.Service.Model = value
		})
	} else {
		hint, action := ocrServiceHint(s)
		if action != "" {
			hint += " · " + action
		}
		settingsDescription(c, hint, p.muted)
		credential(access, draft.edit.Access, func(e *OCREdit, x string) { e.Access = x })
	}
	credential(secret, draft.edit.Secret, func(e *OCREdit, x string) { e.Secret = x })
	if s.Provider == config.OCROpenAI {
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			hint := renderServiceFieldLabel(c, p, "识别提示词", true)
			prompt := s.Prompt.Recognize
			input := ui.TextArea(c.Key("prompt"), &prompt).Label("编辑识别提示词").DescribedBy(hint).
				Placeholder("默认只转录原文，保留段落、换行和代码缩进").PlaceholderColor(p.placeholder).
				Disabled(busy).FillWidth().Lines(2, 2).Padding(7, 10).Radius(6).FontSize(13)
			if input.Changed() {
				update(func(e *OCREdit) { e.Service.Prompt.Recognize = prompt })
			}
		})
	}
	if endpointChanged {
		settingsDescription(c, "地址已更改，原凭证不会沿用，使用中的服务需重新启用", p.warning)
	}
}

func (v *View) confirmOCRDeletion(editor *ocrEditor, open bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ocrEditor == editor {
		editor.deleting = open
	}
}

func (v *View) renderOCRDeletion(c *ui.Context, p settingsPalette, s config.OCRService, editor *ocrEditor) {
	open := true
	cancel := func() { v.confirmOCRDeletion(editor, false) }
	shared.ConfirmDialog(c.Key("ocr-delete"), &open, shared.ConfirmDialogOptions{
		Title:        "删除「" + s.DisplayName() + "」？",
		Message:      "将删除此服务及其在系统密钥环中的凭证，若正在使用该服务，将切回本机识别。",
		CancelLabel:  "取消",
		ConfirmLabel: "确认删除",
		Colors:       shared.ConfirmDialogColors{Dark: p.dark, Panel: p.panel, Border: p.border, Text: p.fg, Muted: p.muted},
		OnCancel:     cancel,
		OnConfirm: func() {
			cancel()
			v.writeOCR(editor, true)
		},
	})
}

func (e OCREdit) normalized() OCREdit {
	e.Service.Name = strings.TrimSpace(e.Service.Name)
	e.Service.BaseURL = strings.TrimRight(strings.TrimSpace(e.Service.BaseURL), "/")
	e.Service.Model = strings.TrimSpace(e.Service.Model)
	e.Service.Prompt.Recognize = strings.TrimSpace(e.Service.Prompt.Recognize)
	return e
}

func (v *View) writeOCR(editor *ocrEditor, remove bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if editor != v.ocrEditor || editor.saving {
		return
	}
	editor.stopProbe()
	editor.saving = true
	edit := editor.edit.normalized()
	v.enqueueSettingsWriteLocked(v.settings, func() error {
		var err error
		action := "保存失败"
		if remove {
			action = "删除失败"
			err = v.actions.DeleteOCR(edit.Service.ID)
		} else {
			err = v.actions.SaveOCR(edit)
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		editor.saving = false
		if v.ocrEditor != editor {
			return err
		}
		if err == nil {
			// A successful save has already checked this account's credentials.
			// Publish a new map because the current frame may still read the old one.
			if v.ocrIssues == nil {
				// The first check had not returned yet; reread every account
				// instead of leaving the page in its loading state.
				v.refreshOCRCredentialsLocked()
			} else {
				issues := maps.Clone(v.ocrIssues)
				delete(issues, edit.Service.ID)
				v.ocrIssues = issues
			}
			v.closeOCREditorLocked()
		} else {
			editor.result = usermessage.Format(action, err)
			editor.failed = true
		}
		return nil
	})
}

func (v *View) testOCR(editor *ocrEditor) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if editor != v.ocrEditor || editor.cancel != nil || editor.saving {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	editor.probe, editor.cancel = ctx, cancel
	editor.result = ""
	edit := editor.edit.normalized()
	go func() {
		defer cancel()
		err := v.actions.TestOCR(ctx, edit)
		v.mu.Lock()
		if editor.probe != ctx || v.ocrEditor != editor {
			v.mu.Unlock()
			return
		}
		editor.probe, editor.cancel = nil, nil
		editor.failed = err != nil
		editor.result = "识别成功"
		if err != nil {
			editor.result = usermessage.Format("测试失败", err)
		}
		v.mu.Unlock()
		v.invalidate()
	}()
}
