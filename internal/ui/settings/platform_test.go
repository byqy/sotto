package settings

import (
	"context"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/keys"
	"sotto/internal/mdict"
)

func writeSettingsPreview(t *testing.T, tt *ui.Tester, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsPlatformShortcutPresentation(t *testing.T) {
	themes, widths := []bool{false}, []int{780}
	if os.Getenv("SOTTO_SETTINGS_PREVIEW") != "" {
		themes, widths = []bool{false, true}, []int{660, 780}
	}
	for _, dark := range themes {
		for _, width := range widths {
			t.Run(fmt.Sprintf("dark=%t/width=%d", dark, width), func(t *testing.T) {
				v := NewView(TabHotkeys, testSettingsConfig(), Actions{})
				defer v.Dispose()
				tt := ui.NewTester(v.Render, width, 600)
				tt.SetDark(dark)
				tt.Frame()
				defaults := config.Default().Hotkeys
				for _, key := range []string{defaults.Panel, defaults.Ocr, defaults.Selection, defaults.MinimalTranslation} {
					if !tt.HasText(displayHotkey(key)) {
						t.Fatalf("missing native shortcut %s", displayHotkey(key))
					}
				}
				if output := os.Getenv("SOTTO_SETTINGS_PREVIEW"); output != "" {
					if err := os.MkdirAll(output, 0755); err != nil {
						t.Fatal(err)
					}
					save := func(state string) {
						t.Helper()
						name := fmt.Sprintf("settings-%d-dark-%t-%s.png", width, dark, state)
						writeSettingsPreview(t, tt, filepath.Join(output, name))
					}
					save("idle")
					if err := tt.Click("翻译面板手动设置"); err != nil {
						t.Fatal(err)
					}
					save("manual")
					if err := tt.Click("翻译面板快捷键"); err != nil {
						t.Fatal(err)
					}
					save("recording")
					v.CaptureGlobalHotkey(config.Default().Hotkeys.Selection)
					tt.Frame()
					save("conflict")
					if err := tt.Click("清除划词翻译快捷键"); err != nil {
						t.Fatal(err)
					}
					drainSettingsTasks(v)
					tt.Frame()
					save("unbound")
				}
			})
		}
	}
}

func TestSettingsPlatformPreferencesPreview(t *testing.T) {
	output := os.Getenv("SOTTO_SETTINGS_PREVIEW")
	if output == "" {
		return
	}
	if err := os.MkdirAll(output, 0755); err != nil {
		t.Fatal(err)
	}
	for _, tab := range []Tab{TabGeneral, TabBehavior, TabOCR, TabText} {
		for _, dark := range []bool{false, true} {
			for _, width := range []int{820, 980} {
				name := fmt.Sprintf("%s-%d-dark-%t", tab, width, dark)
				t.Run(name, func(t *testing.T) {
					v := NewView(tab, config.Default(), Actions{
						SaveGlobalInstructions: func(string) error { return nil },
						SaveHistory:            func(config.HistorySettings, int64) error { return nil },
						ClearHistory:           func() error { return nil },
						ExportBackup:           func(context.Context, config.BackupSelection, string) (string, error) { return "", nil },
						OpenBackup:             func(context.Context) (*config.BackupFile, error) { return nil, nil },
						RestoreBackup:          func(context.Context, config.BackupData, config.BackupSelection) (string, error) { return "", nil },
					})
					defer v.Dispose()
					height := 700
					if width == 820 {
						height = 560
					}
					tt := ui.NewTester(v.Render, width, height)
					tt.SetDark(dark)
					tt.Frame()
					writeSettingsPreview(t, tt, filepath.Join(output, name+".png"))
					if tab == TabOCR {
						// Exercise both platform layouts regardless of the host running the preview.
						cfg := config.Default()
						goos := "darwin"
						if cfg.OCR.Engine == config.EngineVision {
							goos, cfg.OCR.Engine = "windows", config.EnginePPOCR
						}
						v.ApplyExternalSettings(cfg)
						other := ui.NewTester(func(c *ui.Context) { v.render(c, goos) }, width, height)
						other.SetDark(dark)
						writeSettingsPreview(t, other, filepath.Join(output, name+"-"+goos+".png"))
						settingsClick(t, other, "添加在线识别服务")
						writeSettingsPreview(t, other, filepath.Join(output, name+"-catalog.png"))
						settingsClick(t, other, "添加 OpenAI 兼容视觉模型")
						writeSettingsPreview(t, other, filepath.Join(output, name+"-vision.png"))
						settingsClick(t, other, "返回添加服务")
						settingsClick(t, other, "添加 百度 OCR")
						writeSettingsPreview(t, other, filepath.Join(output, name+"-cloud.png"))
						settingsClick(t, other, "关闭添加服务")
						vision := config.NewOCRService(config.OCROpenAI)
						vision.Name, vision.Model, vision.BaseURL = "Magpie OCR", "workbuddy/deepseek-v4.1-flash", "http://127.0.0.1:3425/v1"
						cfg.OCR.Services = []config.OCRService{vision, config.NewOCRService(config.OCRTencent)}
						cfg.OCR.Engine = vision.ID
						v.ApplyExternalSettings(cfg)
						other.Frame()
						writeSettingsPreview(t, other, filepath.Join(output, name+"-online.png"))
						tt.Frame()
						writeSettingsPreview(t, tt, filepath.Join(output, name+"-online-host.png"))
						settingsClick(t, other, "编辑 Magpie OCR")
						other.Frame()
						writeSettingsPreview(t, other, filepath.Join(output, name+"-editor.png"))
					}
					if tab == TabBehavior {
						settingsClick(t, tt, "编辑指令")
						tt.Type("保留产品名称")
						writeSettingsPreview(t, tt, filepath.Join(output, name+"-editing.png"))
						tt.Type("\n保留技术术语\n保留代码格式\n统一人名译法\n保留链接\n使用简洁的措辞")
						writeSettingsPreview(t, tt, filepath.Join(output, name+"-overflow.png"))
						settingsClick(t, tt, "通用")
						writeSettingsPreview(t, tt, filepath.Join(output, name+"-draft.png"))

					}
				})
			}
		}
	}
}

func TestSettingsPlatformServicesPreview(t *testing.T) {
	output := os.Getenv("SOTTO_SETTINGS_PREVIEW")
	if output == "" {
		return
	}
	if err := os.MkdirAll(output, 0755); err != nil {
		t.Fatal(err)
	}
	for _, dark := range []bool{false, true} {
		for _, size := range [][2]int{{820, 560}, {980, 700}} {
			width, height := size[0], size[1]
			t.Run(fmt.Sprintf("dark=%t/width=%d", dark, width), func(t *testing.T) {
				cfg := config.Default()
				cfg.Services = append(cfg.Services, config.Service{ID: "openai-deepseek", Provider: "openai-compatible", Name: "DeepSeek", ServiceOptions: config.ServiceOptions{BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat"}})
				cfg.Services = cfg.Services.WithEnabled("index-translate", "dictionary", "youdaoweb", "openai-deepseek")
				cfg = config.Normalize(cfg)
				cfg.Services.Find("openai-deepseek").Prompt.Mode = config.Summarize
				cfg.Translation.Instructions = "保留产品名称和代码标识符\n将 workspace 统一译为「工作区」\n保留原文的 Markdown 格式"
				v := NewView(TabServices, cfg, Actions{
					Credentials: func(string) (CredentialStatus, error) {
						return CredentialStatus{
							Stored:     []string{keys.OpenAIKeyFor("openai-deepseek"), keys.DeeplKey},
							Configured: []string{"openai-deepseek", "deepl"},
						}, nil
					},
					DeeplUsage: func(context.Context) (DeeplUsage, error) {
						return DeeplUsage{Used: 12000, Limit: 500000}, nil
					},
					MDictBooks: func() []mdict.Book {
						return []mdict.Book{
							{ID: "oxford", Title: "牛津高阶英汉双解词典", Path: "/Users/demo/Dicts/oald.mdx"},
							{ID: "extended", Title: "OALDPEX En-Cn 精装版反查 V2026.11.23 · 英汉双解与例句", Path: "/Users/demo/Dicts/extended.mdx"},
							{ID: "ja", Title: "日汉双解学习词典 第二版", Path: "/Users/demo/Dicts/jp.mdx"},
							{ID: "de", Title: "朗氏德汉双解大词典（修订版）", Path: "/Users/demo/Dicts/de.mdx", Unavailable: true},
							{ID: "concise", Title: "简明英汉词典", Path: "/Users/demo/Dicts/concise.mdx"},
						}
					},
					ImportMDict: func(context.Context, string) error { return nil },
				})
				defer v.Dispose()
				waitSettingsIdle(t, v)
				tt := ui.NewTester(v.Render, width, height)
				tt.SetDark(dark)
				tt.Frame()
				save := func(state string) {
					t.Helper()
					name := fmt.Sprintf("services-%d-dark-%t-%s.png", width, dark, state)
					writeSettingsPreview(t, tt, filepath.Join(output, name))
				}
				save("bilibili")
				if width == 980 {
					settingsClick(t, tt, "Google")
					save("google")
				}
				settingsClick(t, tt, "词典")
				drainSettingsTasks(v)
				tt.Frame()
				save("dictionary")
				settingsClick(t, tt, "DeepSeek · 总结")
				save("selected")
				settingsClick(t, tt, "编辑连接")
				save("connection")
				settingsClick(t, tt, "收起连接")
				settingsClick(t, tt, "翻译模式")
				save("translate")
				settingsScrollClick(t, tt, "自定义模式", width, height)
				save("empty-custom")
				tt.Scroll(float32(width)-44, float32(height)/2, 0, 240)
				settingsScrollClick(t, tt, "编辑自定义提示词", width, height)
				tt.Type("请用 {{target}} 解释以下内容：\n\n{{text}}")
				save("custom")
				settingsClick(t, tt, "翻译行为")
				save("draft")
				settingsClick(t, tt, "翻译服务")
				settingsClick(t, tt, "填入内置模板")
				save("templates")
				tt.Key(0, ui.KeyEscape)
				settingsClick(t, tt, "添加服务")
				save("add-catalog")
				settingsClick(t, tt, "添加OpenAI 兼容服务")
				save("add-openai")
			})
		}
	}
}
