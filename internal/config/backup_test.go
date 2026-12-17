package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
)

func TestBackupRoundTrip(t *testing.T) {
	// Explicitly cleared shortcuts and custom service IDs must survive a restore.
	cfg := Default()
	cfg.OCR.Engine = EngineWinRT
	vision := NewOCRService(OCROpenAI)
	vision.Name, vision.Model, vision.Prompt.Recognize = "Vision", "image-model", "Keep whitespace"
	cfg.OCR.Services = []OCRService{NewOCRService(OCRBaidu), vision}
	cfg.Translation.TargetLanguage = "ja"
	cfg.Translation.Input = InputSettings{FlattenNewlines: true, StripMarkdown: true}
	cfg.Translation.CopyFormats = []string{"kebab", "snake"}
	cfg.Hotkeys.History = ""
	cfg.Hotkeys.OcrText = "Ctrl+Shift+K"
	cfg.Services = append(cfg.Services, Service{ID: "openai-relay", Provider: "openai-compatible", Name: "Relay", ServiceOptions: ServiceOptions{BaseURL: "https://relay.example/v1", Model: "custom"}})
	cfg.Services = cfg.Services.WithEnabled("openai-relay")
	cfg.Services.Find("openai-relay").Manual = true
	cfg.Services.Find("openai-relay").Prompt = PromptSettings{Mode: Custom, Translate: "Keep <code> & whitespace", Polish: "Formal", Summarize: "Brief", Custom: "Explain {{text}} in {{target}}"}
	cfg = Normalize(cfg)
	const password = "备份密码六位"
	const secret = "synthetic-service-credential"
	credentials := map[string]string{"openai-relay-key": secret, "ocr-baidu-secret": secret, "ocr-baidu-access": "account", vision.ID + "-secret": secret}

	for _, tc := range []struct {
		name, password string
		credentials    map[string]string
	}{
		{name: "settings only"},
		{name: "encrypted", password: password, credentials: credentials},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preferences."+BackupExtension)
			if err := SaveBackup(path, cfg, BackupSelection{Sections: BackupAll, Credentials: tc.password != ""}, tc.credentials, tc.password, "test"); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatal("service credential was written in plaintext")
			}
			file, err := OpenBackup(path)
			if err != nil {
				t.Fatal(err)
			}
			if file.CreatedAt.IsZero() || file.AppVersion != "test" {
				t.Fatal("missing backup metadata")
			}
			if file.Platform != runtime.GOOS {
				t.Fatalf("backup platform = %q, want %q", file.Platform, runtime.GOOS)
			}
			data, err := file.Decode(tc.password)
			got, savedKeys := data.Settings, data.Credentials
			if err != nil || !reflect.DeepEqual(got, cfg) || !reflect.DeepEqual(savedKeys, tc.credentials) {
				t.Fatalf("backup round trip did not preserve settings and credentials: %v", err)
			}
			if tc.password == "" {
				if file.Encrypted() {
					t.Fatal("ordinary backup was encrypted")
				}
				return
			}
			if file.Settings != nil || bytes.Contains(raw, []byte(password)) || bytes.Contains(raw, []byte("relay.example")) || bytes.Contains(raw, []byte("Keep")) {
				t.Fatal("encrypted file exposed password or settings")
			}
			if _, err := file.Decode("incorrect password"); !errors.Is(err, ErrBackupUnlock) {
				t.Fatal("opened encrypted backup with a wrong password")
			}
			if file.Platform == "windows" {
				file.Platform = "darwin"
			} else {
				file.Platform = "windows"
			}
			if _, err := file.Decode(password); !errors.Is(err, ErrBackupUnlock) {
				t.Fatalf("changed platform was not detected: %v", err)
			}
			file.Platform = runtime.GOOS
			file.AppVersion = "changed"
			if _, err := file.Decode(password); !errors.Is(err, ErrBackupUnlock) {
				t.Fatal("accepted modified metadata")
			}
			file.AppVersion = "test"
			file.Ciphertext[len(file.Ciphertext)-1] ^= 1
			if _, err := file.Decode(password); err == nil {
				t.Fatal("opened encrypted backup after tampering")
			}
		})
	}
}

func TestBackupRequiresSourcePlatform(t *testing.T) {
	// Reject incomplete headers before offering a password or choosing shortcut defaults.
	path := filepath.Join(t.TempDir(), "missing-platform.sotto-backup")
	for _, password := range []string{"", "sample"} {
		if err := SaveBackup(path, Default(), BackupSelection{Sections: BackupAll, Credentials: password != ""}, nil, password, "test"); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		for _, platform := range []string{"", `null`, `""`, `"unknown"`} {
			delete(doc, "platform")
			if platform != "" {
				doc["platform"] = json.RawMessage(platform)
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenBackup(path); err == nil {
				t.Fatalf("accepted platform %q (encrypted=%v)", platform, password != "")
			}
		}
	}
}

func TestBackupRejectsInvalidFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences."+BackupExtension)
	if err := SaveBackup(path, Default(), BackupSelection{Sections: BackupPreferences, Credentials: true}, map[string]string{"openai-key": "secret"}, "password", "test"); err == nil {
		t.Fatal("included credentials without a service section")
	}
	if err := SaveBackup(path, Default(), BackupSelection{Sections: BackupServices}, map[string]string{"openai-key": "secret"}, "", "test"); err == nil {
		t.Fatal("accepted credentials in an unencrypted backup")
	}
	for _, password := range []string{"", "只有五个字"} {
		if err := SaveBackup(path, Default(), BackupSelection{Sections: BackupServices, Credentials: true}, nil, password, "test"); err == nil {
			t.Fatal("accepted missing or short password")
		}
	}
	for _, data := range []string{
		`{"targetLanguage":"ja"}`,
		`{"format":"sotto-settings","version":1,"platform":"windows","settings":{}}`,
		`{"format":"sotto-settings","version":1,"platform":"windows","settings":{"schemaVersion":2}}`,
		`{"format":"sotto-settings","version":1,"platform":"windows","settings":{"schemaVersion":2,"services":null}}`,
		`{"format":"sotto-settings","version":1,"platform":"windows","settings":{"schemaVersion":2,"services":[],"hotkeys":42}}`,
		`{"format":"sotto-settings","version":1,"platform":"windows","settings":{},"ciphertext":"YQ=="}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenBackup(path); err == nil {
			t.Fatalf("accepted invalid document %s", data)
		}
	}
}

func TestBackupRejectsUnsupportedVersions(t *testing.T) {
	// The envelope version is authenticated independently of the settings schema.
	file, err := (BackupData{Settings: Default(), Sections: BackupAll}).newBackup("test")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "unsupported.sotto-backup")
	for _, version := range []int{0, 3} {
		file.Version = version
		data, err := file.marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenBackup(path); err == nil {
			t.Fatalf("accepted container version %d", version)
		}
	}

	file.Version = 1
	file.Settings = nil
	file.Salt = []byte("0123456789abcdef")
	const password = "sample"
	aead, err := backupCipher(password, file.Salt)
	if err != nil {
		t.Fatal(err)
	}
	for _, settings := range []string{
		`{"services":{},"hotkeys":{},"history":{}}`,
		`{"schemaVersion":1}`,
		`{"schemaVersion":3}`,
		`{"schemaVersion":2,"services":[{"id":"google"}]}`,
	} {
		file.Ciphertext = aead.Seal(nil, nil, []byte(`{"settings":`+settings+`}`), file.associatedData())
		if _, err := file.Decode(password); err == nil || errors.Is(err, ErrBackupUnlock) {
			t.Fatalf("invalid settings after decryption: %s, %v", settings, err)
		}
	}
	// Encrypted backups use the same automatic execution default.
	file.Ciphertext = aead.Seal(nil, nil, []byte(`{"settings":{"schemaVersion":2,
		"services":[{"id":"google","provider":"google","enabled":true}]}}`), file.associatedData())
	data, err := file.Decode(password)
	cfg := data.Settings
	if err != nil {
		t.Fatal(err)
	}
	if auto, _ := cfg.Services.RunIDs(""); !slices.Equal(auto, []string{"google"}) {
		t.Fatalf("automatic services after decryption: %v", auto)
	}
	file.Version++
	if _, err := file.Decode(password); !errors.Is(err, ErrBackupUnlock) {
		t.Fatalf("header tampering: %v", err)
	}
}

func TestBackupMissingPreferences(t *testing.T) {
	// An empty list disables even the services enabled on a fresh install.
	cfg, err := decodeBackupSettings(1, []byte(`{"schemaVersion":2,"services":[]}`))
	want := Default()
	want.Services = want.Services.WithEnabled()
	if err != nil || !reflect.DeepEqual(cfg, want) {
		t.Fatalf("minimal backup: %+v, %v", cfg, err)
	}

	// A missing shortcut inherits its platform default. An explicit null
	// or empty list must still preserve the user's choice to clear it.
	cfg, err = decodeBackupSettings(1, []byte(`{"schemaVersion":2,"services":[],
		"hotkeys":{"panel":null},"translation":{"copyFormats":[]},
		"history":{"enabled":false,"retentionDays":0}}`))
	want.Hotkeys.Panel = ""
	want.Translation.CopyFormats = []string{}
	want.History = HistorySettings{}
	if err != nil || !reflect.DeepEqual(cfg, want) {
		t.Fatalf("explicitly cleared preferences lost: %+v, %v", cfg, err)
	}
}

func TestBackupServiceDefaults(t *testing.T) {
	// Missing manual means automatic execution, but only for enabled services.
	const raw = `{"schemaVersion":2,"services":[
		{"id":"google","provider":"google","enabled":true},
		{"id":"dictionary","provider":"dictionary","enabled":true,"manual":true},
		{"id":"index-translate","provider":"index-translate"},
		{"id":"openai-work","provider":"openai-compatible","options":{"baseURL":"https://example.org/v1"}}
	],"ocr":{"engine":"ocr-openai-JBSWY3DPEHPK3PXP","services":[
		{"id":"ocr-openai-JBSWY3DPEHPK3PXP","provider":"openai-compatible",
		 "options":{"baseURL":"https://example.org/v1","model":"vision"}}
	]}}`
	cfg, err := decodeBackupSettings(1, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	auto, manual := cfg.Services.RunIDs("")
	if !slices.Equal(auto, []string{"google"}) || !slices.Equal(manual, []string{"dictionary"}) {
		t.Fatalf("automatic=%v manual=%v", auto, manual)
	}
	if item := cfg.Services.Find("youdaoweb"); item == nil || item.Enabled {
		t.Fatal("missing built-in service was not restored disabled")
	}
	if item := cfg.Services.Find("openai-work"); item == nil || item.Model == "" || item.BaseURL != "https://example.org/v1" {
		t.Fatal("lost relay endpoint or default model")
	}
	if item, ok := cfg.OCR.Find(cfg.OCR.Engine); !ok || item.Validate() != nil || item.DisplayName() == "" {
		t.Fatal("unnamed vision model was not usable")
	}
}

func TestBackupRejectsInvalidSettings(t *testing.T) {
	// Missing preferences are safe to default. Broken identities or destinations
	// must not reach the credential restore step.
	for name, raw := range map[string]string{
		"missing version":        `{"services":[]}`,
		"future version":         `{"schemaVersion":3,"services":[]}`,
		"missing services":       `{"schemaVersion":2}`,
		"null services":          `{"schemaVersion":2,"services":null}`,
		"missing id":             `{"schemaVersion":2,"services":[{"provider":"google"}]}`,
		"wrong provider":         `{"schemaVersion":2,"services":[{"id":"google","provider":"baidu"}]}`,
		"duplicate translation":  `{"schemaVersion":2,"services":[{"id":"google","provider":"google"},{"id":"google","provider":"google"}]}`,
		"duplicate OCR":          `{"schemaVersion":2,"services":[],"ocr":{"services":[{"id":"ocr-baidu","provider":"baidu"},{"id":"ocr-baidu","provider":"baidu"}]}}`,
		"blank endpoint":         `{"schemaVersion":2,"services":[{"id":"openai","provider":"openai-compatible","options":{"baseURL":" "}}]}`,
		"invalid relay endpoint": `{"schemaVersion":2,"services":[{"id":"openai-work","provider":"openai-compatible","options":{"baseURL":"not-a-host"}}]}`,
		"missing relay endpoint": `{"schemaVersion":2,"services":[{"id":"openai-work","provider":"openai-compatible"}]}`,
		"missing OCR endpoint":   `{"schemaVersion":2,"services":[],"ocr":{"services":[{"id":"ocr-openai-JBSWY3DPEHPK3PXP","provider":"openai-compatible","options":{"model":"vision"}}]}}`,
		"invalid retention":      `{"schemaVersion":2,"services":[],"history":{"retentionDays":-1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeBackupSettings(1, []byte(raw)); err == nil {
				t.Fatal("accepted invalid backup")
			}
		})
	}
}

func TestPlainBackupReturnsIndependentSettings(t *testing.T) {
	// An edit made during a restore attempt must not change a subsequent attempt.
	cfg := Default()
	cfg.Services.Find("openai").Prompt.Translate = "original"
	path := filepath.Join(t.TempDir(), "saved.sotto-backup")
	if err := SaveBackup(path, cfg, BackupSelection{Sections: BackupAll}, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	file, err := OpenBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := file.Decode("")
	first := a.Settings
	if err != nil {
		t.Fatal(err)
	}
	first.Translation.CopyFormats[0] = "edited"
	first.Services[0].ID = "edited"
	first.Services.Find("openai").Prompt.Translate = ""
	b, err := file.Decode("")
	next := b.Settings
	if err != nil || !reflect.DeepEqual(next, cfg) {
		t.Fatalf("restore reused mutable settings: %+v (%v)", next, err)
	}
}

func TestInvalidPromptOnlyBlocksAffectedServiceAndRestore(t *testing.T) {
	// A prompt error in a hand-edited file must not send the entire settings document through damaged-file recovery.
	cfg := Default()
	cfg.Services.Find("openai").Prompt = PromptSettings{Mode: Custom, Translate: "saved"}
	cfg.Translation.TargetLanguage = "de"
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got.Translation.TargetLanguage != "de" || got.Services.PromptFor("openai").Translate != "saved" || got.Services.Find("openai").ValidatePrompt() == nil {
		t.Fatalf("unexpected load: %v %v", got, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeBackupSettings(1, data); err == nil {
		t.Fatal("invalid custom prompt accepted for restore")
	}
	if _, err := SaveUndo(filepath.Join(t.TempDir(), "snapshot"), got, nil, make([]byte, 32), "test"); err == nil {
		t.Fatal("staged an unrestorable snapshot")
	}
	// A failed export must leave the previous recovery point usable.
	backup := filepath.Join(t.TempDir(), "previous."+BackupExtension)
	if err := SaveBackup(backup, Default(), BackupSelection{Sections: BackupAll}, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	if err := SaveBackup(backup, got, BackupSelection{Sections: BackupAll}, nil, "", "test"); err == nil {
		t.Fatal("exported an unrestorable backup")
	}
	if _, err := OpenBackup(backup); err != nil {
		t.Fatalf("lost the existing backup: %v", err)
	}
}

func TestBackupSurvivesNewDefaults(t *testing.T) {
	// Adding a built-in used to invalidate every previously exported snapshot.
	rawOld, err := json.Marshal(Default())
	if err != nil {
		t.Fatal(err)
	}
	old := builtinServiceOrder
	t.Cleanup(func() { builtinServiceOrder = old })
	builtinServiceOrder = append(slices.Clone(old), "future-service")
	var doc map[string]any
	if err := json.Unmarshal(rawOld, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "ocr") // v0.4.0 backups predate OCR settings.
	delete(doc["appearance"].(map[string]any), "bodyFontSize")
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := decodeBackupSettings(1, raw)
	if err != nil {
		t.Fatal(err)
	}
	if svc := cfg.Services.Find("future-service"); svc == nil || svc.Enabled || cfg.OCR.Engine != Default().OCR.Engine || cfg.Appearance.BodyFontSize != DefaultBodyFontSize {
		t.Fatal("new service or preference was not safely defaulted")
	}
}

func TestLocalUndoAuthentication(t *testing.T) {
	// A local snapshot may restore detached keys, so the file type, metadata
	// and ciphertext must all be authenticated before returning any credentials.
	path := filepath.Join(t.TempDir(), "local.undo")
	key := make([]byte, 32)
	if _, err := SaveUndo(path, Default(), map[string]string{"openai-work-key": "private"}, key, "test"); err != nil {
		t.Fatal(err)
	}
	f, err := OpenUndo(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBackup(path); err == nil {
		t.Fatal("local snapshot accepted as portable backup")
	}
	for _, modify := range []func(*BackupFile){
		func(f *BackupFile) { f.Format = backupFormat },
		func(f *BackupFile) { f.AppVersion = "changed" },
		func(f *BackupFile) { f.Ciphertext[0] ^= 1 },
	} {
		altered := *f
		altered.Ciphertext = slices.Clone(f.Ciphertext)
		modify(&altered)
		if data, err := altered.DecodeUndo(key); err == nil || len(data.Credentials) > 0 {
			t.Fatal("tampered snapshot exposed keys")
		}
	}
	if data, err := f.DecodeUndo(key); err != nil || data.Credentials["openai-work-key"] != "private" {
		t.Fatal("valid snapshot failed", err)
	}
}
