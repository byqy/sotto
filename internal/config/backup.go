package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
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
// unlocking, preview and restore.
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

func SaveBackup(path string, cfg Settings, selection BackupSelection, credentials map[string]string, password, appVersion string) error {
	if !strings.EqualFold(filepath.Ext(path), "."+BackupExtension) {
		return usermessage.New("请选择 .sotto-backup 文件")
	}
	if !selection.Valid() || selection.Credentials != (password != "") || (!selection.Credentials && len(credentials) != 0) {
		return usermessage.New("请检查要备份的设置、服务凭证和密码")
	}
	file, err := (BackupData{Settings: cfg, Sections: selection.Sections}).newBackup(appVersion)
	if err != nil {
		return err
	}
	if password != "" {
		if !ValidBackupPassword(password) {
			return usermessage.New(fmt.Sprintf("备份密码至少 %d 个字符", BackupPasswordMin))
		}
		file.Salt = make([]byte, 16)
		rand.Read(file.Salt)
		aead, err := backupCipher(password, file.Salt)
		if err != nil {
			return err
		}
		if err := file.seal(aead, credentials); err != nil {
			return err
		}
	}
	data, err := file.marshal()
	if err != nil {
		return err
	}
	if err := writeSettingsFile(path, data); err != nil {
		return fmt.Errorf("save backup: %w", err)
	}
	return nil
}

func (file *BackupFile) seal(aead cipher.AEAD, credentials map[string]string) error {
	data, err := json.Marshal(backupPayload{Settings: file.Settings, Credentials: credentials})
	if err != nil {
		return fmt.Errorf("encode encrypted backup: %w", err)
	}
	defer clear(data)
	file.Settings = nil
	file.Ciphertext = aead.Seal(nil, nil, data, file.associatedData())
	return nil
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

func OpenBackup(path string) (*BackupFile, error) { return openBackup(path, backupFormat) }

func readBackupFile(path string) ([]byte, error) {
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
	return data, nil
}

func openBackup(path, format string) (*BackupFile, error) {
	data, err := readBackupFile(path)
	if err != nil {
		return nil, err
	}
	var file BackupFile
	if err := jsonv2.Unmarshal(data, &file); err != nil || file.Format != format {
		return nil, usermessage.New("请选择有效的 Sotto 备份文件")
	}
	if (file.Version != 1 && file.Version != backupVersion) || (file.Platform != "windows" && file.Platform != "darwin") {
		return nil, usermessage.New("当前版本不支持此备份格式")
	}
	if file.Encrypted() {
		if file.Settings != nil || (format == backupFormat && len(file.Salt) != 16) || (format == undoFormat && len(file.Salt) != 0) {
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
	return f.decrypt(aead)
}

func (f *BackupFile) decrypt(aead cipher.AEAD) (BackupData, error) {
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
	b.Settings.addMissingBuiltins()
	return b.Settings, b.Validate(b.Sections)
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
	return backupAEAD(key)
}

func backupAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize backup encryption: %w", err)
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// A local undo file can contain detached keyring entries. Keep its authenticated
// format separate from portable files, which must never control those entries.
const undoFormat = "sotto-local-undo"

func OpenUndo(path string) (*BackupFile, error) {
	f, err := openBackup(path, undoFormat)
	if err != nil {
		return nil, err
	}
	if !f.Encrypted() || f.Version != backupVersion || f.Platform != runtime.GOOS {
		return nil, usermessage.New("自动备份格式无效")
	}
	return f, nil
}

func (f *BackupFile) DecodeUndo(key []byte) (BackupData, error) {
	if f.Format != undoFormat {
		return BackupData{}, usermessage.New("自动备份格式无效")
	}
	aead, err := backupAEAD(key)
	if err != nil {
		return BackupData{}, err
	}
	data, err := f.decrypt(aead)
	if err != nil {
		return BackupData{}, err
	}
	if data.Sections != BackupAll {
		return BackupData{}, usermessage.New("自动备份不完整")
	}
	data.Settings.addMissingBuiltins()
	return data, data.Validate(BackupAll)
}

// SaveUndo installs the encrypted snapshot before any destructive writes.
// Call the returned function only if all changes were successfully rolled back.
func SaveUndo(path string, previous Settings, credentials map[string]string, key []byte, version string) (func() error, error) {
	file, err := (BackupData{Settings: previous, Sections: BackupAll}).newBackup(version)
	if err != nil {
		return nil, err
	}
	file.Format = undoFormat
	aead, err := backupAEAD(key)
	if err != nil {
		return nil, err
	}
	if err := file.seal(aead, credentials); err != nil {
		return nil, err
	}
	data, err := file.marshal()
	if err != nil {
		return nil, err
	}
	old, err := readBackupFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read previous undo: %w", err)
	}
	if err := writeSettingsFile(path, data); err != nil {
		return nil, fmt.Errorf("save undo: %w", err)
	}
	return func() error {
		if old == nil {
			return os.Remove(path)
		}
		return writeSettingsFile(path, old)
	}, nil
}
