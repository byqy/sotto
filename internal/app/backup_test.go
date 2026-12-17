package app

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sotto/internal/config"
	"sotto/internal/history"
	"sotto/internal/keys"
	"sotto/internal/translate"
	"sotto/internal/ui/bubble"
	"sotto/internal/ui/settings"
)

func fullBackup(cfg config.Settings, credentials map[string]string) config.BackupData {
	return config.BackupData{Settings: cfg, Sections: config.BackupAll, Credentials: credentials}
}

func TestBackupDialogFilename(t *testing.T) {
	// Supplying the suffix in the macOS name field caused the panel to append it twice.
	date := time.Date(2026, 12, 11, 15, 30, 0, 0, time.UTC)
	for platform, want := range map[string]string{
		"darwin":  "Sotto-2026-12-11-1530",
		"windows": "Sotto-2026-12-11-1530.sotto-backup",
	} {
		if got := backupDialogFilename(date, platform); got != want {
			t.Errorf("%s suggested filename = %q, want %q", platform, got, want)
		}
	}
}

func TestRestoreBackupHotkeyDefault(t *testing.T) {
	// Importing Windows defaults on macOS used to replace Option shortcuts with Ctrl+Option.
	for _, tc := range []struct {
		source, target string
		keep           bool
	}{
		{"windows", "darwin", true}, {"darwin", "windows", true},
		{"windows", "windows", false}, {"darwin", "darwin", false},
	} {
		if keep := fullBackup(config.Default(), nil).DefaultRestore(tc.source, tc.target, 0).KeepHotkeys; keep != tc.keep {
			t.Errorf("%s to %s: keep shortcuts = %t", tc.source, tc.target, keep)
		}
	}
}

func TestRestoreBackupRequiresCredentialConfirmation(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "keep"
		if replace {
			name = "replace"
		}
		t.Run(name, func(t *testing.T) {
			// A credential added after the initial restore preview must still require confirmation.
			current := config.Default()
			next := config.Default()
			next.Translation.TargetLanguage = "ja"
			incoming := map[string]string{keys.OpenAIKey: "backup-openai", keys.DeeplKey: "backup-deepl"}
			keyring := &serviceTestKeyring{values: map[string]string{keys.OpenAIKey: "local-openai"}}
			dir := t.TempDir()
			a := &application{cfg: current, cfgPath: filepath.Join(dir, "settings.json"), keys: keyring, bubbles: bubble.NewManager(nil, bubble.Actions{})}

			_, err := a.commitSettingsBackup(t.Context(), fullBackup(next, incoming), backupChoices{scope: config.BackupAll})
			var conflict backupCredentialConflicts
			if !errors.As(err, &conflict) || !slices.Equal(conflict, []string{"openai"}) {
				t.Fatalf("expected an OpenAI conflict, got %v", err)
			}
			if len(keyring.writes) != 0 || a.settings().Translation.TargetLanguage != current.Translation.TargetLanguage {
				t.Fatal("restore mutated live settings or keys before confirmation")
			}
			if _, err := os.Stat(a.cfgPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("restore persisted settings before confirmation: %v", err)
			}

			if _, err := a.commitSettingsBackup(t.Context(), fullBackup(next, incoming), backupChoices{scope: config.BackupAll, replace: map[string]bool{"openai": replace}}); err != nil {
				t.Fatal(err)
			}
			want := "local-openai"
			if replace {
				want = "backup-openai"
			}
			if keyring.values[keys.OpenAIKey] != want || keyring.values[keys.DeeplKey] != "backup-deepl" {
				t.Fatal("restore ignored the decision or failed to fill an absent credential")
			}
			saved, err := config.Load(a.cfgPath)
			if err != nil || saved.Translation.TargetLanguage != "ja" || a.settings().Translation.TargetLanguage != "ja" {
				t.Fatalf("restore did not publish the committed settings: %v", err)
			}
			backup, err := a.previousBackup(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			data, err := backup.Decode("")
			original, credentials := data.Settings, data.Credentials
			if err != nil || original.Translation.TargetLanguage != current.Translation.TargetLanguage || len(credentials) != 0 {
				t.Fatalf("incorrect settings snapshot before restoring: %v", err)
			}
		})
	}
}

func TestRestoreBackupRollsBackCredentialsAndHotkeys(t *testing.T) {
	// A failed settings replacement must unwind keyring writes and new shortcut registrations.
	current := config.Default()
	keyring := &serviceTestKeyring{values: map[string]string{keys.OpenAIKey: "local-openai"}}
	backend := testShortcutRegistry{held: make(map[string]bool)}
	dir := t.TempDir()
	last := current
	last.Translation.TargetLanguage = "fr"
	recoveryPath := filepath.Join(dir, previousSettingsBackup)
	if err := config.SaveBackup(recoveryPath, last, config.BackupSelection{Sections: config.BackupAll}, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	blockedPath := filepath.Join(dir, "settings.json")
	if err := os.Mkdir(blockedPath, 0700); err != nil {
		t.Fatal(err)
	}
	a := &application{cfg: current, cfgPath: blockedPath, keys: keyring, bubbles: bubble.NewManager(nil, bubble.Actions{}), shortcutBackend: backend}
	if err := a.applyHotkeys(current.Hotkeys); err != nil {
		t.Fatal(err)
	}
	next := current
	next.Hotkeys.OcrText = "Ctrl+Shift+K"
	next.Hotkeys.Panel = ""
	choices := backupChoices{scope: config.BackupAll, replace: map[string]bool{"openai": true}}
	incoming := map[string]string{keys.OpenAIKey: "backup-openai", keys.DeeplKey: "backup-deepl"}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(next, incoming), choices); err == nil {
		t.Fatal("restore accepted an unwritable settings path")
	}
	recovery, err := config.OpenBackup(recoveryPath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := recovery.Decode("")
	settings := data.Settings
	if err != nil || settings.Translation.TargetLanguage != "fr" {
		t.Fatalf("failed restore replaced previous recovery point: %v", err)
	}
	if a.settings().Hotkeys != current.Hotkeys || !backend.held[current.Hotkeys.Panel] || backend.held[next.Hotkeys.OcrText] {
		t.Fatal("failed restore changed active shortcuts")
	}
	if keyring.values[keys.OpenAIKey] != "local-openai" || keyring.values[keys.DeeplKey] != "" {
		t.Fatal("failed restore did not restore original credentials")
	}
}

func TestRestoreBackupWithoutCredentialsDisablesChangedEndpoint(t *testing.T) {
	// A new endpoint without a key stays disabled until it can be configured.
	current := config.Default()
	a := &application{
		cfg: current, cfgPath: filepath.Join(t.TempDir(), "settings.json"),
		keys: &serviceTestKeyring{}, bubbles: bubble.NewManager(nil, bubble.Actions{}),
	}
	next := config.Default()
	next.Services.Find("openai").BaseURL = "https://new.example/v1"
	next.Services.Find("openai").Enabled = true
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(next, nil), backupChoices{scope: config.BackupAll}); err != nil {
		t.Fatal(err)
	}
	got := a.settings()
	if got.Services.Find("openai").BaseURL != next.Services.Find("openai").BaseURL || got.Services.IsEnabled("openai") {
		t.Fatal("restored endpoint must wait for the user to check credentials")
	}
}

func TestRestoreBackupPreservesDevicePreferences(t *testing.T) {
	// Restoring a shorter retention preference must not silently prune local translations.
	ctx := t.Context()
	dir := t.TempDir()
	now := time.Now().AddDate(0, 0, -45)
	store, err := history.Open(ctx, dir, history.Policy{Enabled: true}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	record := store.Begin(history.Key{Text: "old", SourceLang: "en", TargetLang: "ja"}, nil)
	if ok, err := store.Record(ctx, record, history.Task{Provider: "google"}, "古い", history.ResultText); err != nil || !ok {
		t.Fatalf("seed translation: %t, %v", ok, err)
	}
	record.Done()
	now = now.AddDate(0, 0, 45)
	current := config.Default()
	current.History.RetentionDays = 0
	a := &application{
		cfg: current, cfgPath: filepath.Join(dir, "settings.json"), history: store,
		keys: &unusedKeyring{t}, bubbles: bubble.NewManager(nil, bubble.Actions{}),
	}
	next := current
	next.History.RetentionDays = 30
	next.History.Enabled = false
	next.App.OpenAtLogin = true
	next.Translation.TargetLanguage = "ja"
	if _, err := a.commitSettingsBackup(ctx, fullBackup(next, nil), backupChoices{scope: config.BackupAll}); err != nil {
		t.Fatal(err)
	}
	if count, err := store.Count(ctx); err != nil || count != 1 {
		t.Fatalf("restore pruned history: count=%d, err=%v", count, err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []config.Settings{saved, a.settings()} {
		if got.History != current.History || got.App.OpenAtLogin != current.App.OpenAtLogin || got.Translation.TargetLanguage != "ja" {
			t.Fatal("restore changed device preferences or skipped translation preferences")
		}
	}
}

func TestRestoreDoesNotCombineCredentialGroups(t *testing.T) {
	// A saved key without a region must not inherit another account's region after replacement.
	cfg := config.Default()
	local := &serviceTestKeyring{values: map[string]string{keys.AzureKey: "local", keys.AzureRegion: "region"}}
	a := &application{keys: local, cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"), bubbles: bubble.NewManager(nil, bubble.Actions{})}
	incoming := map[string]string{keys.AzureKey: "replacement"}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(cfg, incoming), backupChoices{scope: config.BackupAll, replace: map[string]bool{"azure": false}}); err != nil {
		t.Fatal(err)
	}
	if local.values[keys.AzureKey] != "local" || local.values[keys.AzureRegion] != "region" {
		t.Fatal("keep split the local credential group")
	}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(cfg, incoming), backupChoices{scope: config.BackupAll, replace: map[string]bool{"azure": true}}); err != nil {
		t.Fatal(err)
	}
	if local.values[keys.AzureKey] != "replacement" || local.values[keys.AzureRegion] != "" {
		t.Fatal("replace mixed credentials from two accounts")
	}
}

func TestBackupHotkeyConflictWithInactiveBinding(t *testing.T) {
	// A shortcut that failed to register at startup still reserves its place in saved preferences.
	cfg := config.Default()
	a := &application{cfg: cfg, shortcutBackend: testShortcutRegistry{held: map[string]bool{}}}
	next := cfg
	next.Hotkeys.OcrText = cfg.Hotkeys.Panel
	if err := a.commitBackupHotkeys(&next, cfg.Hotkeys, func() error { t.Fatal("saved conflicting shortcut"); return nil }); err == nil {
		t.Fatal("accepted duplicate binding")
	}
}

func TestRestoreKeepLocalHotkeys(t *testing.T) {
	local, imported := config.Default(), config.Default()
	local.Hotkeys.Panel = ""
	imported.Translation.TargetLanguage = "ja"
	a := &application{cfg: local, cfgPath: filepath.Join(t.TempDir(), "settings.json"), bubbles: bubble.NewManager(nil, bubble.Actions{})}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(imported, nil), backupChoices{scope: config.BackupAll, keepHotkeys: true}); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || saved.Translation.TargetLanguage != "ja" || saved.Hotkeys != local.Hotkeys {
		t.Fatalf("restore changed local bindings: %+v (%v)", saved.Hotkeys, err)
	}
}

func TestSettingsOnlyBackupReusesLocalCredentials(t *testing.T) {
	// #156: an ordinary update should restore configured services without
	// requiring credentials in the file or modifying the system keyring.
	a, store := ocrApp(t)
	relay := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
	relay.BaseURL, relay.Model = "https://relay.example/v1", "new"
	a.cfg.Services = append(a.cfg.Services, relay)
	store.values[keys.OpenAIKeyFor(relay.ID)] = "local"
	store.values[keys.DeeplKey] = "local-deepl"
	saved := a.cfg.Clone()
	saved.Services = saved.Services.WithEnabled(relay.ID, "deepl").Reorder(relay.ID, "deepl")
	saved.Services.Find(relay.ID).Model = "original"
	saved.Appearance.Theme = config.ThemeDark
	path := filepath.Join(t.TempDir(), "update.sotto-backup")
	if err := config.SaveBackup(path, saved, config.BackupSelection{Sections: config.BackupAll}, nil, "", "test"); err != nil {
		t.Fatal(err)
	}
	file, err := config.OpenBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := file.Decode("")
	if err != nil || len(data.Credentials) != 0 {
		t.Fatal("expected settings only", err)
	}
	if _, err := a.restoreSettingsBackup(t.Context(), data, config.BackupSelection{Sections: config.BackupAll}); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load(a.cfgPath)
	if err != nil || !slices.Equal(got.Services.EnabledIDs(), []string{relay.ID, "deepl"}) || got.Services[0].Model != "original" || got.Appearance.Theme != config.ThemeDark || len(store.writes) != 0 {
		t.Fatal("settings-only restore lost preferences, services or local credentials", err)
	}
}

func TestRestoreKeepsEndpointWithLocalKey(t *testing.T) {
	// Restoring twice used to enable the new URL with the retained local key.
	for _, tc := range []struct {
		name     string
		incoming map[string]string
		replace  bool
	}{
		{"settings only", nil, false},
		{"keep local", map[string]string{keys.OpenAIKey: "imported"}, false},
		{"replace", map[string]string{keys.OpenAIKey: "imported"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, imported := config.Default(), config.Default()
			local.Services.Find("openai").Name = "local service"
			imported.Services.Find("openai").BaseURL = "https://relay.example/v1"
			imported.Translation.TargetLanguage = "ja"
			store := &serviceTestKeyring{values: map[string]string{keys.OpenAIKey: "local"}}
			a := &application{cfg: local, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: store, bubbles: bubble.NewManager(nil, bubble.Actions{})}
			choices := backupChoices{scope: config.BackupAll, replace: map[string]bool{"openai": tc.replace}}
			for _, enabled := range []bool{false, true, true} {
				imported.Services.Find("openai").Enabled = enabled
				msg, err := a.commitSettingsBackup(t.Context(), fullBackup(imported, tc.incoming), choices)
				if err != nil {
					t.Fatal(err)
				}
				saved, err := config.Load(a.cfgPath)
				if err != nil {
					t.Fatal(err)
				}
				want, key := local, "local"
				if tc.replace {
					want, key = imported, "imported"
				} else if !strings.Contains(msg, "补全") {
					t.Fatalf("missing endpoint notice: %s", msg)
				}
				if saved.Translation.TargetLanguage != "ja" || *saved.Services.Find("openai") != *want.Services.Find("openai") || store.values[keys.OpenAIKey] != key {
					t.Fatalf("wrong service or credentials after restore: %+v", saved.Services.Find("openai"))
				}
				a.cfg = saved
			}
		})
	}
}

func TestRestoreIsolatesUnpairedCustomKey(t *testing.T) {
	// Removing an instance from settings can leave its key in the system store.
	const id = "openai-work"
	key := keys.OpenAIKeyFor(id)
	store := &serviceTestKeyring{values: map[string]string{key: "local"}}
	a := &application{cfg: config.Default(), cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: store, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	imported := config.Default()
	imported.Services = append(imported.Services, config.NewOpenAICompatibleService(id))
	imported.Services.Find(id).BaseURL = "https://relay.example/v1"
	store.failRead = key
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(imported, nil), backupChoices{scope: config.BackupAll}); err == nil {
		t.Fatal("restored without verifying the existing key")
	}
	store.failRead = ""
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(imported, nil), backupChoices{scope: config.BackupAll}); err != nil {
		t.Fatal(err)
	}
	if a.settings().Services.Find(id) != nil || len(store.writes) > 0 {
		t.Fatal("an orphaned key was paired with an imported URL")
	}
	// A user may customize the isolated row before importing the original key.
	current := a.settings().Clone()
	alias := current.Services.OpenAICompatibleIDs()[0]
	current.Services.Find(alias).Name = "Edited locally"
	if err := a.saveSettings(current); err != nil {
		t.Fatal(err)
	}
	choices := backupChoices{scope: config.BackupServices, replace: map[string]bool{id: true}}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(imported, map[string]string{key: "new"}), choices); err != nil {
		t.Fatal(err)
	}
	if a.settings().Services.Find(alias) != nil || a.settings().Services.Find(id) == nil || store.values[key] != "new" {
		t.Fatal("replacement kept an obsolete copy or failed to restore its credential")
	}
}

func TestReplaceCustomServiceAddress(t *testing.T) {
	// Replacing a list used to keep both versions of a custom service.
	a, store := ocrApp(t)
	s := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
	s.BaseURL, s.Model, s.Enabled = "https://before.example/v1", "test", true
	a.cfg.Services = append(a.cfg.Services, s)
	oldKey := keys.OpenAIKeyFor(s.ID)
	store.values[oldKey] = "local"
	next := a.settings().Clone()
	next.Services.Find(s.ID).BaseURL = "https://after.example/v1"
	sel := config.BackupSelection{Sections: config.BackupServices}
	var isolated string
	for range 2 {
		if _, err := a.restoreSettingsBackup(t.Context(), fullBackup(next, nil), sel); err != nil {
			t.Fatal(err)
		}
		got := a.settings().Services
		ids := got.OpenAICompatibleIDs()
		if len(ids) != 1 || ids[0] == s.ID || got.IsEnabled(ids[0]) || got.Find(ids[0]).BaseURL != "https://after.example/v1" || store.values[oldKey] != "local" || len(store.writes) > 0 {
			t.Fatal("expected only the imported service, isolated from the old key")
		}
		if isolated != "" && isolated != ids[0] {
			t.Fatal("repeated restore created another service identity")
		}
		isolated = ids[0]
	}
}

func TestRestoreRejectsInvalidCredentialsBeforeMutation(t *testing.T) {
	// A decryptable backup can still contain a key for an unknown service.
	dir := t.TempDir()
	path := filepath.Join(dir, "invalid.sotto-backup")
	next := config.Default()
	next.Translation.TargetLanguage = "ja"
	err := config.SaveBackup(path, next, config.BackupSelection{Sections: config.BackupAll, Credentials: true}, map[string]string{"unknown-service-key": "synthetic"}, "password", "test")
	if err != nil {
		t.Fatal(err)
	}
	file, err := config.OpenBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	current := config.Default()
	a := &application{cfg: current, cfgPath: filepath.Join(dir, "settings.json"), keys: &unusedKeyring{t}}
	data, err := file.Decode("password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.restoreSettingsBackup(t.Context(), data, config.BackupSelection{Sections: config.BackupAll, Credentials: true}); err == nil {
		t.Fatal("accepted an unknown key")
	}
	if a.settings().Translation.TargetLanguage != current.Translation.TargetLanguage {
		t.Fatal("changed current preferences")
	}
	for _, name := range []string{a.cfgPath, filepath.Join(dir, previousSettingsBackup)} {
		if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected write to %s: %v", name, err)
		}
	}
}

func TestRestoreRequiresUsableRecoveryPoint(t *testing.T) {
	// A local prompt can load but fail restore validation. Never commit a rollback file we cannot read.
	dir := t.TempDir()
	previous := config.Default()
	previous.Services.Find("openai").Prompt = config.PromptSettings{Mode: config.Custom}
	store := &serviceTestKeyring{values: map[string]string{}}
	a := &application{cfg: previous, cfgPath: filepath.Join(dir, "settings.json"), keys: store}
	if err := config.Save(a.cfgPath, previous); err != nil {
		t.Fatal(err)
	}
	next := config.Default()
	next.Translation.TargetLanguage = "ja"
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(next, map[string]string{keys.OpenAIKey: "synthetic"}), backupChoices{scope: config.BackupAll}); !errors.Is(err, config.ErrEmptyCustomPrompt) {
		t.Fatalf("expected unusable snapshot rejection, got %v", err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || saved.Translation.TargetLanguage != previous.Translation.TargetLanguage || len(store.writes) != 0 {
		t.Fatalf("failed recovery snapshot changed settings or keys, err=%v", err)
	}
}

func TestRestoreLocalEndpointRespectsExecutionPolicy(t *testing.T) {
	// Keeping the local endpoint must not turn a disabled or manual import into an automatic request.
	for _, policy := range []struct{ enabled, manual, localManual bool }{
		{enabled: false},
		{enabled: true, manual: true},
		{enabled: true, localManual: true},
	} {
		local, imported := config.Default(), config.Default()
		before, next := local.Services.Find("openai"), imported.Services.Find("openai")
		before.BaseURL, before.Enabled = "https://relay.example/v1", true
		before.Manual = policy.localManual
		next.Enabled, next.Manual, next.HasAccount = policy.enabled, policy.manual, true
		store := &serviceTestKeyring{values: map[string]string{keys.OpenAIKey: "local"}}
		a := &application{cfg: local, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: store, bubbles: bubble.NewManager(nil, bubble.Actions{})}
		if _, err := a.commitSettingsBackup(t.Context(), fullBackup(imported, nil), backupChoices{scope: config.BackupAll}); err != nil {
			t.Fatal(err)
		}
		got := a.settings().Services.Find("openai")
		if got.BaseURL != before.BaseURL || got.Enabled != next.Enabled || got.RunsFor("") || len(store.writes) != 0 {
			t.Fatalf("restored endpoint or execution policy changed: %+v", got)
		}
	}
}

func TestPartialRestoreUndo(t *testing.T) {
	// A partial restore must leave unselected services alone while saving
	// a complete, credential-free snapshot, even on repeated imports.
	cfg := config.Default()
	cloud := config.NewOCRService(config.OCRBaidu)
	cfg.OCR = config.OCRSettings{Engine: cloud.ID, Services: []config.OCRService{cloud}}
	cfg.Services.Find("openai").Prompt = config.PromptSettings{Mode: config.Custom, Custom: "local"}
	a := &application{cfg: cfg, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: &unusedKeyring{t}, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	source := config.Default()
	source.Translation.Input.StripMarkdown = true
	source.Translation.Instructions = "unrelated"
	source.Services.Find("openai").BaseURL = "https://other.example/v1"
	data := config.BackupData{Settings: source, Sections: config.BackupAll, Credentials: map[string]string{keys.OpenAIKey: "fake"}}
	selection := config.BackupSelection{Sections: config.BackupPreferences}
	for range 2 {
		if _, err := a.restoreSettingsBackup(t.Context(), data, selection); err != nil {
			t.Fatal(err)
		}
	}
	got := a.settings()
	if !got.Translation.Input.StripMarkdown || got.OCR.Engine != cloud.ID || got.Translation.Instructions != "unrelated" || got.Services.Find("openai").Prompt.Mode != config.Custom {
		t.Fatal("changed unrelated settings")
	}
	f, err := a.previousBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	undo, err := f.Decode("")
	if err != nil || undo.Sections != config.BackupAll || undo.Settings.Translation.Input.StripMarkdown || undo.Settings.OCR.Engine != cloud.ID || undo.Settings.Services.Find("openai").Prompt.Custom != "local" || len(undo.Credentials) != 0 {
		t.Fatal("retry lost recovery point", err)
	}
	got.Appearance.Theme = config.ThemeDark
	got.Translation.Input.FlattenNewlines = true
	got.OCR.Engine = config.Default().OCR.Engine
	if err := a.saveSettings(got); err != nil {
		t.Fatal(err)
	}
	if _, err := a.restoreSettingsBackup(t.Context(), undo, selection); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load(a.cfgPath)
	if err != nil || saved.Appearance.Theme != cfg.Appearance.Theme || saved.Translation.Input.StripMarkdown || saved.Translation.Input.FlattenNewlines || saved.OCR.Engine != got.OCR.Engine {
		t.Fatal("snapshot did not replace only the selected preferences", err)
	}
}

func TestRestoreUnpairedServices(t *testing.T) {
	// #156: orphaned keys caused both the original import and undo to lose
	// custom servers. New identities must survive another restore and restart.
	cfg := config.Default()
	relay := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
	relay.BaseURL, relay.Name, relay.Model, relay.Enabled = "https://relay.example/v1", "Relay", "private", true
	cfg.Services = append(cfg.Services, relay)
	cfg.Services.Find("deepl").Enabled = true
	vision := config.NewOCRService(config.OCROpenAI)
	vision.Model = "vision"
	cfg.OCR = config.OCRSettings{Engine: vision.ID, Services: []config.OCRService{vision}}
	store := &serviceTestKeyring{values: map[string]string{keys.OpenAIKeyFor(relay.ID): "old", keys.ForOCR(vision)[0]: "old"}}
	a := &application{cfg: config.Default(), cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: store, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	var translationID, ocrID string
	for i := range 2 {
		if _, err := a.commitSettingsBackup(t.Context(), fullBackup(cfg, nil), backupChoices{scope: config.BackupKeyGroups}); err != nil {
			t.Fatal(err)
		}
		saved, err := config.Load(a.cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		ids := saved.Services.OpenAICompatibleIDs()
		if len(ids) != 1 || len(saved.OCR.Services) != 1 || saved.OCR.Engine != config.Default().OCR.Engine {
			t.Fatal("lost or duplicated restored services")
		}
		item := saved.Services.Find(ids[0])
		ocrItem := saved.OCR.Services[0]
		if i == 0 {
			translationID, ocrID = item.ID, ocrItem.ID
		}
		if item.ID != translationID || item.ID == relay.ID || item.Enabled || item.BaseURL != relay.BaseURL || item.Model != relay.Model || ocrItem.ID != ocrID || ocrItem.ID == vision.ID || ocrItem.Model != vision.Model {
			t.Fatal("unsafe or unstable service identity")
		}
		if saved.Services.IsEnabled("deepl") || !saved.Services.Find("deepl").HasAccount || len(store.writes) > 0 {
			t.Fatal("missing credentials did not stay pending")
		}
		a.cfg = saved
		if msg := (ConfigSvc{a}).TestService(t.Context(), item.ID); msg != translate.UserMessage(translate.ErrNotConfigured) {
			t.Fatalf("unexpected key on probe: %s", msg)
		}
		if _, err := a.ocrCredentials(t.Context(), settings.OCREdit{Service: ocrItem}); err == nil {
			t.Fatal("restored OCR inherited an unpaired key")
		}
	}
	// Importing the same settings with their keys must not keep the
	// temporary, unconfigured copies alongside the restored accounts.
	incoming := map[string]string{keys.OpenAIKeyFor(relay.ID): "translation", keys.ForOCR(vision)[0]: "vision"}
	choices := backupChoices{scope: config.BackupKeyGroups, replace: map[string]bool{relay.ID: true, vision.ID: true}}
	if _, err := a.commitSettingsBackup(t.Context(), fullBackup(cfg, incoming), choices); err != nil {
		t.Fatal(err)
	}
	saved := a.settings()
	if len(saved.Services.OpenAICompatibleIDs()) != 1 || !saved.Services.IsEnabled(relay.ID) || len(saved.OCR.Services) != 1 || saved.OCR.Engine != vision.ID {
		t.Fatal("credentialed import duplicated pending services")
	}
}

func TestRestoreCredentialScope(t *testing.T) {
	// An encrypted file can contain both accounts; only explicitly selected
	// groups may be read from or written to this device.
	cfg := config.Default()
	service := config.NewOCRService(config.OCRBaidu)
	cfg.OCR.Services = []config.OCRService{service}
	key := keys.ForOCR(service)[0]
	store := &serviceTestKeyring{values: map[string]string{keys.DeeplKey: "same"}, failRead: key}
	a := &application{cfg: config.Default(), cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: store, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	data := config.BackupData{Sections: config.BackupAll, Settings: cfg, Credentials: map[string]string{keys.DeeplKey: "same", keys.OpenAIKey: "new", key: "ocr"}}
	choice := config.BackupSelection{Sections: config.BackupServices, Credentials: true}
	if _, err := a.restoreSettingsBackup(t.Context(), data, choice); err != nil {
		t.Fatal(err)
	}
	if store.values[keys.OpenAIKey] != "new" || store.values[key] != "" || len(store.writes) != 1 {
		t.Fatal("wrong credential write or false conflict")
	}
	choice.Sections = config.BackupPreferences
	if _, err := a.restoreSettingsBackup(t.Context(), data, choice); err == nil {
		t.Fatal("credential selection escaped its parent")
	}
}

func TestRestoreChatDestination(t *testing.T) {
	// A trailing slash in a proxy query is part of the destination, unlike
	// the single slash removed before appending /chat/completions.
	local := config.Default().Services
	old := local.Find("openai")
	old.BaseURL = "https://relay.example/v1"
	next := *old
	next.BaseURL += "/"
	if endpointChanged(local, next) {
		t.Fatal("identical request URLs split a service")
	}
	for _, suffix := range []string{"//", "%2F", "?route=/"} {
		next.BaseURL = old.BaseURL + suffix
		if !endpointChanged(local, next) {
			t.Fatal("different proxy path reused a credential")
		}
	}
	old.BaseURL += "?route=work"
	next.BaseURL = old.BaseURL + "/"
	if !endpointChanged(local, next) {
		t.Fatal("query suffix was trimmed")
	}
}

func TestRestoreServiceListAndUndo(t *testing.T) {
	// Replacing both lists must drop local-only rows. A repeated import
	// must still leave the original lists in the automatic snapshot.
	local, imported := config.Default(), config.Default()
	local.Services.Find("openai").BaseURL = "https://local.example/v1"
	custom := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
	custom.BaseURL, custom.Model = "https://custom.example/v1", "custom"
	local.Services = append(local.Services, custom)
	local.OCR.Services = []config.OCRService{config.NewOCRService(config.OCRBaidu)}
	other := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
	other.BaseURL, other.Model = "https://other.example/v1", "other"
	imported.Services = append(imported.Services, other)
	imported.OCR.Services = []config.OCRService{config.NewOCRService(config.OCRTencent)}
	store := &serviceTestKeyring{values: map[string]string{keys.OpenAIKey: "local"}}
	a := &application{cfg: local, cfgPath: filepath.Join(t.TempDir(), "settings.json"), keys: store, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	data := config.BackupData{Settings: imported, Sections: config.BackupKeyGroups}
	selection := config.BackupSelection{Sections: data.Sections}
	for range 2 {
		if _, err := a.restoreSettingsBackup(t.Context(), data, selection); err != nil {
			t.Fatal(err)
		}
	}
	got := a.settings()
	if !slices.Equal(got.Services.OpenAICompatibleIDs(), []string{other.ID}) || !slices.Equal(got.OCR.Services, imported.OCR.Services) {
		t.Fatal("replacement lost or duplicated services")
	}
	file, err := a.previousBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	undo, err := file.Decode("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.restoreSettingsBackup(t.Context(), undo, selection); err != nil {
		t.Fatal(err)
	}
	got = a.settings()
	if !slices.Equal(got.Services.OpenAICompatibleIDs(), []string{custom.ID}) || !slices.Equal(got.OCR.Services, local.OCR.Services) {
		t.Fatal("undo retained imported services")
	}
	if _, err := a.restoreSettingsBackup(t.Context(), data, selection); err != nil {
		t.Fatal(err)
	}
	got = a.settings()
	if !slices.Equal(got.Services.OpenAICompatibleIDs(), []string{other.ID}) || !slices.Equal(got.OCR.Services, imported.OCR.Services) || len(store.writes) != 0 {
		t.Fatal("replacement retained local-only services or overwrote keys")
	}
}

func TestRestoreOmittedFields(t *testing.T) {
	// A missing OCR list must not read or remove local accounts.
	// A later explicit empty list must still remove them.
	dir := t.TempDir()
	importFile := func(raw string) config.BackupData {
		t.Helper()
		path := filepath.Join(dir, "sparse.sotto-backup")
		file := `{"format":"sotto-settings","version":2,"platform":"windows","settings":` + raw + `}`
		if err := os.WriteFile(path, []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
		f, err := config.OpenBackup(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := f.Decode("")
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	local := config.Default()
	local.Translation.Input = config.InputSettings{FlattenNewlines: true, StripMarkdown: true}
	local.Translation.TargetLanguage = "ja"
	local.OCR.Services = []config.OCRService{config.NewOCRService(config.OCRBaidu)}
	a := &application{cfg: local, cfgPath: filepath.Join(dir, "settings.json"), keys: &unusedKeyring{t}, bubbles: bubble.NewManager(nil, bubble.Actions{})}
	data := importFile(`{"schemaVersion":2,"ocr":{"engine":"vision"},"translation":{"input":{"stripMarkdown":false}}}`)
	if _, err := a.restoreSettingsBackup(t.Context(), data, config.BackupSelection{Sections: data.Sections}); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load(a.cfgPath)
	if err != nil || !slices.Equal(got.OCR.Services, local.OCR.Services) || got.Translation.Input.StripMarkdown || !got.Translation.Input.FlattenNewlines || got.Translation.TargetLanguage != "ja" {
		t.Fatalf("restore changed omitted settings: %v", err)
	}
	// A list-only restore used to keep an unusable engine selected.
	service := local.OCR.Services[0]
	raw, err := json.Marshal(service)
	if err != nil {
		t.Fatal(err)
	}
	data = importFile(`{"schemaVersion":2,"ocr":{"services":[` + string(raw) + `]}}`)
	for _, complete := range []bool{false, true} {
		app, store := ocrApp(t)
		app.cfg.OCR = config.OCRSettings{Engine: service.ID, Services: local.OCR.Services}
		want := config.Default().OCR.Engine
		if complete {
			want = service.ID
			for _, name := range keys.ForOCR(service) {
				store.values[name] = "saved"
			}
		}
		if _, err := app.restoreSettingsBackup(t.Context(), data, config.BackupSelection{Sections: config.BackupOCR}); err != nil {
			t.Fatal(err)
		}
		if got := app.settings().OCR; got.Engine != want || !slices.Equal(got.Services, local.OCR.Services) {
			t.Fatalf("complete=%v, restored %+v", complete, got)
		}
	}
	data = importFile(`{"schemaVersion":2,"ocr":{"services":[]}}`)
	if _, err := a.restoreSettingsBackup(t.Context(), data, config.BackupSelection{Sections: data.Sections}); err != nil {
		t.Fatal(err)
	}
	if len(a.settings().OCR.Services) != 0 {
		t.Fatal("ignored explicit empty list")
	}
}

func TestRestoreIncompleteCredentials(t *testing.T) {
	// A partial account must not erase its local partner field, even if
	// replacement was approved for another account in the same backup.
	a, store := ocrApp(t)
	cloud := config.NewOCRService(config.OCRBaidu)
	ocr := keys.ForOCR(cloud)
	a.cfg.OCR.Services = []config.OCRService{cloud}
	a.cfg.Services.Find("baidu").Enabled = true
	store.values = map[string]string{keys.BaiduAppID: "id", keys.BaiduKey: "secret", ocr[0]: "ocr-secret", ocr[1]: "ocr-id"}
	next := a.cfg.Clone()
	next.OCR.Engine = cloud.ID
	data := fullBackup(next, map[string]string{keys.BaiduKey: "different", ocr[1]: "new-id", keys.DeeplKey: "complete"})
	sel := config.BackupSelection{Sections: config.BackupKeyGroups}
	if msg, err := a.restoreSettingsBackup(t.Context(), data, sel); err != nil || msg == "" || len(store.writes) != 0 {
		t.Fatalf("deselected credentials caused a conflict or write: %q %v", msg, err)
	}
	sel.Credentials = true
	msg, err := a.restoreSettingsBackup(t.Context(), data, sel)
	if err != nil || !strings.Contains(msg, "凭证不完整") || !slices.Equal(store.writes, []string{"complete"}) {
		t.Fatalf("partial backup interrupted restore or replaced local credentials: %q %v", msg, err)
	}
	if !a.settings().Services.IsEnabled("baidu") || a.settings().OCR.Engine != cloud.ID {
		t.Fatal("incomplete credentials deactivated working accounts")
	}
}

func TestBackupConflictAddresses(t *testing.T) {
	// Two gateways can share a service name and host but route by path.
	local, incoming := config.Default(), config.Default()
	local.Services.Find("openai").BaseURL = "https://user:secret@relay.example/old?token=secret"
	incoming.Services.Find("openai").BaseURL = "https://relay.example/new#secret"
	detail := backupConflictPrompt(local, incoming, []string{"openai"})
	if !strings.Contains(detail, "https://relay.example/old") || !strings.Contains(detail, "https://relay.example/new") || strings.Contains(detail, "secret") || strings.Contains(detail, "user:") {
		t.Fatalf("misleading or sensitive address in prompt: %q", detail)
	}
	s := config.NewOCRService(config.OCROpenAI)
	s.BaseURL = "https://local.example/v1"
	local.OCR.Services = []config.OCRService{s}
	s.BaseURL = "https://backup.example/v1"
	incoming.OCR.Services = []config.OCRService{s}
	detail = backupConflictPrompt(local, incoming, []string{"openai", s.ID})
	if !strings.Contains(detail, "https://relay.example/new") || !strings.Contains(detail, "local.example") || !strings.Contains(detail, "backup.example") {
		t.Fatalf("missing OCR destinations: %q", detail)
	}
}

func TestBackupReplaceUnusedTemplate(t *testing.T) {
	// Fresh installs export the built-in template even when OpenAI was never set up.
	a, store := ocrApp(t)
	old := a.cfg.Services.Find("openai")
	old.BaseURL, old.Enabled = "https://work.example/v1", true
	store.values[keys.OpenAIKey] = "local"
	sel := config.BackupSelection{Sections: config.BackupServices}
	if _, err := a.restoreSettingsBackup(t.Context(), fullBackup(config.Default(), nil), sel); err != nil {
		t.Fatal(err)
	}
	if got := a.settings().Services.Find("openai"); got.Enabled || got.BaseURL != old.BaseURL || store.values[keys.OpenAIKey] != "local" {
		t.Fatal("unused template activated or redirected a local key")
	}
}

func TestBackupSameCredentialAfterReinstall(t *testing.T) {
	// Reinstalling can remove the settings but leave identical keyring entries.
	a, store := ocrApp(t)
	cfg := config.Default()
	s := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
	s.BaseURL, s.Model, s.Enabled = "https://custom.example/v1", "model", true
	cfg.Services = append(cfg.Services, s)
	v := config.NewOCRService(config.OCROpenAI)
	v.Model = "vision"
	cfg.OCR = config.OCRSettings{Engine: v.ID, Services: []config.OCRService{v}}
	incoming := map[string]string{keys.OpenAIKeyFor(s.ID): "same", keys.ForOCR(v)[0]: "same-vision"}
	for name, value := range incoming {
		store.values[name] = value
	}
	sel := config.BackupSelection{Sections: config.BackupKeyGroups, Credentials: true}
	if msg, err := a.restoreSettingsBackup(t.Context(), fullBackup(cfg, incoming), sel); err != nil || msg == "" {
		t.Fatalf("unexpected conflict: %v", err)
	}
	if !a.settings().Services.IsEnabled(s.ID) || a.settings().OCR.Engine != v.ID || len(store.writes) != 0 {
		t.Fatal("identical account required a repair or credential write")
	}
}

func TestSnapshotDoesNotReattachDetachedKeys(t *testing.T) {
	// An automatic snapshot is a normal unencrypted file. Its addresses can be edited.
	a, store := ocrApp(t)
	s := config.NewOpenAICompatibleService(config.NewOpenAICompatibleID())
	s.BaseURL, s.Model, s.Enabled = "https://work.example/v1", "model", true
	a.cfg.Services = append(a.cfg.Services, s)
	v := config.NewOCRService(config.OCROpenAI)
	v.Model = "vision"
	a.cfg.OCR = config.OCRSettings{Engine: v.ID, Services: []config.OCRService{v}}
	store.values[keys.OpenAIKeyFor(s.ID)] = "local-secret"
	store.values[keys.ForOCR(v)[0]] = "vision-secret"
	sel := config.BackupSelection{Sections: config.BackupKeyGroups}
	if _, err := a.restoreSettingsBackup(t.Context(), fullBackup(config.Default(), nil), sel); err != nil {
		t.Fatal(err)
	}
	file, err := a.previousBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data, err := file.Decode("")
	if err != nil || len(data.Credentials) > 0 {
		t.Fatal("unsafe recovery point", err)
	}
	if _, err := a.restoreSettingsBackup(t.Context(), data, sel); err != nil {
		t.Fatal(err)
	}
	got := a.settings()
	ids := got.Services.OpenAICompatibleIDs()
	if len(ids) != 1 || ids[0] == s.ID || got.Services.Find(ids[0]).BaseURL != s.BaseURL || got.Services.IsEnabled(ids[0]) ||
		len(got.OCR.Services) != 1 || got.OCR.Services[0].ID == v.ID || got.OCR.Services[0].Model != v.Model || got.OCR.Engine != config.Default().OCR.Engine || len(store.writes) != 0 {
		t.Fatal("lost configuration or reused a key with an unverified destination")
	}
}

func TestBackupSnapshotRestoresOCRList(t *testing.T) {
	// An engine change must save the whole list and recheck credentials on restore.
	a, store := ocrApp(t)
	original := config.NewOCRService(config.OCRBaidu)
	for _, name := range keys.ForOCR(original) {
		store.values[name] = "saved"
	}
	a.cfg.OCR = config.OCRSettings{Engine: original.ID, Services: []config.OCRService{original}}
	next := a.cfg.Clone()
	next.OCR.Engine = config.Default().OCR.Engine
	sel := config.BackupSelection{Sections: config.BackupOCR}
	if _, err := a.restoreSettingsBackup(t.Context(), fullBackup(next, nil), sel); err != nil {
		t.Fatal(err)
	}
	extra := config.NewOCRService(config.OCRTencent)
	if err := a.saveOCR(settings.OCREdit{Service: extra, Access: "id", Secret: "secret"}); err != nil {
		t.Fatal(err)
	}
	file, err := a.previousBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data, err := file.Decode("")
	if err != nil || !data.HasOCRServices() || data.Sections != config.BackupAll {
		t.Fatalf("missing recovery snapshot: %v", err)
	}
	delete(store.values, keys.ForOCR(original)[0])
	if _, err := a.restoreSettingsBackup(t.Context(), data, sel); err != nil || a.settings().OCR.Engine != config.Default().OCR.Engine {
		t.Fatal("selected an engine missing credentials", err)
	}
	store.values[keys.ForOCR(original)[0]] = "saved"
	if _, err := a.restoreSettingsBackup(t.Context(), data, sel); err != nil {
		t.Fatal(err)
	}
	if got := a.settings().OCR; got.Engine != original.ID || !slices.Equal(got.Services, []config.OCRService{original}) {
		t.Fatal("snapshot did not restore the original OCR list and engine")
	}
}

func TestBackupCredentialFeedback(t *testing.T) {
	// One saved field previously made an entire feature look fully backed up.
	a, store := ocrApp(t)
	cfg := config.Default()
	cfg.Services.Find("baidu").Enabled, cfg.Services.Find("deepl").HasAccount = true, true
	cfg.Services.Find("azure").Enabled = true
	vision := config.NewOCRService(config.OCROpenAI)
	vision.BaseURL, vision.Model = "http://localhost:9800/v1", "vision"
	cfg.OCR.Services = []config.OCRService{vision, config.NewOCRService(config.OCRBaidu)}
	credentials := map[string]string{keys.BaiduAppID: "id", keys.AzureKey: "global"}
	if n := countIncompleteAccounts(cfg, config.BackupKeyGroups, credentials); n != 3 {
		t.Fatalf("got %d incomplete services", n)
	}
	store.failRead = keys.DeeplKey
	data := fullBackup(cfg, map[string]string{"unknown-key": "unused"})
	_, err := a.restoreSettingsBackup(t.Context(), data, config.BackupSelection{Sections: config.BackupServices})
	if err == nil || !strings.Contains(err.Error(), "DeepL") || !strings.Contains(err.Error(), "翻译服务") {
		t.Fatalf("missing affected account: %v", err)
	}
	data.Settings.Appearance.Theme = config.ThemeDark
	if _, err := a.restoreSettingsBackup(t.Context(), data, config.BackupSelection{Sections: config.BackupPreferences}); err != nil || a.settings().Appearance.Theme != config.ThemeDark {
		t.Fatalf("unselected credentials blocked restore: %v", err)
	}
}

func TestBackupEncryptionChoice(t *testing.T) {
	// An empty keyring must not silently turn an encrypted export into plaintext.
	a, store := ocrApp(t)
	path := filepath.Join(t.TempDir(), "settings.sotto-backup")
	selection := config.BackupSelection{Sections: config.BackupServices}
	if _, err := a.saveSettingsBackup(t.Context(), path, selection, ""); err != nil {
		t.Fatal(err)
	}
	selection.Credentials = true
	clear(store.values)
	if _, err := a.saveSettingsBackup(t.Context(), path, selection, "password"); err != nil {
		t.Fatal(err)
	}
	file, err := config.OpenBackup(path)
	if err != nil || !file.Encrypted() {
		t.Fatalf("unexpected plaintext: %v", err)
	}
	data, err := file.Decode("password")
	if err != nil || len(data.Credentials) != 0 {
		t.Fatalf("expected settings only: %v", err)
	}
	store.values[keys.DeeplKey] = "fixture"
	if _, err := a.saveSettingsBackup(t.Context(), path, selection, "password"); err != nil {
		t.Fatal(err)
	}
	file, err = config.OpenBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err = file.Decode("password")
	if err != nil || data.Credentials[keys.DeeplKey] != "fixture" || len(store.writes) != 0 {
		t.Fatalf("export must read credentials without writing to the keyring: %v", err)
	}
}
