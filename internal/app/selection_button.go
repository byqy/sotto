package app

import (
	"context"
	"errors"
	"log"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"sotto/internal/platform"
	"sotto/internal/selection"
	"sotto/resources"
)

const (
	selectionButtonSize        = 30
	selectionButtonIdleTimeout = 30 * time.Second
)

var selectionButtonIcon = ui.MustParseSVG(resources.SelectionButtonMark)

// The selection button and its pending probe belong to the main thread.
type selectionButton struct {
	win           *mygo.Window
	expiry        *time.Timer
	watch         *selectionButtonWatch
	cancel        context.CancelFunc
	pending       *confirmedButtonSelection
	gesture       selectionButtonGesture
	ignoreThrough uint64
}

type selectionButtonWatch struct {
	stop             func()
	version          atomic.Uint64
	lastCancel       atomic.Uint64
	lastSourceChange atomic.Uint64
}

type selectionPointerInput struct {
	selection.SelectionPointer
	version uint64
}

func (a *application) updateSelectionButton() {
	b := &a.selectionButton
	if !a.settings().Selection.ShowButton {
		b.shutdown()
		return
	}
	if b.watch != nil || a.isQuitting() {
		return
	}
	watch := &selectionButtonWatch{}
	input := make(chan selectionPointerInput, 32)
	done := make(chan struct{})
	stop, err := selection.WatchSelectionPointer(func(event selection.SelectionPointer) {
		watch.enqueue(input, event)
	})
	if err != nil {
		if !errors.Is(err, selection.ErrUnsupported) {
			log.Printf("watch selection button input: %v", err)
		}
		return
	}
	watch.stop = func() { close(done); stop() }
	b.watch = watch
	b.ignoreThrough = 0
	go func() {
		for {
			select {
			case <-done:
				return
			case event := <-input:
				mygo.RunOnMain(func() { a.handleSelectionPointer(watch, event) })
			}
		}
	}()
}

func (watch *selectionButtonWatch) enqueue(input chan<- selectionPointerInput, event selection.SelectionPointer) {
	next := selectionPointerInput{SelectionPointer: event, version: watch.version.Add(1)}
	switch event.Kind {
	case selection.SelectionPointerCancel:
		watch.invalidateThrough(next.version)
	case selection.SelectionPointerSourceChanged:
		watch.lastSourceChange.Store(next.version)
	}
	select {
	case input <- next:
		return
	default:
	}

	// A dropped edge makes pending input ambiguous. Publish the same
	// invalidation used for keyboard, scroll, and foreground changes.
	watch.invalidateThrough(next.version)
	select {
	case input <- next:
	default: // Queued input will apply the invalidation when the UI catches up.
	}
}

func (watch *selectionButtonWatch) invalidateThrough(version uint64) {
	for previous := watch.lastCancel.Load(); previous < version; previous = watch.lastCancel.Load() {
		if watch.lastCancel.CompareAndSwap(previous, version) {
			return
		}
	}
}

func (b *selectionButton) dismiss() {
	if b.watch != nil {
		b.ignoreThrough = b.watch.version.Load()
	}
	b.resetGesture()
}

func (b *selectionButton) resetGesture() {
	b.hide()
	b.gesture = selectionButtonGesture{}
}

func (b *selectionButton) hide() {
	b.discardSelection()
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	if b.win != nil {
		b.win.Hide()
	}
}

func (b *selectionButton) discardSelection() {
	b.pending.release()
	b.pending = nil
}

// Window events and posted expiry checks run on the main thread. Repeated
// input while hidden does not restart the deadline.
func (b *selectionButton) expireAfterHide(post func(func()), destroy func()) {
	if b.expiry != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(selectionButtonIdleTimeout, func() {
		post(func() {
			if b.expiry == timer {
				b.expiry = nil
				destroy()
			}
		})
	})
	b.expiry = timer
}

func (b *selectionButton) cancelExpiry() {
	if b.expiry != nil {
		b.expiry.Stop()
		b.expiry = nil
	}
}

func (b *selectionButton) shutdown() {
	b.dismiss()
	if b.watch != nil {
		b.watch.stop()
		b.watch = nil
	}
	if b.win != nil {
		b.win.Destroy()
		b.win = nil
	}
}

func (a *application) handleSelectionPointer(watch *selectionButtonWatch, event selectionPointerInput) {
	b := &a.selectionButton
	if b.watch != watch || a.isQuitting() || !b.acceptPointerInput(event.version) {
		return
	}
	if event.Kind == selection.SelectionPointerSourceChanged {
		b.hide()
		b.gesture.update(event.SelectionPointer)
		return
	}
	event.Point = selection.SelectionPointerScreenPoint(event.Point)
	if b.win != nil && b.win.IsVisible() && selectionButtonContains(b.win.Bounds(), event.Point) {
		return
	}
	if event.Kind == selection.SelectionPointerDown {
		b.hide()
	}
	if !b.gesture.update(event.SelectionPointer) || event.version != watch.version.Load() {
		return
	}

	// Give the source app time to commit the selection after mouse-up.
	// Cancellation covers a new gesture, a hotkey entry, and shutdown.
	ctx, cancel := context.WithDeadline(context.Background(), event.At.Add(selectionReadTimeout))
	b.cancel = cancel
	cfg := a.settings()
	read, checkSource := selection.PreparePassiveDeferred(cfg.Selection.ProtectClipboard)
	if !cfg.Translation.IsMinimal() {
		ctx = selection.WithReplacement(ctx)
	}
	go func() {
		defer cancel()
		ps, ok := readSelectionForButton(ctx, read)
		if !ok {
			return
		}
		mygo.RunOnMain(func() {
			if b.watch == watch && !a.isQuitting() && checkSource(ctx) == nil && event.version == watch.version.Load() {
				var pending *confirmedButtonSelection
				if ps.Fallback != nil {
					pending = watch.confirmedDeferredSelection(event.version, ps, checkSource)
				} else {
					pending = watch.confirmedSelection(event.version, ps.Selection, checkSource)
				}
				a.showSelectionButton(event.Point, pending)
				ps.Replacement = nil
			}
		})
		// RunOnMain can drop an invocation after the UI loop has stopped.
		ps.Replacement.Close()
	}()
}

func (b *selectionButton) acceptPointerInput(version uint64) bool {
	if canceled := b.watch.lastCancel.Load(); canceled > b.ignoreThrough {
		b.ignoreThrough = canceled
		b.resetGesture()
	}
	return version > b.ignoreThrough
}

func readSelectionForButton(ctx context.Context, read func(context.Context) (selection.PassiveSelection, error)) (selection.PassiveSelection, bool) {
	// A low-level mouse hook can report mouse-up before the app handles it.
	// Read once so a missing selection can trigger at most one simulated copy.
	select {
	case <-ctx.Done():
		return selection.PassiveSelection{}, false
	case <-time.After(75 * time.Millisecond):
	}
	if ctx.Err() != nil {
		return selection.PassiveSelection{}, false
	}
	ps, err := read(ctx)
	if err != nil || ctx.Err() != nil {
		ps.Replacement.Close()
		return selection.PassiveSelection{}, false
	}
	// A deferred read has no text yet: the button still appears so a click can
	// perform the guarded copy. A native read must have usable text.
	if ps.Fallback == nil && selectionText(ps.Text) == "" {
		ps.Replacement.Close()
		return selection.PassiveSelection{}, false
	}
	return ps, true
}

type confirmedButtonSelection struct {
	selection selection.Selection
	fallback  func(context.Context) (selection.Selection, error)
	check     func(context.Context) error
}

// confirmationCheck is the click-time source validation shared by native and
// deferred selections. It rejects a stale source or any input that
// invalidated the selection before the click was processed.
func (watch *selectionButtonWatch) confirmationCheck(version uint64, checkSource func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := checkSource(ctx); err != nil {
			return err
		}
		// An input event can invalidate the selection before its dismissal
		// is processed on the UI thread.
		if max(watch.lastCancel.Load(), watch.lastSourceChange.Load()) > version {
			return selection.ErrSourceChanged
		}
		return nil
	}
}

func (watch *selectionButtonWatch) confirmedSelection(version uint64, sel selection.Selection, checkSource func(context.Context) error) *confirmedButtonSelection {
	return &confirmedButtonSelection{selection: sel, check: watch.confirmationCheck(version, checkSource)}
}

// confirmedDeferredSelection keeps the click-time fallback. No key has been
// injected yet; grab invokes the fallback only at click time.
func (watch *selectionButtonWatch) confirmedDeferredSelection(version uint64, ps selection.PassiveSelection, checkSource func(context.Context) error) *confirmedButtonSelection {
	return &confirmedButtonSelection{
		selection: ps.Selection,
		fallback:  ps.Fallback,
		check:     watch.confirmationCheck(version, checkSource),
	}
}

func (s *confirmedButtonSelection) grab(ctx context.Context) (selection.Selection, error) {
	if err := s.check(ctx); err != nil {
		s.release()
		return selection.Selection{}, err
	}
	if s.fallback != nil {
		// The guarded copy runs here, at click time, never during the read.
		sel, err := s.fallback(ctx)
		if err != nil {
			s.release()
			return selection.Selection{}, err
		}
		return sel, nil
	}
	sel := s.selection
	s.selection.Replacement = nil
	return sel, nil
}

func (s *confirmedButtonSelection) release() {
	if s != nil {
		s.selection.Replacement.Close()
		s.selection.Replacement = nil
	}
}

func (a *application) showSelectionButton(point mygo.Point, pending *confirmedButtonSelection) {
	b := &a.selectionButton
	if b.win == nil {
		var w *mygo.Window
		translate := func() {
			if b.win == w && w.IsVisible() && b.pending != nil && a.settings().Selection.ShowButton && !a.isQuitting() {
				// Transfer ownership before the entry dismisses the button.
				pending := b.pending
				b.pending = nil
				if pending.fallback != nil {
					a.startDeferredSelection(pending)
				} else {
					a.startEntryWithSelection("selection", pending.grab)
				}
			}
		}
		w = mygo.NewWindow(mygo.WindowOptions{
			Title: "划词翻译", Hidden: true, Panel: true,
			Width: selectionButtonSize, Height: selectionButtonSize, UseContentSize: true,
			Frameless: true, DisableResize: true, Transparent: true,
			// MyGo's internal/windows/window.go adds SWP_NOMOVE in wmWindowPosChanging
			// for immovable windows, which also blocks our SetPosition call.
			DisableMove:   runtime.GOOS == "darwin",
			DisableShadow: true,
			Content:       ui.View(func(c *ui.Context) { renderSelectionButton(c, translate) }),
		})
		if err := platform.ConfigureSelectionButtonWindow(w, translate); err != nil {
			log.Printf("configure selection button window: %v", err)
			pending.release()
			w.Destroy()
			return
		}
		b.win = w
		w.OnHide(func() { b.expireAfterHide(mygo.RunOnMain, w.Destroy) })
		w.OnShow(b.cancelExpiry)
		w.OnClosed(func() {
			if b.win == w {
				b.cancelExpiry()
				b.win = nil
				b.discardSelection()
			}
		})
	}
	work := mygo.Screen.DisplayNearestPoint(point).WorkArea
	position := selectionButtonPosition(point, work)
	b.discardSelection()
	b.pending = pending
	b.win.SetPosition(position.X, position.Y)
	b.win.ShowInactive()
}

func renderSelectionButton(c *ui.Context, translate func()) {
	c.Root().Background(ui.Transparent)
	theme := c.Theme()
	button := ui.ButtonBase(c).Fill().Center().Label("翻译选中文字").OnClick(translate)
	background := theme.Surface
	if button.Hovered() {
		background = theme.SurfaceHover
	}
	button.Children(func() {
		ui.Box(c).Size(20, 20).Center().Radius(5).Background(background).Border(1, theme.Border).Children(func() {
			ui.Icon(c, selectionButtonIcon).Size(14, 14).TextColor(theme.Text)
		})
	})
}

type selectionButtonGesture struct {
	down    selection.SelectionPointer
	lastTap selection.SelectionPointer
}

func (g *selectionButtonGesture) update(event selection.SelectionPointer) bool {
	if event.Kind == selection.SelectionPointerSourceChanged {
		// A drag that starts in an inactive app can give it focus on mouse-down.
		g.lastTap = selection.SelectionPointer{}
		return false
	}
	if event.Kind == selection.SelectionPointerDown {
		g.down = event
		return false
	}
	if event.Kind != selection.SelectionPointerUp || g.down.At.IsZero() {
		return false
	}
	from := g.down.Point
	g.down = selection.SelectionPointer{}
	if !selectionButtonNear(from, event.Point, 5) {
		g.lastTap = selection.SelectionPointer{}
		return true
	}
	previous := g.lastTap
	g.lastTap = event
	gap := event.At.Sub(previous.At)
	return gap > 0 && gap <= 500*time.Millisecond && selectionButtonNear(previous.Point, event.Point, 5)
}

func selectionButtonNear(a, b mygo.Point, distance int) bool {
	dx, dy := a.X-b.X, a.Y-b.Y
	return dx >= -distance && dx <= distance && dy >= -distance && dy <= distance
}

func selectionButtonContains(bounds mygo.Rectangle, point mygo.Point) bool {
	return point.X >= bounds.X && point.X < bounds.X+bounds.Width &&
		point.Y >= bounds.Y && point.Y < bounds.Y+bounds.Height
}

func selectionButtonPosition(point mygo.Point, work mygo.Rectangle) mygo.Point {
	const gap = 8
	x, y := point.X+gap, point.Y+gap
	if x+selectionButtonSize > work.X+work.Width {
		x = point.X - gap - selectionButtonSize
	}
	if y+selectionButtonSize > work.Y+work.Height {
		y = point.Y - gap - selectionButtonSize
	}
	if work.Width > 0 && work.Height > 0 {
		x = max(work.X, min(x, work.X+work.Width-selectionButtonSize))
		y = max(work.Y, min(y, work.Y+work.Height-selectionButtonSize))
	}
	return mygo.Point{X: x, Y: y}
}
