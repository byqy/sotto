//go:build windows

package selection

import (
	"context"
	"errors"
	"fmt"
	"runtime"
)

func grabClipboard(ctx context.Context) (Selection, error) {
	hwnd, pid, class := foregroundWindow()
	return grabClipboardFrom(ctx, hwnd, pid, class, false)
}

// A deferred, click-time read may see a clipboard owned by another process:
// the user or another app copied between the passive prepare and the click.
// The text is still safe to read (we only skip restoring a clipboard we do not
// own). Scope the tolerance to the deferred fallback through the context so
// the ordinary grab path and the paste-back check stay strict.
type toleratedClipboardOwnerKey struct{}

func withToleratedClipboardOwner(ctx context.Context) context.Context {
	return context.WithValue(ctx, toleratedClipboardOwnerKey{}, true)
}

func toleratesForeignClipboardOwner(ctx context.Context) bool {
	value, _ := ctx.Value(toleratedClipboardOwnerKey{}).(bool)
	return value
}

// tolerateClipboardOwnerError downgrades only the "foreign owner" classification
// of a read, never an API failure. A foreign owner is reported as both a
// verification error and a source change; other failures lack that pair.
func tolerateClipboardOwnerError(ctx context.Context, err error) bool {
	if !toleratesForeignClipboardOwner(ctx) {
		return false
	}
	return errors.Is(err, ErrClipboardVerification) && errors.Is(err, ErrSourceChanged)
}

// checkClipboardOwnerForRead is the read-path variant of checkClipboardOwner.
// Under a deferred fallback it treats a foreign owner as "not owned" (readable,
// skip restore) rather than fatal; the strict variant remains for paste-back.
func checkClipboardOwnerForRead(ctx context.Context, pid uint32) (bool, error) {
	owned, err := checkClipboardOwner(pid)
	if err != nil && tolerateClipboardOwnerError(ctx, err) {
		return false, nil
	}
	return owned, err
}

// A copy is a bounded transaction. Never undo a late write in the background:
// a later deliberate copy from the same process cannot be distinguished by PID.
func grabClipboardFrom(ctx context.Context, hwnd uintptr, pid uint32, class string, protectClipboard bool) (sel Selection, err error) {
	stage := "wait_slot"
	defer func() { logCopyResult(ctx, stage, err) }()
	select {
	case <-ctx.Done():
		return Selection{}, ctx.Err()
	case <-clipboardMu:
	}
	defer func() { clipboardMu <- struct{}{} }()
	stage = "check_source"
	chord, ok := copyChordFor(class)
	if !ok {
		return Selection{}, ErrNoSelection
	}
	stage = "wait_input_release"
	if err := waitCopyRelease(ctx, func() bool { return copyControlsDown(keyDown) }); err != nil {
		return Selection{}, err
	}
	if !sameForeground(hwnd, pid) {
		return Selection{}, fmt.Errorf("foreground before clipboard snapshot: %w", ErrSourceChanged)
	}
	if err := ctx.Err(); err != nil {
		return Selection{}, err
	}
	stage = "watch_input"
	watch, err := watchCopyInput()
	if err != nil {
		return Selection{}, fmt.Errorf("%w: %w", ErrClipboardUnsafe, err)
	}
	defer watch.stop()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	stage = "snapshot"
	saved, before, err := saveClipboard()
	var prepared *preparedClipboard
	if err == nil {
		stage = "prepare_restore"
		prepared, err = prepareClipboardRestore(saved)
	}
	if prepared != nil {
		defer prepared.free()
	}
	// A delayed clipboard provider can take time. Recheck the source before injecting copy.
	if copyControlsDown(keyDown) {
		return Selection{}, fmt.Errorf("key or button held before copy injection: %w", ErrSourceChanged)
	}
	if clipboardSeq() != before || !sameForeground(hwnd, pid) {
		return Selection{}, fmt.Errorf("clipboard or foreground before copy injection: %w", ErrSourceChanged)
	}
	if err := watch.check("preparing to send copy"); err != nil {
		return Selection{}, err
	}
	if err := checkClipboardBackup(ctx, protectClipboard, stage, err); err != nil {
		return Selection{}, err
	}
	foreground := func() bool { return sameForeground(hwnd, pid) }
	text, seq, owned, err := readWindowsCopy(ctx, pid, chord, before, watch, foreground, &stage)
	if err != nil {
		return Selection{}, err
	}
	if !owned || prepared == nil {
		stage = "read_without_restore"
		return finishClipboardCopy(ctx, text, errRestoreSkipped)
	}
	stage = "restore"
	err = prepared.restore(func() bool {
		return sameForeground(hwnd, pid) && watch.unchanged() && checkCopiedClipboard(pid, seq, true) == nil
	})
	return watch.finishAfterRestore(ctx, text, err, sameForeground(hwnd, pid))
}

// The caller holds the clipboard slot and the input watch until any
// restoration or paste that follows this copy is complete.
func readWindowsCopy(ctx context.Context, pid uint32, chord copyChord, before uint32, watch *copyInputWatch, sourceValid func() bool, stage *string) (text string, seq uint32, owned bool, err error) {
	*stage = "send_copy"
	if err := ctx.Err(); err != nil {
		return "", 0, false, err
	}
	if clipboardSeq() != before {
		return "", 0, false, errors.Join(ErrClipboardVerification, ErrSourceChanged)
	}
	if !sourceValid() || !watch.unchanged() || copyControlsDown(keyDown) {
		return "", 0, false, ErrSourceChanged
	}
	if !sendCopy(chord, watch.marker) {
		return "", 0, false, ErrNoSelection
	}
	*stage = "wait_copy"
	seq, err = waitForStableCopy(ctx, before, func() (uint32, error) {
		if err := watch.check("waiting for copy"); err != nil {
			return 0, err
		}
		if !sourceValid() {
			return 0, fmt.Errorf("foreground while waiting for copy: %w", ErrSourceChanged)
		}
		seq := clipboardSeq()
		if seq != before {
			_, err := checkClipboardOwnerForRead(ctx, pid)
			return seq, err
		}
		return seq, nil
	})
	if err != nil {
		return "", 0, false, err
	}
	*stage = "read_copy"
	owned, err = checkClipboardOwnerForRead(ctx, pid)
	if err != nil {
		return "", 0, false, err
	}
	text = readClipboardText()
	if err := watch.check("reading copy"); err != nil {
		return "", 0, false, err
	}
	if clipboardSeq() != seq {
		return "", 0, false, errors.Join(ErrClipboardVerification, ErrSourceChanged)
	}
	if !sourceValid() {
		return "", 0, false, fmt.Errorf("foreground while reading: %w", ErrSourceChanged)
	}
	stillOwned, err := checkClipboardOwnerForRead(ctx, pid)
	return text, seq, owned && stillOwned, err
}
