// Package selection reads the text selected in the foreground window of
// another app. It uses UI Automation on Windows or Accessibility on macOS,
// falling back to a guarded simulated copy with clipboard preservation.
package selection

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/egoist/mygo"
)

// Rect is a rectangle in mygo's DIP screen coordinates.
type Rect struct{ X, Y, W, H int }

// PrimaryPress captures a left press before a window-leave callback is queued.
// The point is in physical pixels on Windows and MyGo screen DIPs on macOS.
// A zero time means there was no primary press.
type PrimaryPress struct {
	At    time.Time
	Point mygo.Point
}

type SelectionPointerKind uint8

const (
	SelectionPointerCancel SelectionPointerKind = iota
	SelectionPointerDown
	SelectionPointerUp
	SelectionPointerSourceChanged
)

// SelectionPointer reports an input edge without consuming the original event.
// Point uses the same platform coordinates as PrimaryPress.
type SelectionPointer struct {
	Kind  SelectionPointerKind
	At    time.Time
	Point mygo.Point
}

// WindowHasFocus includes owned popups that can hold focus after the window
// itself blurs. Call on the UI thread when handling a queued dismissal.
func WindowHasFocus(w *mygo.Window) bool {
	return w.IsFocused() || WindowOwnsForeground(w.NativeHandle())
}

// Selection is what a grab found. Rect is the selection's on-screen
// bounds, when the path could see them, for placing the bubble.
type Selection struct {
	Text    string
	Rect    Rect
	HasRect bool
	// Via is the path that produced it: "uia", "edit", "ax", "clipboard", or "stdin".
	Via string
	// ClipboardNotRestored records a skipped or incomplete write-back, even for a non-text copy.
	ClipboardNotRestored  bool
	Replacement           *Replacement
	uiaReplacementBlocked bool
	uiaOrigin             chan uiaLocation
	uiaLocation           uiaLocation
}

// The errors Grab reports.
var (
	// ErrNoSelection: nothing was selected, or the foreground app
	// ignored the simulated copy.
	ErrNoSelection            = errors.New("no text selected")
	ErrSourceChanged          = errors.New("selection source changed")
	ErrPasteUnavailable       = errors.New("paste is unavailable at the current selection")
	ErrReplacementUnconfirmed = errors.New("replacement could not be confirmed")
	ErrShortcutHeld           = errors.New("keys or mouse buttons still held")
	ErrClipboardVerification  = errors.New("could not verify clipboard for replacement")
	ErrClipboardUnsafe        = errors.New("clipboard cannot be safely preserved")
	ErrClipboardCopySkipped   = errors.New("simulated copy skipped to preserve clipboard")
	ErrProtectedSelection     = errors.New("当前输入受保护，无法读取选中的文字")
	// ErrSelfWindow: the foreground window is the app's own, whose
	// selection is not what a hotkey means to grab.
	ErrSelfWindow = errors.New("the foreground window is the app's own")
	// ErrUnsupported: this platform has no selection grabbing.
	ErrUnsupported = errors.New("selection is not supported on this platform")
)

var errTrySelectionParent = errors.New("native element does not expose selected text")

// readSelectionParents starts only after the focused node misses. Keep each
// acquired parent alive until the walk has advanced past it.
func readSelectionParents[T comparable](ctx context.Context, node T, maxParents int, read func(context.Context, T) (Selection, error), parent func(T) T, release func(T)) (Selection, error) {
	var none, owned T
	defer func() {
		if owned != none {
			release(owned)
		}
	}()
	for range maxParents {
		if err := ctx.Err(); err != nil {
			return Selection{}, err
		}
		next := parent(node)
		if owned != none {
			release(owned)
		}
		owned = next
		if next == none {
			break
		}
		node = next
		if err := ctx.Err(); err != nil {
			return Selection{}, err
		}
		sel, err := read(ctx, node)
		if err != errTrySelectionParent {
			return sel, err
		}
	}
	return Selection{}, errTrySelectionParent
}

type selectionEntryKey struct{}

// WithEntry associates native selection diagnostics with an application entry.
func WithEntry(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, selectionEntryKey{}, id)
}

func logSelection(ctx context.Context, format string, args ...any) {
	entry, _ := ctx.Value(selectionEntryKey{}).(int64)
	log.Printf("selection: entry=%d "+format, append([]any{entry}, args...)...)
}

// Successful restores are covered by the final selection result.
func logCopyResult(ctx context.Context, stage string, err error) {
	if err != nil {
		logSelection(ctx, "clipboard stage=%s err=%v", stage, err)
	} else if stage == "read_without_restore" {
		logSelection(ctx, "clipboard stage=%s", stage)
	}
}

// Grab returns the selection of the foreground app: through UI
// Automation where it answers, else by simulating a copy. It stays
// within ctx's deadline.
func Grab(ctx context.Context) (Selection, error) {
	return grab(ctx)
}

// GrabUIA runs only the native text path (Windows UIA or macOS AX).
// An app without text support reports ErrNoSelection.
func GrabUIA(ctx context.Context) (Selection, error) {
	return grabUIA(ctx)
}

// GrabClipboard runs only the simulated-copy fallback, for the --grab
// debug command.
func GrabClipboard(ctx context.Context) (Selection, error) {
	return grabClipboard(ctx)
}

// Prepare captures the source on the UI thread for a shortcut-triggered read.
func Prepare(shortcut string, protectClipboard bool) func(context.Context) (Selection, error) {
	read, _ := prepare(shortcut, explicitSelection, protectClipboard)
	return read
}

// PreparePassive never prompts for permission or simulates copy in known
// remote desktop clients. Native selection remains available.
func PreparePassive(protectClipboard bool) (read func(context.Context) (Selection, error), check func(context.Context) error) {
	return prepare("", passiveSelection, protectClipboard)
}

// PassiveSelection is a passive read that keeps the simulated copy deferred.
// When Fallback is nil, Selection holds text already read without injecting a
// key. When Fallback is set, no key has been injected yet: calling it performs
// the guarded copy. Callers must only invoke Fallback at click time.
type PassiveSelection struct {
	Selection
	Fallback func(context.Context) (Selection, error)
}

// PreparePassiveDeferred captures the source on the UI thread and returns a
// reader that never injects a copy key. Native UIA/Edit text is returned
// immediately; when only a simulated copy could produce text, Fallback carries
// the guarded copy to run later, on an explicit click.
func PreparePassiveDeferred(protectClipboard bool) (read func(context.Context) (PassiveSelection, error), check func(context.Context) error) {
	return preparePassiveDeferred(protectClipboard)
}
