package config

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"slices"

	"sotto/internal/usermessage"
)

type BackupScope uint8

const (
	BackupPreferences BackupScope = 1 << iota
	BackupServices
	BackupOCR
	BackupKeyGroups = BackupServices | BackupOCR
	BackupAll       = BackupPreferences | BackupKeyGroups
)

type BackupSelection struct {
	Sections    BackupScope
	Credentials bool
	KeepHotkeys bool
}

func (s BackupSelection) Valid() bool {
	return s.Sections != 0 && s.Sections&^BackupAll == 0 && (!s.Credentials || s.Sections.Has(BackupKeyGroups))
}

func (s BackupScope) Has(group BackupScope) bool { return s&group != 0 }

func (b BackupData) DefaultRestore(source, target string, credentialGroups BackupScope) BackupSelection {
	return BackupSelection{
		Sections:    b.Sections,
		Credentials: b.Sections.Has(credentialGroups & BackupKeyGroups),
		KeepHotkeys: b.HasHotkeys() && source != target,
	}
}

// Preferences travel together. Startup and history stay on this device.
type backupApp struct {
	AutoUpdate      bool   `json:"autoUpdate"`
	TrayClickAction string `json:"trayClickAction"`
}

type backupPreferences struct {
	App         backupApp           `json:"app"`
	Appearance  AppearanceSettings  `json:"appearance"`
	Selection   SelectionSettings   `json:"selection"`
	Translation TranslationSettings `json:"translation"`
	Hotkeys     hotkeySettingsJSON  `json:"hotkeys"`
}

func preferencesOf(s Settings) backupPreferences {
	return backupPreferences{
		App:        backupApp{AutoUpdate: s.App.AutoUpdate, TrayClickAction: s.App.TrayClickAction},
		Appearance: s.Appearance, Selection: s.Selection,
		Translation: s.Translation, Hotkeys: s.Hotkeys.jsonValues(),
	}
}

func (b BackupData) marshalSettings() ([]byte, error) {
	var doc struct {
		SchemaVersion int `json:"schemaVersion"`
		*backupPreferences
		Services *ServiceSettings `json:"services,omitzero"`
		OCR      *backupOCR       `json:"ocr,omitzero"`
	}
	doc.SchemaVersion = schemaVersion
	if b.Sections.Has(BackupPreferences) {
		prefs := preferencesOf(b.Settings)
		doc.backupPreferences = &prefs
	}
	if b.Sections.Has(BackupServices) {
		doc.Services = &b.Settings.Services
	}
	if b.Sections.Has(BackupOCR) {
		doc.OCR = (*backupOCR)(&b.Settings.OCR)
	}
	return jsonv2.Marshal(doc)
}

// Distinguish an omitted list in a legacy backup from an explicit empty list.
type backupOCR struct {
	Engine   string       `json:"engine"`
	Services []OCRService `json:"services"`
}

type BackupData struct {
	Settings                           Settings
	Sections                           BackupScope
	Credentials                        map[string]string
	rawSettings                        []byte
	noHotkeys, noEngine, noOCRServices bool
	serviceErr, ocrErr                 error
}

// Keep service errors scoped to their page so unrelated preferences can
// still be recovered. Envelope, JSON structure and version checks are global.
func (b BackupData) Validate(scope BackupScope) error {
	if scope.Has(BackupServices) && b.serviceErr != nil {
		return b.serviceErr
	}
	if scope.Has(BackupOCR) {
		return b.ocrErr
	}
	return nil
}

func (b BackupData) HasHotkeys() bool     { return b.Sections.Has(BackupPreferences) && !b.noHotkeys }
func (b BackupData) HasOCREngine() bool   { return b.Sections.Has(BackupOCR) && !b.noEngine }
func (b BackupData) HasOCRServices() bool { return b.Sections.Has(BackupOCR) && !b.noOCRServices }

// Overlay sparse legacy preferences onto the latest local values. The hotkey
// document distinguishes a missing shortcut from an explicit null binding.
func (b BackupData) applyPreferences(cfg *Settings) error {
	src := b.Settings
	if b.rawSettings != nil {
		src = *cfg
	}
	prefs := preferencesOf(src)
	// The JSON decoder may reuse the destination slice during a retry.
	prefs.Translation.CopyFormats = slices.Clone(prefs.Translation.CopyFormats)
	if b.rawSettings != nil {
		if err := jsonv2.Unmarshal(b.rawSettings, &prefs); err != nil {
			return usermessage.Explain(err, "备份中的偏好设置无效")
		}
	}
	cfg.App.AutoUpdate, cfg.App.TrayClickAction = prefs.App.AutoUpdate, prefs.App.TrayClickAction
	cfg.Appearance, cfg.Selection = prefs.Appearance, prefs.Selection
	cfg.Translation, cfg.Hotkeys = prefs.Translation, prefs.Hotkeys.bindings()
	return nil
}

func (b BackupData) Apply(local Settings, scope BackupScope) (Settings, error) {
	scope &= b.Sections
	if scope.Has(BackupPreferences) {
		if err := b.applyPreferences(&local); err != nil {
			return Settings{}, err
		}
		local.normalizePreferences()
	}
	if scope.Has(BackupServices) {
		local.Services = b.Settings.Services.Clone()
	}
	if scope.Has(BackupOCR) && b.HasOCREngine() {
		local.OCR.Engine = b.Settings.OCR.Engine
	}
	if scope.Has(BackupOCR) && b.HasOCRServices() {
		local.OCR.Services = slices.Clone(b.Settings.OCR.Services)
	}
	return local, nil
}

func decodeSections(version int, raw []byte) (BackupData, error) {
	// Read the service lists once, without filling in missing sections.
	var doc struct {
		Version     int                        `json:"schemaVersion"`
		History     HistorySettings            `json:"history"`
		App         map[string]json.RawMessage `json:"app"`
		Appearance  map[string]json.RawMessage `json:"appearance"`
		Selection   map[string]json.RawMessage `json:"selection"`
		Translation map[string]json.RawMessage `json:"translation"`
		Hotkeys     map[string]json.RawMessage `json:"hotkeys"`
		Services    ServiceSettings            `json:"services"`
		OCR         backupOCR                  `json:"ocr"`
	}
	cfg := Default()
	doc.History = cfg.History
	if err := jsonv2.Unmarshal(raw, &doc); err != nil {
		return BackupData{}, usermessage.Explain(err, "备份中的设置格式无效，请选择其他备份")
	}
	if doc.Version != schemaVersion {
		return BackupData{}, usermessage.New("不支持此设置版本，请检查备份或升级 Sotto")
	}
	data := BackupData{noHotkeys: len(doc.Hotkeys) == 0, noEngine: doc.OCR.Engine == "", noOCRServices: doc.OCR.Services == nil}
	cfg.History = doc.History
	if doc.App["autoUpdate"] != nil || doc.App["trayClickAction"] != nil || len(doc.Appearance)+len(doc.Selection)+len(doc.Translation)+len(doc.Hotkeys) > 0 {
		data.Sections |= BackupPreferences
		data.rawSettings = raw
		if err := data.applyPreferences(&cfg); err != nil {
			return BackupData{}, err
		}
	}
	if doc.Services != nil {
		data.Sections |= BackupServices
		cfg.Services = doc.Services
	} else if version == 1 {
		return BackupData{}, usermessage.New("备份缺少翻译服务列表")
	}
	if !data.noEngine || !data.noOCRServices {
		data.Sections |= BackupOCR
		cfg.OCR = OCRSettings(doc.OCR)
		if len(cfg.OCR.Services) == 0 {
			cfg.OCR.Services = nil
		}
	}
	if data.Sections == 0 {
		return BackupData{}, usermessage.New("备份中没有可恢复的设置")
	}
	data.Settings = Normalize(cfg)
	if data.Settings.History.RetentionDays != cfg.History.RetentionDays {
		return BackupData{}, usermessage.New("历史保留期限无效")
	}
	data.serviceErr = validateBackupServices(cfg.Services, data.Settings.Services)
	data.ocrErr = validateBackupOCR(cfg.OCR)
	for _, group := range []BackupScope{BackupPreferences, BackupServices, BackupOCR} {
		if data.Sections.Has(group) && data.Validate(group) == nil {
			return data, nil
		}
	}
	return BackupData{}, data.Validate(data.Sections)
}
