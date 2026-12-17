package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"sotto/internal/usermessage"
)

const (
	BackupExtension   = "sotto-backup"
	BackupPasswordMin = 6
	backupFormat      = "sotto-settings"
	backupVersion     = 2
	maxBackupSize     = 8 << 20
)

// BackupFile holds the selected document so the file cannot change between
// the password prompt, preview and restore.
type BackupFile struct {
	plain      *BackupData
	Format     string          `json:"format"`
	Version    int             `json:"version"`
	CreatedAt  time.Time       `json:"createdAt,omitzero"`
	AppVersion string          `json:"appVersion,omitempty"`
	Platform   string          `json:"platform"`
	Settings   json.RawMessage `json:"settings,omitempty"`
	Salt       []byte          `json:"salt,omitempty"`
	Ciphertext []byte          `json:"ciphertext,omitempty"`
}

func (b BackupData) newBackup(appVersion string) (BackupFile, error) {
	if b.Sections == 0 || b.Sections&^BackupAll != 0 {
		return BackupFile{}, usermessage.New("请选择要备份的功能")
	}
	data, err := b.marshalSettings()
	if err != nil {
		return BackupFile{}, fmt.Errorf("encode backup settings: %w", err)
	}
	// Both automatic and manual recovery points must pass the import checks.
	if _, err := decodeBackupSettings(backupVersion, data); err != nil {
		return BackupFile{}, fmt.Errorf("validate exported settings: %w", err)
	}
	return BackupFile{AppVersion: appVersion, CreatedAt: time.Now().UTC(), Format: backupFormat, Version: backupVersion, Platform: runtime.GOOS, Settings: data}, nil
}

func (f *BackupFile) associatedData() []byte {
	return fmt.Appendf(nil, "%s/v%d/%s/%s/%s", f.Format, f.Version, f.Platform, f.CreatedAt.UTC().Format(time.RFC3339Nano), f.AppVersion)
}

type backupPayload struct {
	Settings    json.RawMessage   `json:"settings"`
	Credentials map[string]string `json:"credentials,omitempty"`
}

func (f *BackupFile) Encrypted() bool { return len(f.Ciphertext) != 0 }

var ErrBackupUnlock = usermessage.New("密码错误或备份已损坏")

func ValidBackupPassword(password string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(password)) >= BackupPasswordMin
}

// StagePreviousSettings keeps the prior recovery point intact until restore commits.
// If promotion fails the staged file is itself a usable, settings-only backup.
func (b BackupData) StagePreviousSettings(dir, appVersion string) (string, [32]byte, error) {
	file, err := b.newBackup(appVersion)
	if err != nil {
		return "", [32]byte{}, err
	}
	data, err := file.marshal()
	if err != nil {
		return "", [32]byte{}, err
	}
	path, err := stageFile(dir, "settings-before-restore-*."+BackupExtension, data)
	return path, sha256.Sum256(data), err
}

func SaveBackup(path string, cfg Settings, scope BackupScope, credentials map[string]string, password, appVersion string) error {
	if !strings.EqualFold(filepath.Ext(path), "."+BackupExtension) {
		return usermessage.New("请选择 .sotto-backup 文件")
	}
	file, err := (BackupData{Settings: cfg, Sections: scope}).newBackup(appVersion)
	if err != nil {
		return err
	}
	if password != "" {
		if !ValidBackupPassword(password) {
			return usermessage.New(fmt.Sprintf("备份密码至少 %d 个字符", BackupPasswordMin))
		}
		data, err := json.Marshal(backupPayload{Settings: file.Settings, Credentials: credentials})
		if err != nil {
			return fmt.Errorf("encode encrypted backup: %w", err)
		}
		defer clear(data)
		file.Salt = make([]byte, 16)
		rand.Read(file.Salt)
		aead, err := backupCipher(password, file.Salt)
		if err != nil {
			return err
		}
		file.Settings = nil
		file.Ciphertext = aead.Seal(nil, nil, data, file.associatedData())
	} else if len(credentials) != 0 {
		return usermessage.New("包含服务凭证的备份必须加密")
	}
	data, err := file.marshal()
	if err != nil {
		return err
	}
	return writeSettingsFile(path, data)
}

func (file *BackupFile) marshal() ([]byte, error) {
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode backup file: %w", err)
	}
	if len(data)+1 > maxBackupSize {
		return nil, usermessage.New("备份文件过大")
	}
	return append(data, '\n'), nil
}

func OpenBackup(path string) (*BackupFile, error) {
	return openBackup(path, nil)
}

// Only the local undo workflow may resolve an engine reference against the
// current list or ask the keyring to verify a removed account's binding.
func OpenPreviousBackup(path string, local OCRSettings) (*BackupFile, error) {
	return openBackup(path, &local)
}

func openBackup(path string, local *OCRSettings) (*BackupFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat backup file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxBackupSize {
		return nil, usermessage.New("请选择有效的 Sotto 备份文件")
	}
	src, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open backup file: %w", err)
	}
	defer src.Close()
	data, err := io.ReadAll(io.LimitReader(src, maxBackupSize+1))
	if err != nil {
		return nil, fmt.Errorf("read backup file: %w", err)
	}
	if len(data) > maxBackupSize {
		return nil, usermessage.New("备份文件过大")
	}
	var file BackupFile
	if err := jsonv2.Unmarshal(data, &file); err != nil || file.Format != backupFormat {
		return nil, usermessage.New("请选择有效的 Sotto 备份文件")
	}
	if (file.Version != 1 && file.Version != backupVersion) || (file.Platform != "windows" && file.Platform != "darwin") {
		return nil, usermessage.New("当前版本不支持此备份格式")
	}
	if file.Encrypted() {
		if len(file.Salt) != 16 || file.Settings != nil {
			return nil, usermessage.New("加密备份格式无效")
		}
	} else {
		if len(file.Salt) != 0 {
			return nil, usermessage.New("备份格式无效")
		}
		cfg, err := decodeSections(file.Version, file.Settings)
		if err != nil {
			return nil, fmt.Errorf("decode backup settings: %w", err)
		}
		if local != nil {
			cfg.RecoveryID = sha256.Sum256(data)
			if cfg.engineRef != "" {
				cfg.Settings.OCR.Engine = cfg.engineRef
				if s, ok := local.Find(cfg.engineRef); ok {
					cfg.Settings.OCR.Services = []OCRService{s}
				} else {
					cfg.ocrErr = usermessage.New("原文字识别服务已移除")
				}
			}
		}
		file.plain = &cfg
	}
	return &file, nil
}

func (f *BackupFile) Decode(password string) (BackupData, error) {
	if !f.Encrypted() {
		if f.plain == nil {
			return BackupData{}, usermessage.New("备份缺少有效设置")
		}
		data := *f.plain
		data.Settings = data.Settings.Clone()
		return data, nil
	}
	aead, err := backupCipher(password, f.Salt)
	if err != nil {
		return BackupData{}, err
	}
	data, err := aead.Open(nil, nil, f.Ciphertext, f.associatedData())
	if err != nil {
		return BackupData{}, ErrBackupUnlock
	}
	defer clear(data)
	var payload backupPayload
	if err := jsonv2.Unmarshal(data, &payload); err != nil || payload.Settings == nil {
		return BackupData{}, usermessage.New("加密备份缺少有效设置")
	}
	cfg, err := decodeSections(f.Version, payload.Settings)
	if err != nil {
		return BackupData{}, fmt.Errorf("decode encrypted settings: %w", err)
	}
	cfg.Credentials = payload.Credentials
	return cfg, nil
}

// Exports and whole-file restores require all included services to be valid.
func decodeBackupSettings(version int, data []byte) (Settings, error) {
	b, err := decodeSections(version, data)
	if err != nil {
		return Settings{}, err
	}
	return b.Settings, b.Validate(b.Sections)
}

func readBackupDocument(version int, data []byte) (Settings, error) {
	// A v1 backup always contained services. A v2 backup may omit them.
	cfg := Default()
	cfg.SchemaVersion = 0
	if version == 1 {
		cfg.Services = nil
	}
	if err := jsonv2.Unmarshal(data, (*settingsDocument)(&cfg)); err != nil {
		return Settings{}, usermessage.Explain(err, "备份中的设置格式无效，请选择其他备份")
	}
	if cfg.SchemaVersion != schemaVersion {
		return Settings{}, usermessage.New("不支持此设置版本，请检查备份或升级 Sotto")
	}
	if version == 1 && cfg.Services == nil {
		return Settings{}, usermessage.New("备份缺少翻译服务列表")
	}
	// Keep the in-memory empty list consistent with settings.json, where
	// empty OCR lists are omitted. The backup tracks presence separately.
	if len(cfg.OCR.Services) == 0 {
		cfg.OCR.Services = nil
	}
	return cfg, nil
}

// Check the original addresses before normalization can fill in defaults.
// Prompt support, on the other hand, depends on the effective model.
func validateBackupServices(raw, normalized ServiceSettings) error {
	if err := (Settings{Services: raw}).validateStored(); err != nil {
		return err
	}
	for _, s := range raw {
		if s.Provider == compatibleProvider {
			if strings.TrimSpace(s.BaseURL) == "" {
				return usermessage.New("缺少服务地址")
			}
			if _, err := s.OpenAIEndpoint(); err != nil {
				return err
			}
		}
	}
	for _, s := range normalized {
		if err := s.ValidatePrompt(); err != nil {
			return err
		}
	}
	return nil
}

func validateBackupOCR(ocr OCRSettings) error {
	if err := (Settings{OCR: ocr}).validateStored(); err != nil {
		return err
	}
	for _, s := range ocr.Services {
		if err := s.validateOptions(); err != nil {
			return err
		}
	}
	return nil
}

func backupCipher(password string, salt []byte) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, password, salt, 600_000, 32)
	if err != nil {
		return nil, fmt.Errorf("derive backup key: %w", err)
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize backup encryption: %w", err)
	}
	return cipher.NewGCMWithRandomNonce(block)
}
