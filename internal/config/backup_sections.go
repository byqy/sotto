package config

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"strings"

	"sotto/internal/usermessage"
)

// BackupScope follows the settings pages, not the layout of settings.json.
type BackupScope uint8

const (
	BackupGeneral BackupScope = 1 << iota
	BackupBehavior
	BackupServices
	BackupOCR
	BackupHotkeys
	BackupText
	BackupAll       = BackupGeneral | BackupBehavior | BackupServices | BackupOCR | BackupHotkeys | BackupText
	BackupKeyGroups = BackupServices | BackupOCR
)

type BackupSelection struct {
	Sections        BackupScope
	Credentials     BackupScope
	ReplaceServices bool
}

func (s BackupSelection) Valid() bool {
	return s.Sections != 0 && s.Sections&^BackupAll == 0 && s.Credentials&^(s.Sections&BackupKeyGroups) == 0
}

func (s BackupScope) Has(group BackupScope) bool { return s&group != 0 }

func (s BackupScope) DefaultRestore(source, target string) BackupScope {
	if source != target {
		return s &^ BackupHotkeys
	}
	return s
}

// A field belongs to one settings page even when its parent object spans
// several pages. Keep export, presence detection and restore on the same list.
type backupField struct {
	group  BackupScope
	value  func(*Settings) any
	copyTo func(dst, src *Settings)
}

func settingField[T any](group BackupScope, get func(*Settings) *T) backupField {
	return backupField{group,
		func(s *Settings) any { return *get(s) },
		func(dst, src *Settings) { *get(dst) = *get(src) },
	}
}

var backupFields = map[jsontext.Pointer]backupField{
	"/appearance/theme":    settingField(BackupGeneral, func(s *Settings) *string { return &s.Appearance.Theme }),
	"/app/trayClickAction": settingField(BackupGeneral, func(s *Settings) *string { return &s.App.TrayClickAction }),
	"/app/autoUpdate":      settingField(BackupGeneral, func(s *Settings) *bool { return &s.App.AutoUpdate }),

	"/translation/targetLanguage":   settingField(BackupBehavior, func(s *Settings) *string { return &s.Translation.TargetLanguage }),
	"/translation/displayMode":      settingField(BackupBehavior, func(s *Settings) *string { return &s.Translation.DisplayMode }),
	"/translation/instructions":     settingField(BackupBehavior, func(s *Settings) *string { return &s.Translation.Instructions }),
	"/appearance/bodyFontSize":      settingField(BackupBehavior, func(s *Settings) *int { return &s.Appearance.BodyFontSize }),
	"/translation/bubble/autoHide":  settingField(BackupBehavior, func(s *Settings) *bool { return &s.Translation.Bubble.AutoHide }),
	"/translation/minimal/autoHide": settingField(BackupBehavior, func(s *Settings) *bool { return &s.Translation.Minimal.AutoHide }),
	"/selection/showButton":         settingField(BackupBehavior, func(s *Settings) *bool { return &s.Selection.ShowButton }),
	"/selection/protectClipboard":   settingField(BackupBehavior, func(s *Settings) *bool { return &s.Selection.ProtectClipboard }),

	"/services": settingField(BackupServices, func(s *Settings) *ServiceSettings { return &s.Services }),

	"/ocr/engine":   settingField(BackupOCR, func(s *Settings) *string { return &s.OCR.Engine }),
	"/ocr/services": settingField(BackupOCR, func(s *Settings) *[]OCRService { return &s.OCR.Services }),

	"/hotkeys/panel":              settingField(BackupHotkeys, func(s *Settings) *string { return &s.Hotkeys.Panel }),
	"/hotkeys/ocr":                settingField(BackupHotkeys, func(s *Settings) *string { return &s.Hotkeys.Ocr }),
	"/hotkeys/ocrText":            settingField(BackupHotkeys, func(s *Settings) *string { return &s.Hotkeys.OcrText }),
	"/hotkeys/selection":          settingField(BackupHotkeys, func(s *Settings) *string { return &s.Hotkeys.Selection }),
	"/hotkeys/minimalTranslation": settingField(BackupHotkeys, func(s *Settings) *string { return &s.Hotkeys.MinimalTranslation }),
	"/hotkeys/history":            settingField(BackupHotkeys, func(s *Settings) *string { return &s.Hotkeys.History }),

	"/translation/input/splitIdentifiers":    settingField(BackupText, func(s *Settings) *bool { return &s.Translation.Input.SplitIdentifiers }),
	"/translation/input/stripCommentMarkers": settingField(BackupText, func(s *Settings) *bool { return &s.Translation.Input.StripCommentMarkers }),
	"/translation/input/stripMarkdown":       settingField(BackupText, func(s *Settings) *bool { return &s.Translation.Input.StripMarkdown }),
	"/translation/input/flattenNewlines":     settingField(BackupText, func(s *Settings) *bool { return &s.Translation.Input.FlattenNewlines }),
	"/translation/copyFormats":               settingField(BackupText, func(s *Settings) *[]string { return &s.Translation.CopyFormats }),
}

func (b BackupData) marshalSettings() ([]byte, error) {
	doc := map[string]any{"schemaVersion": schemaVersion}
	for path, f := range backupFields {
		if !b.Sections.Has(f.group) || !b.includes(path) {
			continue
		}
		obj := doc
		for key := range path.Parent().Tokens() {
			if obj[key] == nil {
				obj[key] = map[string]any{}
			}
			obj = obj[key].(map[string]any)
		}
		value := f.value(&b.Settings)
		// settings.json stores an explicitly unbound shortcut as null.
		if f.group == BackupHotkeys && value == "" {
			value = nil
		}
		obj[path.LastToken()] = value
	}
	return jsonv2.Marshal(doc, jsonv2.Deterministic(true))
}

type BackupData struct {
	Settings    Settings
	Sections    BackupScope
	Credentials map[string]string
	RecoveryID  [32]byte `json:"-"`
	// Manual exports include every field in each selected group.
	present            map[jsontext.Pointer]bool
	serviceErr, ocrErr error
	engineRef          string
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

func (b BackupData) includes(path jsontext.Pointer) bool {
	return b.present == nil || b.present[path]
}

func (b BackupData) HasOCREngine() bool {
	return b.Sections.Has(BackupOCR) && b.includes("/ocr/engine")
}
func (b BackupData) HasOCRServices() bool {
	return b.Sections.Has(BackupOCR) && b.includes("/ocr/services")
}

// Apply uses the latest local settings, even if they changed after preview.
func (b BackupData) Apply(local Settings, scope BackupScope) Settings {
	scope &= b.Sections
	src := b.Settings.Clone()
	for path, f := range backupFields {
		if scope.Has(f.group) && b.includes(path) {
			f.copyTo(&local, &src)
		}
	}
	return local
}

// A list replacement must restore the engine it referenced. Switching only
// the engine must leave later additions to the list intact.
func (scope BackupScope) Undo(before, after Settings) BackupData {
	undo := BackupData{Settings: before, present: make(map[jsontext.Pointer]bool)}
	for path, f := range backupFields {
		if scope.Has(f.group) && !reflect.DeepEqual(f.value(&before), f.value(&after)) {
			undo.Sections |= f.group
			undo.present[path] = true
		}
	}
	if undo.present["/ocr/services"] {
		undo.present["/ocr/engine"] = true
	}
	return undo
}

func decodeSections(version int, raw []byte) (BackupData, error) {
	cfg, err := readBackupDocument(version, raw)
	if err != nil {
		return BackupData{}, err
	}
	// Normalization fills missing preferences. Read the original field names
	// without materializing service lists or prompt text a second time.
	data := BackupData{Settings: Normalize(cfg), present: make(map[jsontext.Pointer]bool)}
	if data.Settings.History.RetentionDays != cfg.History.RetentionDays {
		return BackupData{}, usermessage.New("历史保留期限无效")
	}
	data.serviceErr = validateBackupServices(cfg.Services, data.Settings.Services)
	data.ocrErr = validateBackupOCR(cfg.OCR)
	d := jsontext.NewDecoder(bytes.NewReader(raw))
	for d.PeekKind() != 0 {
		token, err := d.ReadToken()
		if err != nil {
			return BackupData{}, fmt.Errorf("read backup field: %w", err)
		}
		if token.Kind() != '"' || d.PeekKind() == '{' {
			continue
		}
		path := d.StackPointer()
		if f, ok := backupFields[path]; ok {
			if d.PeekKind() == 'n' && f.group != BackupHotkeys {
				return BackupData{}, usermessage.New("备份中的设置格式无效，请选择其他备份")
			}
			data.present[path] = true
			data.Sections |= f.group
		}
		if err := d.SkipValue(); err != nil {
			return BackupData{}, fmt.Errorf("skip backup value: %w", err)
		}
	}
	if data.Sections == 0 {
		return BackupData{}, usermessage.New("备份中没有可恢复的设置")
	}
	// Normalization falls back to a local engine when there is no list.
	// Only an undo on this device can resolve the original online ID.
	if data.HasOCREngine() && !data.HasOCRServices() && strings.HasPrefix(cfg.OCR.Engine, "ocr-") {
		data.engineRef = cfg.OCR.Engine
	}
	usable := data.Sections
	if data.serviceErr != nil {
		usable &^= BackupServices
	}
	if data.ocrErr != nil {
		usable &^= BackupOCR
	}
	if usable == 0 {
		return BackupData{}, data.Validate(data.Sections)
	}
	return data, nil
}
