// Package keys reads and writes service credentials in the system
// keyring, so they never land in settings.json.
package keys

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/egoist/mygo"

	"sotto/internal/config"
)

// The keyring entries, by service.
const (
	DeeplKey       = "deepl-key"
	OpenAIKey      = "openai-key"
	SiliconFlowKey = "siliconflow-key"
	ZhipuKey       = "zhipu-key"
	BaiduAppID     = "baidu-appid"
	BaiduKey       = "baidu-key"

	TencentSecretID  = "tencent-secretid"
	TencentSecretKey = "tencent-secretkey"
	YoudaoAppKey     = "youdao-appkey"
	YoudaoSecret     = "youdao-secret"
	AzureKey         = "azure-key"
	AzureRegion      = "azure-region"
	VolcAccessKey    = "volcengine-access-key"
	VolcSecretKey    = "volcengine-secret-key"
)

// Names lists every keyring entry, so the settings page can enumerate them.
var Names = []string{
	DeeplKey, OpenAIKey, SiliconFlowKey, ZhipuKey, BaiduAppID, BaiduKey,
	TencentSecretID, TencentSecretKey, YoudaoAppKey, YoudaoSecret, AzureKey, AzureRegion,
	VolcAccessKey, VolcSecretKey,
}

// ErrUnavailable distinguishes a temporarily inaccessible keyring from an absent key.
var ErrUnavailable = errors.New("system credentials unavailable")

// Store never caches credentials across operations, so external changes recover
// on the next request without retaining secrets for the process lifetime.
type Store struct{}

func (Store) Set(name, value string) error {
	if value == "" {
		return mygo.Secrets.Delete(name)
	}
	return mygo.Secrets.Set(name, []byte(value))
}

// OpenAIKeyFor returns the keyring entry name for "openai" or a custom OpenAI-compatible ID.
func OpenAIKeyFor(service string) string {
	if config.IsOpenAICompatibleID(service) {
		return service + "-key"
	}
	return ""
}

// NamesFor returns all built-in keyring entries plus any entries for the given extra services.
func NamesFor(services ...string) []string {
	names := slices.Clone(Names)
	for _, key := range ForServices(services...) {
		if !slices.Contains(names, key) {
			names = append(names, key)
		}
	}
	return names
}

// ForServices includes optional request credentials as well as required ones.
func ForServices(services ...string) []string {
	var names []string
	for _, service := range services {
		if key := OpenAIKeyFor(service); key != "" {
			if !slices.Contains(names, key) {
				names = append(names, key)
			}
			continue
		}
		for _, name := range serviceKeys[service] {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

var serviceKeys = map[string][]string{
	"deepl":       {DeeplKey},
	"siliconflow": {SiliconFlowKey}, "zhipu": {ZhipuKey},
	"baidu": {BaiduAppID, BaiduKey}, "tencent": {TencentSecretID, TencentSecretKey},
	"youdao": {YoudaoAppKey, YoudaoSecret}, "azure": {AzureKey, AzureRegion},
	"volcengine": {VolcAccessKey, VolcSecretKey},
}

// Snapshot owns the values and read failures for a single operation. Missing
// entries are empty; failures remain observable rather than disabling services.
type Snapshot interface {
	Get(name string) string
	Err(names ...string) error
}

type snapshotData struct {
	values   map[string]string
	failures map[string]error
}

func (s snapshotData) Get(name string) string { return s.values[name] }
func (s snapshotData) Err(names ...string) error {
	var errs []error
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(s.failures))
	}
	for _, name := range names {
		if err := s.failures[name]; err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
func (Store) Snapshot(names []string) Snapshot { return snapshot(names, mygo.Secrets.Get) }
func snapshot(names []string, read func(string) ([]byte, error)) snapshotData {
	out := snapshotData{values: make(map[string]string), failures: make(map[string]error)}
	for _, name := range names {
		value, err := read(name)
		switch {
		case errors.Is(err, mygo.ErrSecretNotFound):
		case err != nil:
			out.failures[name] = fmt.Errorf("%w: read %s: %w", ErrUnavailable, name, err)
		default:
			out.values[name] = string(value)
		}
	}
	return out
}

// ForOCR returns the secret first, followed by the account ID for signed APIs.
func ForOCR(s config.OCRService) []string {
	if !s.Supported() {
		return nil
	}
	names := []string{s.ID + "-secret"}
	if s.Provider != config.OCROpenAI {
		names = append(names, s.ID+"-access")
	}
	return names
}

// BackupKeys maps keyring names to their owning feature. Export, preview,
// and restore must agree on which credentials belong to each selection.
type BackupKeys map[string]config.BackupScope

func BackupKeysFor(cfg config.Settings, scope config.BackupScope) BackupKeys {
	groups := make(BackupKeys)
	if scope.Has(config.BackupServices) {
		for _, s := range cfg.Services {
			for _, name := range ForServices(s.ID) {
				groups[name] = config.BackupServices
			}
		}
	}
	if scope.Has(config.BackupOCR) {
		for _, s := range cfg.OCR.Services {
			for _, name := range ForOCR(s) {
				groups[name] = config.BackupOCR
			}
		}
	}
	return groups
}

// A selected feature can have no saved credentials on this device.
func (groups BackupKeys) Present(values map[string]string) config.BackupScope {
	var present config.BackupScope
	for name, value := range values {
		if value != "" {
			present |= groups[name]
		}
	}
	return present
}
