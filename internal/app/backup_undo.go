package app

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo"

	"sotto/internal/config"
	"sotto/internal/keys"
)

// Only editable destinations need proof of their previous key binding.
// A merge keeps omitted accounts, whereas replacement removes them.
func detachedKeys(before, after config.Settings, scope config.BackupScope, replace bool) []string {
	var names []string
	if scope.Has(config.BackupServices) {
		for _, s := range before.Services {
			if !config.IsOpenAICompatibleID(s.ID) || s.Unconfigured() {
				continue
			}
			next := after.Services.OpenAIOptionsFor(s.ID)
			if !replace && (next == nil || next.Unconfigured()) {
				continue
			}
			if next == nil || !sameChatEndpoint(s, *next) {
				names = append(names, keys.OpenAIKeyFor(s.ID))
			}
		}
	}
	if scope.Has(config.BackupOCR) {
		for _, s := range before.OCR.Services {
			if next, ok := after.OCR.Find(s.ID); s.Provider == config.OCROpenAI && (ok || replace) && !s.SameEndpoint(next) {
				names = append(names, keys.ForOCR(s)...)
			}
		}
	}
	return names
}

// These private keyring entries are never exported. The snapshot digest
// covers the exact service IDs and addresses. A changed key only invalidates
// that account. Chunk large lists to respect the platform secret size limit.
const bindingsPerEntry = mygo.MaxSecretSize / 44 // 43 base64 characters plus a newline

func bindingEntries(count int) []string {
	var entries []string
	for i := 0; i < count; i += bindingsPerEntry {
		entries = append(entries, fmt.Sprintf("settings-undo-bindings-%d", len(entries)))
	}
	return entries
}

func undoBinding(snapshot [32]byte, name, value string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%x:%q:%q", snapshot, name, value))
	return base64.RawStdEncoding.EncodeToString(sum[:])
}

// Commit verification records in the same transaction as the settings.
func (r restoreCredentials) rememberBindings(snapshot [32]byte, before, after config.Settings, scope config.BackupScope) {
	var proofs []string
	for _, name := range detachedKeys(before, after, scope, true) {
		if value := r.get(name); value != "" && value == r.original.Get(name) {
			proofs = append(proofs, undoBinding(snapshot, name, value))
		}
	}
	entries := bindingEntries(len(proofs))
	for chunk := range slices.Chunk(proofs, bindingsPerEntry) {
		r.writes[entries[0]] = strings.Join(chunk, "\n")
		entries = entries[1:]
	}
}

func (a *application) verifyUndoBindings(data config.BackupData, local config.Settings, scope config.BackupScope, r restoreCredentials) {
	if data.RecoveryID == ([32]byte{}) {
		return
	}
	names := detachedKeys(data.Settings, local, scope, true)
	if len(names) == 0 {
		return
	}
	// The user may have selected only one of the original lists.
	entries := bindingEntries(len(data.Settings.Services) + len(data.Settings.OCR.Services))
	stored := a.keys.Snapshot(entries)
	proofs := make(map[string]bool)
	for _, entry := range entries {
		if stored.Err(entry) == nil {
			for proof := range strings.SplitSeq(stored.Get(entry), "\n") {
				proofs[proof] = true
			}
		}
	}
	for _, name := range names {
		if key := r.get(name); key != "" && proofs[undoBinding(data.RecoveryID, name, key)] {
			r.paired[name] = true
		}
	}
}
