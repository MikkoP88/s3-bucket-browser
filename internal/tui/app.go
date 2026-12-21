package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// App is the event loop: it owns the screen and the terminal, reads
// input on a goroutine, coalesces redraws, routes events through the
// modal stack → popup menu → root chain, and restores the terminal no
// matter how it exits. It is also the face's only road to the service
// layer: engine calls ride Go (off the loop, verdict back on it), engine
// events cross the mailbox, and a program that needs the terminal (the
// editor) rides Handoff.
type App struct {
	screen  *Screen
	term    *Terminal
	events  chan Event
	quit    chan struct{}
	quitOne sync.Once

	root  Widget
	onMsg func(AppMsg)

	modals []*Dialog
	menu   *Menu

	// OnQuitRequest is the face's quit guard: Ctrl+Q asks it first, and a
	// face that seats one (the browser's exit ladder — running transfers,
	// unsaved work) either quits or shows its own confirmation. Unset, the
	// key quits directly.
	OnQuitRequest func()

	onPasteTgt func() pasteReceiver // face answers "who gets pasted text now"

	dirty  bool
	frames *frameSink

	// Repaint cap: at most one flush per flushInterval unless the loop
	// was idle (a frame that arrives too soon rides the timer).
	lastFlush    time.Time
	flushTimer   *time.Timer
	flushPending bool

	// Signal etiquette (watchSignals): the loop's exit reason and the
	// channels that feed the resume path.
	exit    *SignalExit
	sigStop func()
	//lint:ignore U1000 unix only — suspend() re-notifies it after the stop; the native Windows staticcheck cannot see signals_unix.go
	sigTstp  chan os.Signal
	watching bool

	// The engine mailbox: service-layer events (api.SetEventSink) arrive
	// on engine goroutines and are drained on the loop — one nudge per
	// burst (MsgEngine), the tick as the safety net for a dropped nudge.
	engMu     sync.Mutex
	engBuf    []EngineEvent
	engPosted atomic.Bool
	onEngine  func(EngineEvent)
	onSettled func()

	// The handoff state: another program holds the terminal.
	handoffActive bool

	// The reader park: the input goroutine must not touch stdin while
	// the terminal belongs to another program.
	readerMu   sync.Mutex
	readerPark *parkReq
}

// ErrLoopClosed is Handoff's answer once the loop has quit.
var ErrLoopClosed = errors.New("event loop closed")

// parkReq is one park of the input goroutine: ack closes when the reader
// has stopped reading, resume closes when it may read again.
type parkReq struct {
	ack, resume chan struct{}
}

// parkTimeout bounds the wait for the reader's ack: a stdin that cannot
// be woken (a pipe on Windows — only a console read is cancelable) parks
// cooperatively, and the handoff proceeds after the wait.
const parkTimeout = 2 * time.Second

// stopSignals ends the OS signal subscriptions (after the loop exits).
func (a *App) stopSignals() {
	if a.sigStop != nil {
		a.sigStop()
		a.sigStop = nil
	}
}

// flushInterval is the repaint cap for a burst of events: the first
// frame paints at once, further frames coalesce onto the next tick —
// a 1000-key paste produces a handful of flushes, never a thousand.
const flushInterval = 16 * time.Millisecond

// NewApp wires the terminal, the screen, and (when asked by env) the
// frame-capture sink the battery reads. The glyph set (UTF-8 or ASCII,
// asciiWanted) and the mouse switch (S3B_TUI_MOUSE=0 disables tracking,
// for terminals where it steals selection) are seated here, once.
func NewApp() (*App, error) {
	setGlyphSet(asciiWanted())
	term := openTerminal()
	w, h := term.Size()
	a := &App{
		term:       term,
		screen:     NewScreen(w, h, os.Stdout),
		events:     make(chan Event, 256),
		quit:       make(chan struct{}),
		flushTimer: time.NewTimer(time.Hour),
	}
	if !a.flushTimer.Stop() {
		<-a.flushTimer.C
	}
	if os.Getenv("S3B_TUI_MOUSE") == "0" {
		a.screen.mouse = false
	}
	if path := os.Getenv("S3B_TUI_FRAMES"); path != "" {
		sink, err := openFrameSink(path)
		if err != nil {
			term.Close()
			return nil, err
		}
		a.frames = sink
		a.screen.FrameCapture = sink.write
	}
	return a, nil
}

// SetRoot seats the face.
func (a *App) SetRoot(w Widget) { a.root = w }

// OnMsg registers the engine-message handler.
func (a *App) OnMsg(fn func(AppMsg)) { a.onMsg = fn }

// Screen exposes the draw surface (face layout + tests).
func (a *App) Screen() *Screen { return a.screen }

// MarkDirty asks for a redraw at the end of the event batch.
func (a *App) MarkDirty() { a.dirty = true }

// Post delivers an engine-side event from any goroutine (blocks only
// while the queue is full; unblocks when the loop quits).
func (a *App) Post(ev Event) {
	select {
	case a.events <- ev:
	case <-a.quit:
	}
}

// TryPost delivers a lossy engine nudge from any goroutine without ever
// blocking: when the queue is full the event is dropped and the call
// answers false. Progress ticks and "state changed" nudges are lossy by
// design — the loop refetches a fresh snapshot on the next one that
// lands, so a dropped nudge never loses a transition (the snapshot law).
func (a *App) TryPost(ev Event) bool {
	select {
	case a.events <- ev:
		return true
	default:
		return false
	}
}

// Quit stops the loop (idempotent).
func (a *App) Quit() { a.quitOne.Do(func() { close(a.quit) }) }

// Quitting reports whether Quit was called.
func (a *App) Quitting() bool {
	select {
	case <-a.quit:
		return true
	default:
		return false
	}
}

// PushModal stacks a dialog (centered; laid out on the next draw).
func (a *App) PushModal(d *Dialog) { a.modals = append(a.modals, d) }

// PopModal removes the top dialog.
func (a *App) PopModal() {
	if n := len(a.modals); n > 0 {
		a.modals = a.modals[:n-1]
	}
}

// TopModal returns the top dialog, if any.
func (a *App) TopModal() *Dialog {
	if n := len(a.modals); n > 0 {
		return a.modals[n-1]
	}
	return nil
}

// OpenMenu seats a context popup; CloseMenu removes it.
func (a *App) OpenMenu(m *Menu) { a.menu = m }
func (a *App) CloseMenu()       { a.menu = nil }

// ── the service-layer bridge ──────────────────────────────────────────────

// EngineEvent is one service-layer event as it crossed into the face:
// the event name and its payload in emission order.
type EngineEvent struct {
	Name string
	Data []any
}

// OnEngineEvent registers the per-event dispatcher; OnSettled registers
// the once-per-drain hook — the snapshot law's seat: after every
// non-empty drain the face refetches one fresh snapshot (transfers,
// tasks), so a nudge dropped by a full queue never loses a transition.
func (a *App) OnEngineEvent(fn func(EngineEvent)) { a.onEngine = fn }
func (a *App) OnSettled(fn func())                { a.onSettled = fn }

// PushEngine appends an engine event from any goroutine and nudges the
// loop — lossy: the nudge may be dropped when the queue is full, the
// event never is (the mailbox holds it until the next drain).
func (a *App) PushEngine(ev EngineEvent) {
	a.engMu.Lock()
	a.engBuf = append(a.engBuf, ev)
	a.engMu.Unlock()
	if !a.engPosted.Swap(true) {
		a.TryPost(AppMsg{Kind: MsgEngine})
	}
}

// drainEngine hands every buffered event to the face on the loop
// goroutine and settles once when anything was handed over.
func (a *App) drainEngine() {
	a.engMu.Lock()
	buf := a.engBuf
	a.engBuf = nil
	a.engPosted.Store(false)
	a.engMu.Unlock()
	if len(buf) == 0 {
		return
	}
	for _, ev := range buf {
		if a.onEngine != nil {
			a.onEngine(ev)
		}
	}
	if a.onSettled != nil {
		a.onSettled()
	}
	a.dirty = true
}

// goResult is MsgGoDone's payload: work's verdict for then.
type goResult struct {
	then func(error)
	err  error
}

// App.Go runs work on its own goroutine — every service-layer call that
// can touch the wire rides this road, never the loop goroutine — and
// hands the verdict to then ON the loop (MsgGoDone rides Post, never the
// lossy road). A panic in work is recovered into the verdict ("internal
// error: …"): a bug answers honestly instead of taking the face down.
func (a *App) Go(work func() error, then func(error)) {
	go func() {
		err := runGuarded(work)
		a.Post(AppMsg{Kind: MsgGoDone, Data: goResult{then: then, err: err}})
	}()
}

// runGuarded runs fn, turning a panic into an honest error verdict.
// goValue is Go for a call that answers a value: work's result crosses
// to then through the closure (the queue's send/receive is the
// happens-before edge), so then runs on the loop with the verdict.
func goValue[T any](a *App, work func() (T, error), then func(T, error)) {
	var v T
	a.Go(func() error {
		var err error
		v, err = work()
		return err
	}, func(err error) { then(v, err) })
}

func runGuarded(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: %v", i18n.T("tui.err.internal"), r)
		}
	}()
	return fn()
}

// handoffReq is MsgHandoff's payload.
type handoffReq struct {
	fn    func() error
	reply chan error
}

// Handoff runs fn ON the loop goroutine with the terminal handed over:
// the alternate screen is left, cooked mode restored, the input reader
// parked (no key typed into fn leaks into the face), and once fn
// returns the face re-enters and repaints. The editor launcher rides
// this road ($EDITOR with inherited stdio). Callable from any
// goroutine; it blocks until fn returned, and answers ErrLoopClosed
// once the loop has quit.
func (a *App) Handoff(fn func() error) error {
	if a.Quitting() {
		return ErrLoopClosed
	}
	req := &handoffReq{fn: fn, reply: make(chan error, 1)}
	a.Post(AppMsg{Kind: MsgHandoff, Data: req})
	return <-req.reply
}

// runHandoff is the loop's side of a handoff: leave the screen, park
// the reader, hand stdin over blocking (what an editor expects), run
// fn right here, then reclaim everything in reverse and repaint.
func (a *App) runHandoff(req *handoffReq) {
	a.handoffActive = true
	a.screen.End()
	a.term.Close()
	a.parkReader()
	a.term.yieldStdin()
	err := runGuarded(req.fn)
	a.term.reclaimStdin()
	a.unparkReader()
	a.term.enterRaw()
	a.screen.Begin()
	a.screen.Invalidate()
	a.handoffActive = false
	req.reply <- err
	a.dirty = true
}

// replyOrphanHandoffs answers every handoff still queued when the loop
// exits, so no goroutine waits forever on a face that is gone.
func (a *App) replyOrphanHandoffs() {
	for {
		select {
		case ev := <-a.events:
			if m, ok := ev.(AppMsg); ok && m.Kind == MsgHandoff {
				m.Data.(*handoffReq).reply <- ErrLoopClosed
			}
		default:
			return
		}
	}
}

// parkReader stops the input goroutine from touching stdin until
// unparkReader: the pause flag flips first, the pending read is woken
// (per-OS: a canceled console read, an expired deadline), and the reader
// acknowledges its park by closing ack.
func (a *App) parkReader() {
	a.readerMu.Lock()
	p := &parkReq{ack: make(chan struct{}), resume: make(chan struct{})}
	a.readerPark = p
	a.readerMu.Unlock()
	a.term.wakeReader()
	select {
	case <-p.ack:
	case <-time.After(parkTimeout):
	}
}

// unparkReader lets the input goroutine read again.
func (a *App) unparkReader() {
	a.readerMu.Lock()
	p := a.readerPark
	a.readerPark = nil
	a.readerMu.Unlock()
	if p != nil {
		close(p.resume)
	}
}

// Run enters the alternate screen and pumps events until Quit. Input
// EOF (the pipe writer closed) also quits — a drained pipe means the
// driving side is done. A termination signal (SIGHUP from a dropped SSH
// session, SIGTERM from the supervisor, SIGINT from kill) ends the loop
// the same way, answered as *SignalExit so the entry point can exit
// 128+signo after its own teardown; the terminal is restored before Run
// returns, whatever the reason.
func (a *App) Run() error {
	a.screen.Begin()
	defer func() {
		a.screen.End()
		a.term.Close()
		a.stopSignals()
		a.replyOrphanHandoffs()
		if a.frames != nil {
			a.frames.Close()
		}
	}()

	go a.readInput()
	a.watchSignals()

	a.resizeRoot()
	a.dirty = true
	a.redraw()

	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-a.quit:
			if a.exit != nil {
				return a.exit
			}
			return nil
		case ev := <-a.events:
			a.handle(ev)
			// Coalesce: drain whatever else is already queued, draw once.
		drain:
			for {
				select {
				case ev := <-a.events:
					a.handle(ev)
				default:
					break drain
				}
			}
			if a.dirty {
				a.redraw()
			}
		case <-a.flushTimer.C:
			// The capped frame's turn: one paint for everything since.
			a.flushPending = false
			if a.dirty {
				a.paint()
			}
		case <-tick.C:
			if a.term.pollSize() {
				w, h := a.term.Size()
				a.screen.Resize(w, h)
				a.resizeRoot()
			}
			// The mailbox's safety net: a nudge dropped by a full
			// queue is caught here, within one tick.
			a.drainEngine()
			if a.onMsg != nil {
				a.onMsg(AppMsg{Kind: MsgTick})
			}
			if a.dirty {
				a.redraw()
			}
		}
	}
}

// SignalExit is Run's return value when a termination signal ended the
// session: nil Error text is never printed by the entry (the exit code
// is the message), Code is the shell convention 128+signo.
type SignalExit struct{ Signal os.Signal }

func (e *SignalExit) Error() string { return "terminated by " + e.Signal.String() }

// Code is the process exit code for the signal (128 + signo).
func (e *SignalExit) Code() int { return 128 + signalNumber(e.Signal) }

// ExitCode answers the exit code the entry point should use for err:
// SignalExit → 128+signo; nil → 0; any other error → 1.
func ExitCode(err error) int {
	var se *SignalExit
	if errors.As(err, &se) {
		return se.Code()
	}
	if err != nil {
		return 1
	}
	return 0
}

// readInput pumps stdin bytes through the parser into the event queue.
// A park (a terminal handoff) wakes the pending read: the reader sees
// the wake (an error or an empty read) with the pause flag set,
// acknowledges, and waits for the resume — the bytes the other program
// typed never reach the face.
func (a *App) readInput() {
	p := &InputParser{}
	buf := make([]byte, 4096)
	for {
		n, err := a.term.in.Read(buf)
		if a.term.woken() && (err != nil || n == 0) {
			// A park wake (canceled console read / expired deadline):
			// ack the pending park and wait it out — and a wake that
			// lands after the park already ended is just swallowed.
			// Neither is ever a quit.
			a.readerMu.Lock()
			park := a.readerPark
			a.readerMu.Unlock()
			if park != nil {
				close(park.ack)
				<-park.resume
			}
			a.term.afterResume()
			continue
		}
		if n > 0 {
			for _, ev := range p.Feed(buf[:n]) {
				if _, isPasteStart := ev.(pasteStart); isPasteStart {
					p.pasting = true
					continue
				}
				a.Post(ev)
			}
		}
		if err != nil {
			a.Quit()
			return
		}
	}
}

// handle routes one event through the chrome chain. The toolkit's own
// messages (signal / suspend / resume / the service-layer bridge) are
// consumed here and never reach the face's onMsg.
func (a *App) handle(ev Event) {
	switch e := ev.(type) {
	case KeyEvent:
		if a.handleKeyChain(e) {
			a.dirty = true
		}
	case MouseEvent:
		if !a.screen.mouse {
			return // S3B_TUI_MOUSE=0: the face never sees the mouse
		}
		if a.handleMouseChain(e) {
			a.dirty = true
		}
	case PasteEvent:
		if ti := a.pasteTarget(); ti != nil {
			ti.HandlePaste(e.Text)
			a.dirty = true
		}
	case ResizeEvent:
		a.screen.Resize(e.W, e.H)
		a.resizeRoot()
		a.dirty = true
	case FocusEvent:
		// focus loss/gain: no-op for now (future: pause redraws)
	case AppMsg:
		switch e.Kind {
		case MsgSignal:
			if sig, ok := e.Data.(os.Signal); ok {
				a.exit = &SignalExit{Signal: sig}
			}
			a.Quit()
		case MsgSuspend:
			a.suspend()
			a.dirty = true
		case MsgResume:
			a.resume()
			a.dirty = true
		case MsgGoDone:
			if r, ok := e.Data.(goResult); ok && r.then != nil {
				r.then(r.err)
			}
			a.dirty = true
		case MsgEngine:
			a.drainEngine()
		case MsgHandoff:
			if req, ok := e.Data.(*handoffReq); ok {
				a.runHandoff(req)
			}
		case MsgClip:
			if text, ok := e.Data.(string); ok {
				a.screen.ClipboardOSC52(text)
			}
		default:
			if a.onMsg != nil {
				a.onMsg(e)
			}
			a.dirty = true
		}
	}
}

// pasteReceiver is the widget that accepts pasted text (TextInput).
type pasteReceiver interface{ HandlePaste(string) }

// OnPasteTarget registers the face's callback answering "who gets
// pasted text right now" (the modal input, else the command bar).
func (a *App) OnPasteTarget(fn func() pasteReceiver) { a.onPasteTgt = fn }

// pasteTarget answers the current paste receiver, if any.
func (a *App) pasteTarget() pasteReceiver {
	if a.onPasteTgt != nil {
		return a.onPasteTgt()
	}
	return nil
}

func (a *App) handleKeyChain(k KeyEvent) bool {
	if m := a.TopModal(); m != nil {
		return m.HandleKey(k)
	}
	if a.menu != nil {
		if k.Key == KeyEsc {
			a.CloseMenu()
			return true
		}
		if a.menu.HandleKey(k) {
			return true
		}
		a.CloseMenu()
		return true
	}
	if a.root != nil && a.root.HandleKey(k) {
		return true
	}
	return a.appKey(k)
}

func (a *App) handleMouseChain(m MouseEvent) bool {
	if d := a.TopModal(); d != nil {
		return d.HandleMouse(m)
	}
	if a.menu != nil {
		x, y, w, h := a.menu.Rect()
		if m.X >= x && m.X < x+w && m.Y >= y && m.Y < y+h {
			return a.menu.HandleMouse(m)
		}
		if m.Type == MousePress {
			a.CloseMenu()
			return true
		}
		return true // motions outside the popup stay popup-owned while open
	}
	if a.root != nil {
		return a.root.HandleMouse(m)
	}
	return false
}

// appKey is the toolkit's own grammar, reached only when no modal, menu
// or face claimed the key: Ctrl+Q quits (through the face's guard when
// one is seated — the browser's exit ladder), Ctrl+Z suspends (unix: raw
// mode keeps ISIG off, so the suspend key arrives here and is emulated).
// Ctrl+C is NOT a quit key here: the desktop face's Copy verb owns it,
// and a terminal habit of "hammer Ctrl+C until it dies" must never end a
// session that has work in flight.
func (a *App) appKey(k KeyEvent) bool {
	if k.Key == KeyRune && k.Rune == 'q' && k.Mod == ModCtrl {
		if a.OnQuitRequest != nil {
			a.OnQuitRequest()
		} else {
			a.Quit()
		}
		return true
	}
	if k.Key == KeyRune && k.Rune == 'z' && k.Mod == ModCtrl && a.canSuspend() {
		a.suspend()
		return true
	}
	return false
}

// Repaint forgets what the terminal last showed so the next loop pass
// redraws everything: the damage diff is dropped and the dirty flag
// raised, so a torn or stale frame (a program that wrote over the alt
// screen, a stray line a background job printed) heals even when no
// event is queued. The :repaint command — the desktop's Ctrl+L, which
// this face spends on the event log drawer; the loop repaints in full
// on its own after a suspend or a resize.
func (a *App) Repaint() {
	a.screen.Invalidate()
	a.dirty = true
}

// resizeRoot stretches the root to the full screen.
func (a *App) resizeRoot() {
	w, h := a.screen.Size()
	if a.root != nil {
		a.root.SetRect(0, 0, w, h)
	}
}

// redraw is the loop's draw request under the repaint cap: a frame that
// arrives within flushInterval of the last flush is deferred to the
// flush timer (one paint covers the whole burst); an idle loop paints
// at once.
func (a *App) redraw() {
	if !a.lastFlush.IsZero() && time.Since(a.lastFlush) < flushInterval {
		a.dirty = true
		if !a.flushPending {
			a.flushPending = true
			a.flushTimer.Reset(flushInterval - time.Since(a.lastFlush))
		}
		return
	}
	a.paint()
}

// paint renders the frame (compose) and flushes the diff.
func (a *App) paint() {
	a.compose()
	a.screen.Flush()
	a.dirty = false
	a.lastFlush = time.Now()
}

// tooSmallReporter is implemented by a root that bails out of layout
// below a size floor (the face draws one message instead of the
// chrome).
type tooSmallReporter interface{ TooSmall() bool }

// compose paints root → menu → modal stack over the dimmed backdrop
// into the back grid. When the root reports the screen too small, no
// menu or modal is drawn over its size message (keys still route to
// whatever is open, so Esc always recovers).
func (a *App) compose() {
	s := a.screen
	s.Clear()
	if a.root != nil {
		a.root.Draw(s)
	}
	if ts, ok := a.root.(tooSmallReporter); ok && ts.TooSmall() {
		return
	}
	w, h := s.Size()
	if a.menu != nil {
		a.menu.Draw(s)
	}
	for _, m := range a.modals {
		s.FillRect(0, 0, w, h, Style{Bg: theme.Overlay})
		m.Layout(w, h)
		m.Draw(s)
	}
}

// ── frame sink ────────────────────────────────────────────────────────────

// frameSink appends every flushed frame as one JSONL record — the
// battery's oracle: write keys to the pipe, read frames as text.
type frameSink struct {
	f *os.File
}

type frameRecord struct {
	Frame int      `json:"frame"`
	W     int      `json:"w"`
	H     int      `json:"h"`
	Lines []string `json:"lines"`
}

func openFrameSink(path string) (*frameSink, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &frameSink{f: f}, nil
}

func (fs *frameSink) write(frame, w, h int, lines []string) {
	b, err := json.Marshal(frameRecord{Frame: frame, W: w, H: h, Lines: lines})
	if err != nil {
		return
	}
	fs.f.Write(append(b, '\n'))
}

func (fs *frameSink) Close() { fs.f.Close() }
