package app

import (
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sotto/internal/config"
	"sotto/internal/keys"
	"sotto/internal/ui/bubble"
	"sotto/internal/ui/settings"
)

func ocrApp(t *testing.T) (*application, *serviceTestKeyring) {
	k := &serviceTestKeyring{values: map[string]string{keys.BaiduKey: "translation-only"}}
	return &application{cfg: config.Default(), cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: k, bubbles: bubble.NewManager(nil, bubble.Actions{})}, k
}

func TestOCRCredentialTransaction(t *testing.T) {
	a, k := ocrApp(t)
	original := a.cfg.OCR.Engine
	s := config.NewOCRService(config.OCRBaidu)
	names := keys.ForOCR(s)
	edit := settings.OCREdit{Service: s, Access: "example-account", Secret: "example-secret"}
	k.fail = names[0]
	if err := a.saveOCR(edit); err == nil || len(k.values) != 1 || len(a.cfg.OCR.Services) != 0 {
		t.Fatal("partial keyring writes survived")
	}
	k.fail = ""
	if err := a.saveOCR(edit); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(a.cfgPath)
	if err != nil || strings.Contains(string(data), "example-") || a.cfg.OCR.Engine != original {
		t.Fatal("credentials persisted or online implicitly enabled")
	}
	if k.values[names[0]] != edit.Secret || k.values[names[1]] != edit.Access || k.values[keys.BaiduKey] != "translation-only" {
		t.Fatal("OCR credentials mixed with translation")
	}
	next := a.settings().Clone()
	next.OCR.Engine = s.ID
	if err := a.updateSettings(next); err != nil {
		t.Fatal(err)
	}
	shot := a.screenshotEngine(a.cfg.OCR)
	if err := a.deleteOCR(s.ID); err != nil {
		t.Fatal(err)
	}
	if a.cfg.OCR.Engine != original || len(k.values) != 1 {
		t.Fatal("active service deletion must restore local and remove both keys")
	}
	if err := a.updateSettings(next); err == nil {
		t.Fatal("stale settings resurrected deleted engine")
	}
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	img.Set(1, 2, color.White)
	if _, err := shot.Recognize(t.Context(), img); err == nil {
		t.Fatal("obsolete selection should fail closed")
	}
}

func TestOCRBackupEndpoint(t *testing.T) {
	// A different URL must not inherit the old key, but its own approved key restores activation.
	a, k := ocrApp(t)
	s := config.NewOCRService(config.OCROpenAI)
	s.Name, s.Model = "Example", "model"
	key := keys.ForOCR(s)[0]
	if err := a.saveOCR(settings.OCREdit{Service: s, Secret: "local-key"}); err != nil {
		t.Fatal(err)
	}
	next := a.settings().Clone()
	next.OCR.Engine = s.ID
	if err := a.updateSettings(next); err != nil {
		t.Fatal(err)
	}
	next.OCR.Services[0].BaseURL = "https://new.example/v1"
	edit := settings.OCREdit{Service: next.OCR.Services[0]}
	if _, err := a.ocrCredentials(t.Context(), edit); err == nil {
		t.Fatal("draft probe reused secret across endpoints")
	}
	if err := a.saveOCR(edit); err == nil {
		t.Fatal("changed endpoint without reentering key")
	}
	if keys.BackupKeysFor(next, config.BackupAll)[key] != config.BackupOCR {
		t.Fatal("missing backup key")
	}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(next, nil), backupChoices{scope: config.BackupAll}); err != nil {
		t.Fatal(err)
	}
	if a.cfg.OCR.Engine != config.Default().OCR.Engine || len(a.cfg.OCR.Services) != 1 || a.cfg.OCR.Services[0].ID == s.ID || a.cfg.OCR.Services[0].BaseURL != edit.Service.BaseURL {
		t.Fatal("unsafe plain restore")
	}
	// After repair, a repeat import should select the isolated service.
	alias := a.cfg.OCR.Services[0]
	k.values[keys.ForOCR(alias)[0]] = "repaired"
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(next, nil), backupChoices{scope: config.BackupOCR}); err != nil || a.cfg.OCR.Engine != alias.ID {
		t.Fatalf("lost the repaired engine on reimport: %v", err)
	}
	incoming := map[string]string{key: "new-key"}
	_, err := a.commitSettingsBackup(t.Context(), fullBackup(next, incoming), backupChoices{scope: config.BackupAll})
	var conflicts backupCredentialConflicts
	if !errors.As(err, &conflicts) || !slices.Equal(conflicts, []string{s.ID}) {
		t.Fatalf("expected OCR key conflict, got %v", err)
	}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(next, incoming), backupChoices{scope: config.BackupAll, replace: map[string]bool{s.ID: true}}); err != nil {
		t.Fatal(err)
	}
	if a.cfg.OCR.Engine != s.ID || a.cfg.OCR.Services[0] != edit.Service || k.values[key] != "new-key" {
		t.Fatal("approved backup did not restore endpoint with key")
	}
	if _, ok := a.cfg.OCR.Find(alias.ID); ok || k.values[keys.ForOCR(alias)[0]] != "repaired" {
		t.Fatal("replacement retained an extra row or deleted its credentials")
	}
}

func TestRestoreSelectedOCR(t *testing.T) {
	// Restoring always reset the engine, even with complete credentials.
	a, k := ocrApp(t)
	s := config.NewOCRService(config.OCRBaidu)
	names := keys.ForOCR(s)
	local := a.cfg.OCR.Engine
	cfg := config.Default()
	cfg.OCR = config.OCRSettings{Engine: s.ID, Services: []config.OCRService{s}}
	data := fullBackup(cfg, map[string]string{names[0]: "secret", names[1]: "account"})
	choice := config.BackupSelection{Sections: config.BackupOCR}
	restore := func(data config.BackupData, want string) {
		t.Helper()
		if _, err := a.restoreSettingsBackup(t.Context(), data, choice); err != nil {
			t.Fatal(err)
		}
		saved, err := config.Load(a.cfgPath)
		if err != nil || saved.OCR.Engine != want || a.settings().OCR.Engine != want {
			t.Fatalf("engine on disk %q, in memory %q, want %q: %v", saved.OCR.Engine, a.settings().OCR.Engine, want, err)
		}
	}
	k.values[names[0]] = "incomplete"
	restore(data, local)
	delete(k.values, names[0])
	choice.Credentials = true
	restore(data, s.ID)
	choice.Credentials = false
	restore(fullBackup(config.Default(), nil), local)
	file, err := a.previousBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	undo, err := file.Decode("")
	if err != nil {
		t.Fatal(err)
	}
	restore(undo, s.ID)
	if len(k.writes) != 2 {
		t.Fatal("undo rewrote matching local credentials")
	}
}

func TestOCRChangeEndpoint(t *testing.T) {
	// Re-saving a URL with a trailing slash must not reset the active engine.
	a, k := ocrApp(t)
	s := config.NewOCRService(config.OCROpenAI)
	s.Name, s.Model, s.BaseURL = "Vision", "vl", "https://example.org/v1/"
	if err := a.saveOCR(settings.OCREdit{Service: s, Secret: "example"}); err != nil {
		t.Fatal(err)
	}
	next := a.settings().Clone()
	next.OCR.Engine = s.ID
	if err := a.updateSettings(next); err != nil {
		t.Fatal(err)
	}
	s.BaseURL = "https://example.org/v1"
	if err := a.saveOCR(settings.OCREdit{Service: s}); err != nil || a.cfg.OCR.Engine != s.ID || len(k.writes) != 1 {
		t.Fatalf("unnecessary reactivation or key change: %v", err)
	}
	// A keyless local gateway must never receive the previous remote key.
	s.BaseURL = "http://127.0.0.1:3425/v1"
	if err := a.saveOCR(settings.OCREdit{Service: s}); err != nil {
		t.Fatal(err)
	}
	if a.cfg.OCR.Engine == s.ID || k.values[keys.ForOCR(s)[0]] != "" {
		t.Fatal("local gateway inherited remote activation or credentials")
	}
}

func TestOCRCredentialIssues(t *testing.T) {
	// Missing credentials after restore and transient keyring errors are distinct.
	a, store := ocrApp(t)
	cloud := config.NewOCRService(config.OCRBaidu)
	local := config.NewOCRService(config.OCROpenAI)
	local.BaseURL, local.Model = "http://localhost:8787/v1", "vision"
	other := config.NewOCRService(config.OCRTencent)
	a.cfg.OCR.Services = []config.OCRService{cloud, local, other}
	names := keys.ForOCR(cloud)
	store.values[names[0]] = "secret"
	store.failRead = keys.ForOCR(other)[0]
	issues := a.ocrCredentialIssues()
	if len(issues) != 2 || !strings.Contains(issues[cloud.ID], "待配置") || !strings.Contains(issues[other.ID], "无法读取") {
		t.Fatalf("unexpected credential status: %v", issues)
	}
	store.values[names[1]] = "account"
	if a.ocrCredentialIssues()[cloud.ID] != "" {
		t.Fatal("complete service still pending")
	}
}
