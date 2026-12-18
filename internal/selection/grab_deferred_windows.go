//go:build windows

package selection

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"
)

// preparePassiveDeferred captures the foreground source on the UI thread and
// returns a keyless reader plus a source check. The reader uses only the native
// UI Automation and Edit paths: it never injects a simulated copy. When neither
// native path yields text, the returned PassiveSelection carries a Fallback
// closure that performs the guarded copy, and only runs when the caller
// decides to (on selection-button click). Keeping the injection out of the
// passive read removes keystrokes from the drag/read phase.
func preparePassiveDeferred(protectClipboard bool) (func(context.Context) (PassiveSelection, error), func(context.Context) error) {
	hwnd, pid, class := foregroundWindow()
	self := pid != 0 && pid == windows.GetCurrentProcessId()
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if self {
			return ErrSelfWindow
		}
		if !sameForeground(hwnd, pid) {
			return ErrSourceChanged
		}
		return nil
	}

	// uiaSel holds the UIA result from the button-show read. A source such as
	// Excel or a PDF may expose a range without text, so the native read misses
	// but still locates the range. The click-time copy must inherit that
	// location for paste-back verification, just as the original grab does.
	// read writes it before the button is shown; fallback reads it afterwards,
	// with the UI-thread hand-off providing the happens-before edge.
	var uiaSel Selection

	// fallback is the only place that injects copy. It re-checks the source
	// captured at prepare time against the foreground at click time, applies
	// the remote-client copy guard, tolerates a foreign clipboard owner on the
	// read path, and reuses the Edit replacement logic.
	fallback := func(ctx context.Context) (Selection, error) {
		if err := check(ctx); err != nil {
			return Selection{}, err
		}
		if err := passiveSelection.checkCopyFallback(ctx, func() bool {
			return windowsRemoteClient(processExecutable(pid))
		}); err != nil {
			return Selection{}, err
		}
		copied, err := grabClipboardFrom(withToleratedClipboardOwner(ctx), hwnd, pid, class, protectClipboard)
		if err == nil && copied.Text != "" {
			copied.uiaLocation, copied.uiaOrigin = uiaSel.uiaLocation, uiaSel.uiaOrigin
			copied.uiaReplacementBlocked = uiaSel.uiaReplacementBlocked
			thread, _ := windowThread(hwnd)
			source := winEdit{window: hwnd, control: threadFocus(thread), pid: pid, thread: thread}
			copied.Replacement = source.replacement(ctx, copied, editSelection{})
		}
		return copied, err
	}

	// read mirrors the native (UIA then Edit) portion of prepare() verbatim.
	// On a native hit it returns the text immediately. On a native miss it
	// returns an empty Selection with Fallback set, so no key is injected until
	// the button is clicked.
	read := func(ctx context.Context) (PassiveSelection, error) {
		logSelection(ctx, "event=source pid=%d self=%t hwnd=%x class=%q", pid, self, hwnd, class)
		if err := check(ctx); err != nil {
			return PassiveSelection{}, err
		}
		var source winEdit
		var capture chan Selection
		var standardEdit bool
		switch class {
		case "ConsoleWindowClass", "mintty", "CASCADIA_HOSTING_WINDOW_CLASS":
			// Terminal selections are for copying, not editing.
		default:
			thread, _ := windowThread(hwnd)
			source = winEdit{window: hwnd, control: threadFocus(thread), pid: pid, thread: thread}
			if wantsReplacement(ctx) {
				capture = make(chan Selection, 1)
			}
			if style, enabled, known := source.editStyle(); known {
				if style&editStylePassword != 0 {
					return PassiveSelection{}, ErrProtectedSelection
				}
				standardEdit = enabled
			}
		}
		sel, err := grabUIAFrom(ctx, pid, capture)
		uiaSel = sel
		if sourceErr := check(ctx); sourceErr != nil {
			return PassiveSelection{}, sourceErr
		}
		var native editSelection
		if standardEdit && sel.Text == "" && !errors.Is(err, ErrProtectedSelection) {
			native, err = source.readEditFallback(ctx)
			if err != nil {
				return PassiveSelection{}, err
			}
			if native.text != "" {
				if sourceErr := check(ctx); sourceErr != nil {
					return PassiveSelection{}, sourceErr
				}
				sel.Text, sel.Via = native.text, "edit"
				logSelection(ctx, "edit hit=range")
			}
		}
		if err == nil && sel.Text != "" {
			if capture != nil {
				sel.Replacement = source.replacement(ctx, sel, native)
			}
			return PassiveSelection{Selection: sel}, nil
		}
		if errors.Is(err, ErrProtectedSelection) {
			return PassiveSelection{}, err
		}
		return PassiveSelection{Fallback: fallback}, nil
	}
	return read, check
}
