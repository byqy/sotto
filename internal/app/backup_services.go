package app

import (
	"fmt"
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
	original   keys.Snapshot
	writes     map[string]string
	aliases    map[string]string
	paired     map[string]bool // indexed by the first credential name of each account
	incomplete []string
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
		id   string
		keys []string
	}
	cfg, incoming := data.Settings, data.Credentials
	r := restoreCredentials{
		writes:  make(map[string]string),
		aliases: make(map[string]string),
		paired:  make(map[string]bool),
	}
	var accounts []account
	var names []string
	include := func(id string, group []string, needLocal bool) {
		if slices.ContainsFunc(group, func(k string) bool { return incoming[k] != "" }) {
			accounts = append(accounts, account{id, group})
		} else if !needLocal {
			return
		}
		names = append(names, group...)
	}
	if choices.scope.Has(config.BackupServices) {
		for _, s := range cfg.Services {
			include(s.ID, keys.ForServices(s.ID), !s.Unconfigured() || (choices.replaceServices && endpointChanged(previous.Services, s)))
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
			include(s.ID, keys.ForOCR(s), true)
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
	lists := choices.scope
	if !data.HasOCRServices() {
		lists &^= config.BackupOCR
	}
	if detached := detachedKeys(previous, cfg, lists, choices.replaceServices); len(detached) > 0 {
		names = append(names, detached...)
		names = append(names, bindingEntries(len(detached))...)
		slices.Sort(names)
		names = slices.Compact(names)
	}
	if len(names) == 0 {
		return r, nil
	}
	r.original = a.keys.Snapshot(names)
	if err := r.original.Err(); err != nil {
		return r, backupReadError(cfg, previous, r.original, err)
	}
	a.verifyUndoBindings(data, previous, lists, r)
	var conflicts backupCredentialConflicts
	for _, account := range accounts {
		stored, same := false, true
		for _, name := range account.keys {
			value := r.original.Get(name)
			stored = stored || value != ""
			same = same && value == incoming[name]
		}
		if same {
			// The user supplied this exact account for the imported endpoint.
			// No keyring mutation or overwrite confirmation is needed.
			r.paired[account.keys[0]] = true
			continue
		}
		if stored {
			// Replacing a credential group clears omitted fields. Only optional
			// fields (e.g. Azure region) may be dropped from an existing account.
			ocr, online := cfg.OCR.Find(account.id)
			get := func(name string) string { return incoming[name] }
			if (online && missingOCRCredentials(ocr, get)) || (!online && missingTranslationCredentials(cfg, account.id, account.keys, get)) {
				label := shared.ServiceDisplayName(cfg.Services, account.id)
				if online {
					label = "文字识别 · " + ocr.DisplayName()
				}
				r.incomplete = append(r.incomplete, label)
				continue
			}
			overwrite, decided := choices.replace[account.id]
			if !decided {
				conflicts = append(conflicts, account.id)
			}
			if !overwrite {
				continue
			}
		}
		r.paired[account.keys[0]] = true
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
		protected := changed && !creds.paired[key] && creds.get(key) != ""
		// Built-in templates are serialized even when the account was never added.
		if s.Unconfigured() && len(group) > 0 {
			if !creds.paired[group[0]] {
				if old != nil && (protected || !replace) {
					s = *old
					if replace && changed {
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
			group = keys.ForServices(s.ID)
		}
		if missingTranslationCredentials(cfg, s.ID, group, creds.get) {
			s.Enabled = false
			s.HasAccount = true
			pending = append(pending, shared.ServiceDisplayName(config.ServiceSettings{s}, s.ID))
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
	if !data.HasOCREngine() {
		result.Engine = local.Engine
	}
	var pending []string
	for _, s := range imported.Services {
		selected := data.HasOCREngine() && s.ID == imported.Engine
		old, exists := local.Find(s.ID)
		if s.Provider == config.OCROpenAI && !old.SameEndpoint(s) {
			key := keys.ForOCR(s)[0]
			if !creds.paired[key] && creds.get(key) != "" {
				if exists {
					result.Services = append(result.Services, old)
				}
				s.RestoredFrom, s.ID = s.ID, creds.aliases[s.ID]
				if s.ID == "" {
					s.ID = config.NewOCRService(config.OCROpenAI).ID
				}
			}
		}
		missing := missingOCRCredentials(s, creds.get)
		if missing {
			pending = append(pending, "文字识别 · "+s.DisplayName())
		}
		// Follow the imported endpoint even if an unrelated local key forced a new ID.
		if selected {
			result.Engine = s.ID
		}
		if result.Engine == s.ID && (missing || s.Validate() != nil) {
			result.Engine = config.Default().OCR.Engine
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
		if old, online := local.Find(local.Engine); online {
			if current, ok := result.Find(old.ID); !ok || !old.SameEndpoint(current) {
				result.Engine = config.Default().OCR.Engine
			}
		}
	}
	return result, pending
}

// A failed snapshot must abort before any writes, but the user can still
// restore unrelated features without retrying the failing account.
func backupReadError(cfg, local config.Settings, stored keys.Snapshot, err error) error {
	for _, source := range []config.Settings{cfg, local} {
		for _, s := range source.Services {
			if names := keys.ForServices(s.ID); len(names) > 0 && stored.Err(names...) != nil {
				return usermessage.Explain(err, fmt.Sprintf("无法读取「%s」的凭证，请稍后重试，或取消勾选翻译服务", shared.ServiceDisplayName(source.Services, s.ID)))
			}
		}
		for _, s := range source.OCR.Services {
			if names := keys.ForOCR(s); len(names) > 0 && stored.Err(names...) != nil {
				return usermessage.Explain(err, fmt.Sprintf("无法读取「%s」的凭证，请稍后重试，或取消勾选文字识别", s.DisplayName()))
			}
		}
	}
	return usermessage.Explain(err, "无法读取系统凭证，请稍后重试")
}

func missingTranslationCredentials(cfg config.Settings, id string, names []string, get func(string) string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		return get(name) == "" && (config.IsOpenAICompatibleID(id) || translate.RequiresCredential(cfg, id, name))
	})
}

func missingOCRCredentials(s config.OCRService, get func(string) string) bool {
	return !s.LocalEndpoint() && slices.ContainsFunc(keys.ForOCR(s), func(name string) bool { return get(name) == "" })
}

func incompleteAccounts(cfg config.Settings, scope config.BackupScope, values map[string]string) int {
	get := func(name string) string { return values[name] }
	count := 0
	if scope.Has(config.BackupServices) {
		for _, s := range cfg.Services {
			group := keys.ForServices(s.ID)
			if s.Unconfigured() && !slices.ContainsFunc(group, func(k string) bool { return values[k] != "" }) {
				continue
			}
			if missingTranslationCredentials(cfg, s.ID, group, get) {
				count++
			}
		}
	}
	if scope.Has(config.BackupOCR) {
		for _, s := range cfg.OCR.Services {
			if missingOCRCredentials(s, get) {
				count++
			}
		}
	}
	return count
}
