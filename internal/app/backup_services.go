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
	imported   map[string]bool // service IDs whose backup credentials were accepted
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

type backupAccount struct {
	id   string
	keys []string
}

func (a *application) backupCredentials(previous config.Settings, data config.BackupData, choices backupChoices) (restoreCredentials, error) {
	cfg, incoming := data.Settings, data.Credentials
	r := restoreCredentials{
		writes:   make(map[string]string),
		aliases:  make(map[string]string),
		imported: make(map[string]bool),
	}
	var accounts []backupAccount
	var names []string
	include := func(id string, group []string, needLocal bool) {
		if slices.ContainsFunc(group, func(k string) bool { return incoming[k] != "" }) {
			accounts = append(accounts, backupAccount{id, group})
		} else if !needLocal {
			return
		}
		names = append(names, group...)
	}
	if choices.scope.Has(config.BackupServices) {
		for _, s := range cfg.Services {
			include(s.ID, keys.ForServices(s.ID), !s.Unconfigured() || endpointChanged(previous.Services, s))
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
	if len(names) == 0 {
		return r, nil
	}
	r.original = a.keys.Snapshot(names)
	if err := r.original.Err(); err != nil {
		return r, backupReadError(cfg, r.original, err)
	}
	err := r.resolve(accounts, data, choices.replace)
	return r, err
}

// A decision applies to the entire account, including omitted optional fields.
func (r *restoreCredentials) resolve(accounts []backupAccount, data config.BackupData, replace map[string]bool) error {
	incoming := data.Credentials
	get := func(name string) string { return incoming[name] }
	var conflicts backupCredentialConflicts
	for _, account := range accounts {
		stored, same := false, true
		for _, name := range account.keys {
			value := r.original.Get(name)
			stored = stored || value != ""
			same = same && value == incoming[name]
		}
		if stored && !same {
			if label := account.incompleteLabel(data.Settings, get); label != "" {
				r.incomplete = append(r.incomplete, label)
				continue
			}
			overwrite, decided := replace[account.id]
			if !decided {
				conflicts = append(conflicts, account.id)
			}
			if !overwrite {
				continue
			}
		}
		// An identical account verifies the destination without a keyring write.
		r.imported[account.id] = true
		if same {
			continue
		}
		for _, name := range account.keys {
			r.writes[name] = incoming[name]
		}
	}
	if len(conflicts) != 0 {
		return conflicts
	}
	return nil
}

// Only a verified credential may follow a changed endpoint. A disabled
// service can still run connection tests, so an unpaired key needs a new ID.
func (r restoreCredentials) unpaired(id string, names []string) bool {
	return !r.imported[id] && slices.ContainsFunc(names, func(name string) bool { return r.get(name) != "" })
}

func restoreServices(local config.ServiceSettings, cfg config.Settings, creds restoreCredentials) (config.ServiceSettings, []string) {
	var result config.ServiceSettings
	var pending []string
	for _, s := range cfg.Services {
		group := keys.ForServices(s.ID)
		if len(group) == 0 {
			result = append(result, s)
			continue
		}
		changed := endpointChanged(local, s) && creds.unpaired(s.ID, group)
		if s.Unconfigured() {
			// A fresh install includes an unused OpenAI template.
			if creds.imported[s.ID] {
				s.HasAccount = true
			} else if old := local.Find(s.ID); changed && old != nil {
				s = *old
				s.Enabled = false
			}
			result = append(result, s)
			continue
		}
		if changed {
			// The built-in slot cannot be removed or redirected to a new host.
			if old := local.Find(s.ID); s.ID == "openai" && old != nil {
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
	return result, pending
}

func restoreOCR(local config.OCRSettings, ocr config.OCRSettings, selected bool, creds restoreCredentials) (config.OCRSettings, []string) {
	var pending []string
	for i, s := range ocr.Services {
		old, _ := local.Find(s.ID)
		if s.Provider == config.OCROpenAI && !old.SameEndpoint(s) && creds.unpaired(s.ID, keys.ForOCR(s)) {
			s.RestoredFrom, s.ID = s.ID, creds.aliases[s.ID]
			if s.ID == "" {
				s.ID = config.NewOCRService(config.OCROpenAI).ID
			}
			if selected && ocr.Engine == s.RestoredFrom {
				ocr.Engine = s.ID
			}
			ocr.Services[i] = s
		}
		if missingOCRCredentials(s, creds.get) {
			pending = append(pending, "文字识别 · "+s.DisplayName())
		}
	}
	// A list-only restore must not redirect the active engine.
	active, online := ocr.Find(ocr.Engine)
	previous, wasOnline := local.Find(local.Engine)
	if online && (missingOCRCredentials(active, creds.get) || active.Validate() != nil) ||
		!selected && wasOnline && (!online || !previous.SameEndpoint(active)) {
		ocr.Engine = config.Default().OCR.Engine
	}
	return ocr, pending
}

// A failed snapshot must abort before any writes, but the user can still
// restore unrelated features without retrying the failing account.
func backupReadError(cfg config.Settings, stored keys.Snapshot, err error) error {
	for _, s := range cfg.Services {
		if names := keys.ForServices(s.ID); len(names) > 0 && stored.Err(names...) != nil {
			return usermessage.Explain(err, fmt.Sprintf("无法读取「%s」的凭证，请稍后重试，或取消勾选翻译服务", shared.ServiceDisplayName(cfg.Services, s.ID)))
		}
	}
	for _, s := range cfg.OCR.Services {
		if names := keys.ForOCR(s); len(names) > 0 && stored.Err(names...) != nil {
			return usermessage.Explain(err, fmt.Sprintf("无法读取「%s」的凭证，请稍后重试，或取消勾选文字识别", s.DisplayName()))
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

func (a backupAccount) incompleteLabel(cfg config.Settings, get func(string) string) string {
	if ocr, ok := cfg.OCR.Find(a.id); ok {
		if missingOCRCredentials(ocr, get) {
			return "文字识别 · " + ocr.DisplayName()
		}
	} else if missingTranslationCredentials(cfg, a.id, a.keys, get) {
		return shared.ServiceDisplayName(cfg.Services, a.id)
	}
	return ""
}

func countIncompleteAccounts(cfg config.Settings, scope config.BackupScope, values map[string]string) int {
	get := func(name string) string { return values[name] }
	missing := 0
	if scope.Has(config.BackupServices) {
		for _, s := range cfg.Services {
			group := keys.ForServices(s.ID)
			if s.Unconfigured() && !slices.ContainsFunc(group, func(k string) bool { return values[k] != "" }) {
				continue
			}
			if missingTranslationCredentials(cfg, s.ID, group, get) {
				missing++
			}
		}
	}
	if scope.Has(config.BackupOCR) {
		for _, s := range cfg.OCR.Services {
			if missingOCRCredentials(s, get) {
				missing++
			}
		}
	}
	return missing
}
