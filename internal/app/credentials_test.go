package app

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"sotto/internal/config"
	"sotto/internal/keys"
	"sotto/internal/translate"
	"sotto/internal/ui/bubble"
	"sotto/internal/ui/settings"
)

func TestDeeplUsageRejectsCanceledRequestBeforeReadingCredentials(t *testing.T) {
	// A query canceled while queued must not start keyring or network work.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := &application{keys: &unusedKeyring{t: t}}
	if _, err := (ConfigSvc{a}).DeeplUsage(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled usage: %v", err)
	}
}

func TestKeylessTranslationDoesNotWaitForSettingsCredentialRead(t *testing.T) {
	// Opening Settings may hold the configuration lock while the keyring waits for authorization.
	a := &application{keys: &unusedKeyring{t: t}}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()

	for _, retry := range []string{"", "google"} {
		cfg := config.Default()
		if retry != "" {
			cfg.Services = cfg.Services.WithEnabled("openai", retry)
		}
		done := make(chan error, 1)
		go func() {
			_, err := a.translationCredentials(t.Context(), &cfg, retry)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("a keyless request waited for the configuration lock")
		}
	}
}

func TestCanceledTranslationSkipsKeyringAfterAcquiringLock(t *testing.T) {
	// A request canceled behind a settings read must stop before any keyring access.
	a := &application{keys: &unusedKeyring{t: t}}
	cfg := config.Default()
	cfg.Services = cfg.Services.WithEnabled("openai")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	a.configWriteMu.Lock()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		_, err := a.translationCredentials(ctx, &cfg, "")
		done <- err
	}()
	<-started
	cancel()
	a.configWriteMu.Unlock()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled translation returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled translation did not finish")
	}
}

type unusedKeyring struct {
	t *testing.T
}

func (k *unusedKeyring) Snapshot([]string) keys.Snapshot {
	k.t.Fatal("settings mutation read the keyring")
	return nil
}
func (k *unusedKeyring) Set(string, string) error {
	k.t.Fatal("unrelated settings mutation wrote the keyring")
	return nil
}

func TestSettingsPreserveServicesWithoutReadingKeyring(t *testing.T) {
	// Saving an unrelated setting must not erase enabled services on keyring failure.
	cfg := config.Default()
	cfg.Services = cfg.Services.WithEnabled("openai", "deepl", "azure")
	keyring := &unusedKeyring{t: t}
	a := &application{cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: keyring, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	changed := cfg
	changed.Translation.TargetLanguage = "ja"
	if err := a.updateSettings(changed); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(a.cfgPath)
	savedIDs := slices.Sorted(slices.Values(saved.Services.EnabledIDs()))
	wantIDs := slices.Sorted(slices.Values(cfg.Services.EnabledIDs()))
	if err != nil || !slices.Equal(savedIDs, wantIDs) || !slices.Equal(saved.Services.IDs(), cfg.Services.IDs()) {
		t.Fatalf("saved=%v err=%v", saved.Services.EnabledIDs(), err)
	}
}

type serviceTestKeyring struct {
	values   map[string]string
	fail     string
	failRead string
	writes   []string
}

type testCredentialSnapshot struct {
	values map[string]string
	failed string
}

func (s testCredentialSnapshot) Get(name string) string { return s.values[name] }
func (s testCredentialSnapshot) Err(names ...string) error {
	if s.failed != "" && (len(names) == 0 || slices.Contains(names, s.failed)) {
		return keys.ErrUnavailable
	}
	return nil
}

func (k *serviceTestKeyring) Snapshot(names []string) keys.Snapshot {
	out := testCredentialSnapshot{values: make(map[string]string, len(names))}
	for _, name := range names {
		if name == k.failRead {
			out.failed = name
			continue
		}
		out.values[name] = k.values[name]
	}
	return out
}

func (k *serviceTestKeyring) Set(name, value string) error {
	if name == k.fail {
		return errors.New("keyring locked")
	}
	k.writes = append(k.writes, value)
	if value == "" {
		delete(k.values, name)
	} else {
		k.values[name] = value
	}
	return nil
}

func TestConnectionProbeReadsDisabledServiceCredentials(t *testing.T) {
	// Connection tests are available before enabling an automatic or manual service.
	cfg := config.Default()
	cfg.Services.Find("openai").Manual = true
	a := &application{cfg: cfg, keys: &serviceTestKeyring{failRead: keys.OpenAIKey}}
	if got := (ConfigSvc{a}).TestService(t.Context(), "openai"); got != translate.UserMessage(keys.ErrUnavailable) {
		t.Fatalf("disabled service probe skipped its credential check: %q", got)
	}
}

func TestServiceCredentialsIgnoreUnrelatedKeyringFailure(t *testing.T) {
	// An unrelated unreadable credential must not block the edited service's status.
	keyring := &serviceTestKeyring{
		values:   map[string]string{keys.OpenAIKey: "key"},
		failRead: keys.DeeplKey,
	}
	svc := ConfigSvc{&application{cfg: config.Default(), keys: keyring}}
	if _, err := svc.Credentials(""); err == nil {
		t.Fatal("the full read did not report the unreadable credential")
	}
	status, err := svc.Credentials("openai")
	if err != nil || !slices.Equal(status.Stored, []string{keys.OpenAIKey}) ||
		!slices.Equal(status.Configured, []string{"openai"}) {
		t.Fatalf("scoped read did not return the edited service: %+v, %v", status, err)
	}
}

func TestSaveMagpieServiceOptionsWithoutCredentials(t *testing.T) {
	// Saving local gateway settings must not overwrite OpenAI or open the keyring.
	cfg := config.Default()
	a := &application{
		cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"),
		keys: &unusedKeyring{t: t}, bubbles: bubble.NewManager(nil, bubble.Actions{}),
	}
	svc := ConfigSvc{a}
	port, model := " 4425 ", " group/translation "
	if _, err := svc.SaveService("magpie", settings.ServiceChanges{Port: &port, Model: &model}); err != nil {
		t.Fatal(err)
	}
	badPort := "65536"
	if _, err := svc.SaveService("magpie", settings.ServiceChanges{Port: &badPort}); err == nil {
		t.Fatal("saved an invalid TCP port")
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || saved.Services.MagpieOptions() != (config.MagpieOptions{Port: 4425, Model: "group/translation"}) ||
		saved.Services.Find("openai").ServiceOptions != cfg.Services.Find("openai").ServiceOptions {
		t.Fatalf("saved services: %+v, err: %v", saved.Services, err)
	}
	auto := ""
	if _, err := svc.SaveService("magpie", settings.ServiceChanges{Port: &auto, Model: &auto}); err != nil {
		t.Fatal(err)
	}
	if got := a.settings().Services.MagpieOptions(); got != (config.MagpieOptions{}) {
		t.Fatalf("clearing options did not restore discovery: %+v", got)
	}
}

func TestSaveServiceTranslationInstructions(t *testing.T) {
	// Saving or clearing a service's instructions must preserve other requests' snapshots.
	cfg := config.Default()
	cfg.Translation.Instructions = "Use a neutral tone"
	a := &application{
		cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"),
		keys: &unusedKeyring{t: t}, bubbles: bubble.NewManager(nil, bubble.Actions{}),
	}
	svc := ConfigSvc{a}
	want := map[string]string{
		"openai":          "Use the project glossary\nPreserve identifiers",
		"magpie":          "Use informal phrasing",
		"siliconflow":     "保留品牌名",
		"zhipu":           "用正式语气",
		"index-translate": "使用简洁措辞",
	}
	for name, instructions := range want {
		value := " \n" + instructions + "\t "
		if _, err := svc.SaveService(name, settings.ServiceChanges{Prompt: &config.PromptSettings{Translate: value}}); err != nil {
			t.Fatalf("save %s instructions: %v", name, err)
		}
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || !maps.Equal(serviceInstructions(saved.Services), want) {
		t.Fatalf("saved instructions = %v, err: %v", serviceInstructions(saved.Services), err)
	}
	snapshot := a.settings()
	value := " \n\t "
	changes := settings.ServiceChanges{Prompt: &config.PromptSettings{Translate: value}}
	if _, err := svc.SaveService("google", changes); err == nil {
		t.Fatal("accepted instructions for a service without model prompts")
	}
	if _, err := svc.SaveService("openai", changes); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(serviceInstructions(snapshot.Services), want) {
		t.Fatalf("clearing instructions altered an earlier snapshot: %v", serviceInstructions(snapshot.Services))
	}
	delete(want, "openai")
	saved, err = config.Load(a.cfgPath)
	if err != nil || !maps.Equal(serviceInstructions(saved.Services), want) || saved.Translation.Instructions != cfg.Translation.Instructions {
		t.Fatalf("instructions after clearing OpenAI = %v, err: %v", serviceInstructions(saved.Services), err)
	}
}

func TestSaveGlobalTranslationInstructions(t *testing.T) {
	// A stale ordinary settings write must not roll back the explicit instruction save.
	cfg := config.Default()
	a := &application{
		cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"),
		keys: &unusedKeyring{t: t}, bubbles: bubble.NewManager(nil, bubble.Actions{}),
	}
	svc := ConfigSvc{a}
	const instructions = "Use a neutral tone\nKeep placeholders"
	if err := svc.SaveGlobalTranslationInstructions(" \n" + instructions + " \t"); err != nil {
		t.Fatal(err)
	}
	override := "Preserve identifiers"
	if _, err := svc.SaveService("openai", settings.ServiceChanges{Prompt: &config.PromptSettings{Translate: override}}); err != nil {
		t.Fatal(err)
	}
	cfg.Translation.TargetLanguage = "ja"
	if err := svc.Set(cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || saved.Translation.TargetLanguage != "ja" || saved.Translation.Instructions != instructions ||
		saved.TranslationInstructionsFor("openai") != override || saved.TranslationInstructionsFor("google") != "" {
		t.Fatalf("unexpected saved configuration: %+v, err: %v", saved, err)
	}
	if err := svc.SaveGlobalTranslationInstructions(" \n"); err != nil {
		t.Fatal(err)
	}
	saved, err = config.Load(a.cfgPath)
	if err != nil || saved.Translation.Instructions != "" || saved.TranslationInstructionsFor("openai") != override {
		t.Fatalf("clearing the global instruction changed an override: %+v, err: %v", saved, err)
	}
}

func TestSaveServiceRollsBackWhenSettingsWriteFails(t *testing.T) {
	// A succeeded keyring write cannot leave the new key paired with the old endpoint.
	cfg := config.Default()
	keyring := &serviceTestKeyring{values: map[string]string{keys.OpenAIKey: "old-key"}}
	root := t.TempDir()
	a := &application{cfg: cfg, cfgPath: filepath.Join(root, "missing", "settings.json"), keys: keyring, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	baseURL := "https://proxy.example/v1"
	changes := settings.ServiceChanges{
		BaseURL:     &baseURL,
		Credentials: map[string]string{keys.OpenAIKey: "new-key"},
	}
	svc := ConfigSvc{a}
	if _, err := svc.SaveService("openai", changes); err == nil {
		t.Fatal("save succeeded without a settings directory")
	}
	if keyring.values[keys.OpenAIKey] != "old-key" || !slices.Equal(keyring.writes, []string{"new-key", "old-key"}) ||
		a.settings().Services.Find("openai").ServiceOptions != cfg.Services.Find("openai").ServiceOptions {
		t.Fatal("failed save did not restore the previous key and configuration")
	}
	a.cfgPath = filepath.Join(root, "settings.json")
	if _, err := svc.SaveService("openai", changes); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || saved.Services.Find("openai").BaseURL != baseURL || keyring.values[keys.OpenAIKey] != "new-key" {
		t.Fatalf("retry did not commit both fields: %v", err)
	}
}

func TestSaveServiceRollsBackMultipleCredentials(t *testing.T) {
	// A failed second credential write cannot leave half of a credential pair configured.
	keyring := &serviceTestKeyring{values: map[string]string{}, fail: keys.BaiduKey}
	a := &application{cfg: config.Default(), cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: keyring}
	changes := settings.ServiceChanges{
		Credentials: map[string]string{keys.BaiduAppID: "id", keys.BaiduKey: "key"},
	}
	if _, err := (ConfigSvc{a}).SaveService("baidu", changes); err == nil || len(keyring.values) != 0 {
		t.Fatal("failed credential pair was not rolled back")
	}
}

func TestSaveServiceRemovingCredentialUpdatesEnablement(t *testing.T) {
	// Only removing a required credential disables a service.
	cfg := config.Default()
	cfg.Services = cfg.Services.WithEnabled("openai", "deepl", "azure")
	// Manual services still depend on required keys, but Azure's region is optional.
	cfg.Services.Find("azure").Manual = true
	cfg.Services.Find("openai").Manual = true
	keyring := &serviceTestKeyring{values: map[string]string{
		keys.AzureKey: "azure-key", keys.AzureRegion: "region", keys.OpenAIKey: "openai-key",
	}}
	a := &application{
		cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"),
		keys: keyring, bubbles: bubble.NewManager(nil, bubble.Actions{}),
	}
	svc := ConfigSvc{a}
	result, err := svc.SaveService("azure", settings.ServiceChanges{Credentials: map[string]string{keys.AzureRegion: ""}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Disabled || !slices.Equal(a.settings().Services.EnabledIDs(), cfg.Services.EnabledIDs()) ||
		keyring.values[keys.AzureRegion] != "" || keyring.values[keys.AzureKey] != "azure-key" {
		t.Fatal("optional region removal did not preserve the key and enablement")
	}
	result, err = svc.SaveService("openai", settings.ServiceChanges{Credentials: map[string]string{keys.OpenAIKey: ""}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Disabled || keyring.values[keys.OpenAIKey] != "" {
		t.Fatal("required credential removal did not delete the key and report disablement")
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || !slices.Equal(saved.Services.EnabledIDs(), []string{"deepl", "azure"}) {
		t.Fatalf("removal changed unrelated services: %v, %v", saved.Services.EnabledIDs(), err)
	}
}

func TestCreateAndDeleteMultipleOpenAICompatibleServices(t *testing.T) {
	cfg := config.Default()
	keyring := &serviceTestKeyring{values: map[string]string{}}
	a := &application{
		cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"),
		keys: keyring, bubbles: bubble.NewManager(nil, bubble.Actions{}),
	}
	svc := ConfigSvc{a}

	name1, url1, model1 := "DeepSeek", "https://api.deepseek.com/v1", "deepseek-chat"
	_, err := svc.SaveService("openai-1111", settings.ServiceChanges{
		Create: true, Name: &name1, BaseURL: &url1, Model: &model1,
		Credentials: map[string]string{keys.OpenAIKeyFor("openai-1111"): "sk-1"},
	})
	if err != nil {
		t.Fatalf("create first custom OpenAI failed: %v", err)
	}

	name2, url2, model2 := "Local", "http://localhost:11434/v1", "qwen2.5"
	_, err = svc.SaveService("openai-2222", settings.ServiceChanges{
		Create: true, Name: &name2, BaseURL: &url2, Model: &model2,
		Credentials: map[string]string{keys.OpenAIKeyFor("openai-2222"): "sk-2"},
	})
	if err != nil {
		t.Fatalf("create second custom OpenAI failed: %v", err)
	}

	status, err := svc.Credentials("")
	if err != nil || !slices.Contains(status.Configured, "openai-1111") || !slices.Contains(status.Configured, "openai-2222") {
		t.Fatalf("Credentials(\"\") did not report custom OpenAI services: %+v, err=%v", status, err)
	}

	if err := svc.DeleteService("openai-1111"); err != nil {
		t.Fatalf("DeleteService(openai-1111): %v", err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Services.IsOpenAICompatible("openai-1111") || !saved.Services.IsOpenAICompatible("openai-2222") {
		t.Fatalf("unexpected custom OpenAI services after delete: %+v", saved.Services)
	}
	if keyring.values[keys.OpenAIKeyFor("openai-1111")] != "" || keyring.values[keys.OpenAIKeyFor("openai-2222")] != "sk-2" {
		t.Fatalf("unexpected keyring values after delete: %+v", keyring.values)
	}

	// Deleting a built-in keyless service must be rejected.
	if err := svc.DeleteService("google"); err == nil {
		t.Fatal("DeleteService allowed deleting built-in keyless service")
	}
}

func TestCustomServiceRejectsStaleEditsAndRollsBackDelete(t *testing.T) {
	// A retried create or an edit submitted after deletion must not replace credentials.
	const id = "openai-relay"
	cfg := config.Default()
	cfg.Services = append(cfg.Services, config.Service{ID: id, Provider: "openai-compatible", Name: "Relay", ServiceOptions: config.ServiceOptions{Model: "model"}})
	cfg.Services = cfg.Services.WithEnabled(id)
	cfg.Services.Find(id).Prompt.Translate = "short"
	cfg = config.Normalize(cfg)
	key := keys.OpenAIKeyFor(id)
	keyring := &serviceTestKeyring{values: map[string]string{key: "saved"}}
	root := t.TempDir()
	a := &application{cfg: cfg, cfgPath: filepath.Join(root, "missing", "settings.json"), keys: keyring, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	svc := ConfigSvc{a}
	change := settings.ServiceChanges{Create: true, Credentials: map[string]string{key: "replacement"}}
	if _, err := svc.SaveService(id, change); err == nil || len(keyring.writes) != 0 {
		t.Fatal("duplicate create touched existing credentials")
	}
	if err := svc.DeleteService(id); err == nil {
		t.Fatal("deleted service without a writable settings directory")
	}
	after := a.settings().Services
	if !after.IsOpenAICompatible(id) || !after.IsEnabled(id) || after.PromptFor(id).Translate != "short" || keyring.values[key] != "saved" {
		t.Fatal("failed deletion changed the active service")
	}
	a.cfgPath = filepath.Join(root, "settings.json")
	if err := svc.DeleteService(id); err != nil {
		t.Fatal(err)
	}
	change.Create = false
	if _, err := svc.SaveService(id, change); err == nil || keyring.values[key] != "" || a.settings().Services.IsOpenAICompatible(id) {
		t.Fatal("stale save recreated a deleted service")
	}
}

func serviceInstructions(services config.ServiceSettings) map[string]string {
	out := make(map[string]string)
	for _, item := range services {
		if item.Prompt.Translate != "" {
			out[item.ID] = item.Prompt.Translate
		}
	}
	return out
}

func TestReadOnlySettingsProtectCredentials(t *testing.T) {
	// A key-only edit previously bypassed the check on the settings file.
	svc := ConfigSvc{&application{cfg: config.Default(), keys: &unusedKeyring{t}}}
	for _, value := range []string{"new", ""} {
		_, err := svc.SaveService("openai", settings.ServiceChanges{Credentials: map[string]string{keys.OpenAIKey: value}})
		if !errors.Is(err, errSettingsReadOnly) {
			t.Fatalf("credential-only edit in read-only mode: %v", err)
		}
	}
	if err := svc.DeleteService("openai"); !errors.Is(err, errSettingsReadOnly) {
		t.Fatalf("delete in read-only mode: %v", err)
	}
}

func TestTranslationRefreshesInstructionsWithCredentials(t *testing.T) {
	// A restore between input preparation and dispatch could pair the previous
	// global instructions with a newly configured endpoint.
	before := config.Default()
	before.Services = before.Services.WithEnabled("openai")
	before.Translation.Instructions = "before"
	current := before.Clone()
	current.Translation.Instructions = "after"
	current.Services.Find("openai").BaseURL = "https://relay.example/v1"
	a := &application{cfg: current, keys: &serviceTestKeyring{values: map[string]string{keys.OpenAIKey: "new"}}}
	for _, mode := range []string{"full", "retry", "minimal"} {
		cfg := before
		var credentials keys.Snapshot
		var err error
		switch mode {
		case "full":
			credentials, err = a.translationCredentials(t.Context(), &cfg, "")
		case "retry":
			credentials, err = a.translationCredentials(t.Context(), &cfg, "openai")
		case "minimal":
			_, credentials, err = a.pickMinimalProvider(t.Context(), &cfg)
		}
		if err != nil || credentials == nil || credentials.Get(keys.OpenAIKey) != "new" ||
			cfg.Services.Find("openai").BaseURL != current.Services.Find("openai").BaseURL ||
			cfg.TranslationInstructionsFor("openai") != "after" {
			t.Fatalf("%s mixed settings across a restore: %v", mode, err)
		}
	}
}

func TestSavePromptAndModelTogether(t *testing.T) {
	// A switch back to Hunyuan-MT must not silently leave a non-translation task active.
	a := &application{cfg: config.Default(), cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: &unusedKeyring{t: t}, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	svc := ConfigSvc{a}
	prompt := config.PromptSettings{Mode: config.Custom, Custom: "Explain {{text}}"}
	for _, id := range []string{"siliconflow", "index-translate"} {
		if _, err := svc.SaveService(id, settings.ServiceChanges{Prompt: &prompt}); err == nil {
			t.Fatalf("%s accepted a custom task", id)
		}
	}
	model := "Qwen/Qwen3-8B"
	if _, err := svc.SaveService("siliconflow", settings.ServiceChanges{Model: &model, Prompt: &prompt}); err != nil {
		t.Fatal(err)
	}
	for _, specialist := range []string{"", "Pro/" + config.DefaultSiliconFlowModel} {
		if _, err := svc.SaveService("siliconflow", settings.ServiceChanges{Model: &specialist}); err == nil {
			t.Fatal("accepted incompatible model")
		}
	}
	if _, err := svc.SaveService("siliconflow", settings.ServiceChanges{Prompt: &config.PromptSettings{Mode: config.Custom, Custom: "  "}}); err == nil {
		t.Fatal("accepted empty custom prompt")
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || saved.Services.ModelName("siliconflow") != model || saved.Services.PromptFor("siliconflow") != prompt {
		t.Fatalf("lost previous service: %v %v", saved.Services, err)
	}
}

func TestServiceExecutionIgnoresInvalidSavedPrompt(t *testing.T) {
	// A locally edited prompt must not block disabling automatic requests.
	cfg := config.Default()
	cfg.Services.Find("openai").Prompt = config.PromptSettings{Mode: config.Custom}
	a := &application{cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: &unusedKeyring{t: t}, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	manual := true
	if _, err := (ConfigSvc{a}).SaveService("openai", settings.ServiceChanges{Manual: &manual}); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Services.IsManual("openai") || saved.Services.PromptFor("openai") != cfg.Services.PromptFor("openai") {
		t.Fatal("changing execution must preserve the saved prompt")
	}
}

func TestManualServiceSettingsAndCredentials(t *testing.T) {
	// Saving a layout from an older snapshot must not make a paid service automatic again.
	cfg := config.Default()
	cfg.Services = cfg.Services.WithEnabled("openai", "google").Reorder("openai", "google")
	a := &application{cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: &unusedKeyring{t: t}, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	svc := ConfigSvc{a}
	manual := true
	if _, err := svc.SaveService("openai", settings.ServiceChanges{Manual: &manual}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Set(cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	auto, waiting := saved.Services.RunIDs("")
	if !slices.Equal(auto, []string{"google"}) || !slices.Equal(waiting, []string{"openai"}) || cfg.Services.IsManual("openai") {
		t.Fatalf("automatic=%v manual=%v", auto, waiting)
	}
	if _, err := a.translationCredentials(t.Context(), &saved, ""); err != nil {
		t.Fatal(err)
	}
	if got := translationCredentialNames(saved.Services, "openai"); !slices.Equal(got, []string{keys.OpenAIKey}) {
		t.Fatalf("explicit credentials=%v", got)
	}
	minimal, err := a.prepareMinimalRequest(t.Context(), "Example")
	if err != nil || minimal.provider == nil || minimal.provider.Name() != "google" {
		t.Fatalf("minimal translation: %v, %v", minimal.provider, err)
	}
	manual = false
	if _, err := svc.SaveService("openai", settings.ServiceChanges{Manual: &manual}); err != nil {
		t.Fatal(err)
	}
	if got := translationCredentialNames(a.settings().Services, ""); !slices.Equal(got, []string{keys.OpenAIKey}) {
		t.Fatalf("automatic credentials=%v", got)
	}
}

func TestCustomTranslationRequiresEndpoint(t *testing.T) {
	// A blank custom address used to silently select the built-in destination.
	const id = "openai-work"
	cfg := config.Default()
	a := &application{cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: &unusedKeyring{t: t}}
	svc := ConfigSvc{a}
	changes := settings.ServiceChanges{Create: true, Credentials: map[string]string{keys.OpenAIKeyFor(id): "fixture"}}
	if _, err := svc.SaveService(id, changes); err == nil {
		t.Fatal("created a relay without a destination")
	}
	item := config.NewOpenAICompatibleService(id)
	item.BaseURL = "https://example.org/v1"
	a.cfg.Services = append(a.cfg.Services, item)
	empty := "   "
	changes.Create = false
	changes.BaseURL = &empty
	if _, err := svc.SaveService(id, changes); err == nil || a.settings().Services.Find(id).BaseURL != item.BaseURL {
		t.Fatal("cleared the relay destination")
	}
}
