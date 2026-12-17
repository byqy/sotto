package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestBackupFeatureCombinations(t *testing.T) {
	// A partial backup used to restore defaults for the features it omitted.
	source := Default()
	source.Appearance.Theme = ThemeDark
	source.App.AutoUpdate = true
	source.App.TrayClickAction = TrayActionHistory
	source.Appearance.BodyFontSize = 18
	source.Selection.ProtectClipboard = true
	source.Translation.Instructions = "private prompt"
	source.Translation.TargetLanguage = "ja"
	source.Translation.SetMinimal(true)
	source.Translation.Bubble.AutoHide = false
	source.Translation.Minimal.AutoHide = true
	source.Translation.Input.StripMarkdown = true
	source.Translation.CopyFormats = []string{}
	source.Hotkeys.Panel = ""
	source.Services.Find("openai").BaseURL = "https://relay.example/v1"
	vision := NewOCRService(OCROpenAI)
	vision.Model = "private-vision"
	source.OCR.Services = []OCRService{vision}
	source = Normalize(source)
	base := Default()
	base.History.RetentionDays = 0
	base.App.OpenAtLogin = true
	base.Translation.CopyFormats = []string{"snake"}
	base.Hotkeys.Panel = "Ctrl+K"
	path := filepath.Join(t.TempDir(), "selection.sotto-backup")
	for scope := BackupScope(1); scope <= BackupAll; scope++ {
		if err := SaveBackup(path, source, scope, nil, "", "test"); err != nil {
			t.Fatal(err)
		}
		file, err := OpenBackup(path)
		if err != nil {
			t.Fatal(err)
		}
		checkBackupPaths(t, file, source, scope)
		data, err := file.Decode("")
		if err != nil || data.Sections != scope {
			t.Fatalf("scope %d: %v, %v", scope, data.Sections, err)
		}
		got := data.Apply(base, scope)
		want := base.Clone()
		if scope.Has(BackupGeneral) {
			want.Appearance.Theme = source.Appearance.Theme
			want.App.AutoUpdate, want.App.TrayClickAction = source.App.AutoUpdate, source.App.TrayClickAction
		}
		if scope.Has(BackupBehavior) {
			want.Appearance.BodyFontSize, want.Selection = source.Appearance.BodyFontSize, source.Selection
			want.Translation = source.Translation
			want.Translation.Input, want.Translation.CopyFormats = base.Translation.Input, base.Translation.CopyFormats
		}
		if scope.Has(BackupText) {
			want.Translation.Input, want.Translation.CopyFormats = source.Translation.Input, source.Translation.CopyFormats
		}
		if scope.Has(BackupServices) {
			want.Services = source.Services
		}
		if scope.Has(BackupOCR) {
			want.OCR = source.OCR
		}
		if scope.Has(BackupHotkeys) {
			want.Hotkeys = source.Hotkeys
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("scope %d: got %+v, want %+v", scope, got, want)
		}
	}
	if err := SaveBackup(path, source, 0, nil, "", "test"); err == nil {
		t.Fatal("empty selection overwrote backup")
	}
}

func TestLegacyBackupOmittedOCR(t *testing.T) {
	// Old full settings documents can lack the entire OCR feature. Reading
	// either envelope must preserve that absence through the restore.
	cfg := Default()
	cfg.Hotkeys.Panel = ""
	cfg.Services.Find("google").Enabled = true
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "ocr")
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, password := range []string{"", "sample"} {
		file := BackupFile{Version: 1, Format: backupFormat, Platform: runtime.GOOS, AppVersion: "0.4.0", Settings: raw}
		if password != "" {
			file.Salt = []byte("0123456789abcdef")
			aead, err := backupCipher(password, file.Salt)
			if err != nil {
				t.Fatal(err)
			}
			payload, err := json.Marshal(backupPayload{Settings: raw, Credentials: map[string]string{"deepl-key": "fake"}})
			if err != nil {
				t.Fatal(err)
			}
			file.Settings = nil
			file.Ciphertext = aead.Seal(nil, nil, payload, file.associatedData())
		}
		encoded, err := file.marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "old.sotto-backup")
		if err := os.WriteFile(path, encoded, 0600); err != nil {
			t.Fatal(err)
		}
		f, err := OpenBackup(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.Decode(password)
		if err != nil || got.Sections != BackupAll&^BackupOCR || !got.Settings.Services.IsEnabled("google") || got.Settings.Hotkeys.Panel != "" || (password != "") != (got.Credentials["deepl-key"] == "fake") {
			t.Fatalf("legacy import failed, scope=%v %v", got.Sections, err)
		}
	}
}

// Compare each exported subset with settings.json. Checking only decoded
// settings would miss private fields accidentally shipped in the file.
func checkBackupPaths(t *testing.T, file *BackupFile, source Settings, scope BackupScope) {
	t.Helper()
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(file.Settings, &got); err != nil {
		t.Fatal(err)
	}
	delete(want, "history")
	delete(want["app"].(map[string]any), "openAtLogin")
	appearance, tr := want["appearance"].(map[string]any), want["translation"].(map[string]any)
	if !scope.Has(BackupGeneral) {
		delete(want, "app")
		delete(appearance, "theme")
	}
	if !scope.Has(BackupBehavior) {
		delete(want, "selection")
		delete(appearance, "bodyFontSize")
		for _, field := range []string{"targetLanguage", "displayMode", "instructions", "bubble", "minimal"} {
			delete(tr, field)
		}
	}
	if !scope.Has(BackupText) {
		delete(tr, "input")
		delete(tr, "copyFormats")
	}
	if len(appearance) == 0 {
		delete(want, "appearance")
	}
	if len(tr) == 0 {
		delete(want, "translation")
	}
	for section, name := range map[BackupScope]string{BackupOCR: "ocr", BackupServices: "services", BackupHotkeys: "hotkeys"} {
		if !scope.Has(section) {
			delete(want, name)
		}
	}
	if file.Version != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("scope %d changed settings paths or values: %s", scope, file.Settings)
	}
}

func TestBackupSparseSettings(t *testing.T) {
	// The normal settings decoder fills platform defaults. Those defaults
	// must not overwrite the user's options when the input omitted them.
	base := Default()
	base.App.AutoUpdate = true
	base.App.TrayClickAction = TrayActionHistory
	base.Appearance.Theme, base.Appearance.BodyFontSize = ThemeDark, 18
	base.Translation.TargetLanguage, base.Translation.Instructions = "ja", "local"
	base.Translation.Input = InputSettings{FlattenNewlines: true, StripMarkdown: true}
	base.Hotkeys.Panel, base.Hotkeys.Ocr = "Ctrl+K", "Ctrl+L"
	base.Selection.ShowButton = true
	want := base.Clone()
	want.App.AutoUpdate = false
	want.Translation.Instructions = ""
	want.Translation.Input.StripMarkdown = false
	want.Translation.CopyFormats = []string{}
	want.Hotkeys.Panel = ""
	for _, version := range []int{1, 2} {
		raw := `{"schemaVersion":2,"services":[], "app":{"autoUpdate":false},
			"translation":{"instructions":"","input":{"stripMarkdown":false},"copyFormats":[]},
			"hotkeys":{"panel":null}}`
		data, err := decodeSections(version, []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if data.Sections != BackupAll&^BackupOCR {
			t.Fatalf("wrong scope %v", data.Sections)
		}
		got := data.Apply(base, data.Sections&^BackupServices)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("v%d replaced omitted values or lost explicit clears: %+v", version, got)
		}
	}
	for raw, want := range map[string]BackupScope{
		`{"schemaVersion":2,"appearance":{"bodyFontSize":18}}`:                BackupBehavior,
		`{"schemaVersion":2,"appearance":{"theme":"dark"}}`:                   BackupGeneral,
		`{"schemaVersion":2,"translation":{"input":{"stripMarkdown":false}}}`: BackupText,
		`{"schemaVersion":2,"translation":{"instructions":""}}`:               BackupBehavior,
		`{"schemaVersion":2,"services":[]}`:                                   BackupServices,
		`{"schemaVersion":2,"hotkeys":{"panel":null}}`:                        BackupHotkeys,
	} {
		data, err := decodeSections(2, []byte(raw))
		if err != nil || data.Sections != want {
			t.Fatalf("%s: got %d, %v", raw, data.Sections, err)
		}
	}
	for _, raw := range []string{
		`{"translation":{"instructions":"test"}}`,
		`{"schemaVersion":3,"services":[]}`,
		`{"schemaVersion":2,"services":null}`,
		`{"schemaVersion":2,"translation":{},"hotkeys":{},"app":{"openAtLogin":true}}`,
		`{"schemaVersion":2,"sections":["text"],"text":{"copyFormats":[]}}`,
	} {
		if _, err := decodeSections(2, []byte(raw)); err == nil {
			t.Fatalf("accepted invalid partial backup %s", raw)
		}
	}
}

func TestEncryptedPartialBackup(t *testing.T) {
	// A file without translation services must open without appVersion.
	path := filepath.Join(t.TempDir(), "partial.sotto-backup")
	cfg := Default()
	cfg.Translation.Input.StripMarkdown = true
	cfg.Translation.Instructions = "private"
	cfg.OCR.Services = []OCRService{NewOCRService(OCRBaidu)}
	if err := SaveBackup(path, cfg, BackupText|BackupOCR, map[string]string{"ocr-baidu-secret": "sample"}, "password", ""); err != nil {
		t.Fatal(err)
	}
	file, err := OpenBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := file.Decode("password")
	if err != nil || data.Sections != BackupText|BackupOCR || !data.Settings.Translation.Input.StripMarkdown || data.Settings.Translation.Instructions != "" || data.Credentials["ocr-baidu-secret"] != "sample" {
		t.Fatalf("encrypted partial backup lost its scope or credentials: %v", err)
	}
}
