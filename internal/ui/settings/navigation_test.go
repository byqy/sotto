package settings

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/keys"
)

func TestPreferencesKeepScrollPerPage(t *testing.T) {
	// A scrolled page used to push the next page's heading off the top.
	v := NewView(TabBehavior, config.Default(), Actions{})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 480)
	y := func(label string) float32 {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q", label)
		}
		return r.Y
	}
	start := y("选择默认翻译语言")
	tt.Scroll(750, 260, 0, 160)
	after := y("选择默认翻译语言")
	if after >= start {
		t.Fatal("behavior did not scroll")
	}
	settingsClick(t, tt, "文本处理")
	if y("翻译前处理") <= 0 {
		t.Fatal("text processing inherited another page's offset")
	}
	settingsClick(t, tt, "翻译行为")
	if y("选择默认翻译语言") != after {
		t.Fatal("returning to behavior lost its scroll position")
	}
}

func TestSettingsSwitchRowSavesOnce(t *testing.T) {
	// Extending the pointer target must not double-commit clicks on the switch.
	var got []bool
	v := NewView(TabBehavior, config.Default(), Actions{SaveSettings: func(cfg config.Settings) error {
		got = append(got, cfg.Selection.ShowButton)
		return nil
	}})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 560)
	settingsScrollClick(t, tt, "划词后显示翻译按钮", 820, 560)
	settingsScrollClick(t, tt, "切换划词翻译按钮", 820, 560)
	drainSettingsTasks(v)
	if len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("row and switch saved %v", got)
	}
}

func TestGlobalInstructionNavigationAndDiscard(t *testing.T) {
	// Switching tabs must retain the draft until discard or window close.
	cfg := config.Default()
	cfg.Translation.Instructions = "saved"
	v := NewView(TabBehavior, cfg, Actions{})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 820, 560)
	settingsClick(t, tt, "编辑指令")
	settingsClick(t, tt, "编辑全局翻译指令")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("draft")
	settingsClick(t, tt, "通用")
	if _, ok := tt.Find("切换开机自启"); !ok {
		t.Fatal("global draft blocked navigation")
	}
	settingsClick(t, tt, "翻译行为")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑全局翻译指令"); !ok || field.Value != "draft" {
		t.Fatal("changing tabs lost the draft")
	}
	settingsClick(t, tt, "放弃更改")
	settingsClick(t, tt, "编辑指令")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑全局翻译指令"); !ok || field.Value != "saved" {
		t.Fatalf("discard left %q", field.Value)
	}
}

func TestServiceAndGlobalDraftsSurviveNavigation(t *testing.T) {
	// Editing the global instruction used to discard pending edits across services.
	cfg := testSettingsConfig()
	cfg.Translation.Instructions = "全局术语"
	cfg.Services = cfg.Services.WithEnabled("index-translate", "openai").Reorder("index-translate", "openai")
	v := NewView(TabServices, cfg, Actions{Credentials: func(string) (CredentialStatus, error) {
		return CredentialStatus{Stored: []string{keys.OpenAIKey}, Configured: []string{"openai"}}, nil
	}})
	defer v.Dispose()
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 820, 560)
	settingsClick(t, tt, serviceInstructionsEditor)
	tt.Type("专属术语")
	settingsClick(t, tt, "OpenAI")
	settingsClick(t, tt, "总结模式")
	settingsClick(t, tt, "编辑总结补充指令")
	tt.Type("三个要点")
	settingsClick(t, tt, "翻译行为")
	settingsClick(t, tt, "编辑指令")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("未保存的全局术语")
	settingsClick(t, tt, "翻译服务")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑总结补充指令"); !ok || field.Value != "三个要点" {
		t.Fatal("lost the summary draft")
	}
	settingsClick(t, tt, "Bilibili")
	if field, ok := tt.AccessByRole(ui.RoleTextField, serviceInstructionsEditor); !ok || field.Value != "专属术语" {
		t.Fatal("lost the translation override")
	}
	settingsClick(t, tt, "翻译行为")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑全局翻译指令"); !ok || field.Value != "未保存的全局术语" {
		t.Fatal("returning from services lost global edits")
	}
}

func TestAddServiceDismissOnlyDiscardsNewDraft(t *testing.T) {
	// Dismissing an add form must only drop the draft owned by that form.
	v := NewView(TabServices, config.Default(), Actions{Credentials: func(string) (CredentialStatus, error) { return CredentialStatus{}, nil }})
	defer v.Dispose()
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 980, 900)
	settingsClick(t, tt, serviceInstructionsEditor)
	tt.Type("保留术语")
	settingsClick(t, tt, "添加服务")
	settingsClick(t, tt, "添加OpenAI 兼容服务")
	settingsClick(t, tt, "编辑服务名称")
	tt.Type("Local")
	// A shortcut can request another page even while the sidebar is behind the modal.
	v.SetActiveTab(TabGeneral)
	tt.Frame()
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑服务名称"); !ok || field.Value != "Local" {
		t.Fatal("lost the new instance")
	}
	settingsClick(t, tt, "返回添加服务")
	settingsClick(t, tt, "添加OpenAI 兼容服务")
	settingsClick(t, tt, "编辑服务名称")
	tt.Type("Second")
	tt.Key(0, ui.KeyEscape)
	if field, ok := tt.AccessByRole(ui.RoleTextField, serviceInstructionsEditor); !ok || field.Value != "保留术语" {
		t.Fatal("discarding the add form lost another draft")
	}
}

func TestServiceConnectionDisclosure(t *testing.T) {
	// The mode editor used to sit below the fold, while typing a connection edit must keep the fields in place.
	cfg := testSettingsConfig()
	cfg.Services.Find("openai").BaseURL = "https://user:secret@example.org/private?token=secret"
	v := NewView(TabServices, cfg, Actions{Credentials: func(string) (CredentialStatus, error) { return CredentialStatus{Configured: []string{"openai"}}, nil }})
	defer v.Dispose()
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 820, 560)
	settingsClick(t, tt, "OpenAI")
	if _, ok := tt.Find("编辑Base URL"); ok || strings.Contains(strings.Join(tt.Texts(), ""), "secret") {
		t.Fatal("the summary revealed endpoint details")
	}
	if editor, ok := tt.Find(serviceInstructionsEditor); !ok || editor.Y+editor.H > 560 {
		t.Fatal("editor is below the fold")
	}
	settingsClick(t, tt, "编辑连接")
	before, _ := tt.Find("编辑模型")
	settingsClick(t, tt, "编辑模型")
	tt.Type("extra")
	after, ok := tt.Find("编辑模型")
	if !ok || after.Y != before.Y || !tt.Focused("编辑模型") {
		t.Fatal("editing moved the model field or dropped focus")
	}
	settingsClick(t, tt, "Google")
	settingsClick(t, tt, "OpenAI")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑模型"); !ok || !strings.Contains(field.Value, "extra") {
		t.Fatal("connection draft hidden on return")
	}
}

func TestSubmittedDraftFailureAfterNavigation(t *testing.T) {
	// Leaving during a write must not discard the only retryable copy if that write fails.
	for _, tab := range []Tab{TabServices, TabBehavior} {
		t.Run(string(tab), func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			fail := func() error { close(started); <-release; return errors.New("write failed") }
			file := testBackupFile(t, config.BackupAll)
			var restored config.BackupScope
			v := NewView(tab, config.Default(), Actions{
				Credentials:            func(string) (CredentialStatus, error) { return CredentialStatus{}, nil },
				SaveService:            func(string, ServiceChanges) (ServiceSaveResult, error) { return ServiceSaveResult{}, fail() },
				SaveGlobalInstructions: func(string) error { return fail() },
				OpenBackup:             func(context.Context) (*config.BackupFile, error) { return file, nil },
				RestoreBackup: func(_ context.Context, _ config.BackupData, selection config.BackupSelection) (string, error) {
					restored = selection.Sections
					return "已恢复设置", nil
				},
			})
			defer v.Dispose()
			defer unblock()
			drainSettingsTasks(v)
			tt := ui.NewTester(v.Render, 980, 700)
			field, save, page := serviceInstructionsEditor, "保存配置", "翻译服务"
			if tab == TabBehavior {
				settingsClick(t, tt, "编辑指令")
				field, save, page = "编辑全局翻译指令", "保存全局翻译指令", "翻译行为"
			}
			settingsClick(t, tt, field)
			tt.Type("draft")
			settingsClick(t, tt, save)
			<-started
			settingsClick(t, tt, "通用")
			if _, ok := tt.Find("切换开机自启"); !ok {
				t.Fatal("submitted draft blocked navigation")
			}
			v.openBackup()
			unblock()
			drainSettingsTasks(v)
			tt.Frame()
			if bounds, ok := tt.Find("恢复设置"); ok {
				tt.ClickAt(bounds.X+bounds.W/2, bounds.Y+bounds.H/2)
			}
			drainSettingsTasks(v)
			if restored != 0 {
				t.Fatal("restore overwrote a failed draft")
			}
			group := page
			if tab == TabBehavior {
				group = "应用偏好"
			}
			settingsClick(t, tt, "恢复"+group)
			settingsClick(t, tt, "恢复设置")
			drainSettingsTasks(v)
			tt.Frame()
			expected := config.BackupAll &^ config.BackupServices
			if tab == TabBehavior {
				expected = config.BackupAll &^ config.BackupPreferences
			}
			if restored != expected {
				t.Fatalf("unrelated restore = %v, want %v", restored, expected)
			}
			settingsClick(t, tt, page)
			if input, ok := tt.AccessByRole(ui.RoleTextField, field); !ok || input.Value != "draft" {
				t.Fatal("lost a failed write after navigation")
			}
		})
	}
}

func TestSettingsCloseKeepsSubmittedSaveOnly(t *testing.T) {
	// Closing the window must discard pending edits without cancelling an explicit save.
	cfg := testSettingsConfig()
	cfg.Services = cfg.Services.WithEnabled("index-translate", "openai").Reorder("index-translate", "openai")
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	v := NewView(TabServices, cfg, Actions{
		Credentials: func(string) (CredentialStatus, error) {
			return CredentialStatus{Stored: []string{keys.OpenAIKey}, Configured: []string{"openai"}}, nil
		},
		GetSettings: func() config.Settings { return cfg },
		SaveService: func(id string, changes ServiceChanges) (ServiceSaveResult, error) {
			<-release
			cfg.Services.Find(id).Prompt = *changes.Prompt
			return ServiceSaveResult{}, nil
		},
	})
	defer v.Dispose()
	defer unblock()
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 980, 700)
	settingsClick(t, tt, serviceInstructionsEditor)
	tt.Type("submitted")
	settingsClick(t, tt, "保存配置")
	settingsClick(t, tt, "OpenAI")
	settingsClick(t, tt, serviceInstructionsEditor)
	tt.Type("discard")
	settingsClick(t, tt, "翻译行为")
	settingsClick(t, tt, "编辑指令")
	tt.Type("discard global")
	v.DetachWindow()
	unblock()
	drainSettingsTasks(v)
	v.SetActiveTab(TabServices)
	drainSettingsTasks(v)
	tt = ui.NewTester(v.Render, 980, 700)
	for service, want := range map[string]string{"Bilibili": "submitted", "OpenAI": ""} {
		settingsClick(t, tt, service)
		if field, ok := tt.AccessByRole(ui.RoleTextField, serviceInstructionsEditor); !ok || field.Value != want {
			t.Fatalf("reopened %s with %q, want %q", service, field.Value, want)
		}
	}
	settingsClick(t, tt, "翻译行为")
	settingsClick(t, tt, "编辑指令")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "编辑全局翻译指令"); !ok || field.Value != cfg.Translation.Instructions {
		t.Fatal("unsaved global draft survived closing")
	}
}

func TestInstructionEditorsKeepHeightAcrossOverflow(t *testing.T) {
	// The sixth line of a global instruction used to push the controls below it down.
	v := NewView(TabServices, config.Default(), Actions{
		Credentials: func(string) (CredentialStatus, error) { return CredentialStatus{}, nil },
	})
	defer v.Dispose()
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 820, 560)
	bounds := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q", label)
		}
		return r
	}
	height := bounds(serviceInstructionsEditor).H
	for _, field := range []string{serviceInstructionsEditor, "编辑全局翻译指令"} {
		if field != serviceInstructionsEditor {
			settingsClick(t, tt, "翻译行为")
			settingsClick(t, tt, "编辑指令")
		}
		settingsClick(t, tt, field)
		before := bounds("插入{{target}}")
		content := strings.Repeat("保留术语\n", 7)
		tt.Type(content)
		settingsClick(t, tt, "插入{{target}}")
		if got := bounds(field).H; got != height || bounds("插入{{target}}").Y != before.Y {
			t.Fatalf("%s moved controls on overflow, height %v, want %v", field, got, height)
		}
		if input, ok := tt.AccessByRole(ui.RoleTextField, field); !ok || input.Value != content+"{{target}}" {
			t.Fatalf("overflow lost input or caret in %s: %q", field, input.Value)
		}
	}
}
