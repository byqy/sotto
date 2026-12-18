// Package config stores the app's settings in a JSON file under the user
// data directory. Service credentials are not part of it: they live in the
// system keyring (see internal/keys).
package config

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"sotto/internal/languages"
	"sotto/internal/naming"
	"sotto/internal/usermessage"
)

const openAICompatiblePrefix = "openai-"

// ServiceSettings stores configured instances in card and translation order.
type ServiceSettings []Service

type Service struct {
	// Keep configured accounts distinguishable from unused built-in templates
	// when a settings-only backup moves to a machine without the key.
	HasAccount     bool           `json:"hasAccount,omitzero"`
	ID             string         `json:"id"`
	Provider       string         `json:"provider"`
	Enabled        bool           `json:"enabled"`
	Manual         bool           `json:"manual"`
	Name           string         `json:"name,omitempty"`
	Prompt         PromptSettings `json:"prompt,omitzero"`
	ServiceOptions `json:"options,omitempty"`
}

type ServiceOptions struct {
	BaseURL string `json:"baseURL,omitempty"`
	Model   string `json:"model,omitempty"`
	Port    int    `json:"port,omitzero"`
}

// MagpieOptions use zero for automatic port discovery and an empty model for
// automatic selection when the gateway lists a single chat model.
type MagpieOptions struct {
	Port  int
	Model string
}

// Clone isolates editable entries from previously published settings.
func (s ServiceSettings) Clone() ServiceSettings { return slices.Clone(s) }

func (s ServiceSettings) Find(id string) *Service {
	for i := range s {
		if s[i].ID == id {
			return &s[i]
		}
	}
	return nil
}

func (s ServiceSettings) IDs() []string {
	ids := make([]string, 0, len(s))
	for _, item := range s {
		ids = append(ids, item.ID)
	}
	return ids
}

func (s ServiceSettings) EnabledIDs() []string {
	ids := make([]string, 0, len(s))
	for _, item := range s {
		if item.Enabled {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

// ActiveIDs excludes providers this build cannot run, even if the file enables them.
func (s ServiceSettings) ActiveIDs() []string {
	var ids []string
	for _, item := range s {
		if item.Enabled && item.known() {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

// RunsFor keeps explicit card and history requests independent of the saved policy.
func (s Service) RunsFor(only string) bool {
	if only != "" {
		return s.Enabled && s.ID == only
	}
	return s.Enabled && !s.Manual
}

// RunIDs separates workers from idle cards in display order.
func (s ServiceSettings) RunIDs(only string) (running, waiting []string) {
	for _, item := range s {
		if !item.Enabled || !item.known() {
			continue
		}
		if item.RunsFor(only) {
			running = append(running, item.ID)
		} else if only == "" {
			waiting = append(waiting, item.ID)
		}
	}
	return running, waiting
}

func (s ServiceSettings) IsEnabled(id string) bool {
	item := s.Find(id)
	return item != nil && item.Enabled
}

func (s ServiceSettings) IsManual(id string) bool {
	item := s.Find(id)
	return item != nil && item.Manual
}

func (s ServiceSettings) WithEnabled(ids ...string) ServiceSettings {
	next := s.Clone()
	for i := range next {
		next[i].Enabled = slices.Contains(ids, next[i].ID)
	}
	return next
}

// Reorder moves the supplied entries in order and appends the remaining entries.
func (s ServiceSettings) Reorder(ids ...string) ServiceSettings {
	out := make(ServiceSettings, 0, len(s))
	for _, id := range ids {
		if item := s.Find(id); item != nil && out.Find(id) == nil {
			out = append(out, *item)
		}
	}
	for _, item := range s {
		if out.Find(item.ID) == nil {
			out = append(out, item)
		}
	}
	return out
}

// ApplyLayout uses the requested order and enablement for existing services.
// The receiver owns service options and membership.
func (s ServiceSettings) ApplyLayout(layout ServiceSettings) ServiceSettings {
	out := s.Reorder(layout.IDs()...)
	for i := range out {
		if row := layout.Find(out[i].ID); row != nil {
			out[i].Enabled = row.Enabled
		}
	}
	return out
}

// IsOpenAICompatibleID reports whether service is the built-in OpenAI ID or a custom instance ID.
func IsOpenAICompatibleID(service string) bool {
	return service == "openai" || (strings.HasPrefix(service, openAICompatiblePrefix) && len(service) > len(openAICompatiblePrefix))
}

func NewOpenAICompatibleID() string { return openAICompatiblePrefix + rand.Text() }

func (s ServiceSettings) IsOpenAICompatible(id string) bool {
	return s.OpenAIOptionsFor(id) != nil
}

func (s ServiceSettings) OpenAICompatibleIDs() []string {
	var ids []string
	for _, item := range s {
		if item.Provider == compatibleProvider && item.ID != "openai" {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

func (s ServiceSettings) OpenAIOptionsFor(id string) *Service {
	item := s.Find(id)
	if item != nil && item.Provider == compatibleProvider {
		return item
	}
	return nil
}

func (s ServiceSettings) OpenAIName(id string) string {
	item := s.OpenAIOptionsFor(id)
	if item == nil {
		return ""
	}
	if name := strings.TrimSpace(item.Name); name != "" {
		return name
	}
	if id == "openai" {
		return "OpenAI"
	}
	return "OpenAI 兼容"
}

func (s Service) known() bool {
	return s.Provider == compatibleProvider || slices.Contains(builtinServiceOrder, s.ID)
}

func (s ServiceSettings) KnowsService(id string) bool {
	item := s.Find(id)
	return item != nil && item.known()
}

func (s ServiceSettings) Model(id string) *string {
	return s.Find(id).modelField()
}

func (item *Service) modelField() *string {
	if item == nil {
		return nil
	}
	switch item.Provider {
	case compatibleProvider, "magpie", "siliconflow", "zhipu":
		return &item.Model
	}
	return nil
}

func (s ServiceSettings) MagpieOptions() MagpieOptions {
	if item := s.Find("magpie"); item != nil {
		return MagpieOptions{Port: item.Port, Model: item.Model}
	}
	return MagpieOptions{}
}

func SupportsTranslationInstructions(id string) bool {
	return IsOpenAICompatibleID(id) || id == "magpie" || id == "siliconflow" || id == "zhipu" || id == "index-translate"
}

func (s Settings) TranslationInstructionsFor(id string) string {
	prompt := s.Services.PromptFor(id)
	if !SupportsTranslationInstructions(id) || prompt.Mode != Translate {
		return ""
	}
	if instructions := strings.TrimSpace(prompt.Translate); instructions != "" {
		return instructions
	}
	return strings.TrimSpace(s.Translation.Instructions)
}

const (
	DefaultOpenAIBaseURL    = "https://api.openai.com/v1"
	DefaultOpenAIModel      = "gpt-4o-mini"
	DefaultSiliconFlowModel = "tencent/Hunyuan-MT-7B"
	DefaultZhipuModel       = "glm-4.7-flash"
)

// HotkeySettings use platform modifier names in accelerator syntax. An empty
// string represents an unbound action in memory.
type HotkeySettings struct {
	Panel              string
	Ocr                string
	OcrText            string
	Selection          string
	MinimalTranslation string
	History            string
}

func (h *HotkeySettings) binding(id string) *string {
	switch id {
	case "panel":
		return &h.Panel
	case "selection":
		return &h.Selection
	case "ocr":
		return &h.Ocr
	case "ocrText":
		return &h.OcrText
	case "minimalTranslation":
		return &h.MinimalTranslation
	case "history":
		return &h.History
	default:
		return nil
	}
}

// Get returns the configured accelerator, or an empty string for an unbound action.
func (h HotkeySettings) Get(id string) string {
	if binding := h.binding(id); binding != nil {
		return *binding
	}
	return ""
}

// Set updates a known action and reports whether the action exists.
func (h *HotkeySettings) Set(id, value string) bool {
	binding := h.binding(id)
	if binding == nil {
		return false
	}
	*binding = value
	return true
}

// HistorySettings controls local recording and retention. Zero days is unlimited.
type HistorySettings struct {
	Enabled       bool `json:"enabled"`
	RetentionDays int  `json:"retentionDays"`
}

// BubbleSettings control bubble behavior.
type BubbleSettings struct {
	// AutoHide hides an unpinned bubble when it loses focus.
	AutoHide bool `json:"autoHide"`
}

const (
	ThemeSystem = "system"
	ThemeLight  = "light"
	ThemeDark   = "dark"
)

// Themes lists the supported application appearances in display order.
var Themes = []string{ThemeSystem, ThemeLight, ThemeDark}

const (
	TrayActionPanel    = "panel"
	TrayActionOcr      = "ocr"
	TrayActionHistory  = "history"
	TrayActionMenu     = "menu"
	TrayActionSettings = "settings"
)

// TrayClickActions lists the supported primary-click actions in display order.
var TrayClickActions = []string{
	TrayActionPanel,
	TrayActionOcr,
	TrayActionHistory,
	TrayActionMenu,
	TrayActionSettings,
}

// Settings is the current settings document used by the app and backups.
type Settings struct {
	SchemaVersion int                 `json:"schemaVersion"`
	App           AppSettings         `json:"app"`
	Appearance    AppearanceSettings  `json:"appearance"`
	Selection     SelectionSettings   `json:"selection"`
	OCR           OCRSettings         `json:"ocr"`
	Translation   TranslationSettings `json:"translation"`
	Services      ServiceSettings     `json:"services"`
	Hotkeys       HotkeySettings      `json:"hotkeys"`
	History       HistorySettings     `json:"history"`
}

type AppSettings struct {
	OpenAtLogin     bool   `json:"openAtLogin"`
	AutoUpdate      bool   `json:"autoUpdate"`
	TrayClickAction string `json:"trayClickAction"`
}

type AppearanceSettings struct {
	Theme        string `json:"theme"`
	BodyFontSize int    `json:"bodyFontSize"`
}

type SelectionSettings struct {
	ShowButton       bool `json:"showButton"`
	ProtectClipboard bool `json:"protectClipboard"`
}

const (
	EnginePPOCR  = "ppocr"
	EngineWinRT  = "winrt"
	EngineVision = "vision"
)

// Old settings and backups from the other platform use the native default.
func ocrEngineFor(goos, engine string) string {
	if goos == "darwin" {
		return EngineVision
	}
	if engine == EngineWinRT {
		return EngineWinRT
	}
	return EnginePPOCR
}

type TranslationSettings struct {
	TargetLanguage string         `json:"targetLanguage"`
	DisplayMode    string         `json:"displayMode"`
	Instructions   string         `json:"instructions"`
	Input          InputSettings  `json:"input"`
	CopyFormats    []string       `json:"copyFormats"`
	Bubble         BubbleSettings `json:"bubble"`
	Minimal        BubbleSettings `json:"minimal"`
}

type InputSettings struct {
	SplitIdentifiers    bool `json:"splitIdentifiers"`
	StripCommentMarkers bool `json:"stripCommentMarkers"`
	StripMarkdown       bool `json:"stripMarkdown"`
	FlattenNewlines     bool `json:"flattenNewlines"`
}

const (
	ModeBubble  = "bubble"
	ModeMinimal = "minimal"
)

func (s TranslationSettings) IsMinimal() bool { return s.DisplayMode == ModeMinimal }

func (s *TranslationSettings) SetMinimal(enabled bool) {
	s.DisplayMode = ModeBubble
	if enabled {
		s.DisplayMode = ModeMinimal
	}
}

// Clone isolates editable slices from other snapshots.
func (s Settings) Clone() Settings {
	s.Services = s.Services.Clone()
	s.OCR.Services = slices.Clone(s.OCR.Services)
	s.Translation.CopyFormats = slices.Clone(s.Translation.CopyFormats)
	return s
}

const (
	MinBodyFontSize     = 12
	DefaultBodyFontSize = 14
	MaxBodyFontSize     = 24
)

func NormalizeBodyFontSize(size int) int {
	if size == 0 {
		return DefaultBodyFontSize
	}
	return max(MinBodyFontSize, min(MaxBodyFontSize, size))
}

// Extend the current catalog here without changing the legacy migration defaults.
var builtinServiceOrder = slices.Clone(initialServiceOrder)

func defaultService(id string) Service {
	item := Service{ID: id, Provider: id}
	switch id {
	case "openai":
		item.Provider = compatibleProvider
		item.BaseURL, item.Model = DefaultOpenAIBaseURL, DefaultOpenAIModel
	case "siliconflow":
		item.Model = DefaultSiliconFlowModel
	case "zhipu":
		item.Model = DefaultZhipuModel
	}
	return item
}

// An untouched built-in account is present in settings.json even before
// the user adds it. It should not become a missing-key repair task.
func (s Service) Unconfigured() bool { return s == defaultService(s.ID) }

// Default returns the settings a fresh install starts with.
func Default() Settings {
	services := make(ServiceSettings, 0, len(builtinServiceOrder))
	for _, id := range builtinServiceOrder {
		item := defaultService(id)
		item.Enabled = id == "index-translate" || id == "youdaoweb"
		services = append(services, item)
	}
	return Settings{
		SchemaVersion: schemaVersion,
		App:           AppSettings{TrayClickAction: TrayActionPanel},
		Appearance:    AppearanceSettings{Theme: ThemeSystem, BodyFontSize: DefaultBodyFontSize},
		OCR:           OCRSettings{Engine: ocrEngineFor(runtime.GOOS, "")},
		Translation: TranslationSettings{
			TargetLanguage: "zh-HANS", DisplayMode: ModeBubble, Input: InputSettings{SplitIdentifiers: true},
			CopyFormats: slices.Clone(naming.Styles), Bubble: BubbleSettings{AutoHide: true},
		},
		Services: services,
		Hotkeys:  defaultHotkeys(runtime.GOOS),
		History:  HistorySettings{Enabled: true, RetentionDays: 30},
	}
}

// Load returns the settings stored at path, or the defaults when the file
// is missing. Damaged settings are preserved in .bak before resetting
// preferences with history recording and expiry disabled.
func Load(path string) (Settings, error) {
	s, _, err := LoadWithStatus(path)
	return s, err
}

// LoadWithStatus reports a successful reset separately so the replacement remains writable.
func LoadWithStatus(path string) (cfg Settings, reset bool, err error) {
	s := Default()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, false, Save(path, s)
	}
	if err != nil {
		return s, false, err
	}
	loaded, version, err := decodeSettings(data)
	// A recognized legacy document may contain values the migration cannot
	// interpret. Keep the original in place so a later launch can retry.
	if err != nil && version == 1 {
		return s, false, usermessage.Explain(err, "旧版设置无法转换，原文件已保留，请用旧版检查设置后重试")
	}
	if errors.Is(err, errSettingsVersion) {
		return s, false, err
	}
	if err != nil {
		// Only local v2 settings may discard broken service rows. If the
		// history policy is unreadable, disable recording and expiry.
		reset = true
		s.History = HistorySettings{}
		if version == schemaVersion {
			if recovered, recoverErr := recoverServices(data); recoverErr == nil {
				s, reset = recovered, false
			}
		}
		if err := writeSettingsFile(path+".bak", data); err != nil {
			return s, false, fmt.Errorf("preserve damaged settings: %w", err)
		}
		err = Save(path, s)
		return s, reset && err == nil, err
	}
	if version != schemaVersion {
		// Keep the exact source for downgrades, including fields unknown to this build.
		original := strings.TrimSuffix(path, filepath.Ext(path)) + ".v1.json"
		if err := writeSettingsFile(original, data); err != nil {
			return loaded, false, usermessage.Explain(err, "无法备份旧版设置，已取消升级，请检查目录权限和剩余空间后重启")
		}
		if err := Save(path, loaded); err != nil {
			return loaded, false, usermessage.Explain(err, "无法保存新版设置，原文件已保留，请检查目录权限和剩余空间后重启")
		}
	}
	return loaded, false, nil
}

// Save atomically writes s to path, through a temporary file.
func Save(path string, s Settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeSettingsFile(path, append(data, '\n'))
}

func writeSettingsFile(path string, data []byte) error {
	name, err := stageFile(filepath.Dir(path), "settings-*.tmp", data)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	return os.Rename(name, path)
}

func stageFile(dir, pattern string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// Normalize fills defaults and appends newly available built-in services.
func Normalize(s Settings) Settings {
	s.normalizeFields()
	s.addMissingBuiltins()
	return s
}

func (s *Settings) addMissingBuiltins() {
	for _, id := range builtinServiceOrder {
		if s.Services.Find(id) == nil {
			s.Services = append(s.Services, defaultService(id))
		}
	}
}

// Portable backups must not invent service rows while normalizing options.
func (s *Settings) normalizeFields() {
	s.SchemaVersion = schemaVersion
	if item, ok := s.OCR.Find(s.OCR.Engine); !ok || item.Validate() != nil {
		s.OCR.Engine = ocrEngineFor(runtime.GOOS, s.OCR.Engine)
	}
	switch s.History.RetentionDays {
	case 0, 7, 14, 30:
	default:
		s.History.RetentionDays = 30
	}
	s.Services = s.Services.Clone()
	for i := range s.Services {
		item := &s.Services[i]
		if item.Provider == compatibleProvider {
			item.Name = strings.TrimSpace(item.Name)
			item.BaseURL = item.openAIBaseURL()
			item.Model = cmp.Or(strings.TrimSpace(item.Model), DefaultOpenAIModel)
		} else if model := item.modelField(); model != nil {
			*model = cmp.Or(strings.TrimSpace(*model), defaultService(item.ID).Model)
		}
		if item.Provider == "magpie" && (item.Port < 0 || item.Port > 65535) {
			item.Port = 0
		}
		item.Prompt.normalize()
	}
	s.normalizePreferences()
}

func (s *Settings) normalizePreferences() {
	s.Appearance.BodyFontSize = NormalizeBodyFontSize(s.Appearance.BodyFontSize)
	t := &s.Translation
	t.Instructions = strings.TrimSpace(t.Instructions)
	if t.DisplayMode != ModeMinimal {
		t.DisplayMode = ModeBubble
	}
	if t.TargetLanguage != "auto" && !languages.Valid(t.TargetLanguage) {
		t.TargetLanguage = "zh-HANS"
	}
	if !slices.Contains(Themes, s.Appearance.Theme) {
		s.Appearance.Theme = ThemeSystem
	}
	if !slices.Contains(TrayClickActions, s.App.TrayClickAction) {
		s.App.TrayClickAction = TrayActionPanel
	}
	t.CopyFormats = validFormats(t.CopyFormats)
	if t.CopyFormats == nil {
		t.CopyFormats = slices.Clone(naming.Styles)
	}
}

func defaultHotkeys(goos string) HotkeySettings {
	if goos == "darwin" {
		return HotkeySettings{Panel: "Option+A", Ocr: "Option+S", Selection: "Option+D", MinimalTranslation: "Option+F", History: "Option+H"}
	}
	return HotkeySettings{Panel: "Ctrl+Alt+A", Ocr: "Ctrl+Alt+S", Selection: "Ctrl+Alt+D", MinimalTranslation: "Ctrl+Alt+F", History: "Ctrl+Alt+H"}
}

func validFormats(formats []string) []string {
	// An explicit empty list disables all naming formats.
	if len(formats) == 0 {
		return formats
	}
	var out []string
	for _, f := range formats {
		if slices.Contains(naming.Styles, f) && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// Only the built-in service has an implicit destination.
func (s Service) openAIBaseURL() string {
	base := strings.TrimSpace(s.BaseURL)
	if base == "" && s.ID == "openai" {
		return DefaultOpenAIBaseURL
	}
	return base
}

// OpenAIEndpoint resolves the same destination for the editor, provider
// selection and requests. Callers can append the API path to their own URL.
func (s Service) OpenAIEndpoint() (*url.URL, error) {
	base := s.openAIBaseURL()
	if base == "" {
		return nil, usermessage.New("请填写自定义服务的 Base URL")
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, usermessage.New("服务地址格式有误，请检查服务设置")
	}
	return u, nil
}

// OpenAIChatEndpoint resolves the final chat request URL; restore compares
// it to describe endpoint changes in conflict prompts.
func (s Service) OpenAIChatEndpoint() (*url.URL, error) {
	endpoint, err := s.OpenAIEndpoint()
	if err != nil {
		return nil, err
	}
	// Keep custom proxy paths verbatim, including escaped and repeated slashes.
	const completionsPath = "/chat/completions"
	escapedPath, trailingSlash := strings.CutSuffix(endpoint.EscapedPath(), "/")
	if trailingSlash {
		endpoint.Path = strings.TrimSuffix(endpoint.Path, "/")
	}
	endpoint.Path += completionsPath
	endpoint.RawPath = escapedPath + completionsPath
	return endpoint, nil
}

func NewOpenAICompatibleService(id string) Service {
	return Service{ID: id, Provider: compatibleProvider}
}

// RemoveOrReset removes a custom endpoint or restores a built-in service.
func (s *ServiceSettings) RemoveOrReset(id string) {
	for i, item := range *s {
		if item.ID != id {
			continue
		}
		if id != "openai" && item.Provider == compatibleProvider {
			*s = slices.Delete(*s, i, i+1)
		} else {
			(*s)[i] = defaultService(id)
		}
		return
	}
}

func (s ServiceSettings) ModelName(id string) string {
	if model := s.Model(id); model != nil {
		return *model
	}
	return ""
}

func (s ServiceSettings) HasCustomOpenAIOptions() bool {
	item := s.OpenAIOptionsFor("openai")
	return item != nil && (item.Name != "" || item.ServiceOptions != defaultService("openai").ServiceOptions)
}
