package keys

import (
	"errors"
	"slices"
	"testing"

	"github.com/egoist/mygo"

	"sotto/internal/config"
)

func TestSnapshotDistinguishesMissingAndUnreadable(t *testing.T) {
	// A locked keyring used to silently look like a deleted credential.
	failure := errors.New("locked")
	calls := 0
	read := func(name string) ([]byte, error) {
		calls++
		if name == OpenAIKey {
			return nil, failure
		}
		return nil, mygo.ErrSecretNotFound
	}
	got := snapshot([]string{OpenAIKey, DeeplKey}, read)
	if calls != 2 || !errors.Is(got.Err(OpenAIKey), ErrUnavailable) || !errors.Is(got.Err(OpenAIKey), failure) || got.Err(DeeplKey) != nil {
		t.Fatalf("calls=%d errors=%v", calls, got.Err())
	}
	recovered := snapshot([]string{OpenAIKey}, func(string) ([]byte, error) { return []byte("restored"), nil })
	if recovered.Get(OpenAIKey) != "restored" || recovered.Err() != nil {
		t.Fatal("read failure did not recover")
	}
}

func TestKeylessSnapshotDoesNotReadSystemCredentials(t *testing.T) {
	got := snapshot(ForServices("google", "index-translate"), func(string) ([]byte, error) { t.Fatal("read unrelated credentials"); return nil, nil })
	if got.Err() != nil {
		t.Fatal(got.Err())
	}
}

func TestOpenAICompatibleKeys(t *testing.T) {
	if got := OpenAIKeyFor("openai"); got != OpenAIKey {
		t.Fatalf("OpenAIKeyFor(openai) = %q, want %q", got, OpenAIKey)
	}
	if got := OpenAIKeyFor("openai-abc123"); got != "openai-abc123-key" {
		t.Fatalf("OpenAIKeyFor(openai-abc123) = %q", got)
	}
	if got := OpenAIKeyFor("google"); got != "" {
		t.Fatalf("OpenAIKeyFor(google) = %q, want empty", got)
	}
	names := NamesFor("openai-abc123", "openai-abc123")
	if !slices.Equal(names, append(slices.Clone(Names), "openai-abc123-key")) {
		t.Fatalf("unexpected keyring entries: %v", names)
	}
	// An unfiltered status read must surface failures for custom keys too.
	failure := errors.New("locked")
	got := snapshot(ForServices("openai-abc123"), func(string) ([]byte, error) { return nil, failure })
	if !errors.Is(got.Err(), failure) {
		t.Fatalf("missing custom credential read failure: %v", got.Err())
	}
}

func TestOCRBackupKeys(t *testing.T) {
	// An unavailable provider must never read or export credentials based on its ID.
	cfg := config.Default()
	vision := config.NewOCRService(config.OCROpenAI)
	unknown := config.NewOCRService("future")
	cfg.OCR.Services = []config.OCRService{vision, unknown}
	names := BackupKeysFor(cfg, config.BackupAll)
	if names[vision.ID+"-secret"] != config.BackupOCR || len(ForOCR(unknown)) != 0 {
		t.Fatal("incorrect OCR credential scope")
	}
}

func TestBackupNamesByFeature(t *testing.T) {
	// Using the same provider for translation and OCR must not cross key stores.
	cfg := config.Default()
	vision := config.NewOCRService(config.OCRBaidu)
	cfg.OCR.Services = []config.OCRService{vision}
	ocr, translation := BackupKeysFor(cfg, config.BackupOCR), BackupKeysFor(cfg, config.BackupServices)
	if len(ocr) != 2 || ocr[vision.ID+"-access"] != config.BackupOCR || ocr[vision.ID+"-secret"] != config.BackupOCR {
		t.Fatal("OCR export would read unrelated credentials")
	}
	if len(translation) != len(ForServices(cfg.Services.IDs()...)) || translation[BaiduKey] != config.BackupServices || translation[vision.ID+"-secret"] != 0 {
		t.Fatal("translation export would read unrelated credentials")
	}
	credentials := map[string]string{BaiduKey: "translation"}
	if BackupKeysFor(cfg, config.BackupAll).Present(credentials) != config.BackupServices || ocr.Present(credentials) != 0 {
		t.Fatal("missing OCR credentials counted as exported")
	}
	if len(BackupKeysFor(cfg, config.BackupAll&^config.BackupKeyGroups)) != 0 {
		t.Fatal("preferences export accessed the keyring")
	}
}
