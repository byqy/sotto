package config

import (
	jsonv2 "encoding/json/v2"
	"net"
	"net/url"
	"strings"

	"sotto/internal/usermessage"
)

const (
	OCROpenAI     = compatibleProvider
	OCRBaidu      = "baidu"
	OCRTencent    = "tencent"
	OCRVolcengine = "volcengine"
)

type OCRSettings struct {
	// Engine identifies a built-in engine or a configured service.
	Engine   string       `json:"engine"`
	Services []OCRService `json:"services,omitempty"`
}

// OCR services have their own identities and credentials, even when a
// translation service uses the same cloud provider.
type OCRService struct {
	RestoredFrom      string            `json:"restoredFrom,omitempty"`
	ID                string            `json:"id"`
	Provider          string            `json:"provider"`
	Name              string            `json:"name,omitempty"`
	Prompt            OCRPromptSettings `json:"prompt,omitzero"`
	OCRServiceOptions `json:"options,omitempty"`
}

// Keep provider options separate from prompt overrides, as in Service.
type OCRServiceOptions struct {
	BaseURL string `json:"baseURL,omitempty"`
	Model   string `json:"model,omitempty"`
}

type OCRPromptSettings struct {
	Recognize string `json:"recognize,omitempty"`
}

func (s *OCRService) UnmarshalJSON(data []byte) error {
	var identity serviceIdentity
	if err := jsonv2.Unmarshal(data, &identity); err != nil {
		return err
	}
	item := OCRService{ID: identity.ID, Provider: identity.Provider, Name: identity.Name}
	if item.Supported() {
		type document OCRService
		if err := jsonv2.Unmarshal(data, (*document)(&item)); err != nil {
			return err
		}
	}
	*s = item
	return nil
}

func NewOCRService(provider string) OCRService {
	s := OCRService{ID: "ocr-" + provider, Provider: provider}
	if provider == OCROpenAI {
		s.ID = "ocr-" + NewOpenAICompatibleID()
		s.BaseURL = DefaultOpenAIBaseURL
	}
	return s
}

func (o OCRSettings) Find(id string) (OCRService, bool) {
	for _, s := range o.Services {
		if s.ID == id {
			return s, true
		}
	}
	return OCRService{}, false
}

var ocrProviders = map[string]string{
	OCROpenAI:     "OpenAI 兼容视觉模型",
	OCRBaidu:      "百度 OCR",
	OCRTencent:    "腾讯云 OCR",
	OCRVolcengine: "火山引擎 OCR",
}

func (s OCRService) Supported() bool {
	_, ok := ocrProviders[s.Provider]
	return ok
}

func (s OCRService) DisplayName() string {
	if name := strings.TrimSpace(s.Name); name != "" {
		return name
	}
	if name := ocrProviders[s.Provider]; name != "" {
		return name
	}
	return s.Provider
}

func (s OCRService) LocalEndpoint() bool {
	u, err := url.Parse(s.BaseURL)
	return err == nil && localOCRHost(u.Hostname())
}

func localOCRHost(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

// The chat request appends its path after removing any trailing slashes.
func (s OCRService) SameEndpoint(other OCRService) bool {
	return s.Provider == other.Provider && strings.TrimRight(s.BaseURL, "/") == strings.TrimRight(other.BaseURL, "/")
}

func (s OCRService) Validate() error {
	if !s.Supported() {
		return usermessage.New("当前版本不支持此识别服务")
	}
	if err := s.validateStored(); err != nil {
		return err
	}
	return s.validateOptions()
}

// Backups can retain unsupported providers without allowing them to run.
func (s OCRService) validateOptions() error {
	if s.Provider == OCROpenAI {
		if strings.TrimSpace(s.Model) == "" {
			return usermessage.New("请填写视觉模型")
		}
		if strings.TrimSpace(s.BaseURL) == "" {
			return usermessage.New("请填写文字识别服务地址")
		}
	}
	return nil
}

func (s OCRService) validateStored() error {
	invalid := usermessage.New("文字识别服务配置无效")
	id, ok := strings.CutPrefix(s.ID, "ocr-")
	if !ok || id == "" || strings.TrimSpace(id) != id || strings.TrimSpace(s.Provider) == "" {
		return invalid
	}
	switch s.Provider {
	case OCRBaidu, OCRTencent, OCRVolcengine:
		if id != s.Provider || s.Name != "" || s.OCRServiceOptions != (OCRServiceOptions{}) || s.Prompt != (OCRPromptSettings{}) {
			return invalid
		}
	case OCROpenAI:
		suffix, ok := strings.CutPrefix(id, openAICompatiblePrefix)
		if !ok || len(suffix) < 16 || len(suffix) > 64 || strings.Trim(suffix, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
			return invalid
		}
		if strings.TrimSpace(s.BaseURL) == "" {
			return nil
		}
		u, err := url.Parse(s.BaseURL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && localOCRHost(u.Hostname()))) {
			return usermessage.New("请填写不带凭证和查询参数的 HTTPS 地址，本机服务可用 HTTP")
		}
	default:
		if _, reserved := ocrProviders[id]; reserved || strings.HasPrefix(id, openAICompatiblePrefix) {
			return invalid
		}
	}
	return nil
}
