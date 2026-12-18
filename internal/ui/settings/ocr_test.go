package settings

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/usermessage"
)

func TestOCREngineSelection(t *testing.T) {
	// A click on the row or its radio must save exactly one choice, even across navigation.
	cfg := config.Default()
	cfg.OCR.Engine = config.EnginePPOCR
	var saved []string
	v := NewView(TabGeneral, cfg, Actions{SaveSettings: func(next config.Settings) error {
		saved = append(saved, next.OCR.Engine)
		return nil
	}})
	defer v.Dispose()
	tt := ui.NewTester(func(c *ui.Context) { v.render(c, "windows") }, 660, 480)
	settingsClick(t, tt, "文字识别")
	settingsClick(t, tt, "Windows OCR")
	settingsClick(t, tt, "使用 Windows OCR")
	settingsClick(t, tt, "通用")
	settingsClick(t, tt, "文字识别")
	if radio, ok := tt.AccessByRole(ui.RoleRadio, "使用 Windows OCR"); !ok || !radio.Checked {
		t.Fatal("Windows OCR selection lost on return")
	}
	settingsClick(t, tt, "使用 PP-OCR v6 Small（推荐）")
	tt.Key(0, ui.KeyDown)
	drainSettingsTasks(v)
	if !slices.Equal(saved, []string{config.EngineWinRT, config.EnginePPOCR, config.EngineWinRT}) {
		t.Fatalf("saved engines %v", saved)
	}
}

func TestOCREngineSaveFailure(t *testing.T) {
	// A failed write must restore the saved choice and leave the same option retryable.
	cfg := config.Default()
	cfg.OCR.Engine = config.EnginePPOCR
	attempts := 0
	v := NewView(TabOCR, cfg, Actions{
		GetSettings: func() config.Settings { return cfg },
		SaveSettings: func(next config.Settings) error {
			attempts++
			if attempts == 1 {
				return errors.New("disk full")
			}
			cfg = next
			return nil
		},
	})
	defer v.Dispose()
	tt := ui.NewTester(func(c *ui.Context) { v.render(c, "windows") }, 660, 480)
	for _, want := range []bool{false, true} {
		settingsClick(t, tt, "使用 Windows OCR")
		drainSettingsTasks(v)
		tt.Frame()
		if radio, ok := tt.AccessByRole(ui.RoleRadio, "使用 Windows OCR"); !ok || radio.Checked != want {
			t.Fatalf("Windows OCR checked=%v, want %v", radio.Checked, want)
		}
	}
}

func TestOCRCredentialConsole(t *testing.T) {
	// OCR used to omit the console link, and Baidu translation keys cannot be used for OCR.
	for _, provider := range []string{config.OCRBaidu, config.OCRTencent, config.OCRVolcengine, config.OCROpenAI} {
		t.Run(provider, func(t *testing.T) {
			opened := make(chan string, 1)
			v := NewView(TabOCR, config.Default(), Actions{
				OpenOCRKeyPage: func(target string) error { opened <- target; return nil },
			})
			defer v.Dispose()
			tt := ui.NewTester(v.Render, 820, 700)
			settingsClick(t, tt, "添加在线识别服务")
			settingsClick(t, tt, "添加 "+config.NewOCRService(provider).DisplayName())
			settingsClick(t, tt, "前往控制台获取凭证")
			if got := <-opened; got != provider {
				t.Fatalf("opened %q, want %q", got, provider)
			}
			if provider == config.OCROpenAI {
				settingsClick(t, tt, "编辑Base URL")
				tt.Type("relay")
				if _, ok := tt.Find("前往控制台获取凭证"); ok {
					t.Fatal("custom OCR endpoint offered OpenAI credentials")
				}
			}
		})
	}
}

func TestOCRKeyRequirementFollowsAddress(t *testing.T) {
	// A placeholder alone hid the local key exemption once the user typed a key.
	v := NewView(TabOCR, config.Default(), Actions{})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 700)
	settingsClick(t, tt, "添加在线识别服务")
	settingsClick(t, tt, "添加 OpenAI 兼容视觉模型")
	settingsClick(t, tt, "编辑API Key")
	tt.Type("example")
	assertServiceFieldOptional(t, tt, "编辑API Key", false)
	settingsClick(t, tt, "编辑Base URL")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type(" http://127.0.0.1:3425/v1/ ")
	assertServiceFieldOptional(t, tt, "编辑API Key", true)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("https://example.com/v1")
	assertServiceFieldOptional(t, tt, "编辑API Key", false)
}

func TestOnlineOCRSettings(t *testing.T) {
	// Adding or testing a service must never start uploading screenshot crops.
	cfg := config.Default()
	cfg.OCR.Engine = config.EngineVision
	var saved OCREdit
	tested := make(chan OCREdit, 1)
	refreshed := make(chan struct{}, 1)
	var deleted string
	v := NewView(TabOCR, cfg, Actions{
		GetSettings:  func() config.Settings { return cfg },
		SaveSettings: func(next config.Settings) error { cfg = next; return nil },
		SaveOCR: func(edit OCREdit) error {
			saved = edit
			cfg.OCR.Services = []config.OCRService{edit.Service}
			return nil
		},
		DeleteOCR: func(id string) error {
			deleted = id
			cfg.OCR = config.OCRSettings{Engine: config.EngineVision}
			return nil
		},
		Invalidate: func() {
			select {
			case refreshed <- struct{}{}:
			default:
			}
		},
		TestOCR: func(ctx context.Context, edit OCREdit) error { tested <- edit; return nil },
	})
	defer v.Dispose()
	tt := ui.NewTester(func(c *ui.Context) { v.render(c, "darwin") }, 820, 700)
	click := func(label string) { settingsClick(t, tt, label) }
	click("添加在线识别服务")
	click("添加 百度 OCR")
	click("编辑API Key")
	tt.Type("abc")
	click("编辑Secret Key")
	tt.Type("def")
	click("测试识别")
	if test := <-tested; test.Access != "abc" || test.Secret != "def" {
		t.Fatal("probe missed draft credentials")
	}
	<-refreshed
	tt.Frame()
	if _, ok := tt.Find("识别成功"); !ok {
		t.Fatal("probe result not shown")
	}
	click("保存配置")
	drainSettingsTasks(v)
	tt.Frame()
	if saved.Access != "abc" || saved.Secret != "def" || cfg.OCR.Engine != config.EngineVision {
		t.Fatalf("unexpected state %v %v", saved, cfg.OCR)
	}
	click("百度 OCR")
	drainSettingsTasks(v)
	tt.Frame()
	if cfg.OCR.Engine != saved.Service.ID {
		t.Fatal("online engine not selected")
	}
	click("使用 Apple Vision")
	drainSettingsTasks(v)
	tt.Frame()
	if cfg.OCR.Engine != config.EngineVision {
		t.Fatal("failed to restore local OCR")
	}
	click("编辑 百度 OCR")
	drainSettingsTasks(v)
	if cfg.OCR.Engine != config.EngineVision {
		t.Fatal("editing an inactive service changed the engine")
	}
	click("删除服务")
	click("确认删除")
	drainSettingsTasks(v)
	if deleted != saved.Service.ID || len(cfg.OCR.Services) != 0 {
		t.Fatal("service not removed")
	}
}

func TestOCRLongServiceActions(t *testing.T) {
	// A long service name or model must not push Edit out of a narrow window.
	service := config.NewOCRService(config.OCROpenAI)
	service.Name = strings.Repeat("文档识别服务", 8)
	service.Model = strings.Repeat("vision-model-", 6)
	cfg := config.Default()
	cfg.OCR.Engine = service.ID
	cfg.OCR.Services = []config.OCRService{service}
	v := NewView(TabOCR, cfg, Actions{})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 660, 480)
	settingsClick(t, tt, "编辑 "+service.Name)
	if f, ok := tt.AccessByRole(ui.RoleTextField, "编辑视觉模型"); !ok || f.Value != service.Model {
		t.Fatal("could not edit the full model name")
	}
	tt.Key(0, ui.KeyEscape)
	settingsClick(t, tt, "使用 "+service.Name)
	tt.Key(ui.Shift, ui.KeyTab)
	tt.Key(0, ui.KeyEnter)
	settingsClick(t, tt, "添加 百度 OCR")
}

func TestOCRSaveRetry(t *testing.T) {
	// The dialog must keep the draft and show a failed save in place of an old probe result.
	var attempts []OCREdit
	v := NewView(TabOCR, config.Default(), Actions{SaveOCR: func(edit OCREdit) error {
		attempts = append(attempts, edit)
		if len(attempts) == 1 {
			return usermessage.New("无法写入凭证")
		}
		return nil
	}})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 560)
	settingsClick(t, tt, "添加在线识别服务")
	settingsClick(t, tt, "添加 百度 OCR")
	settingsClick(t, tt, "编辑API Key")
	tt.Type("example")
	settingsClick(t, tt, "保存配置")
	drainSettingsTasks(v)
	tt.Frame()
	if _, ok := tt.Find("保存失败：无法写入凭证"); !ok {
		t.Fatal("missing save failure in editor")
	}
	settingsClick(t, tt, "保存配置")
	drainSettingsTasks(v)
	if len(attempts) != 2 || attempts[1].Access != "example" || attempts[0] != attempts[1] {
		t.Fatal("retry lost draft credentials")
	}
}

func TestVisionOCRDraft(t *testing.T) {
	// An edited probe must not publish a result for an old model or save a stale draft.
	started := make(chan context.Context, 1)
	canceled := make(chan struct{})
	var saved OCREdit
	v := NewView(TabOCR, config.Default(), Actions{
		TestOCR: func(ctx context.Context, draft OCREdit) error {
			started <- ctx
			<-ctx.Done()
			close(canceled)
			return nil
		},
		SaveOCR: func(edit OCREdit) error { saved = edit; return nil },
	})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 700)
	click := func(label string) { settingsClick(t, tt, label) }
	click("添加在线识别服务")
	click("添加 OpenAI 兼容视觉模型")
	click("编辑服务名称")
	tt.Type("Vision")
	click("编辑视觉模型")
	tt.Type("model")
	click("编辑API Key")
	tt.Type("key")
	click("测试识别")
	ctx := <-started
	click("编辑识别提示词")
	tt.Type("keep code")
	if ctx.Err() != context.Canceled {
		t.Fatal("editing prompt did not cancel the old probe")
	}
	<-canceled
	v.SetActiveTab(TabGeneral)
	tt.Frame()
	click("保存配置")
	drainSettingsTasks(v)
	if saved.Service.Name != "Vision" || saved.Service.Model != "model" || saved.Secret != "key" || saved.Service.Prompt.Recognize != "keep code" {
		t.Fatalf("lost draft %#v", saved)
	}
}

func TestOCRDialogDismissal(t *testing.T) {
	// Back and Escape discard a new draft. Canceling deletion should keep the open editor.
	cfg := config.Default()
	saved := config.NewOCRService(config.OCROpenAI)
	saved.Name, saved.Model = "My Vision", "vl"
	cfg.OCR.Services = []config.OCRService{saved}
	v := NewView(TabOCR, cfg, Actions{})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 560)
	click := func(label string) { settingsClick(t, tt, label) }
	click("添加在线识别服务")
	click("添加 OpenAI 兼容视觉模型")
	click("编辑服务名称")
	tt.Type("draft")
	click("返回添加服务")
	click("添加 OpenAI 兼容视觉模型")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑服务名称"); !ok || field.Value != "" {
		t.Fatal("returning to picker kept discarded fields")
	}
	tt.Key(0, ui.KeyEscape)
	click("编辑 My Vision")
	click("编辑服务名称")
	tt.Type(" (edited)")
	click("删除服务")
	tt.Key(0, ui.KeyEscape)
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑服务名称"); !ok || field.Value == "My Vision" {
		t.Fatal("canceling deletion lost the edit")
	}
	click("关闭编辑服务")
	click("编辑 My Vision")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑服务名称"); !ok || field.Value != "My Vision" {
		t.Fatal("closing changed the saved service")
	}
}

func TestUnavailableOCRSelection(t *testing.T) {
	// A newer provider must not be editable or capture images through a recognized provider.
	cfg := config.Default()
	unknown := config.NewOCRService("future")
	cfg.OCR = config.OCRSettings{Engine: unknown.ID, Services: []config.OCRService{unknown, config.NewOCRService(config.OCRBaidu)}}
	cfg = config.Normalize(cfg)
	var saved string
	v := NewView(TabOCR, cfg, Actions{SaveSettings: func(next config.Settings) error { saved = next.OCR.Engine; return nil }})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 560)
	if _, ok := tt.Find("使用 future"); ok {
		t.Fatal("unavailable provider was selectable")
	}
	if _, ok := tt.Find("编辑 future"); ok {
		t.Fatal("unavailable provider was editable")
	}
	settingsClick(t, tt, "使用 百度 OCR")
	drainSettingsTasks(v)
	if saved != "ocr-baidu" {
		t.Fatal("unavailable entry blocked a supported engine")
	}
}

func TestQueuedPreferenceAfterOCRFailure(t *testing.T) {
	// A later preference save must not replay a failed online selection.
	cfg := config.Default()
	local := cfg.OCR.Engine
	cfg.OCR.Services = []config.OCRService{config.NewOCRService(config.OCRBaidu)}
	release := make(chan struct{})
	var attempts int
	v := NewView(TabOCR, cfg, Actions{
		GetSettings: func() config.Settings { return cfg },
		SaveSettings: func(next config.Settings) error {
			attempts++
			if attempts == 1 {
				<-release
				return errors.New("keyring unavailable")
			}
			cfg = next
			return nil
		},
	})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 560)
	func() {
		defer close(release)
		settingsClick(t, tt, "使用 百度 OCR")
		settingsClick(t, tt, "通用")
		settingsClick(t, tt, "切换自动检查更新")
	}()
	drainSettingsTasks(v)
	if attempts != 2 || cfg.OCR.Engine != local || !cfg.App.AutoUpdate {
		t.Fatalf("queued preference lost or changed engine: attempts=%d, engine=%q", attempts, cfg.OCR.Engine)
	}
}

func TestOnlineOCRSwitchRollback(t *testing.T) {
	// A failed one-click switch must restore the active radio and allow an immediate retry.
	cfg := config.Default()
	cfg.OCR.Engine = config.EnginePPOCR
	cloud := config.NewOCRService(config.OCRTencent)
	cfg.OCR.Services = []config.OCRService{cloud}
	var saved []string
	v := NewView(TabOCR, cfg, Actions{
		GetSettings: func() config.Settings { return cfg },
		SaveSettings: func(next config.Settings) error {
			saved = append(saved, next.OCR.Engine)
			if len(saved) == 1 {
				return errors.New("keyring unavailable")
			}
			cfg = next
			return nil
		},
	})
	defer v.Dispose()
	tt := ui.NewTester(func(c *ui.Context) { v.render(c, "windows") }, 660, 480)
	for _, want := range []bool{false, true} {
		settingsClick(t, tt, "使用 腾讯云 OCR")
		drainSettingsTasks(v)
		tt.Frame()
		radio, ok := tt.AccessByRole(ui.RoleRadio, "使用 腾讯云 OCR")
		if !ok || radio.Checked != want || (cfg.OCR.Engine == cloud.ID) != want {
			t.Fatalf("incorrect selection after save: %v", cfg.OCR.Engine)
		}
	}
	settingsClick(t, tt, "腾讯云 OCR")
	settingsClick(t, tt, "使用 Windows OCR")
	tt.Key(0, ui.KeyDown)
	drainSettingsTasks(v)
	if !slices.Equal(saved, []string{cloud.ID, cloud.ID, config.EngineWinRT, config.EnginePPOCR}) {
		t.Fatalf("unexpected engine changes: %v", saved)
	}
}

func TestRepairIncompleteOCR(t *testing.T) {
	// An incomplete service must remain editable without being selectable.
	cfg := config.Default()
	item := config.NewOCRService(config.OCROpenAI)
	item.Name = "Work"
	cfg.OCR.Services = []config.OCRService{item}
	var saved OCREdit
	v := NewView(TabOCR, cfg, Actions{SaveOCR: func(edit OCREdit) error { saved = edit; return nil }})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 640)
	if _, ok := tt.Find("使用 Work"); ok {
		t.Fatal("incomplete model could be selected")
	}
	settingsClick(t, tt, "编辑 Work")
	settingsClick(t, tt, "编辑视觉模型")
	tt.Type("vision-model")
	settingsClick(t, tt, "保存配置")
	drainSettingsTasks(v)
	if saved.Service.ID != item.ID || saved.Service.Model != "vision-model" || saved.Service.Validate() != nil {
		t.Fatalf("repair lost service: %+v", saved.Service)
	}
}

func TestPendingOCRRepair(t *testing.T) {
	// Restored engines without credentials looked selectable until a failed save.
	cfg := config.Default()
	cloud := config.NewOCRService(config.OCRBaidu)
	cfg.OCR.Services = []config.OCRService{cloud}
	local := cfg.OCR.Engine
	ready := false
	v := NewView(TabGeneral, cfg, Actions{
		GetSettings: func() config.Settings { return cfg },
		OCRCredentialIssues: func() map[string]string {
			if ready {
				return map[string]string{}
			}
			return map[string]string{cloud.ID: "待配置，缺少服务凭证"}
		},
		SaveOCR: func(edit OCREdit) error {
			ready = edit.Service.ID == cloud.ID && edit.Secret == "sample"
			if !ready {
				return errors.New("missing credentials")
			}
			return nil
		},
		SaveSettings: func(next config.Settings) error { cfg = next; return nil },
	})
	defer v.Dispose()
	v.SetActiveTab(TabOCR)
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 880, 640)
	backupPreview(t, tt, "ocr-pending")
	if _, ok := tt.Find("使用 百度 OCR"); ok {
		t.Fatal("pending engine was selectable")
	}
	settingsClick(t, tt, "编辑 百度 OCR")
	settingsClick(t, tt, "编辑Secret Key")
	tt.Type("sample")
	settingsClick(t, tt, "保存配置")
	drainSettingsTasks(v)
	tt.Frame()
	if !ready || cfg.OCR.Engine != local {
		t.Fatal("repair failed or selected the engine without consent")
	}
	settingsClick(t, tt, "使用 百度 OCR")
	drainSettingsTasks(v)
	if cfg.OCR.Engine != cloud.ID {
		t.Fatal("repaired engine could not be selected")
	}
}

func TestOCRRefreshPreservesSelection(t *testing.T) {
	// A pending keyring read used to hide previously usable radios on every visit.
	cfg := config.Default()
	service := config.NewOCRService(config.OCRBaidu)
	cfg.OCR = config.OCRSettings{Engine: service.ID, Services: []config.OCRService{service}}
	started, release := make(chan struct{}), make(chan struct{})
	first := true
	v := NewView(TabOCR, cfg, Actions{OCRCredentialIssues: func() map[string]string {
		if first {
			first = false
			return map[string]string{}
		}
		close(started)
		<-release
		return map[string]string{service.ID: "待配置，缺少服务凭证"}
	}})
	defer v.Dispose()
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 880, 640)
	v.SetActiveTab(TabGeneral)
	tt.Frame()
	v.SetActiveTab(TabOCR)
	<-started
	tt.Frame()
	radio, ok := tt.AccessByRole(ui.RoleRadio, "使用 百度 OCR")
	visible := ok && radio.Checked
	close(release)
	drainSettingsTasks(v)
	tt.Frame()
	if _, stillAvailable := tt.Find("使用 百度 OCR"); !visible || stillAvailable {
		t.Fatal("refresh either hid a cached selection or ignored the updated credential status")
	}
}

func TestOCRSaveRereadsPendingCredentialCheck(t *testing.T) {
	// A save finishing while the first credential check was pending used to
	// leave the page showing "正在检查凭证…" until the user changed tabs.
	cfg := config.Default()
	cloud := config.NewOCRService(config.OCRBaidu)
	cfg.OCR.Services = []config.OCRService{cloud}
	calls := 0
	v := NewView(TabOCR, cfg, Actions{
		GetSettings: func() config.Settings { return cfg },
		OCRCredentialIssues: func() map[string]string {
			calls++
			return map[string]string{}
		},
		SaveOCR: func(OCREdit) error { return nil },
	})
	defer v.Dispose()
	drainSettingsTasks(v)
	// Simulate a reset (for example after a restore) while a check is pending.
	v.mu.Lock()
	v.ocrIssues = nil
	v.mu.Unlock()
	v.editOCR(cloud)
	v.mu.Lock()
	editor := v.ocrEditor
	v.mu.Unlock()
	v.writeOCR(editor, false)
	// The save queues another credential check after its own task.
	drainSettingsTasks(v)
	drainSettingsTasks(v)
	v.mu.Lock()
	issues := v.ocrIssues
	v.mu.Unlock()
	if issues == nil || calls != 2 {
		t.Fatalf("pending credential check was not restarted: calls=%d issues=%v", calls, issues)
	}
}
