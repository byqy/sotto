package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/keys"
)

func testBackupFile(t *testing.T, scope config.BackupScope) *config.BackupFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sotto-backup")
	if err := config.SaveBackup(path, config.Default(), config.BackupSelection{Sections: scope}, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	file, err := config.OpenBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func TestSettingsBackupPasswordOptIn(t *testing.T) {
	// An ordinary backup must not ask for or pass a password. Including credentials
	// must wait until the password has been entered twice.
	var passwords []string
	v := NewView(TabGeneral, config.Default(), Actions{
		ExportBackup: func(_ context.Context, _ config.BackupSelection, password string) (string, error) {
			passwords = append(passwords, password)
			return "已保存", nil
		},
		OpenBackup: func(context.Context) (*config.BackupFile, error) { return nil, nil },
		RestoreBackup: func(context.Context, config.BackupData, config.BackupSelection) (string, error) {
			t.Error("export invoked restore")
			return "", nil
		},
	})
	t.Cleanup(v.Dispose)
	const width, height = 860, 660
	tt := ui.NewTester(v.Render, width, height)

	settingsScrollClick(t, tt, "备份设置", width, height)
	settingsClick(t, tt, "保存备份")
	drainSettingsTasks(v)
	tt.Frame()
	if len(passwords) != 1 || passwords[0] != "" {
		t.Fatal("default export included a password")
	}

	settingsScrollClick(t, tt, "备份设置", width, height)
	settingsClick(t, tt, "包含服务凭证")
	settingsClick(t, tt, "设置密码")
	// Keyboard export must require confirmation and preserve input on return.
	backupPreview(t, tt, "backup-password")
	const password = "sample"
	tt.Type(password)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	drainSettingsTasks(v)
	if len(passwords) != 1 {
		t.Fatal("unconfirmed password started an export")
	}
	settingsClick(t, tt, "返回")
	settingsClick(t, tt, "设置密码")
	tt.Key(0, ui.KeyTab)
	// A mismatch must block keyboard submission just like the save button.
	tt.Type(password + "x")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	drainSettingsTasks(v)
	if len(passwords) != 1 {
		t.Fatal("mismatched passwords started an export")
	}
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	drainSettingsTasks(v)
	if len(passwords) != 2 || passwords[1] != password {
		t.Fatal("encrypted export did not receive the confirmed password")
	}
}

func encryptedTestBackup(t *testing.T) *config.BackupFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sotto-backup")
	err := config.SaveBackup(path, config.Default(), config.BackupSelection{Sections: config.BackupAll, Credentials: true}, map[string]string{keys.DeeplKey: "fixture"}, "password", "test")
	if err != nil {
		t.Fatal(err)
	}
	file, err := config.OpenBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func TestSettingsBackupRetriesOnlyUnlockErrors(t *testing.T) {
	// A storage failure after unlock used to send the user back to password entry.
	attempt := 0
	file := encryptedTestBackup(t)
	v := NewView(TabGeneral, config.Default(), Actions{
		PreviousBackup: func(context.Context) (*config.BackupFile, error) {
			if attempt > 0 {
				return file, nil
			}
			return nil, nil
		},
		UndoBackup: func(context.Context, *config.BackupFile) (string, error) {
			return "", nil
		},
		OpenBackup: func(context.Context) (*config.BackupFile, error) {
			return file, nil
		},
		ExportBackup: func(context.Context, config.BackupSelection, string) (string, error) {
			return "", nil
		},
		RestoreBackup: func(_ context.Context, data config.BackupData, choice config.BackupSelection) (string, error) {
			if !choice.Sections.Has(config.BackupServices) || data.Credentials[keys.DeeplKey] != "fixture" {
				t.Error("manual unlock lost credentials")
			}
			attempt++
			return "", errors.New("disk unavailable")
		},
	})
	t.Cleanup(v.Dispose)
	const width, height = 860, 660
	tt := ui.NewTester(v.Render, width, height)
	settingsScrollClick(t, tt, "从备份恢复", width, height)
	drainSettingsTasks(v)
	tt.Frame()
	backupPreview(t, tt, "backup-unlock")
	for _, pwd := range []string{"incorrect", "password"} {
		settingsClick(t, tt, "备份密码")
		tt.Type(pwd)
		tt.Frame()
		settingsClick(t, tt, "继续")
		drainSettingsTasks(v)
		tt.Frame()
	}
	settingsClick(t, tt, "恢复设置")
	drainSettingsTasks(v)
	tt.Frame()
	if _, ok := tt.Find("备份密码"); ok || attempt != 1 {
		t.Fatal("storage error restarted the unlock dialog")
	}
	// A failed credential rollback can leave the first usable undo snapshot.
	settingsClick(t, tt, "取消")
	settingsScrollClick(t, tt, "还原自动备份", width, height)
}

func TestRestorePreviousSettings(t *testing.T) {
	// Undo must not open a picker, request a password or run another merge.
	file := testBackupFile(t, config.BackupPreferences)
	restored := false
	v := NewView(TabGeneral, config.Default(), Actions{
		ExportBackup: func(context.Context, config.BackupSelection, string) (string, error) {
			return "", nil
		},
		OpenBackup: func(context.Context) (*config.BackupFile, error) { t.Error("opened file picker"); return nil, nil },
		UndoBackup: func(_ context.Context, snapshot *config.BackupFile) (string, error) {
			restored = snapshot == file
			return "已还原", nil
		},
		PreviousBackup: func(context.Context) (*config.BackupFile, error) { return file, nil },
		RestoreBackup: func(_ context.Context, got config.BackupData, selection config.BackupSelection) (string, error) {
			t.Error("undo ran an import")
			return "", nil
		},
	})
	t.Cleanup(v.Dispose)
	v.RefreshPreviousBackup()
	drainSettingsTasks(v)
	const width, height = 820, 560
	tt := ui.NewTester(v.Render, width, height)
	settingsScrollClick(t, tt, "还原自动备份", width, height)
	drainSettingsTasks(v)
	tt.Frame()
	backupPreview(t, tt, "previous")
	settingsClick(t, tt, "取消")
	if restored {
		t.Fatal("cancelled undo changed settings")
	}
	settingsScrollClick(t, tt, "还原自动备份", width, height)
	drainSettingsTasks(v)
	tt.Frame()
	settingsClick(t, tt, "确认还原")
	drainSettingsTasks(v)
	tt.Frame()
	if !restored {
		t.Fatal("snapshot was not restored")
	}
}

func backupPreview(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if output := os.Getenv("SOTTO_SETTINGS_PREVIEW"); output != "" {
		if err := os.MkdirAll(output, 0755); err != nil {
			t.Fatal(err)
		}
		writeSettingsPreview(t, tt, filepath.Join(output, name+".png"))
	}
}

func TestBackupScopeSelection(t *testing.T) {
	// Removing all service groups must clear the credential choice.
	var saved, restored config.BackupSelection
	file := testBackupFile(t, config.BackupPreferences|config.BackupServices)
	v := NewView(TabGeneral, config.Default(), Actions{
		ExportBackup: func(_ context.Context, choice config.BackupSelection, password string) (string, error) {
			if password != "" {
				t.Error("deselected credentials retained password")
			}
			saved = choice
			return "已保存", nil
		},
		OpenBackup: func(context.Context) (*config.BackupFile, error) { return file, nil },
		RestoreBackup: func(_ context.Context, _ config.BackupData, choice config.BackupSelection) (string, error) {
			restored = choice
			return "已恢复设置", nil
		},
	})
	defer v.Dispose()
	const w, h = 820, 590
	tt := ui.NewTester(v.Render, w, h)
	click := func(name string) { t.Helper(); settingsClick(t, tt, name); drainSettingsTasks(v); tt.Frame() }
	settingsScrollClick(t, tt, "备份设置", w, h)
	backupPreview(t, tt, "backup-export")
	// Expanding the password fields used to move the switch under the pointer.
	before, ok := tt.Find("包含服务凭证")
	click("包含服务凭证")
	if after, found := tt.Find("包含服务凭证"); !ok || !found || before.Y != after.Y {
		t.Fatalf("credential checkbox moved from %v to %v", before, after)
	}
	backupPreview(t, tt, "backup-credentials")
	click("设置密码")
	tt.Type("discard")
	tt.Frame()
	click("返回")
	click("备份翻译服务")
	click("备份文字识别")
	click("备份应用偏好")
	backupPreview(t, tt, "backup-disabled")
	if bounds, ok := tt.Find("保存备份"); ok {
		tt.ClickAt(bounds.X+bounds.W/2, bounds.Y+bounds.H/2)
	}
	drainSettingsTasks(v)
	if saved.Sections != 0 {
		t.Fatal("exported empty selection")
	}
	click("备份翻译服务")
	click("保存备份")
	if saved.Sections != config.BackupServices || saved.Credentials {
		t.Fatalf("unexpected selection %+v", saved)
	}
	settingsScrollClick(t, tt, "从备份恢复", w, h)
	drainSettingsTasks(v)
	tt.Frame()
	if _, ok := tt.Find("恢复文字识别"); ok {
		t.Fatal("offered OCR from a backup without it")
	}
	backupPreview(t, tt, "backup-import")
	click("保留本机快捷键")
	click("恢复翻译服务")
	click("恢复设置")
	if restored != (config.BackupSelection{Sections: config.BackupPreferences, KeepHotkeys: true}) {
		t.Fatalf("unexpected restore %+v", restored)
	}
}

func TestBackupCredentialSelection(t *testing.T) {
	// Credentials follow the selected service list, without a second switch.
	cfg := config.Default()
	relay := cfg.Services.Find("openai")
	relay.Enabled, relay.BaseURL = true, "https://relay.example/v1"
	cfg.OCR.Services = []config.OCRService{config.NewOCRService(config.OCRBaidu)}
	cfg.OCR.Engine = cfg.OCR.Services[0].ID
	path := filepath.Join(t.TempDir(), "encrypted.sotto-backup")
	creds := map[string]string{keys.DeeplKey: "translation", "ocr-baidu-secret": "ocr", "ocr-baidu-access": "example"}
	err := config.SaveBackup(path, cfg, config.BackupSelection{Sections: config.BackupKeyGroups, Credentials: true}, creds, "password", "test")
	if err != nil {
		t.Fatal(err)
	}
	var restored config.BackupSelection
	v := NewView(TabGeneral, config.Default(), Actions{
		OpenBackup: func(context.Context) (*config.BackupFile, error) { return config.OpenBackup(path) },
		RestoreBackup: func(_ context.Context, _ config.BackupData, choice config.BackupSelection) (string, error) {
			restored = choice
			return "已恢复设置", nil
		},
	})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 860, 660)
	v.openBackup()
	drainSettingsTasks(v)
	tt.Frame()
	settingsClick(t, tt, "备份密码")
	tt.Type("password")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	drainSettingsTasks(v)
	tt.Frame()
	backupPreview(t, tt, "backup-ocr")
	const destination = "恢复后，自动翻译可能将原文发送至 relay.example"
	if _, ok := tt.Find(destination); !ok {
		t.Fatal("missing automatic translation destination")
	}
	settingsClick(t, tt, "恢复翻译服务")
	if _, ok := tt.Find(destination); ok {
		t.Fatal("deselected translation destination remained in the preview")
	}
	if _, ok := tt.Find("恢复服务凭证"); ok {
		t.Fatal("credentials could be detached from the service")
	}
	settingsClick(t, tt, "恢复设置")
	drainSettingsTasks(v)
	if restored.Sections != config.BackupOCR {
		t.Fatalf("unexpected selection %+v", restored)
	}
}

func TestBackupTranslationHosts(t *testing.T) {
	// Service URLs may embed secrets. Only show distinct automatic destinations.
	cfg := config.Default()
	cfg.Services.Find("openai").Enabled = true
	for _, address := range []string{"https://name:secret@Relay.example/secret?key=secret", "https://relay.example/v2", "https://second.example:8080", "https://manual.example", "https://off.example"} {
		s := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
		s.BaseURL, s.Enabled, s.Manual = address, address != "https://off.example", address == "https://manual.example"
		cfg.Services = append(cfg.Services, s)
	}
	if hosts := backupTranslationHosts(cfg.Services); hosts != "relay.example、second.example:8080" {
		t.Fatalf("incorrect preview destinations: %q", hosts)
	}
}

func TestRestorePendingAccount(t *testing.T) {
	// A restored DeepL account used to disappear until the user added it again.
	cfg := config.Default()
	cfg.Services.Find("deepl").HasAccount = true
	var saved string
	v := NewView(TabServices, cfg, Actions{
		GetSettings: func() config.Settings { return cfg },
		Credentials: func(string) (CredentialStatus, error) {
			if saved != "" {
				return CredentialStatus{Stored: []string{keys.DeeplKey}, Configured: []string{"deepl"}}, nil
			}
			return CredentialStatus{}, nil
		},
		SaveService: func(name string, changes ServiceChanges) (ServiceSaveResult, error) {
			if name == "deepl" {
				saved = changes.Credentials[keys.DeeplKey]
			}
			return ServiceSaveResult{}, nil
		},
	})
	defer v.Dispose()
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 960, 720)
	settingsClick(t, tt, "DeepL")
	if _, ok := tt.Find("启用DeepL"); ok {
		t.Fatal("account was usable without a key")
	}
	settingsClick(t, tt, "编辑API Key")
	tt.Type("sample")
	settingsClick(t, tt, "保存配置")
	drainSettingsTasks(v)
	tt.Frame()
	if _, ok := tt.Find("启用DeepL"); !ok || saved != "sample" {
		t.Fatal("account could not be repaired in place")
	}
}

func TestBackupRestoreUnaffectedPage(t *testing.T) {
	// A broken gateway must not prevent recovery of unrelated preferences.
	path := filepath.Join(t.TempDir(), "partial.sotto-backup")
	raw := `{"format":"sotto-settings","version":2,"platform":"windows","settings":{"schemaVersion":2,"appearance":{"theme":"dark"},"services":[{"id":"openai-work","provider":"openai-compatible","options":{"baseURL":"invalid"}}]}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	var restored config.BackupScope
	v := NewView(TabGeneral, config.Default(), Actions{
		OpenBackup: func(context.Context) (*config.BackupFile, error) { return config.OpenBackup(path) },
		RestoreBackup: func(_ context.Context, data config.BackupData, sel config.BackupSelection) (string, error) {
			restored = sel.Sections
			if cfg, err := data.Apply(config.Default(), restored); err != nil || cfg.Appearance.Theme != config.ThemeDark {
				t.Error("lost valid preference")
			}
			return "已恢复设置", nil
		},
	})
	defer v.Dispose()
	tt := ui.NewTester(v.Render, 860, 660)
	v.openBackup()
	drainSettingsTasks(v)
	tt.Frame()
	backupPreview(t, tt, "backup-invalid")
	if bounds, ok := tt.Find("恢复设置"); ok {
		tt.ClickAt(bounds.X+bounds.W/2, bounds.Y+bounds.H/2)
	}
	drainSettingsTasks(v)
	if restored != 0 {
		t.Fatal("invalid service reached restore")
	}
	settingsClick(t, tt, "恢复翻译服务")
	settingsClick(t, tt, "恢复设置")
	drainSettingsTasks(v)
	if restored != config.BackupPreferences {
		t.Fatalf("unexpected restore scope %v", restored)
	}
}

func TestRestoreRefreshesActiveOCRCredentials(t *testing.T) {
	// Restoring after the OCR page had checked credentials left online
	// engines unavailable until the user switched tabs.
	file := testBackupFile(t, config.BackupOCR)
	cfg := config.Default()
	service := config.NewOCRService(config.OCRBaidu)
	cfg.OCR.Services = []config.OCRService{service}
	restored := false
	v := NewView(TabOCR, cfg, Actions{
		OCRCredentialIssues: func() map[string]string {
			if !restored {
				return map[string]string{service.ID: "待配置，缺少服务凭证"}
			}
			return map[string]string{}
		},
		OpenBackup: func(context.Context) (*config.BackupFile, error) { return file, nil },
		RestoreBackup: func(_ context.Context, _ config.BackupData, sel config.BackupSelection) (string, error) {
			restored = sel.Sections.Has(config.BackupOCR)
			return "已恢复设置", nil
		},
	})
	t.Cleanup(v.Dispose)
	drainSettingsTasks(v)
	tt := ui.NewTester(v.Render, 880, 660)
	tt.Frame()
	if _, ok := tt.Find("使用 百度 OCR"); ok {
		t.Fatal("online OCR selectable without credentials")
	}
	v.openBackup()
	drainSettingsTasks(v)
	tt.Frame()
	settingsClick(t, tt, "恢复设置")
	// Drain both the restore and the credential check it queues.
	drainSettingsTasks(v)
	drainSettingsTasks(v)
	tt.Frame()
	if _, ok := tt.Find("使用 百度 OCR"); !ok {
		t.Fatal("online OCR still unavailable after restoring credentials")
	}
}

func TestRestoreRefreshesActiveServiceCredentials(t *testing.T) {
	// A restore finishing while the Services page was open cleared the
	// credential cache without reading it again, hiding keyed services.
	file := testBackupFile(t, config.BackupPreferences|config.BackupServices)
	started, release := make(chan struct{}), make(chan struct{})
	reads := 0
	v := NewView(TabServices, config.Default(), Actions{
		Credentials: func(string) (CredentialStatus, error) {
			reads++
			return CredentialStatus{Configured: []string{"deepl"}}, nil
		},
		OpenBackup: func(context.Context) (*config.BackupFile, error) { return file, nil },
		RestoreBackup: func(context.Context, config.BackupData, config.BackupSelection) (string, error) {
			close(started)
			<-release
			return "已恢复设置", nil
		},
		ExportBackup: func(context.Context, config.BackupSelection, string) (string, error) {
			return "", nil
		},
	})
	t.Cleanup(v.Dispose)
	drainSettingsTasks(v)
	v.openBackup()
	drainSettingsTasks(v)
	v.mu.Lock()
	form := v.backupForm
	v.mu.Unlock()
	if form == nil {
		t.Fatal("backup form did not open")
	}
	v.submitBackup(form, false)
	<-started
	close(release)
	// The restore task queues the refresh itself, so drain it as well.
	drainSettingsTasks(v)
	drainSettingsTasks(v)
	v.mu.Lock()
	loaded, configured := v.credentialsLoaded, slices.Clone(v.credentials.Configured)
	v.mu.Unlock()
	if reads != 2 || !loaded || !slices.Equal(configured, []string{"deepl"}) {
		t.Fatalf("credentials were not refreshed: reads=%d loaded=%v configured=%v", reads, loaded, configured)
	}
}
