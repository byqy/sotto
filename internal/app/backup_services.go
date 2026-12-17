package app

import (
	"slices"

	"sotto/internal/config"
	"sotto/internal/keys"
	"sotto/internal/translate"
	"sotto/internal/ui/shared"
	"sotto/internal/usermessage"
)

// Resolve each account as a unit. Credential parts from different snapshots
// must never be combined, even if one part is optional.
type restoreCredentials struct {
	original keys.Snapshot
	writes   map[string]string
	aliases  map[string]string
}

func (r restoreCredentials) get(name string) string {
	if value, ok := r.writes[name]; ok {
		return value
	}
	if r.original == nil {
		return ""
	}
	return r.original.Get(name)
}

func (a *application) backupCredentials(previous config.Settings, data config.BackupData, choices backupChoices) (restoreCredentials, error) {
	type account struct {
		id    string
		keys  []string
		moved bool
	}
	cfg, incoming := data.Settings, data.Credentials
	r := restoreCredentials{writes: make(map[string]string), aliases: make(map[string]string)}
	var accounts []account
	var names []string
	include := func(id string, group []string, moved, configured bool) {
		if slices.ContainsFunc(group, func(k string) bool { return incoming[k] != "" }) {
			accounts = append(accounts, account{id, group, moved})
		} else if !configured && !moved {
			return
		}
		names = append(names, group...)
	}
	if choices.scope.Has(config.BackupServices) {
		for _, s := range cfg.Services {
			include(s.ID, keys.ForServices(s.ID), endpointChanged(previous.Services, s), !s.Unconfigured())
		}
		for _, old := range previous.Services {
			if old.RestoredFrom == "" || !config.IsOpenAICompatibleID(old.ID) || cfg.Services.Find(old.ID) != nil {
				continue
			}
			if source := cfg.Services.OpenAIOptionsFor(old.RestoredFrom); source != nil && sameChatEndpoint(old, *source) {
				r.aliases[source.ID] = old.ID
				names = append(names, keys.OpenAIKeyFor(old.ID))
			}
		}
	}
	if choices.scope.Has(config.BackupOCR) && data.HasOCRServices() {
		for _, s := range cfg.OCR.Services {
			old, _ := previous.OCR.Find(s.ID)
			include(s.ID, keys.ForOCR(s), s.Provider == config.OCROpenAI && !old.SameEndpoint(s), true)
		}
		for _, old := range previous.OCR.Services {
			if _, present := cfg.OCR.Find(old.ID); present || old.RestoredFrom == "" || old.Provider != config.OCROpenAI {
				continue
			}
			if source, ok := cfg.OCR.Find(old.RestoredFrom); ok && old.SameEndpoint(source) {
				r.aliases[source.ID] = old.ID
				names = append(names, keys.ForOCR(old)...)
			}
		}
	}
	if len(names) == 0 {
		return r, nil
	}
	r.original = a.keys.Snapshot(names)
	if err := r.original.Err(); err != nil {
		return r, usermessage.Explain(err, "无法读取本机凭证，请稍后重试")
	}
	var conflicts backupCredentialConflicts
	for _, account := range accounts {
		stored, same := false, !account.moved
		for _, name := range account.keys {
			value := r.original.Get(name)
			stored = stored || value != ""
			same = same && value == incoming[name]
		}
		if same {
			continue
		}
		if stored {
			overwrite, decided := choices.replace[account.id]
			if !decided {
				conflicts = append(conflicts, account.id)
			}
			if !overwrite {
				continue
			}
		}
		for _, name := range account.keys {
			r.writes[name] = incoming[name]
		}
	}
	if len(conflicts) != 0 {
		return r, conflicts
	}
	return r, nil
}

// A key can outlive its server settings. A disabled service with the old
// ID could still use that key in a probe. Give the imported server its own
// identity and reuse it only for the same source and destination.
func restoreServices(local config.ServiceSettings, cfg config.Settings, creds restoreCredentials, replace bool) (config.ServiceSettings, []string) {
	var result config.ServiceSettings
	var pending []string
	for _, s := range cfg.Services {
		old := local.Find(s.ID)
		group := keys.ForServices(s.ID)
		key := keys.OpenAIKeyFor(s.ID)
		changed := endpointChanged(local, s)
		protected := changed && creds.writes[key] == "" && creds.get(key) != ""
		// Built-in templates are serialized even when the account was never added.
		if s.Unconfigured() && len(group) > 0 {
			if !slices.ContainsFunc(group, func(k string) bool { return creds.writes[k] != "" }) {
				if old != nil && (protected || !replace) {
					s = *old
					if changed {
						s.Enabled = false
					}
				}
				result = append(result, s)
				continue
			}
			s.HasAccount = true
		}
		if protected {
			if old != nil {
				retained := *old
				retained.Enabled = old.Enabled && s.Enabled
				retained.Manual = old.Manual || s.Manual
				result = append(result, retained)
			}
			s.RestoredFrom, s.ID = s.ID, creds.aliases[s.ID]
			if prev := local.Find(s.ID); prev != nil {
				s.Enabled = s.Enabled && prev.Enabled
				s.Manual = s.Manual || prev.Manual
			} else {
				s.ID = config.NewOpenAICompatibleID()
				s.Enabled = false
			}
		}
		for _, k := range keys.ForServices(s.ID) {
			if creds.get(k) == "" && (config.IsOpenAICompatibleID(s.ID) || translate.RequiresCredential(cfg, s.ID, k)) {
				s.Enabled = false
				s.HasAccount = true
				pending = append(pending, shared.ServiceDisplayName(config.ServiceSettings{s}, s.ID))
				break
			}
		}
		result = append(result, s)
	}
	if !replace {
		for _, old := range local {
			if result.Find(old.ID) != nil {
				continue
			}
			// After a later credentialed restore, discard only an unchanged,
			// still-keyless placeholder. Keep edited or repaired accounts.
			if creds.aliases[old.RestoredFrom] == old.ID && creds.get(keys.OpenAIKeyFor(old.ID)) == "" {
				src := *cfg.Services.Find(old.RestoredFrom)
				src.ID, src.RestoredFrom, src.Enabled, src.HasAccount = old.ID, old.RestoredFrom, false, true
				if src == old {
					continue
				}
			}
			result = append(result, old)
		}
	}
	return result, pending
}

func restoreOCR(local config.OCRSettings, data config.BackupData, creds restoreCredentials, replace bool) (config.OCRSettings, []string) {
	imported := data.Settings.OCR
	result := config.OCRSettings{Engine: imported.Engine}
	var pending []string
	for _, s := range imported.Services {
		selected := s.ID == imported.Engine
		old, exists := local.Find(s.ID)
		if s.Provider == config.OCROpenAI && !old.SameEndpoint(s) {
			key := keys.ForOCR(s)[0]
			if creds.writes[key] == "" && creds.get(key) != "" {
				if exists {
					result.Services = append(result.Services, old)
				}
				s.RestoredFrom, s.ID = s.ID, creds.aliases[s.ID]
				if s.ID == "" {
					s.ID = config.NewOCRService(config.OCROpenAI).ID
				}
			}
		}
		missing := !s.LocalEndpoint() && slices.ContainsFunc(keys.ForOCR(s), func(k string) bool { return creds.get(k) == "" })
		if missing {
			pending = append(pending, "文字识别 · "+s.DisplayName())
		}
		// Follow the imported endpoint even if an unrelated local key forced a new ID.
		if selected {
			result.Engine = s.ID
			if missing || s.Validate() != nil {
				result.Engine = config.Default().OCR.Engine
			}
		}
		result.Services = append(result.Services, s)
	}
	if !replace {
		for _, old := range local.Services {
			if _, ok := result.Find(old.ID); ok {
				continue
			}
			if creds.aliases[old.RestoredFrom] == old.ID && creds.get(keys.ForOCR(old)[0]) == "" {
				src, _ := imported.Find(old.RestoredFrom)
				src.ID, src.RestoredFrom = old.ID, old.RestoredFrom
				if src == old {
					continue
				}
			}
			result.Services = append(result.Services, old)
		}
	}
	// A list-only backup cannot switch the current engine to another server.
	if !data.HasOCREngine() {
		result.Engine = local.Engine
		if old, online := local.Find(local.Engine); online {
			if current, ok := result.Find(old.ID); !ok || !old.SameEndpoint(current) {
				result.Engine = config.Default().OCR.Engine
			}
		}
	}
	return result, pending
}
