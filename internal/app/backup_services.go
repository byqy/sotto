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

// A restore decision always covers the service and all its credential fields.
type serviceMerge struct {
	local                 keys.Snapshot
	incoming              map[string]string
	confirmed             *serviceConflicts
	writes                map[string]string
	conflicts             []string
	pending               []string
	added, replaced, kept int
}

func (m *serviceMerge) get(name string) string { return m.incoming[name] }

func (m *serviceMerge) take(id string, names []string, exists, same, localComplete, incomingComplete bool) bool {
	for _, k := range names {
		same = same && m.local.Get(k) == m.get(k)
	}
	switch {
	case !exists:
		m.added++
	case same:
		return true
	case localComplete && !incomingComplete:
		m.kept++
		return false
	case localComplete == incomingComplete:
		if m.confirmed == nil {
			m.conflicts = append(m.conflicts, id)
			return false
		}
		if !m.confirmed.replace {
			m.kept++
			return false
		}
	}
	if exists {
		m.replaced++
	}
	// A missing field must also replace the old value, even for a detached ID.
	for _, k := range names {
		if m.local.Get(k) != m.get(k) {
			m.writes[k] = m.get(k)
		}
	}
	return true
}

func (m *serviceMerge) translations(local, incoming config.Settings) config.ServiceSettings {
	result := make(config.ServiceSettings, 0, len(incoming.Services))
	for _, s := range incoming.Services {
		old := local.Services.Find(s.ID)
		names := keys.ForServices(s.ID)
		hasIncoming := slices.ContainsFunc(names, func(k string) bool { return m.get(k) != "" })
		if len(names) > 0 && s.Unconfigured() && !hasIncoming {
			if old != nil {
				s = *old
			}
			result = append(result, s)
			continue
		}
		complete := !missingTranslationCredentials(incoming, s.ID, names, m.get)
		if !complete {
			s.Enabled = false
			s.HasAccount = true
		} else if hasIncoming && s.Unconfigured() {
			s.HasAccount = true
		}
		exists := old != nil && (len(names) == 0 || !old.Unconfigured() || slices.ContainsFunc(names, func(k string) bool { return m.local.Get(k) != "" }))
		localComplete := exists && !missingTranslationCredentials(local, s.ID, names, m.local.Get)
		same := false
		if exists {
			before := *old
			// Only an activation change on an otherwise identical account is automatic.
			before.Enabled = s.Enabled
			before.HasAccount = s.HasAccount
			same = before == s
		}
		if !m.take(s.ID, names, exists, same, localComplete, complete) {
			s = *old
			complete = localComplete
		}
		if !complete {
			m.pending = append(m.pending, shared.ServiceDisplayName(config.ServiceSettings{s}, s.ID))
		}
		result = append(result, s)
	}
	for _, s := range local.Services {
		if incoming.Services.Find(s.ID) == nil {
			m.kept++
			result = append(result, s)
		}
	}
	return result
}

func (m *serviceMerge) ocr(local, incoming config.OCRSettings, selected bool) config.OCRSettings {
	result := config.OCRSettings{Engine: incoming.Engine}
	for _, s := range incoming.Services {
		old, exists := local.Find(s.ID)
		complete := s.Validate() == nil && !missingOCRCredentials(s, m.get)
		localComplete := exists && old.Validate() == nil && !missingOCRCredentials(old, m.local.Get)
		if !m.take(s.ID, keys.ForOCR(s), exists, old == s, localComplete, complete) {
			if result.Engine == s.ID && !old.SameEndpoint(s) {
				result.Engine = local.Engine
			}
			s = old
			complete = localComplete
		}
		if !complete {
			m.pending = append(m.pending, "文字识别 · "+s.DisplayName())
		}
		result.Services = append(result.Services, s)
	}
	for _, s := range local.Services {
		if _, ok := incoming.Find(s.ID); !ok {
			m.kept++
			result.Services = append(result.Services, s)
		}
	}
	// A list-only restore cannot grant consent to send images to a new endpoint.
	active, online := result.Find(result.Engine)
	previous, wasOnline := local.Find(local.Engine)
	get := func(name string) string {
		if v, ok := m.writes[name]; ok {
			return v
		}
		return m.local.Get(name)
	}
	if online && (missingOCRCredentials(active, get) || active.Validate() != nil) || !selected && wasOnline && (!online || !previous.SameEndpoint(active)) {
		result.Engine = config.Default().OCR.Engine
	}
	return result
}

// Manual exports can omit the affected section and retry.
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
