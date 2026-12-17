package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestIsolateDamagedServices(t *testing.T) {
	// One bad row used to reset every preference. Neither side of a duplicate
	// may inherit the credential, even when only one row can be decoded.
	const raw = `{"schemaVersion":2,"translation":{"targetLanguage":"ja"},"history":{"enabled":false,"retentionDays":7},
	"services":[
	  {"id":"google","provider":"google","enabled":true},
	  {"id":"openai-work","provider":"openai-compatible","enabled":true,"options":{"baseURL":"https://example.org"}},
	  {"id":"openai-work","provider":"openai-compatible","options":{"model":42}},
	  {"id":"deepl","provider":"baidu","enabled":true},
	  {"id":"youdao","provider":"youdao","enabled":true},
	  {"id":"youdao","provider":"youdao","enabled":true},
	  {"id":"openai-bad","provider":"openai-compatible","options":{"model":[]}},
	  {"id":"future","provider":"future","enabled":true,"options":{"model":["future-model"]}},
	  {"id":"dictionary","provider":"dictionary","enabled":true}
	],
	"ocr":{"engine":"ocr-baidu","services":[
	  {"id":"ocr-baidu","provider":"baidu"},
	  {"id":"ocr-baidu","provider":"baidu"},
	  {"id":"ocr-volcengine","provider":"tencent"},
	  {"id":"ocr-openai-JBSWY3DPEHPK3PXP","provider":"openai-compatible","options":{"model":42}},
	  {"id":"ocr-tencent","provider":"tencent"}
	]}}`
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, reset, err := LoadWithStatus(path)
	if err != nil || reset {
		t.Fatalf("load: %+v %v", reset, err)
	}
	saved, reset, err := LoadWithStatus(path)
	if err != nil || reset {
		t.Fatalf("reloaded: %+v %v", reset, err)
	}
	if original, err := os.ReadFile(path + ".bak"); err != nil || string(original) != raw {
		t.Fatal("lost original rows after reload")
	}
	for _, s := range []Settings{cfg, saved} {
		if s.Translation.TargetLanguage != "ja" || s.History != (HistorySettings{RetentionDays: 7}) ||
			!slices.Equal(s.Services.ActiveIDs(), []string{"google", "dictionary"}) ||
			s.Services.Find("openai-work") != nil || s.Services.Find("openai-bad") != nil || s.Services.Find("future") == nil ||
			s.OCR.Engine != Default().OCR.Engine || !slices.Equal(s.OCR.Services, []OCRService{NewOCRService(OCRTencent)}) {
			t.Fatalf("recovery changed unrelated preferences or reused a bad entry: %+v", s)
		}
	}
	if data, err := os.ReadFile(path); err != nil || bytes.Contains(data, []byte("future-model")) {
		t.Fatal("copied opaque provider options")
	}
}

func TestIncompleteServicesStayEditable(t *testing.T) {
	// Neither an incomplete model nor a missing relay URL should change
	// unrelated settings, redirect requests, or prevent subsequent edits.
	const raw = `{"schemaVersion":2,
	"services":[{"id":"openai-work","provider":"openai-compatible","enabled":true,"options":{"baseURL":"  ","model":"work"}}],
	"ocr":{"engine":"ocr-openai-JBSWY3DPEHPK3PXP","services":[
	{"id":"ocr-openai-JBSWY3DPEHPK3PXP","provider":"openai-compatible","name":"Vision","options":{"baseURL":"https://example.org"}}]}}`
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, reset, err := LoadWithStatus(path)
	if err != nil || reset || cfg.OCR.Engine != Default().OCR.Engine {
		t.Fatalf("%+v %v", reset, err)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatal("incomplete options triggered damaged-file recovery")
	}
	cfg.Translation.TargetLanguage = "ja"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil || cfg.Translation.TargetLanguage != "ja" || cfg.OCR.Engine != Default().OCR.Engine {
		t.Fatalf("lost preferences: %v", err)
	}
	work := cfg.Services.Find("openai-work")
	if work == nil || work.BaseURL != "" || work.Model != "work" {
		t.Fatalf("redirected custom service: %+v", work)
	}
	if len(cfg.OCR.Services) != 1 || cfg.OCR.Services[0].Validate() == nil || cfg.OCR.Services[0].Name != "Vision" {
		t.Fatal("lost incomplete OCR entry")
	}
	work.BaseURL = "https://example.org"
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeBackupSettings(1, data); err == nil {
		t.Fatal("imported incomplete OCR service")
	}
	cfg.OCR.Services[0].Model = "vision"
	cfg.OCR.Engine = cfg.OCR.Services[0].ID
	data, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if restored, err := decodeBackupSettings(1, data); err != nil || restored.OCR.Engine != cfg.OCR.Engine {
		t.Fatalf("repaired settings: %v", err)
	}
}

func TestServiceRecoveryCopyFailure(t *testing.T) {
	// A failed recovery copy must leave the original available for repair.
	path := filepath.Join(t.TempDir(), "settings.json")
	const raw = `{"schemaVersion":2,"translation":{"targetLanguage":"ja"},"services":[42]}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".bak", 0700); err != nil {
		t.Fatal(err)
	}
	cfg, reset, err := LoadWithStatus(path)
	if err == nil || reset || cfg.Translation.TargetLanguage != "ja" {
		t.Fatalf("failed recovery: %+v %v", reset, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != raw {
		t.Fatal("changed the original without a recovery copy")
	}
}
