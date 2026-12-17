package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/keys"
)

func testBackupFile(t *testing.T, scope config.BackupScope, password string) *config.BackupFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sotto-backup")
	if err := config.SaveBackup(path, config.Default(), scope, nil, password, "test"); err != nil {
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
	settingsClick(t, tt, "同时备份翻译服务凭证")
	settingsClick(t, tt, "设置密码")
	// Keyboard export must require confirmation and preserve input on return.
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

func TestSettingsBackupRetriesOnlyUnlockErrors(t *testing.T) {
	// A storage failure after unlock used to send the user back to password entry.
	attempt := 0
	file := testBackupFile(t, config.BackupAll, "password")
	v := NewView(TabGeneral, config.Default(), Actions{
		OpenBackup: func(context.Context) (*config.BackupFile, error) {
			return file, nil
		},
		ExportBackup: func(context.Context, config.BackupSelection, string) (string, error) { return "", nil },
		RestoreBackup: func(context.Context, config.BackupData, config.BackupSelection) (string, error) {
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
		t.Fatal("non-password error restarted the unlock dialog")
	}
}

func TestRestorePreviousSettings(t *testing.T) {
	// The recovery point must go through the normal restore flow without opening a picker.
	file := testBackupFile(t, config.BackupText, "")
	restored := false
	v := NewView(TabGeneral, config.Default(), Actions{
		ExportBackup:   func(context.Context, config.BackupSelection, string) (string, error) { return "", nil },
		OpenBackup:     func(context.Context) (*config.BackupFile, error) { t.Error("opened file picker"); return nil, nil },
		PreviousBackup: func(context.Context) (*config.BackupFile, error) { return file, nil },
		RestoreBackup: func(_ context.Context, got config.BackupData, selection config.BackupSelection) (string, error) {
			restored = got.Sections == config.BackupText && selection.Sections == config.BackupText
			return "", nil
		},
	})
	t.Cleanup(v.Dispose)
	v.RefreshPreviousBackup()
	drainSettingsTasks(v)
	const width, height = 820, 560
	tt := ui.NewTester(v.Render, width, height)
	settingsScrollClick(t, tt, "恢复此备份", width, height)
	drainSettingsTasks(v)
	tt.Frame()
	settingsClick(t, tt, "恢复设置")
	drainSettingsTasks(v)
	tt.Frame()
	if !restored {
		t.Fatal("snapshot was not restored")
	}
	backupPreview(t, tt, "previous")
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
	// Dropping a group must also clear its credential choice, even after selecting it again.
	var saved, restored config.BackupSelection
	file := testBackupFile(t, config.BackupText|config.BackupServices, "")
	v := NewView(TabGeneral, config.Default(), Actions{
		ExportBackup: func(_ context.Context, choice config.BackupSelection, pw string) (string, error) {
			if pw != "" {
				t.Error("unencrypted export retained a password")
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
	// Inline password fields used to move the checkbox under the pointer.
	before, ok := tt.Find("同时备份翻译服务凭证")
	click("同时备份翻译服务凭证")
	if after, found := tt.Find("同时备份翻译服务凭证"); !ok || !found || before.Y != after.Y {
		t.Fatalf("credential checkbox moved from %v to %v", before, after)
	}
	backupPreview(t, tt, "backup-credentials")
	click("设置密码")
	backupPreview(t, tt, "backup-password")
	click("备份密码")
	tt.Type("sample")
	tt.Frame()
	click("返回")
	if _, ok := tt.Find("设置密码"); !ok {
		t.Fatal("going back lost the credential selection")
	}
	click("取消全选")
	if off, found := tt.Find("同时备份翻译服务凭证"); !found || off.Y != before.Y {
		t.Fatal("disabling services moved the credential checkbox")
	}
	backupPreview(t, tt, "backup-disabled")
	if bounds, ok := tt.Find("保存备份"); ok {
		tt.ClickAt(bounds.X+bounds.W/2, bounds.Y+bounds.H/2)
	}
	drainSettingsTasks(v)
	if saved.Sections != 0 {
		t.Fatal("exported empty selection")
	}
	click("备份翻译服务")
	click("备份文本处理")
	click("保存备份")
	if saved.Sections != (config.BackupText|config.BackupServices) || saved.Credentials != 0 {
		t.Fatalf("unexpected selection %+v", saved)
	}
	settingsScrollClick(t, tt, "从备份恢复", w, h)
	drainSettingsTasks(v)
	tt.Frame()
	if _, ok := tt.Find("恢复快捷键"); ok {
		t.Fatal("offered shortcuts from a backup without them")
	}
	backupPreview(t, tt, "backup-import")
	// Replacement consent must not survive a change to the service selection.
	click("替换翻译服务列表")
	click("恢复翻译服务")
	click("恢复设置")
	if restored != (config.BackupSelection{Sections: config.BackupText}) {
		t.Fatalf("unexpected restore %+v", restored)
	}
}

func TestBackupCredentialSelection(t *testing.T) {
	// Unlocking should not force both sets of credentials onto this machine.
	cfg := config.Default()
	relay := cfg.Services.Find("openai")
	relay.Enabled, relay.BaseURL = true, "https://relay.example/v1"
	cfg.OCR.Services = []config.OCRService{config.NewOCRService(config.OCRBaidu)}
	cfg.OCR.Engine = cfg.OCR.Services[0].ID
	path := filepath.Join(t.TempDir(), "encrypted.sotto-backup")
	creds := map[string]string{keys.DeeplKey: "translation", "ocr-baidu-secret": "ocr", "ocr-baidu-access": "example"}
	if err := config.SaveBackup(path, cfg, config.BackupKeyGroups, creds, "password", "test"); err != nil {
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
	tt.Frame()
	settingsClick(t, tt, "继续")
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
	settingsClick(t, tt, "替换文字识别服务列表")
	settingsClick(t, tt, "恢复翻译服务")
	settingsClick(t, tt, "使用备份中的翻译服务凭证")
	settingsClick(t, tt, "使用备份中的文字识别凭证")
	settingsClick(t, tt, "替换翻译服务和文字识别服务列表")
	backupPreview(t, tt, "backup-replace")
	settingsClick(t, tt, "恢复设置")
	drainSettingsTasks(v)
	if restored.Sections != config.BackupKeyGroups || restored.Credentials != config.BackupServices || !restored.ReplaceServices {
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
			if data.Apply(config.Default(), restored).Appearance.Theme != config.ThemeDark {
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
	if restored != config.BackupGeneral {
		t.Fatalf("unexpected restore scope %v", restored)
	}
}
