package app

import (
	"context"
	"slices"
	"strings"

	"sotto/internal/config"
	"sotto/internal/keys"
	"sotto/internal/ocr"
	"sotto/internal/ui/settings"
	"sotto/internal/usermessage"
)

var ocrKeyPages = map[string]string{
	config.OCRBaidu:      "https://console.bce.baidu.com/ai/#/ai/ocr/app/list",
	config.OCRTencent:    "https://console.cloud.tencent.com/cam/capi",
	config.OCRVolcengine: "https://console.volcengine.com/iam/keymanage/",
	config.OCROpenAI:     "https://platform.openai.com/api-keys",
}

func (ConfigSvc) OpenOCRKeyPage(provider string) error {
	return openCredentialPage(ocrKeyPages, provider)
}

// Read each account independently so a locked entry doesn't hide other engines.
// Only the status, never the credential values, reaches the settings view.
func (a *application) ocrCredentialIssues() map[string]string {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	issues := make(map[string]string)
	for _, s := range a.settings().OCR.Services {
		if s.LocalEndpoint() || s.Validate() != nil {
			continue
		}
		names := keys.ForOCR(s)
		stored := a.keys.Snapshot(names)
		if stored.Err() != nil {
			issues[s.ID] = "暂时无法读取系统凭证，请稍后重试"
		} else if slices.ContainsFunc(names, func(k string) bool { return stored.Get(k) == "" }) {
			issues[s.ID] = "待配置，缺少服务凭证"
		}
	}
	return issues
}

func (a *application) screenshotEngine(cfg config.OCRSettings) *ocr.Screenshot {
	service, ok := cfg.Find(cfg.Engine)
	if !ok {
		return ocr.NewScreenshot(cfg.Engine)
	}
	return ocr.NewOnlineScreenshot(service, func(ctx context.Context) (ocr.Credentials, error) {
		a.configWriteMu.Lock()
		defer a.configWriteMu.Unlock()
		current := a.settings().OCR
		// A selection can outlive an engine switch, deletion or endpoint edit.
		selected, ok := current.Find(current.Engine)
		if !ok || selected != service {
			return ocr.Credentials{}, usermessage.New("文字识别服务已更改")
		}
		return a.ocrCredentials(ctx, settings.OCREdit{Service: service})
	})
}

// The caller holds configWriteMu. A test may use draft credentials but must
// never forward a saved key to an edited endpoint.
func (a *application) ocrCredentials(ctx context.Context, edit settings.OCREdit) (ocr.Credentials, error) {
	if err := ctx.Err(); err != nil {
		return ocr.Credentials{}, err
	}
	s := edit.Service
	if err := s.Validate(); err != nil {
		return ocr.Credentials{}, err
	}
	creds := ocr.Credentials{Access: strings.TrimSpace(edit.Access), Secret: strings.TrimSpace(edit.Secret)}
	old, exists := a.settings().OCR.Find(s.ID)
	names := keys.ForOCR(s)
	if exists && old.SameEndpoint(s) && (creds.Secret == "" || (len(names) > 1 && creds.Access == "")) {
		stored := a.keys.Snapshot(names)
		if stored.Err() != nil {
			return ocr.Credentials{}, usermessage.New("无法读取系统凭证，请稍后重试")
		}
		if creds.Secret == "" {
			creds.Secret = stored.Get(names[0])
		}
		if len(names) > 1 && creds.Access == "" {
			creds.Access = stored.Get(names[1])
		}
	}
	if creds.Secret == "" && !s.LocalEndpoint() {
		if exists && !old.SameEndpoint(s) {
			return ocr.Credentials{}, usermessage.New("更改地址后请重新输入 API Key")
		}
		return ocr.Credentials{}, usermessage.New("请填写文字识别服务凭证")
	}
	if len(names) > 1 && creds.Access == "" {
		return ocr.Credentials{}, usermessage.New("请填写完整的文字识别服务凭证")
	}
	return creds, nil
}

func (a *application) saveOCR(edit settings.OCREdit) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	creds, err := a.ocrCredentials(context.Background(), edit)
	if err != nil {
		return err
	}
	next := a.settings().Clone()
	s := edit.Service
	idx := slices.IndexFunc(next.OCR.Services, func(item config.OCRService) bool { return item.ID == s.ID })
	sameEndpoint := idx >= 0 && next.OCR.Services[idx].SameEndpoint(s)
	if idx < 0 {
		next.OCR.Services = append(next.OCR.Services, s)
	} else {
		if next.OCR.Engine == s.ID && !sameEndpoint {
			next.OCR.Engine = config.Default().OCR.Engine
		}
		next.OCR.Services[idx] = s
	}
	names := keys.ForOCR(s)
	// Omitted fields reuse saved credentials without writing a snapshot back
	// over newer keyring values. A new address must clear any old local key.
	writes := map[string]string{}
	if !sameEndpoint || strings.TrimSpace(edit.Secret) != "" {
		writes[names[0]] = creds.Secret
	}
	if len(names) > 1 && strings.TrimSpace(edit.Access) != "" {
		writes[names[1]] = creds.Access
	}
	return a.commitService(next, true, writes)
}

func (a *application) deleteOCR(id string) error {
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	next := a.settings().Clone()
	s, ok := next.OCR.Find(id)
	if !ok {
		return usermessage.New("文字识别服务不存在")
	}
	next.OCR.Services = slices.DeleteFunc(next.OCR.Services, func(item config.OCRService) bool { return item.ID == id })
	clearKeys := map[string]string{}
	for _, name := range keys.ForOCR(s) {
		clearKeys[name] = ""
	}
	return a.commitService(next, true, clearKeys)
}

func (a *application) testOCR(ctx context.Context, edit settings.OCREdit) error {
	a.configWriteMu.Lock()
	creds, err := a.ocrCredentials(ctx, edit)
	a.configWriteMu.Unlock()
	if err != nil {
		return err
	}
	if err := ocr.TestService(ctx, edit.Service, creds); err != nil {
		msg, _ := ocr.FailureFeedback(err)
		return usermessage.New(msg)
	}
	return nil
}
