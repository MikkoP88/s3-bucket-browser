package tui

import (
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/appsettings"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/listing"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

const (
	toastTTL = 4 * time.Second

	// Layout floor: below this the chrome is not laid out at all — the
	// face draws one message (and the App draws no menu or modal over
	// it) instead of a torn grid. S3B_TUI_SIZE below the floor is not
	// honored (term.sizeOverride).
	minCols = 40
	minRows = 8

	// logRing is the event log the Ctrl+L drawer (A2) reads: the last
	// logRing service lines, oldest dropped.
	logRing = 500

	// staleKeep bounds the retired-stream memory: a page from a stream
	// canceled this many reloads ago cannot still be in flight.
	staleKeep = 32

	// streamFoldCap is the A1 scale law for streamed S3 listings: every
	// page re-projects the grid while the listing is under this many
	// entries (first rows appear as they land), and beyond it the grid
	// re-projects once at Done — a 150k-key prefix is 150 pages, and
	// 150 growing re-projections of 150k rows would stall the loop.
	// C5 replaces this with the GUI's sliding window.
	streamFoldCap = 20000

	// logDrawerLines is how many of the ring the Ctrl+L drawer shows at
	// most (its window scrolls with the ring's tail: the newest line is
	// always the bottom one).
	logDrawerLines = 500
)

// statusHints is the status bar's key-hint strip in its order: the key
// cap and the translation key of the word it does. The caps are the keys
// themselves (never translated); the words ride the dictionaries (the
// word column is a key the translation law checks).
var statusHints = []struct{ keys, word string }{
	{keys: "f1", word: "tui.hint.help"}, {keys: "f2", word: "tui.hint.rename"}, {keys: "f7", word: "tui.hint.mkdir"}, {keys: "del", word: "tui.hint.delete"},
	{keys: "u", word: "tui.hint.upload"}, {keys: "d", word: "tui.hint.download"}, {keys: "c", word: "tui.hint.copy"}, {keys: "v", word: "tui.hint.paste"},
	{keys: "f3", word: "tui.hint.xfers"}, {keys: "ctrl+l", word: "tui.hint.log"}, {keys: "q", word: "tui.hint.quit"},
}

// statusHintsLine is the status bar's key-hint strip, built from the
// active glyph set so the ASCII face stays pure ASCII.
func statusHintsLine() string {
	parts := make([]string, len(statusHints))
	for i, h := range statusHints {
		parts[i] = " " + h.keys + " " + i18n.T(h.word) + " "
	}
	return strings.Join(parts, string(glSep))
}

// titleTables seats the source rail's and the listing's titles and column
// heads in the seated language — at the boot and at a language switch.
func (b *Browser) titleTables() {
	b.src.Title = i18n.T("search.scope")
	b.src.Cols[0].Title = i18n.T("col.source")
	b.grid.Cols[0].Title = i18n.T("col.name")
	b.grid.Cols[1].Title = i18n.T("col.size")
	b.grid.Cols[2].Title = i18n.T("tui.col.modified")
}

// Panel focus: Tab walks the listing → the source rail → the transfers
// panel (when open) → the tasks panel (when open) → the listing. A
// panel's keys act on its selected row; everything else stays the
// face's grammar (the quit keys included).
const (
	panelNone = iota
	panelXfer
	panelTasks
	panelLog // the Ctrl+L drawer: a rect for the hit test only, never a focus stop

	// stopRail is the source rail's stop on the Tab cycle — the rail is
	// not a panel, so it carries a sentinel below every panel id.
	stopRail = -1
)

// Browser is the interactive face: a source rail on the left, the
// current listing on the right, a dim status bar of key hints, a ':'
// command bar, a '/' filter, and the GUI's verb grammar — F2 rename,
// Del delete, F7 new folder, uploads and downloads with live progress,
// Alt+Enter properties. It rides the one service the desktop face binds
// (pkg/api): every verb is the service's verb, so every law the GUI gets
// from it — the conflict policy, the delete ladders, read-only guards,
// the event log — is the TUI's law too.
//
// Concurrency law (the loop law): every service call runs inside App.Go
// on a worker goroutine and never touches face state; verdicts cross
// back as MsgGoDone envelopes, service events cross through the engine
// mailbox, and every mutation happens on the loop goroutine (event
// handlers, onMsg, onEngine, settled). The instant allow-list
// (ListSources, SetViewSource, CancelList, ActiveTransfers, …) is the
// only road that calls the service from the loop; looplaw_test.go pins
// both halves at the source level.
type Browser struct {
	BaseWidget
	app *App
	svc *api.App

	src  *Table // source rail
	grid *Table // listing
	pane bool   // false = listing focused, true = sources focused

	sources []profile.Source // the service's public (masked) views, sorted by name
	sel     int
	dialed  bool   // a source is seated (dial succeeded) — verbs need a seat
	s3      bool   // the seated source is S3
	bucket  string // S3 only; "" = account-wide bucket view
	prefix  string

	// S3 prefixes are kept without the leading slash ("" = bucket root,
	// "photos/" inside); remote prefixes are "/"-anchored paths.
	entries []listing.Entry
	view    []listing.Entry // filtered + sorted projection the grid shows
	sortCol int             // 0 name, 1 size, 2 modified
	sortAsc bool
	loading bool
	listSeq int // stale-listing guard
	// listToken is the live listing stream ("" when none). A stream
	// whose token the face has retired — canceled, or started for a
	// view that moved on — is remembered in stale so its late pages
	// can never be adopted by the next listing of the same view.
	listToken string
	// pending holds pages that outran their stream's start verdict (the
	// stream goroutine can emit before the worker returns the token):
	// they fold in once the verdict names the live stream.
	pending []api.ListPage
	stale   []string

	filter     string
	filterPrev string
	filtering  bool
	filterIn   *TextInput

	cmdOpen bool
	cmdIn   *TextInput

	toast    string // the standing toast, seated in the glyph set of its flash
	toastRaw string // the same line as flashed — a glyph-set change re-seats it
	toastOk  bool
	toastT   time.Time
	// greetAfter re-seats the empty-rail greeting once the acceptance toast
	// expires: the gate's boot flashed it behind the modal, and a user who
	// just unlocked an empty face should not land on a silent status line.
	greetAfter bool
	// toastGreet: the toast standing is the empty-rail greeting (the
	// legacy count re-seats it once the old store has been read); any
	// other flash clears it.
	toastGreet bool

	panel   int // panelNone | panelXfer | panelTasks — which bottom panel holds the keys
	xfer    []*xferRow
	xferOn  bool
	xferSel int // the transfers panel's selected row, -1 when none
	xferOff int // its viewport fold
	taskOn  bool
	tasks   []api.TaskInfo // the service's merged task snapshot (every job + every tracked task)
	taskSel int
	taskOff int
	logOn   bool // the Ctrl+L event-log drawer
	clip    []clipEntry
	clipDir string // the prefix the clipboard was copied from (the same-folder refusal)

	logs         []api.LogLine        // the event log ring
	legacyN      int                  // on-disk legacy source count; -1 until counted
	reloadWanted bool                 // a change nudge or a landing job: re-list on settle
	pf           api.ProfileFileState // the profile-file session marker (refreshPf, on every sources refresh)
	prefs        appsettings.TUIPrefs // the terminal face's persisted preferences (settings.go; read at boot, written on Save)

	clipMu   sync.Mutex
	clipText string // the OS-clipboard road's in-process buffer (OSC 52's twin)

	// The navigation history (Alt+Left back, Alt+Right forward): every seat
	// the user left, by source NAME (indices shift when sources come and
	// go), with its bucket and prefix; histAt is the current seat (-1
	// before the first). Written on the loop goroutine only.
	hist   []histEntry
	histAt int

	lastAction string // the key map line the dispatch last ran (keymap_test reads it)

	version string
}

// histEntry is one seat in the navigation history.
type histEntry struct{ src, bucket, prefix string }

// clipEntry is one copied S3 object awaiting paste.
type clipEntry struct{ bucket, key, name string }

// xferRow is one transfer in the panel, mirror of one service job: it
// seats at the gesture (ID empty until the start call answers) and from
// then on the job snapshot drives it. Created and mutated on the loop
// goroutine only.
type xferRow struct {
	ID     string
	Label  string
	Sent   int64
	Totl   int64
	Files  string // "done/total files" once the job names them
	Done   bool
	Cancel bool
	Paused bool
	Err    string
}

// live reports a row whose job is still running (the panel's pause,
// cancel and retry verbs key on it).
func (x *xferRow) live() bool { return x.ID != "" && !x.Done && x.Err == "" && !x.Cancel }

// settledFailed reports a row whose job ended with failures or a cancel
// and so has something RetryTransfer can resubmit.
func (x *xferRow) settledFailed() bool { return x.ID != "" && (x.Err != "" || x.Cancel) }

// listResult is the MsgList payload of the non-streamed listings (the
// account's buckets, remote folders).
type listResult struct {
	seq     int
	entries []listing.Entry
	err     error
}

// deleteAsk is the delete dialog's payload: the victims, the preview
// that is counted off-loop, and — above the force threshold — the typed
// confirmation the Delete button demands. Written on the loop goroutine
// only (the count phase hands its verdict over goValue's channel).
type deleteAsk struct {
	ents     []listing.Entry
	preview  string // the counts line ("" until the preview lands)
	err      string // the preview failed: nothing can be deleted
	escalate bool   // L2: the typed "delete" is required
	ready    bool   // the count landed — Delete is armed
	ti       *TextInput
}

// deletePreview is the count phase's verdict: the counts line and whether
// the act needs the typed escalation.
type deletePreview struct {
	line     string
	escalate bool
}

// NewBrowser builds the face; version lands in the header.
func NewBrowser(app *App, svc *api.App, version string) *Browser {
	b := &Browser{
		app:     app,
		svc:     svc,
		sortAsc: true,
		prefix:  "/",
		legacyN: -1,
		xferSel: -1,
		taskSel: -1,
		histAt:  -1,
		version: version,
	}

	b.src = NewTable("", Column{Flex: true})
	b.src.OnActivate = func(r *Row) { b.pickSourceByRow(r) }

	b.grid = NewTable("",
		Column{Flex: true},
		Column{Width: 10, Right: true},
		Column{Width: 16, Right: true},
	)
	b.titleTables()
	b.grid.Multi = true
	b.grid.OnActivate = func(*Row) { b.openEntry() }
	b.grid.OnHeader = func(col int) { b.sortBy(col) }

	b.cmdIn = &TextInput{Prompt: ":", Focused: true}
	b.cmdIn.OnSubmit = func(v string) { b.runCommand(v) }
	b.cmdIn.OnCancel = func() { b.cmdOpen = false }
	b.filterIn = &TextInput{Prompt: "/", Focused: true}
	b.filterIn.OnChange = func(v string) { b.filter = v; b.applyView() }
	b.filterIn.OnSubmit = func(v string) { b.setFilter(v) }
	b.filterIn.OnCancel = func() {
		b.filter = b.filterPrev
		b.filtering = false
		b.applyView()
	}

	app.OnMsg(b.onMsg)
	app.OnEngineEvent(b.onEngine)
	app.OnSettled(b.settled)
	app.OnQuitRequest = b.requestQuit // every quit key rides the exit guard
	app.OnPasteTarget(func() pasteReceiver {
		if ti := b.activeInput(); ti != nil {
			return ti
		}
		return nil
	})

	b.refreshSources()
	if len(b.sources) > 0 {
		b.dial(0)
	} else {
		b.greet()
		goValue(app, legacySources, func(srcs []profile.Source, err error) {
			if err != nil {
				return // the hint stays; :import-legacy reports the error itself
			}
			b.legacyN = len(srcs)
			if len(b.sources) == 0 && b.toastGreet {
				b.greet()
			}
		})
	}
	return b
}

// noSourcesHint is the empty-rail greeting: what seats a source in this
// face, with the on-disk count once it is known.
func (b *Browser) noSourcesHint() string {
	if b.legacyN > 0 {
		return i18n.N("tui.hint.noSourcesCounted", b.legacyN)
	}
	return i18n.T("tui.hint.noSources")
}

// greet flashes the empty-rail greeting and remembers that the toast
// standing is the greeting, so the legacy count can re-seat it once the
// old store has been read.
func (b *Browser) greet() {
	b.flash(b.noSourcesHint(), false)
	b.toastGreet = true
}

// Close retires the live listing (called once the loop exits).
func (b *Browser) Close() { b.cancelList() }

// ── drawing ───────────────────────────────────────────────────────────────

func (b *Browser) Draw(s *Screen) {
	if b.TooSmall() {
		s.Text(0, 0, i18n.T("tui.tooSmall"), stDanger())
		s.Text(0, 1, i18n.T("tui.needSize", "w", minCols, "h", minRows), stDim())
		return
	}
	w, h := s.Size()
	// A panel a resize squeezed out releases the keys here too — the
	// paint and the key router must agree on what holds focus.
	if b.panel != panelNone && !b.panelVisible(b.panel) {
		b.panel, b.pane = panelNone, false
	}
	// The bottom panels stack above the status bar — transfers, tasks,
	// the log drawer — each sized to its rows under a shared budget that
	// keeps the listing the larger part of the face whatever is open.
	xferH, taskH, logH := b.panelHeights(h)
	bodyH := h - 2 - xferH - taskH - logH

	// Header: identity, breadcrumb, the profile-file session marker (the
	// desktop's status pill), version.
	s.Text(1, 0, " s3b ", stAccent().Bold())
	mark := truncateFits(b.pfMarker(), max(w/3, 10))
	crumbW := w - StringWidth(" s3b ") - StringWidth(b.version) - 10
	if mark != "" {
		crumbW -= StringWidth(mark) + 2
	}
	s.Text(7, 0, truncateFits(b.crumb(), crumbW), stDim())
	if mark != "" {
		st := stInfo()
		if b.pf.Dirty || !b.pf.Open {
			st = stWarn() // unsaved: the marker is a warning, not a fact
		}
		s.TextRight(w-4-StringWidth(b.version), 0, mark, st)
	}
	s.TextRight(w-2, 0, b.version+" ", stDim())

	// Source rail + listing.
	railW := min(30, max(w/4, 18, StringWidth(b.src.Title)+6)) // the rail's title whole in the seated language (the box's title budget)
	b.src.SetRect(0, 1, railW, bodyH)
	b.src.Focused = b.pane && b.panel == panelNone
	b.src.Draw(s)

	b.grid.SetRect(railW, 1, w-railW, bodyH)
	b.grid.Focused = !b.pane && b.panel == panelNone
	b.grid.Title = i18n.T("objects")
	if b.loading {
		b.grid.Title = i18n.T("objects") + " " + string(glSep) + " " + i18n.T("loading")
	} else if b.filter != "" {
		b.grid.Title = i18n.T("objects") + " " + string(glSep) + " " + b.filter
	}
	b.grid.Draw(s)

	// The panels, bottom-up: tasks, transfers, the log drawer.
	y := h - 1
	if taskH > 0 {
		y -= taskH
		bx := Box{BaseWidget: BaseWidget{x: 0, y: y, w: w, h: taskH}, Title: i18n.T("tasks.title"), Hint: accelerator("tasks"), Focused: b.panel == panelTasks}
		bx.Draw(s)
		ix, iy, iw, _ := bx.Inner()
		visible := taskH - 2
		b.taskOff = clampWindow(b.taskOff, b.taskSel, len(b.tasks), visible)
		for vi := range min(visible, len(b.tasks)-b.taskOff) {
			ti := b.taskOff + vi
			if ti < 0 || ti >= len(b.tasks) {
				break
			}
			yy := iy + vi
			if ti == b.taskSel {
				s.FillRect(ix, yy, iw, 1, stSel())
			}
			b.drawTask(s, ix, yy, iw, &b.tasks[ti], ti == b.taskSel)
		}
	}
	if xferH > 0 {
		y -= xferH
		bx := Box{BaseWidget: BaseWidget{x: 0, y: y, w: w, h: xferH}, Title: i18n.T("transfer.managerTitle"), Hint: accelerator("transfers"), Focused: b.panel == panelXfer}
		bx.Draw(s)
		ix, iy, iw, _ := bx.Inner()
		visible := xferH - 2
		b.xferOff = clampWindow(b.xferOff, b.xferSel, len(b.xfer), visible)
		for vi := range min(visible, len(b.xfer)-b.xferOff) {
			xi := b.xferOff + vi
			if xi < 0 || xi >= len(b.xfer) {
				break
			}
			xr := b.xfer[xi]
			yy := iy + vi
			if xi == b.xferSel {
				s.FillRect(ix, yy, iw, 1, stSel())
			}
			st := stPlain()
			if xi == b.xferSel {
				st = stSel()
			}
			switch {
			case xr.Err != "":
				st = stDanger()
			case xr.Done:
				st = stOk()
			case xr.Paused:
				st = stWarn()
			}
			label := truncateFits(asciiSafe(xr.Label), iw/2)
			s.Text(ix, yy, label, st)
			// The row's right edge: the verdict or progress, then the
			// file count before it when the job counts files.
			tail := xferTail(xr)
			filesW := 0
			if xr.Files != "" {
				filesW = StringWidth(xr.Files) + 2
			}
			barW := iw - StringWidth(label) - 16 - filesW
			if barW > 4 && xr.Totl > 0 {
				drawProgress(s, ix+iw-barW-13-filesW, yy, barW, float64(xr.Sent)/float64(xr.Totl))
			}
			if xr.Files != "" {
				s.TextRight(ix+iw-2-StringWidth(tail)-2, yy, xr.Files, stDim())
			}
			s.TextRight(ix+iw-2, yy, tail, stDim())
		}
	}
	if logH > 0 {
		y -= logH
		bx := Box{BaseWidget: BaseWidget{x: 0, y: y, w: w, h: logH}, Title: i18n.T("tui.panel.log"), Hint: accelerator("log"), Focused: false}
		bx.Draw(s)
		ix, iy, iw, _ := bx.Inner()
		// The ring's tail, newest at the bottom — the line a verdict just
		// wrote is always the last one under the eye.
		tail := b.logs
		if len(tail) > logH-2 {
			tail = tail[len(tail)-(logH-2):]
		}
		lw := min(34, iw/2) // the stamp/scope column; the message takes the rest
		for i, l := range tail {
			st := stDim()
			switch l.Level {
			case api.LogError:
				st = stDanger()
			case api.LogWarn:
				st = stWarn()
			}
			line := l.Time.Format("15:04:05") + " " + l.Level + " " + l.Scope
			if l.Source != "" {
				line += " " + l.Source
			}
			s.Text(ix, iy+i, truncateFits(line, lw), st)
			s.Text(ix+lw+2, iy+i, truncateFits(asciiSafe(l.Message), iw-lw-2), st)
		}
	}

	b.drawStatus(s, w, h)
}

// Panel geometry: every open bottom panel is guaranteed its frame, a
// header and one row; no panel grows past panelMaxH rows (it folds).
const (
	panelMinH = 3
	panelMaxH = 8
)

// panelHeights answers the three bottom panels' heights at screen height
// h: each open panel asks for its rows plus the frame, and the stack
// shares a budget of three fifths of the chrome-free height so the
// listing never becomes the smaller part of the face while every open
// panel keeps its minimum. The transfers panel is served first — the
// thing the user just started — then the tasks, then the log; what a
// panel cannot get within the budget it yields in that same order, and
// a panel the size squeezed out entirely (height 0) is not drawn and
// cannot hold the keys (panelVisible).
func (b *Browser) panelHeights(h int) (xferH, taskH, logH int) {
	room := h - 2 - panelMinH // the listing keeps three rows whatever is open
	if room < 0 {
		room = 0
	}
	budget := min(room, (h-2)*3/5)
	want := func(rows int) int { return min(max(rows, 1)+2, panelMaxH) }
	var wants []int
	if b.xferOn && len(b.xfer) > 0 {
		wants = append(wants, want(len(b.xfer)))
	} else {
		wants = append(wants, 0)
	}
	if b.taskOn {
		wants = append(wants, want(len(b.tasks)))
	} else {
		wants = append(wants, 0)
	}
	if b.logOn {
		wants = append(wants, want(min(len(b.logs), logDrawerLines)))
	} else {
		wants = append(wants, 0)
	}
	// Every open panel is reserved its minimum before the first is
	// served its full request.
	open := 0
	for _, w := range wants {
		if w > 0 {
			open++
		}
	}
	if budget < panelMinH*open {
		budget = min(panelMinH*open, room)
	}
	for i, w := range wants {
		if w == 0 {
			continue
		}
		later := 0
		for _, w2 := range wants[i+1:] {
			if w2 > 0 {
				later += panelMinH
			}
		}
		n := min(w, max(budget-later, 0))
		if n < w && budget-n-later > 0 && budget-n-later < panelMinH {
			n += budget - n - later // a sliver left over would be a frame with no row
		}
		wants[i] = n
		budget -= n
	}
	return wants[0], wants[1], wants[2]
}

// panelRects answers where Draw seats the three bottom panels at the
// current size — the mouse hit-test's map (it must agree with the paint
// exactly, so both read the one formula).
func (b *Browser) panelRects(w, h int) (map[int][4]int, int) {
	xferH, taskH, logH := b.panelHeights(h)
	out := map[int][4]int{}
	y := h - 1
	if taskH > 0 {
		y -= taskH
		out[panelTasks] = [4]int{0, y, w, taskH}
	}
	if xferH > 0 {
		y -= xferH
		out[panelXfer] = [4]int{0, y, w, xferH}
	}
	if logH > 0 {
		y -= logH
		out[panelLog] = [4]int{0, y, w, logH}
	}
	return out, h - 2 - xferH - taskH - logH
}

// clampWindow keeps sel visible inside a rows-long list shown through a
// viewport of `visible` rows: the fold follows the selection, never the
// other way round, and never leaves the universe.
func clampWindow(off, sel, rows, visible int) int {
	if visible < 1 || rows <= visible {
		return 0
	}
	if sel >= 0 {
		if sel < off {
			off = sel
		} else if sel >= off+visible {
			off = sel - visible + 1
		}
	}
	return min(max(off, 0), rows-visible)
}

// drawTask paints one tasks-panel row: the kind, the label, and the
// verdict or the live progress on the right.
func (b *Browser) drawTask(s *Screen, x, y, w int, t *api.TaskInfo, sel bool) {
	st := stDim()
	switch t.Status {
	case api.TaskError:
		st = stDanger()
	case api.TaskDone:
		st = stOk()
	case api.TaskCanceled:
		st = stWarn()
	case api.TaskRunning, api.TaskQueued:
		if t.Phase == api.PhasePaused {
			st = stWarn()
		} else {
			st = stPlain()
		}
	}
	if sel {
		st = stSel()
		if t.Status == api.TaskError {
			st = Style{Bg: theme.SelBg, Fg: theme.Danger}
		}
	}
	// The row leads with its verb, then the label (a window — the
	// desktop's own row); the phase chip and the verdict sit at the right.
	s.Text(x, y, truncateFits(taskVerb(t)+" "+asciiSafe(t.Label), w/2), st)
	end := x + w - 2
	if tail := taskTail(t); tail != "" {
		s.TextRight(end, y, tail, st)
		end -= StringWidth(tail) + 3
	}
	if chip := taskPhase(t); chip != "" {
		s.TextRight(end, y, chip, stDim())
	}
}

// taskTail is the right edge of a tasks row: the verdict for a settled
// task, the counted progress for a running one.
func taskTail(t *api.TaskInfo) string {
	switch t.Status {
	case api.TaskDone:
		return string(glCheck) + " " + i18n.T("transfer.stDone")
	case api.TaskError:
		return string(glCross) + " " + truncateFits(asciiSafe(t.Error), 24)
	case api.TaskCanceled:
		return string(glCross) + " " + i18n.T("transfer.stCanceled")
	}
	if t.TotalUnits > 0 {
		return fmt.Sprintf("%d/%d", t.DoneUnits, t.TotalUnits)
	}
	if t.Current != "" {
		return truncateFits(asciiSafe(t.Current), 28)
	}
	return i18n.T("transfer.stRunning") // queued or running without a count: the status chip's word
}

// taskVerb is the desktop's taskKindVerb in the terminal's glyphs: the
// action's translated verb leading the row, the raw kind in brackets for
// one the desktop does not name either.
func taskVerb(t *api.TaskInfo) string {
	switch t.Kind {
	case "upload":
		return string(glUp) + " " + i18n.T("transfer.verbUploading")
	case "download":
		return string(glDown) + " " + i18n.T("transfer.verbDownloading")
	case "transfer", "copy":
		return string(glSwap) + " " + i18n.T("transfer.verbCopying")
	case "move":
		return string(glSwap) + " " + i18n.T("transfer.verbMoving")
	case "delete":
		return string(glCross) + " " + i18n.T("tasks.verbDelete")
	case "purge":
		return string(glCross) + " " + i18n.T("tasks.verbPurge")
	case "empty":
		return i18n.T("tasks.verbEmpty")
	case "convert":
		return i18n.T("tasks.verbConvert")
	case "search":
		return i18n.T("tasks.verbSearch")
	case "list":
		return i18n.T("tasks.verbListing")
	case "edit":
		return i18n.T("tasks.verbEdit")
	case "mkdir", "mkfile":
		return i18n.T("tasks.verbMkdir")
	case "compare":
		return i18n.T("tasks.verbCompare")
	case "doctor":
		return i18n.T("tasks.verbDoctor")
	}
	return "[" + t.Kind + "]"
}

// taskPhase is a running task's phase chip — the desktop's: the count
// phase, a pause, the move's cleanup; "" for the rest.
func taskPhase(t *api.TaskInfo) string {
	if t.Status != api.TaskRunning && t.Status != api.TaskQueued {
		return ""
	}
	switch t.Phase {
	case api.TaskPhaseCount:
		return i18n.T("tasks.counting")
	case api.PhasePaused:
		return i18n.T("transfer.pausedChip")
	case api.PhaseCleanup: // TaskPhaseCleanup is the same word
		return i18n.T("transfer.phaseCleanup")
	}
	return ""
}

// TooSmall reports that the screen is below the layout floor: Draw
// paints the size message only, and the App paints no menu or modal
// over it (the message must stay legible; keys still reach whatever
// is open, so Esc always recovers).
func (b *Browser) TooSmall() bool {
	if b.app == nil {
		return false
	}
	w, h := b.app.Screen().Size()
	return w < minCols || h < minRows
}

func (b *Browser) drawStatus(s *Screen, w, h int) {
	y := h - 1
	if b.filtering {
		b.filterIn.SetRect(0, y, w, 1)
		b.filterIn.Draw(s)
		return
	}
	if b.cmdOpen {
		b.cmdIn.SetRect(0, y, w, 1)
		b.cmdIn.Draw(s)
		return
	}
	count := ""
	if n := len(b.view); n > 0 {
		count = i18n.N("tui.status.items", n) + " "
	}
	if b.toast != "" && time.Since(b.toastT) < toastTTL {
		st := stWarn()
		if b.toastOk {
			st = stOk()
		}
		s.Text(1, y, truncateFits(b.toast, w-StringWidth(count)-2), st)
	} else {
		// the resting status line: a face with sources names its keys; an
		// empty rail says how to seat a source — every verb the hints
		// advertise would refuse there (TUI-27: the language switch's own
		// toast expired onto the key hints of a face that had nothing to
		// act on)
		text := statusHintsLine()
		if len(b.sources) == 0 {
			text = b.noSourcesHint()
		}
		s.Text(0, y, truncateFits(text, w-StringWidth(count)-2), stDim()) // a cell of air before the count
	}
	s.TextRight(w-2, y, count, stDim())
}

// xferTail paints the right edge of a transfer row: verdict or percent,
// a parked job behind the pause bar.
func xferTail(x *xferRow) string {
	switch {
	case x.Err != "":
		return string(glCross) + " " + i18n.T("transfer.stError") + " "
	case x.Cancel:
		return string(glCross) + " " + i18n.T("transfer.stCanceled") + " "
	case x.Done:
		return string(glCheck) + " " + i18n.T("transfer.stDone") + " "
	case x.Totl > 0:
		pct := fmt.Sprintf("%d%%", int(float64(x.Sent)/float64(x.Totl)*100)) + " "
		if x.Paused {
			return string(glVert) + string(glVert) + " " + pct
		}
		return pct
	case x.Paused:
		return string(glVert) + string(glVert) + " "
	}
	return ""
}

// pasteOwner is a dialog payload that owns text fields (a form): the
// paste road asks it for the focused input.
type pasteOwner interface{ PasteTarget() *TextInput }

// activeInput answers the text input that should receive typing.
func (b *Browser) activeInput() *TextInput {
	if m := b.app.TopModal(); m != nil {
		if ti, ok := m.Data.(*TextInput); ok {
			return ti
		}
		if ask, ok := m.Data.(*deleteAsk); ok && ask.escalate {
			return ask.ti
		}
		if po, ok := m.Data.(pasteOwner); ok {
			return po.PasteTarget()
		}
		return nil
	}
	if b.filtering {
		return b.filterIn
	}
	if b.cmdOpen {
		return b.cmdIn
	}
	return nil
}

// ── input routing ─────────────────────────────────────────────────────────

// HandleKey is the key map's walk: a text-entry mode swallows every key
// to its input first, then the table's lines answer in order (lookup —
// first match wins: keymap.go's order IS the grammar's precedence, the
// rail's own verbs before the face's, a panel's retry before the
// listing's refresh), and a key no line claims falls to the focused
// widget. No key is compared here: a key the face answers is a line in
// keymap.go, and keymap_test.go pins this function key-literal-free.
func (b *Browser) HandleKey(k KeyEvent) bool {
	if b.filtering || b.cmdOpen {
		return b.textEntryKey(k)
	}
	if bd := b.lookup(k); bd != nil {
		b.lastAction = bd.ID
		return bd.Run(b, k)
	}

	// A focused panel owns the navigation keys — unless a resize squeezed
	// it off the screen, in which case the keys fall back to the listing
	// (an invisible panel must never swallow them).
	if b.panel != panelNone {
		if !b.panelVisible(b.panel) {
			b.panel = panelNone
			b.pane = false
		} else {
			return b.panelKeys(k)
		}
	}

	b.src.Focused, b.grid.Focused = b.pane, !b.pane
	if b.pane {
		return b.src.HandleKey(k)
	}
	return b.grid.HandleKey(k)
}

// textEntryKey is a text-entry mode's law: the bar's input takes every
// key (Tab stays the bar's — the focus never cycles away under typing),
// and Enter closes the bar once the input's submit ran.
func (b *Browser) textEntryKey(k KeyEvent) bool {
	if k.Key == KeyTab || k.Key == KeyBacktab {
		return true
	}
	ti := b.cmdIn
	if b.filtering {
		ti = b.filterIn
	}
	ti.HandleKey(k)
	if k.Key == KeyEnter {
		b.filtering, b.cmdOpen = false, false
	}
	return true
}

// openFilter seats the filter bar on the live filter (the desktop's Ctrl+F
// lands on the filter input with its text selected).
func (b *Browser) openFilter() {
	b.filterPrev = b.filter
	b.filtering = true
	b.filterIn.SetValue(b.filter)
}

// openCommandBar opens the command bar empty.
func (b *Browser) openCommandBar() {
	b.cmdOpen = true
	b.cmdIn.SetValue("")
}

// escape is the Esc ladder: each press dismisses the one thing that is
// on, the thing in motion first — an in-flight listing is canceled, the
// log drawer closes, a focused panel releases its focus, the filter
// clears, and last the marks (the desktop face's Esc law).
func (b *Browser) escape() bool {
	switch {
	case b.loading:
		b.cancelListing()
		return true
	case b.logOn:
		b.logOn = false
		return true
	case b.panel != panelNone:
		b.panel = panelNone
		return true
	case b.filter != "":
		b.setFilter("")
		return true
	case len(b.grid.Marks) > 0:
		b.grid.Marks = map[int]bool{}
		return true
	}
	return false
}

// cycleFocus walks the focus stops: listing → source rail → transfers
// panel (when it has rows) → tasks panel (when open) → listing; Backtab
// walks the same loop backwards.
func (b *Browser) cycleFocus(back bool) {
	stops := []int{panelNone, stopRail}
	if b.panelVisible(panelXfer) {
		stops = append(stops, panelXfer)
	}
	if b.panelVisible(panelTasks) {
		stops = append(stops, panelTasks)
	}
	cur := panelNone
	if b.pane {
		cur = stopRail
	}
	if b.panel != panelNone {
		cur = b.panel
	}
	at := 0
	for i, s := range stops {
		if s == cur {
			at = i
		}
	}
	if back {
		at = (at - 1 + len(stops)) % len(stops)
	} else {
		at = (at + 1) % len(stops)
	}
	b.pane = stops[at] == stopRail
	b.panel = panelNone
	if stops[at] != panelNone && stops[at] != stopRail {
		b.panel = stops[at]
	}
}

// toggleXfers shows or hides the transfers panel; closing a panel that
// held the keys hands focus back to the listing (a hidden panel can
// never keep the keys).
func (b *Browser) toggleXfers() {
	b.xferOn = !b.xferOn
	if b.xferOn && len(b.xfer) == 0 {
		b.flash(i18n.T("tui.xfer.noneYet"), false)
	}
	b.releasePanel(panelXfer)
}

// toggleTasks shows or hides the tasks panel; opening it takes a fresh
// snapshot of the service's merged task list.
func (b *Browser) toggleTasks() {
	b.taskOn = !b.taskOn
	if b.taskOn {
		b.syncTasks()
	}
	b.releasePanel(panelTasks)
}

// releasePanel drops the keys from a panel that just went hidden or
// empty.
func (b *Browser) releasePanel(panel int) {
	if b.panel == panel && !b.panelVisible(panel) {
		b.panel = panelNone
	}
}

// panelVisible reports whether the panel has a rect on screen at the
// current size: a panel the budget squeezed out can neither draw nor
// hold the keys.
func (b *Browser) panelVisible(panel int) bool {
	w, h := b.app.Screen().Size()
	rects, _ := b.panelRects(w, h)
	_, ok := rects[panel]
	return ok
}

func (b *Browser) HandleMouse(m MouseEvent) bool {
	w, h := b.app.Screen().Size()
	rects, _ := b.panelRects(w, h)
	for id, r := range rects {
		if m.X < r[0] || m.X >= r[0]+r[2] || m.Y < r[1] || m.Y >= r[1]+r[3] {
			continue
		}
		if id == panelLog {
			return true // the drawer is read-only: its clicks land nowhere
		}
		return b.panelMouse(id, m, r)
	}
	// A click on the listing or the rail brings the focus back there.
	if m.Type == MousePress && b.panel != panelNone {
		b.panel = panelNone
	}
	if b.src.HandleMouse(m) {
		b.pane = true
		// The tree's grammar: a left click opens the row, a right click
		// opens the row's menu (the row under the pointer, seated or not).
		if m.Type == MousePress && b.src.Sel >= 0 && b.src.Sel < len(b.sources) {
			if m.Button == ButtonRight {
				b.openSourceMenu(m.X, m.Y)
			} else if m.Button == ButtonLeft {
				b.dial(b.src.Sel)
			}
		}
		return true
	}
	if b.grid.HandleMouse(m) {
		b.pane = false
		if m.Button == ButtonRight && m.Type == MousePress {
			b.openContextMenu(m.X, m.Y)
		}
		return true
	}
	return false
}

// ── the exit guard ─────────────────────────────────────────────────────────

// requestQuit is every quit key's road (q, Ctrl+Q, :q): the service's
// exit ladder answers first — an instant registry read — and a clean
// session quits now; a busy one asks with the desktop's own grammar,
// Cancel focused (the safe default), before anything is left behind.
func (b *Browser) requestQuit() {
	reason := b.svc.ExitBusyReason()
	if reason == "" {
		b.app.Quit()
		return
	}
	b.confirmExit(reason)
}

// confirmExit is the exit-confirm dialog: the ladder's reason, the
// question, and the two answers — Cancel (focused; Enter and Esc both
// keep the session) and Exit anyway (the service's ConfirmExit releases
// its guard, the loop ends, and Teardown's bounded Shutdown cancels and
// closes whatever is still running).
func (b *Browser) confirmExit(reason string) {
	dw := max(StringWidth(reason)+6, 48)
	d := &Dialog{
		Title:  i18n.T("tui.exit.title"),
		Width:  min(dw, 80),
		Height: 7,
		Content: func(s *Screen, x, y, w, _ int) {
			s.Text(x, y+1, truncateFits(reason, w), stWarn())
			s.Text(x, y+3, i18n.T("tui.exit.anywayQ"), stPlain())
		},
		Buttons: []DialogButton{
			{Label: i18n.T("dlg.cancel"), Action: func() { b.app.PopModal() }},
			{Label: i18n.T("tui.exit.anyway"), Style: Style{Fg: theme.Danger}, Action: func() {
				b.svc.ConfirmExit()
				b.app.Quit()
			}},
		},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)
}

// ── read-only ──────────────────────────────────────────────────────────────

// readOnly reports whether the seated source is a read-only mount: every
// write affordance rests — the verb refuses before a prompt opens, with
// the source named — while the reads (listing, download, properties)
// stay. The service refuses the write anyway (ErrReadOnlySource); the
// face refusing first is the desktop's law: no prompt that cannot end
// well.
func (b *Browser) readOnly() bool {
	return b.seated() && b.sources[b.sel].ReadOnly
}

// refuseReadOnly is the write verbs' one refusal; verb is the verb's
// word in the seated language (i18n.T of a tui.verb.* key).
func (b *Browser) refuseReadOnly(verb string) bool {
	if !b.readOnly() {
		return false
	}
	b.flash(i18n.T("tui.ro.refused", "name", b.sources[b.sel].Name, "verb", verb), false)
	return true
}

// ── the listing in flight ──────────────────────────────────────────────────

// cancelListing is Esc on an in-flight listing: the stream is retired
// and canceled by token (instant), the sequence moves on so a whole
// listing already on the wire lands nowhere, and the face says so — the
// rows that landed stay (a streamed page is truth), a listing that had
// not landed yet leaves an honest empty grid under its crumb.
func (b *Browser) cancelListing() {
	b.cancelList()
	b.listSeq++
	b.pending = nil
	b.loading = false
	b.applyView()
	b.flash(i18n.T("tui.listing.canceled"), false)
}

// ── the bottom panels: transfers and tasks ─────────────────────────────────

// syncTasks mirrors the service's merged task snapshot (every job and
// every tracked engine task) into the tasks panel — instant, a registry
// read — and keeps the selection inside the universe.
func (b *Browser) syncTasks() {
	b.tasks = b.svc.RunningTasks()
	if b.taskSel >= len(b.tasks) {
		b.taskSel = len(b.tasks) - 1
	}
	if b.taskOn && b.taskSel < 0 && len(b.tasks) > 0 {
		b.taskSel = 0 // the panel came up over rows: the first is seated
	}
}

// panelRows answers how many rows the panel shows at the current size.
func (b *Browser) panelRows(panel int) int {
	w, h := b.app.Screen().Size()
	rects, _ := b.panelRects(w, h)
	if r, ok := rects[panel]; ok {
		return max(r[3]-2, 1)
	}
	return 1
}

// xferSelRow answers the transfers panel's selected row, nil when none.
func (b *Browser) xferSelRow() *xferRow {
	if b.xferSel < 0 || b.xferSel >= len(b.xfer) {
		return nil
	}
	return b.xfer[b.xferSel]
}

// panelKeys is a focused panel's navigation: the arrows, the page keys,
// Home and End move its selection. The panel's verbs (pause, retry,
// cancel, clear finished) are key map lines in keymap.go, answered before
// this walk; anything else falls through to the face's grammar (the quit
// keys included).
func (b *Browser) panelKeys(k KeyEvent) bool {
	n, sel := len(b.xfer), &b.xferSel
	if b.panel == panelTasks {
		n, sel = len(b.tasks), &b.taskSel
	}
	move := func(d int) {
		switch {
		case n == 0:
			*sel = -1
		case *sel < 0 && d > 0:
			*sel = 0
		case *sel < 0:
			*sel = n - 1
		default:
			*sel = min(max(*sel+d, 0), n-1)
		}
	}
	page := b.panelRows(b.panel)
	switch k.Key {
	case KeyUp:
		move(-1)
		return true
	case KeyDown:
		move(1)
		return true
	case KeyPgUp:
		move(-page)
		return true
	case KeyPgDn:
		move(page)
		return true
	case KeyHome:
		if n > 0 {
			*sel = 0
		}
		return true
	case KeyEnd:
		if n > 0 {
			*sel = n - 1
		}
		return true
	}
	return false
}

// panelMouse is a mouse event inside a panel's rect: the wheel scrolls
// its fold, a press seats the selection on the row under the pointer
// (and the focus on the panel), a right press opens the row's menu.
func (b *Browser) panelMouse(panel int, m MouseEvent, r [4]int) bool {
	n := len(b.xfer)
	off, sel := &b.xferOff, &b.xferSel
	if panel == panelTasks {
		n, off, sel = len(b.tasks), &b.taskOff, &b.taskSel
	}
	visible := max(r[3]-2, 1)
	*off = clampWindow(*off, *sel, n, visible)
	switch m.Type {
	case MouseWheelUp:
		*off = max(*off-3, 0)
		return true
	case MouseWheelDown:
		*off = min(*off+3, max(n-visible, 0))
		return true
	case MouseRelease, MouseMotion:
		return true
	}
	// A press on a row: select it, focus the panel, and let the right
	// button open the row's menu.
	if row := m.Y - r[1] - 1; row >= 0 && row < visible && *off+row < n {
		*sel = *off + row
	} else if *sel >= n {
		*sel = n - 1
	}
	b.pane, b.panel = false, panel
	if m.Button == ButtonRight {
		b.openPanelMenu(panel, m.X, m.Y)
	}
	return true
}

// xferPauseResume toggles the selected live job's gate (instant: the
// registry flips the phase; the job's walker honors it at its boundary
// — uploads and downloads freeze the in-flight file mid-stream, cross
// transfers at the next file).
func (b *Browser) xferPauseResume() {
	x := b.xferSelRow()
	if x == nil {
		b.flash(i18n.T("tui.xfer.noSelection"), false)
		return
	}
	if !x.live() {
		b.flash(i18n.T("tui.xfer.notRunning", "name", x.Label), false)
		return
	}
	if x.Paused {
		if b.svc.ResumeTransfer(x.ID) {
			x.Paused = false
			b.flash(i18n.T("tui.xfer.resumed", "name", x.Label), true)
		}
		return
	}
	if b.svc.PauseTransfer(x.ID) {
		x.Paused = true
		b.flash(i18n.T("tui.xfer.paused", "name", x.Label), true)
	}
}

// panelCancel cancels the selected row's work (instant: a by-id cancel —
// a transfer job, or any tracked task the tasks panel names).
func (b *Browser) panelCancel() {
	if b.panel == panelTasks {
		if b.taskSel < 0 || b.taskSel >= len(b.tasks) {
			b.flash(i18n.T("tui.task.noSelection"), false)
			return
		}
		t := b.tasks[b.taskSel]
		if t.Status != api.TaskRunning && t.Status != api.TaskQueued {
			b.flash(i18n.T("tui.task.notRunning", "name", t.Label), false)
			return
		}
		if b.svc.CancelTask(t.ID) {
			b.flash(i18n.T("tui.task.canceling", "name", t.Label), true)
		}
		b.syncTasks()
		return
	}
	x := b.xferSelRow()
	if x == nil {
		b.flash(i18n.T("tui.xfer.noSelection"), false)
		return
	}
	if !x.live() {
		b.flash(i18n.T("tui.xfer.notRunning", "name", x.Label), false)
		return
	}
	if b.svc.CancelTransfer(x.ID) {
		b.flash(i18n.T("tui.xfer.canceling", "name", x.Label), true)
	}
}

// xferRetry resubmits the selected settled job's failed items as a fresh
// job (a worker road; the service's refusions — still running, nothing
// failed, no per-item rows — land as the toast).
func (b *Browser) xferRetry() {
	x := b.xferSelRow()
	if x == nil {
		b.flash(i18n.T("tui.xfer.noSelection"), false)
		return
	}
	if !x.settledFailed() {
		b.flash(i18n.T("tui.xfer.nothingToRetry", "name", x.Label), false)
		return
	}
	id := x.ID
	b.startJob(i18n.T("tui.xfer.retryLabel", "name", strings.TrimPrefix(x.Label, i18n.T("tui.xfer.retryLabel", "name", ""))), func() (string, error) {
		return b.svc.RetryTransfer(id)
	})
}

// panelClearFinished drops the settled rows of the focused panel and
// the service's finished jobs/tasks with them.
func (b *Browser) panelClearFinished() {
	if b.panel == panelTasks {
		b.clearTasks()
		return
	}
	b.clearXfers()
}

// menuAction is one popup entry with the verb it runs.
type menuAction struct {
	MenuItem
	run func()
}

// openMenu seats a popup at (x,y) — the toolkit pulls it inside the
// screen — and closes it on a pick (Esc is the App's own law).
func (b *Browser) openMenu(items []menuAction, x, y int) {
	mi := make([]MenuItem, len(items))
	for i, it := range items {
		mi[i] = it.MenuItem
	}
	m := &Menu{Items: mi, OnPick: func(i int) {
		b.app.CloseMenu()
		if items[i].run != nil {
			items[i].run()
		}
	}}
	w, h := b.app.Screen().Size()
	m.OpenAt(x, y, w, h)
	b.app.OpenMenu(m)
}

// openContextMenu is the listing's context menu (right click, m, F10):
// the desktop's object menu in the terminal's grammar — every entry is
// the face's own verb, the write entries rest on a read-only source.
func (b *Browser) openContextMenu(mx, my int) {
	e := b.selected()
	has := e != nil
	ro := b.readOnly()
	s3 := b.s3 && b.bucket != ""
	// Every accelerator reads off the key map (accelerator): the menu
	// names the key the face answers, or the sheet and the menu drift.
	items := []menuAction{
		{MenuItem{Label: i18n.T("dirv.openDir"), Accelerator: accelerator("open"), Disabled: !has || !e.IsDir}, b.openEntry},
		{MenuItem{Label: i18n.T("tui.ctx.properties"), Accelerator: accelerator("properties"), Disabled: !has}, b.showProperties},
		{MenuItem{Label: i18n.T("menu.rename") + glyphEllipsis, Accelerator: accelerator("rename"), Disabled: !has || ro}, b.promptRename},
		{MenuItem{Label: i18n.T("menu.delete") + glyphEllipsis, Accelerator: accelerator("delete"), Danger: true, Disabled: !has || ro}, b.confirmDelete},
		{MenuItem{Separator: true}, nil},
		{MenuItem{Label: i18n.T("transfer.kindDownload") + glyphEllipsis, Accelerator: accelerator("download"), Disabled: !has || e.IsDir}, b.promptDownload},
		{MenuItem{Label: i18n.T("menu.copy"), Accelerator: accelerator("copy"), Disabled: !has || !s3}, b.copyMarked},
		{MenuItem{Label: i18n.T("menu.copyUrl"), Disabled: !has}, b.copyUrls},
		{MenuItem{Label: i18n.T("tui.ctx.pasteHere"), Accelerator: accelerator("paste"), Disabled: !s3 || ro || len(b.clip) == 0}, b.pasteInto},
		{MenuItem{Separator: true}, nil},
		{MenuItem{Label: i18n.T("transfer.kindUpload") + glyphEllipsis, Accelerator: accelerator("upload"), Disabled: ro}, b.promptUpload},
		{MenuItem{Label: i18n.T("tui.ctx.newFolder") + glyphEllipsis, Accelerator: accelerator("new-folder"), Disabled: ro}, b.promptMkdir},
		{MenuItem{Label: i18n.T("menu.refresh"), Accelerator: accelerator("refresh")}, b.reload},
	}
	if mx < 0 || my < 0 {
		// The keyboard road: the menu opens on the selected row when it
		// is on screen, else at the listing's top-left.
		mx, my = b.grid.x+b.grid.w/3, b.grid.y+3
		if has {
			if _, iy, _, ih := b.grid.InnerRect(); b.grid.Sel-b.grid.Off >= 0 && b.grid.Sel-b.grid.Off < ih-2 {
				mx, my = b.grid.x+8, iy+2+b.grid.Sel-b.grid.Off+1
			}
		}
	}
	b.openMenu(items, mx, my)
}

// openPanelMenu is a panel row's menu: the row's own verbs.
func (b *Browser) openPanelMenu(panel int, mx, my int) {
	if panel == panelTasks {
		if b.taskSel < 0 || b.taskSel >= len(b.tasks) {
			return
		}
		t := b.tasks[b.taskSel]
		live := t.Status == api.TaskRunning || t.Status == api.TaskQueued
		b.openMenu([]menuAction{
			{MenuItem{Label: i18n.T("tasks.cancel"), Accelerator: accelerator("cancel-job"), Danger: true, Disabled: !live}, b.panelCancel},
			{MenuItem{Separator: true}, nil},
			{MenuItem{Label: i18n.T("tui.xfer.clearFinished"), Accelerator: accelerator("clear-finished")}, b.panelClearFinished},
		}, mx, my)
		return
	}
	x := b.xferSelRow()
	if x == nil {
		return
	}
	label := i18n.T("transfer.pauseJob")
	if x.Paused {
		label = i18n.T("transfer.resumeJob")
	}
	b.openMenu([]menuAction{
		{MenuItem{Label: label, Accelerator: accelerator("pause-resume"), Disabled: !x.live()}, b.xferPauseResume},
		{MenuItem{Label: i18n.T("transfer.cancelJob"), Accelerator: accelerator("cancel-job"), Danger: true, Disabled: !x.live()}, b.panelCancel},
		{MenuItem{Label: i18n.T("transfer.retryFailed"), Accelerator: accelerator("retry"), Disabled: !x.settledFailed()}, b.xferRetry},
		{MenuItem{Separator: true}, nil},
		{MenuItem{Label: i18n.T("tui.xfer.clearFinished"), Accelerator: accelerator("clear-finished")}, b.panelClearFinished},
	}, mx, my)
}

// ── sources ───────────────────────────────────────────────────────────────

// seated reports whether a source is seated: dial succeeded for the
// row b.sel names. Verbs refuse without a seat.
func (b *Browser) seated() bool { return b.dialed && b.sel >= 0 && b.sel < len(b.sources) }

// sourceName answers the seated source's canonical name — the handle
// every pinned service verb takes.
func (b *Browser) sourceName() string {
	if !b.seated() {
		return ""
	}
	return b.sources[b.sel].Name
}

// refreshSources re-reads the service's workspace (instant: a registry
// read) and rebuilds the rail rows.
func (b *Browser) refreshSources() {
	srcs, err := b.svc.ListSources()
	if err != nil {
		b.flash(string(glCross)+" "+err.Error(), false)
		return
	}
	b.sources = srcs
	b.refreshPf() // the header's session marker rides the same refresh
	b.rebuildRail()
	b.pruneHist() // a source that left takes its seats out of the history
}

// rebuildRail composes the rail rows over the seated source list — on
// a refresh, and on a glyph-set change (the glyphs are baked into a
// row when it is composed).
func (b *Browser) rebuildRail() {
	rows := make([]Row, len(b.sources))
	for i, src := range b.sources {
		bd, ok := typeBadges[src.Type]
		if !ok {
			bd = badge{Glyph: glDot, Color: theme.Dim}
		}
		scope := ""
		if src.Type == profile.TypeS3 {
			if src.Bucket != "" {
				scope = " /" + src.Bucket
			} else {
				scope = " /*"
			}
		}
		rows[i] = Row{
			Cells:      []string{string(bd.Glyph) + " " + src.Name + scope + roTag(src)},
			CellStyles: []Style{{Fg: bd.Color}},
			Data:       i,
		}
	}
	b.src.SetRows(rows)
	if b.sel >= len(b.sources) {
		b.sel = max(len(b.sources)-1, 0)
	}
	b.src.Sel = b.sel
	b.src.MoveSel(0)
}

// roTag marks a read-only source on the rail — the write verbs rest on
// it, and the rail says so before the first refusal.
func roTag(src profile.Source) string {
	if src.ReadOnly {
		return " " + string(glSep) + " " + i18n.T("tui.rail.readOnly")
	}
	return ""
}

func (b *Browser) pickSourceByRow(r *Row) {
	if r == nil {
		return
	}
	if i, ok := r.Data.(int); ok && i != b.sel {
		b.dial(i)
	}
}

// dial seats a source and lists it: the view source for S3 (instant —
// the service remembers the name; every pinned verb dials its own
// client), the root for remote engines, then the first listing. Failures
// surface as listing errors: a dead endpoint is honest about the seat it
// names.
func (b *Browser) dial(i int) {
	if b.seatSource(i) {
		b.navReload()
	}
}

// seatSource is dial without the listing and without the history push —
// the seat itself (what a dial and a history walk share). False when the
// service refuses the view source (the failure is on the frame).
func (b *Browser) seatSource(i int) bool {
	if i < 0 || i >= len(b.sources) {
		return false
	}
	src := b.sources[i]
	b.cancelList()
	b.s3, b.bucket, b.prefix = false, "", "/"
	b.setFilter("")

	switch src.Type {
	case profile.TypeS3:
		if err := b.svc.SetViewSource(src.Name); err != nil {
			b.dialed = false
			b.fail(faceRefusal("tui.err.source", "name", src.Name).wrap(err))
			return false
		}
		b.s3 = true
		b.bucket = src.Bucket
		// A bucket-scoped source seats on its bucket's root — the S3
		// prefix form (openEntry's law): "" names the root, "/" is a
		// prefix nothing has and lists an empty view.
		b.prefix = ""
	}
	// The seat follows the dial: crumb() and the rail read b.sel.
	b.sel = i
	b.dialed = true
	b.src.Sel = i
	b.src.MoveSel(0)
	return true
}

// crumb answers where we are: source › bucket › path.
func (b *Browser) crumb() string {
	if !b.seated() {
		return "s3b"
	}
	src := b.sources[b.sel]
	var sb strings.Builder
	sb.WriteString(src.Name)
	if b.s3 {
		if b.bucket == "" {
			sb.WriteString(" " + glCrumb + " " + i18n.T("buckets"))
		} else {
			sb.WriteString(" " + glCrumb + " ")
			sb.WriteString("s3://" + b.bucket)
			if b.prefix != "" {
				sb.WriteString("/" + strings.TrimSuffix(b.prefix, "/"))
			}
		}
	} else if b.prefix != "/" && b.prefix != "" {
		sb.WriteString("://" + b.prefix)
	}
	return sb.String()
}

// ── listing ───────────────────────────────────────────────────────────────

// reload lists the current view. S3 object views stream (pages land as
// engine events, the token follows from the worker); the account's
// buckets and remote folders land whole through MsgList. The old rows
// stay on screen (the fold intact) until the new listing's first rows
// land — a streamed re-list never passes through an empty grid that
// would bounds-clamp the fold away.
func (b *Browser) reload() {
	b.cancelList()
	b.pending = nil // pages of streams this reload supersedes
	b.loading = true
	b.listSeq++
	seq := b.listSeq
	b.entries = nil
	if !b.seated() {
		b.landListing(listResult{seq: seq, err: faceRefusal("tui.err.noSource")})
		return
	}
	src := b.sourceName()
	isS3, bucket, prefix := b.s3, b.bucket, b.prefix
	switch {
	case isS3 && bucket == "":
		b.goList(seq, func() ([]listing.Entry, error) {
			bs, err := b.svc.ListSourceBuckets(src)
			if err != nil {
				return nil, err
			}
			out := make([]listing.Entry, len(bs))
			for i, bk := range bs {
				out[i] = listing.Entry{Key: bk.Name, Name: bk.Name, IsDir: true, LastModified: bk.CreatedAt}
			}
			return out, nil
		})
	case isS3:
		goValue(b.app, func() (string, error) {
			return b.svc.ListSourceObjectsStream(src, bucket, prefix)
		}, func(token string, err error) {
			if err != nil {
				b.landListing(listResult{seq: seq, err: err})
				return
			}
			if seq != b.listSeq {
				// A start that outlived its view: the stream is
				// retired and canceled; the listing in flight owns
				// the pending slots.
				b.retire(token)
				b.dropPending(token)
				b.svc.CancelList(token)
				return
			}
			// The verdict names the live stream: its early pages (and
			// only its) fold in from pending; anything else in pending
			// belonged to a stream this one supersedes.
			b.listToken = token
			for _, p := range b.pending {
				if p.Token == token {
					b.foldPage(p)
				}
			}
			b.pending = nil
		})
	default:
		b.goList(seq, func() ([]listing.Entry, error) { return b.svc.RemoteList(src, prefix) })
	}
}

// goList runs one whole-listing call off the loop and lands it through
// the seq guard.
func (b *Browser) goList(seq int, work func() ([]listing.Entry, error)) {
	goValue(b.app, work, func(entries []listing.Entry, err error) {
		b.landListing(listResult{seq: seq, entries: entries, err: err})
	})
}

// navReload re-lists a CHANGED view from its top and records the seat in
// the history: dial, descent, ascent, :cd — every road a user takes into
// a view. The fold never survives a view change — an Off carried from the
// previous listing (bounds-clamped into a shorter universe) hides the new
// view's early rows — and neither does the selection: the new view seats
// its first row (applyView), never whatever row happens to carry the old
// index. reload() keeps both for same-view refreshes (F5, r, post-verb
// re-lists, the root refusal) and records nothing.
func (b *Browser) navReload() {
	b.pushHist()
	b.viewReload()
}

// viewReload is navReload's listing half without the history record: the
// history walk itself re-seats a location that is already in it.
func (b *Browser) viewReload() {
	b.grid.Off = 0
	b.grid.Sel = -1
	b.reload()
}

// retire remembers a stream token whose pages must never be adopted.
func (b *Browser) retire(token string) {
	if token == "" {
		return
	}
	b.stale = append(b.stale, token)
	if len(b.stale) > staleKeep {
		b.stale = b.stale[len(b.stale)-staleKeep:]
	}
}

func (b *Browser) retired(token string) bool {
	for _, t := range b.stale {
		if t == token {
			return true
		}
	}
	return false
}

// dropPending forgets the parked pages of one stream.
func (b *Browser) dropPending(token string) {
	kept := b.pending[:0]
	for _, p := range b.pending {
		if p.Token != token {
			kept = append(kept, p)
		}
	}
	b.pending = kept
}

// cancelList retires the live stream (instant: the service cancels by
// token; a canceled stream answers its final page with no error).
func (b *Browser) cancelList() {
	if b.listToken == "" {
		return
	}
	b.retire(b.listToken)
	b.svc.CancelList(b.listToken)
	b.listToken = ""
}

// dirPrefixOf mirrors the service's prefix form (dirPrefix): no leading
// slash, a trailing slash unless empty — what list:page carries.
func dirPrefixOf(p string) string {
	p = strings.TrimPrefix(p, "/")
	if p == "" || strings.HasSuffix(p, "/") {
		return p
	}
	return p + "/"
}

// onListPage folds one streamed page into the listing. A page of a token
// other than the live one is dropped — retired stream, foreign view —
// unless it outran its own start verdict: then it parks in pending for
// the verdict to name it (the stream goroutine emits before the worker
// returns the token).
func (b *Browser) onListPage(page api.ListPage) {
	if page.Token != b.listToken {
		if b.retired(page.Token) || !b.loading ||
			page.Bucket != b.bucket || page.Prefix != dirPrefixOf(b.prefix) {
			return
		}
		b.pending = append(b.pending, page)
		return
	}
	b.foldPage(page)
}

// foldPage appends one live page and re-projects under the scale law;
// the final page ends the listing (a canceled stream ends the same
// way, with no error — what landed stays on screen).
func (b *Browser) foldPage(page api.ListPage) {
	if page.Error != "" {
		b.fail(errors.New(page.Error))
		return
	}
	b.entries = append(b.entries, page.Entries...)
	if page.Done {
		b.loading = false
		b.listToken = ""
		b.applyView()
		return
	}
	if len(b.entries) <= streamFoldCap {
		b.applyView()
	}
}

// landListing lands a whole listing through the stale-seq guard.
func (b *Browser) landListing(lr listResult) {
	if lr.seq != b.listSeq {
		return // a newer listing already landed
	}
	b.loading = false
	if lr.err != nil {
		b.fail(lr.err)
		return
	}
	b.entries = lr.entries
	b.applyView()
}

func (b *Browser) onMsg(m AppMsg) {
	switch m.Kind {
	case MsgList:
		if lr, ok := m.Data.(listResult); ok {
			b.landListing(lr)
		}
	case MsgError:
		if s, ok := m.Data.(string); ok {
			b.flash(string(glCross)+" "+s, false)
		}
	case MsgTick:
		if b.toast != "" && time.Since(b.toastT) >= toastTTL {
			b.toast, b.toastRaw = "", ""
			if b.greetAfter {
				// once: the acceptance's own toast gives way to the greeting
				// it replaced — an empty face says how to seat a source
				b.greetAfter = false
				if len(b.sources) == 0 {
					b.greet()
				}
			}
			b.app.MarkDirty() // the status line changed: the frame follows on an idle face too
		}
	}
}

// onEngine dispatches one service event: streamed pages fold straight
// in, change events and the transfer/task nudges only raise the
// reload flag — the snapshot is taken once per drain (settled).
func (b *Browser) onEngine(ev EngineEvent) {
	if len(ev.Data) == 0 {
		return
	}
	switch ev.Name {
	case api.EventListPage:
		if page, ok := ev.Data[0].(api.ListPage); ok {
			b.onListPage(page)
		}
	case api.EventS3Changed:
		// The payload names the bucket (and sometimes the source);
		// the account view re-lists for any bucket.
		if m, ok := ev.Data[0].(map[string]string); ok && b.s3 &&
			(m["source"] == "" || m["source"] == b.sourceName()) &&
			(b.bucket == "" || m["bucket"] == "" || m["bucket"] == b.bucket) {
			b.reloadWanted = true
		}
	case api.EventRemoteChanged:
		if m, ok := ev.Data[0].(map[string]string); ok && m["source"] == b.sourceName() {
			b.reloadWanted = true
		}
	case api.EventLogLine:
		if l, ok := ev.Data[0].(api.LogLine); ok {
			b.logs = append(b.logs, l)
			if len(b.logs) > logRing {
				b.logs = b.logs[len(b.logs)-logRing:]
			}
		}
	case api.EventTransferUpdate, api.EventTasksUpdate:
		// A nudge only: the job snapshot settled() takes after the drain
		// is the truth, so a dropped nudge loses no transition.
	}
}

// settled runs once per non-empty mailbox drain (the snapshot law): one
// fresh job snapshot drives every transfer row, and a change nudge or a
// landing job re-lists the view once.
func (b *Browser) settled() {
	b.syncXfer(b.svc.ActiveTransfers())
	if b.taskOn {
		b.syncTasks()
	}
	if b.reloadWanted {
		b.reloadWanted = false
		if b.seated() {
			b.reload()
		}
	}
}

// syncXfer mirrors the service's jobs into the panel rows by ID. A row
// whose job left the snapshot (cleared) is history and stays as it
// last read; a landing job re-lists the view — a failed transfer may
// have written some of its files, and the listing tells the truth.
func (b *Browser) syncXfer(jobs []api.JobInfo) {
	if len(b.xfer) == 0 {
		return
	}
	byID := make(map[string]*api.JobInfo, len(jobs))
	for i := range jobs {
		byID[jobs[i].ID] = &jobs[i]
	}
	for _, x := range b.xfer {
		if x.ID == "" {
			continue // the start verdict has not landed yet
		}
		j, ok := byID[x.ID]
		if !ok {
			continue
		}
		wasLive := !x.Done && x.Err == ""
		x.Sent, x.Totl = j.SentBytes, j.TotalBytes
		x.Files = ""
		if j.TotalFiles > 0 {
			x.Files = fmt.Sprintf("%d/%d", j.DoneFiles, j.TotalFiles)
		}
		x.Paused = false
		switch j.Status {
		case api.JobRunning:
			x.Paused = j.Phase == api.PhasePaused
		case api.JobDone:
			x.Done, x.Sent = true, x.Totl
		case api.JobError:
			x.Err = j.Error
			if x.Err == "" {
				x.Err = i18n.T("transfer.stError") // the service named no error: the desktop's own status word, never a bare English leak
			}
		case api.JobCanceled:
			x.Done, x.Cancel = true, true
		}
		if wasLive && (x.Done || x.Err != "") {
			b.reloadWanted = true
			if x.Err != "" {
				b.flash(string(glCross)+" "+x.Label+": "+x.Err, false)
			}
		}
	}
	if b.xferSel >= len(b.xfer) {
		b.xferSel = len(b.xfer) - 1
	}
}

// fail is the honest failure: the stale rows go — a new crumb over the
// previous view's rows is a lie — and the error reaches the toast (and
// the log ring, which keeps the service's own line for the drawer).
func (b *Browser) fail(err error) {
	b.loading = false
	b.listToken = ""
	b.pending = nil
	b.entries = nil
	b.applyView()
	b.flash(string(glCross)+" "+faceText(err), false)
}

func (b *Browser) flash(msg string, ok bool) {
	b.toastGreet = false
	// A service string (a refusal, a wrapped error) reaches the frame here:
	// its own punctuation lands in the seated glyph set with it — and the
	// raw line stays beside it, so a glyph-set change re-seats a standing
	// toast instead of leaving it in the set it was flashed under.
	b.toast, b.toastRaw, b.toastOk, b.toastT = asciiSafe(msg), msg, ok, time.Now()
}

// applyView re-filters and re-sorts into grid rows.
func (b *Browser) applyView() {
	// Marks survive a same-view refresh by key: a listing that lands
	// while the user is marking the next batch must not drop the batch.
	// Only TRUE marks survive — MarkedRows' selected-row fallback is the
	// verbs' "acts on what you see" law, and letting it in here marked the
	// selected row on every re-list (the TUI-04 walk: Del on a freshly
	// selected row asked about the row selected before it).
	marked := map[string]bool{}
	for i := range b.grid.Rows {
		if b.grid.Marks[i] && i < len(b.view) {
			marked[b.view[i].Key] = true
		}
	}
	view := b.entries
	if f := strings.ToLower(b.filter); f != "" {
		view = nil
		for _, e := range b.entries {
			if strings.Contains(strings.ToLower(e.Name), f) {
				view = append(view, e)
			}
		}
	}
	b.view = view
	b.sortView()
	rows := make([]Row, len(b.view))
	for i, e := range b.view {
		name, nameSt := "  "+e.Name, stPlain()
		if e.IsDir {
			name, nameSt = string(glFolder)+" "+e.Name, Style{Fg: theme.Bright}
		}
		rows[i] = Row{
			Cells:      []string{name, b.sizeCell(e), b.timeCell(e)},
			CellStyles: []Style{nameSt, stInfo(), stDim()},
			Data:       e,
		}
	}
	b.grid.SetRows(rows)
	for i, e := range b.view {
		if marked[e.Key] && e.Key != "" {
			b.grid.Marks[i] = true
		}
	}
	if b.grid.Sel < 0 && len(rows) > 0 {
		b.grid.Sel = 0 // a listing always seats a selection — verbs need a victim
	}
}

// sortView orders folders-first by the active column.
func (b *Browser) sortView() {
	v := b.view
	sort.SliceStable(v, func(i, j int) bool {
		a, c := v[i], v[j]
		if a.IsDir != c.IsDir {
			return a.IsDir
		}
		switch b.sortCol {
		case 1:
			if a.Size == c.Size {
				return false
			}
			return (a.Size < c.Size) == b.sortAsc
		case 2:
			at, ct := timeOf(a), timeOf(c)
			if at.Equal(ct) {
				return false
			}
			return at.Before(ct) == b.sortAsc
		default:
			an, cn := strings.ToLower(a.Name), strings.ToLower(c.Name)
			if an == cn {
				return false
			}
			return (an < cn) == b.sortAsc
		}
	})
}

func timeOf(e listing.Entry) time.Time {
	if e.LastModified != nil {
		return *e.LastModified
	}
	return time.Time{}
}

func (b *Browser) sizeCell(e listing.Entry) string {
	if e.IsDir {
		return glDash
	}
	return humanBytes(e.Size)
}

func (b *Browser) timeCell(e listing.Entry) string {
	if e.LastModified == nil {
		return ""
	}
	return e.LastModified.Format("2006-01-02 15:04")
}

func humanBytes(n int64) string {
	const k = 1024
	if n < k {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(k), 0
	for m := n / k; m >= k; m /= k {
		div *= k
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (b *Browser) sortBy(col int) {
	if b.sortCol == col {
		b.sortAsc = !b.sortAsc
	} else {
		b.sortCol, b.sortAsc = col, col != 1 // sizes start big-first
	}
	b.applyView()
}

func (b *Browser) setFilter(v string) {
	b.filter = strings.TrimSpace(v)
	b.filtering = false
	b.applyView()
}

// markAll is the desktop's Ctrl+A over the listing as it stands: every
// row of the view (the filtered, sorted projection the grid shows) is
// marked, and the count is said aloud — a 10k-row listing marks rows no
// fold will ever show. An empty view has nothing to mark and says so.
func (b *Browser) markAll() {
	if len(b.grid.Rows) == 0 {
		b.flash(i18n.T("tui.mark.nothing"), false)
		return
	}
	for i := range b.grid.Rows {
		b.grid.Marks[i] = true
	}
	b.flash(i18n.N("tui.mark.counted", len(b.grid.Rows)), true)
	b.app.MarkDirty()
}

// invertMarks is the desktop's Ctrl+I: every row's mark flips — the
// marked go, the unmarked come — and the count after the flip is said.
func (b *Browser) invertMarks() {
	if len(b.grid.Rows) == 0 {
		b.flash(i18n.T("tui.mark.nothing"), false)
		return
	}
	n := 0
	for i := range b.grid.Rows {
		if b.grid.Marks[i] {
			delete(b.grid.Marks, i)
			continue
		}
		b.grid.Marks[i] = true
		n++
	}
	if n == 0 {
		b.flash(i18n.T("tui.mark.none"), true)
		return
	}
	b.flash(i18n.N("tui.mark.counted", n), true)
	b.app.MarkDirty()
}

// selectedEntries answers the marked rows (or the selected one).
func (b *Browser) selectedEntries() []listing.Entry {
	idx := b.grid.MarkedRows()
	out := make([]listing.Entry, 0, len(idx))
	for _, i := range idx {
		if i >= 0 && i < len(b.view) {
			out = append(out, b.view[i])
		}
	}
	return out
}

func (b *Browser) selected() *listing.Entry {
	if r := b.grid.SelectedRow(); r != nil {
		if e, ok := r.Data.(listing.Entry); ok {
			return &e
		}
	}
	return nil
}

// ── navigation ────────────────────────────────────────────────────────────

func (b *Browser) openEntry() {
	e := b.selected()
	if e == nil {
		return
	}
	if !e.IsDir {
		b.showProperties()
		return
	}
	if b.s3 {
		if b.bucket == "" {
			b.bucket = e.Name // account-wide: into the bucket
			b.prefix = ""
		} else {
			// Prefix form (trailing slash included) — a second slash
			// was a real MinIO 400 on every descent.
			b.prefix = prefixForm(b.prefix, e.Name)
		}
	} else {
		b.prefix = cleanRemote(joinKey(strings.TrimPrefix(b.prefix, "/"), e.Name))
	}
	b.navReload()
}

// up climbs to the parent folder (Backspace, Alt+Up) under the desktop's
// parentUp rule: a bucket-scoped S3 source's home IS the bucket's
// contents — the account's bucket list is not a view a single-bucket
// source offers, so its root has nothing above it; an account-wide
// source climbs from a bucket's root to the bucket list and stops there.
func (b *Browser) up() {
	if b.s3 {
		switch {
		case b.bucket == "":
			b.flash(i18n.T("tui.nav.accountRoot"), false)
			b.reload() // same view — the refusal keeps the fold
			return
		case b.prefix == "":
			if b.seated() && b.sources[b.sel].Bucket != "" {
				b.flash(i18n.T("tui.nav.sourceRoot"), false)
				b.reload()
				return
			}
			b.bucket = ""
		default:
			p := strings.TrimSuffix(b.prefix, "/")
			if i := strings.LastIndex(p, "/"); i > 0 {
				b.prefix = p[:i+1]
			} else {
				b.prefix = ""
			}
		}
	} else {
		if b.prefix == "/" || b.prefix == "" {
			b.flash(i18n.T("tui.nav.sourceRoot"), false)
			return
		}
		b.prefix = cleanRemote(path.Dir(strings.TrimSuffix(b.prefix, "/")))
	}
	b.navReload()
}

// ── keys ──────────────────────────────────────────────────────────────────

// joinKey joins parts into an object key: segments separated by single
// slashes, no trailing slash (the service's transfer.JoinKey law, kept
// here so the face never reaches into the engine package for it).
func joinKey(parts ...string) string {
	var segs []string
	for _, p := range parts {
		for _, s := range strings.Split(strings.ReplaceAll(p, "\\", "/"), "/") {
			if s != "" {
				segs = append(segs, s)
			}
		}
	}
	return strings.Join(segs, "/")
}

// objKey joins a seat prefix and one name into an object key — NO
// trailing slash. Keys must not carry prefix form: an upload at
// "dir/name/" lands as a folder marker and the file's bytes hide
// behind a synthetic directory.
func objKey(parts ...string) string { return joinKey(parts...) }

// prefixForm joins a seat prefix and a name into prefix form (trailing
// slash included) — right for prefixes (descent, up, :cd).
func prefixForm(parts ...string) string {
	if k := joinKey(parts...); k != "" {
		return k + "/"
	}
	return ""
}

// cleanRemote mirrors remotefs.CleanPath: backslashes to slashes, the
// root as "/", path.Clean over a rooted path.
func cleanRemote(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" || p == "/" {
		return "/"
	}
	c := path.Clean("/" + strings.TrimPrefix(p, "/"))
	if c == "." || c == "" {
		return "/"
	}
	return c
}

// remotePath answers a remote entry's anchored path: the listing's own
// key when it carries one, else the seat prefix joined with its name.
func (b *Browser) remotePath(e listing.Entry) string {
	if e.Key != "" {
		return e.Key
	}
	return cleanRemote(joinKey(strings.TrimPrefix(b.prefix, "/"), e.Name))
}

// ── verbs: folders and names ──────────────────────────────────────────────

// runVerb runs one service verb off-loop and lands its verdict: the error
// as a warn toast, success as the ok toast — and a fresh listing either
// way. The remote verbs emit no change event (the GUI re-lists itself),
// and a verb that failed midway may have changed the view (a rename whose
// copy landed before its delete refused), so the listing is re-read after
// every verdict; the rows stay until the new ones land (the fold law), and
// a listing that itself fails clears them honestly (fail).
func (b *Browser) runVerb(okMsg string, fn func() error) {
	b.app.Go(fn, func(err error) {
		if err != nil {
			b.flash(string(glCross)+" "+faceText(err), false)
		} else {
			b.flash(string(glCheck)+" "+okMsg, true)
		}
		if b.seated() {
			b.reload()
		}
	})
}

func (b *Browser) promptMkdir() {
	if b.refuseReadOnly(i18n.T("tui.verb.newFolder")) {
		return
	}
	b.promptInput(i18n.T("tui.ctx.newFolder"), i18n.T("tui.mkdir.label"), "", func(name string) { b.mkdirAt(name) })
}

func (b *Browser) mkdirAt(name string) {
	if !b.seated() {
		b.flash(i18n.T("tui.err.noSource"), false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash(i18n.T("tui.err.noBucket"), false)
		return
	}
	if b.refuseReadOnly(i18n.T("tui.verb.newFolder")) {
		return
	}
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	dir := cleanRemote(joinKey(strings.TrimPrefix(prefix, "/"), name))
	b.runVerb(i18n.T("tui.mkdir.done", "name", name), func() error {
		if isS3 {
			return b.svc.SourceCreateFolder(src, bucket, prefix, name)
		}
		return b.svc.RemoteMkdir(src, dir)
	})
}

func (b *Browser) promptRename() {
	e := b.selected()
	if e == nil {
		b.flash(i18n.T("tui.err.nothingSelected"), false)
		return
	}
	if b.refuseReadOnly(i18n.T("tui.verb.rename")) {
		return
	}
	b.promptInput(i18n.T("menu.rename"), i18n.T("tui.rename.label"), e.Name, func(name string) { b.renameEntry(*e, name) })
}

func (b *Browser) renameEntry(e listing.Entry, name string) {
	if !b.seated() {
		b.flash(i18n.T("tui.err.noSource"), false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash(i18n.T("tui.err.noBucket"), false)
		return
	}
	if b.refuseReadOnly(i18n.T("tui.verb.rename")) {
		return
	}
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	oldKey := objKey(prefix, e.Name)
	if e.IsDir {
		oldKey += "/"
	}
	rp := b.remotePath(e)
	b.runVerb(i18n.T("tui.rename.done", "name", name), func() error {
		if isS3 {
			return b.svc.SourceRenameObject(src, bucket, oldKey, name)
		}
		return b.svc.RemoteRename(src, rp, name)
	})
}

// ── verbs: delete ─────────────────────────────────────────────────────────

// confirmDelete opens the Delete dialog at once — victims named, the
// safe Cancel focused — while the service counts what the delete would
// remove off-loop (count-then-act). Delete stays unarmed until the
// count lands; above the force threshold the dialog grows the typed
// "delete" the GUI demands (L2), and the act carries force only then.
func (b *Browser) confirmDelete() {
	ents := b.selectedEntries()
	if len(ents) == 0 {
		b.flash(i18n.T("tui.err.nothingSelected"), false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash(i18n.T("tui.err.noBucket"), false)
		return
	}
	if b.refuseReadOnly(i18n.T("tui.verb.delete")) {
		return
	}
	ask := &deleteAsk{ents: ents, ti: &TextInput{Placeholder: i18n.T("tui.delete.typePlaceholder"), Focused: true}}
	shown := min(len(ents), 3)
	d := &Dialog{
		Title:  i18n.T("delw.title"),
		Width:  64,
		Height: 7 + shown + boolInt(len(ents) > shown),
		Data:   ask,
		Content: func(s *Screen, x, y, w, _ int) {
			s.Text(x, y+1, truncateFits(i18n.N("tui.delete.question", len(ents)), w), stPlain())
			for i := range shown {
				// a neutral bullet: the cross glyph is the error mark, and a
				// victim list reading like failures invites the wrong glance
				s.Text(x, y+2+i, truncateFits("  "+string(glDot)+" "+ents[i].Name, w), stDanger())
			}
			if len(ents) > shown {
				s.Text(x, y+2+shown, "  "+string(glyphEllipsis)+" "+i18n.N("tui.delete.more", len(ents)-shown), stDim())
			}
			yy := y + 3 + shown
			switch {
			case ask.err != "":
				s.Text(x, yy, truncateFits(string(glCross)+" "+ask.err, w), stWarn())
			case !ask.ready:
				s.Text(x, yy, i18n.T("tasks.counting")+glyphEllipsis, stDim())
			default:
				s.Text(x, yy, truncateFits(ask.preview, w), stWarn())
			}
			if ask.escalate {
				s.Text(x, yy+2, i18n.T("delw.typeWord", "word", "delete"), stDanger())
				ask.ti.SetRect(x, yy+3, w, 1)
				ask.ti.Draw(s)
			}
		},
		OnKey: func(k KeyEvent, _ *Dialog) bool {
			if ask.escalate && k.Key != KeyTab && k.Key != KeyBacktab && k.Key != KeyEnter && k.Key != KeyEsc {
				return ask.ti.HandleKey(k)
			}
			return false
		},
		Buttons: []DialogButton{
			{Label: i18n.T("dlg.cancel"), Action: func() { b.app.PopModal() }},
			{Label: i18n.T("delw.go"), Style: Style{Fg: theme.Danger}, Action: func() {
				if !ask.ready || ask.err != "" {
					return // unarmed: no count, no delete
				}
				if ask.escalate && strings.TrimSpace(ask.ti.Value()) != "delete" {
					return // the typed escalation is the GUI's law too
				}
				b.app.PopModal()
				b.deleteEntries(ents, ask.escalate)
			}},
		},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)

	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	// The worker reads no face state: the glyph set is a boot-time fact,
	// snapshotted with the seat's other facts so the count's line is
	// composed from what the loop saw.
	sep, dash := glSep, glDash
	keys := make([]string, len(ents))
	for i, e := range ents {
		keys[i] = objKey(prefix, e.Name)
		if e.IsDir {
			keys[i] += "/"
		}
		if !isS3 {
			keys[i] = b.remotePath(e)
		}
	}
	goValue(b.app, func() (deletePreview, error) {
		if isS3 {
			p, err := b.svc.SourcePreviewDelete(src, bucket, keys)
			if err != nil {
				return deletePreview{}, err
			}
			// The walk total leads: the typed escalation above the force
			// threshold must be legible as a count (51 objects behind one
			// folder row), not inferred from "1 folder".
			return deletePreview{
				line: i18n.N("tui.delete.previewItems", int(p.Count), "sep", sep,
					"objects", i18n.N("tui.delete.objects", p.Objects), "folders", i18n.N("tui.delete.folders", p.Folders), "dash", dash, "size", humanBytes(p.Bytes)),
				escalate: p.RequiresL2,
			}, nil
		}
		p, err := b.svc.RemoteDeletePreview(src, keys)
		if err != nil {
			return deletePreview{}, err
		}
		line := i18n.T("tui.delete.previewRemote", "files", i18n.N("tui.delete.files", int(p.Files)), "folders", i18n.N("tui.delete.folders", int(p.Folders)),
			"dash", dash, "size", humanBytes(p.Bytes))
		if len(p.Errors) > 0 {
			line += " " + sep + " " + i18n.N("tui.delete.unreadable", len(p.Errors))
		}
		return deletePreview{line: line, escalate: p.RequiresL2}, nil
	}, func(p deletePreview, err error) {
		if b.app.TopModal() == nil || b.app.TopModal().Data != ask {
			return // the user already walked away
		}
		if err != nil {
			ask.err = asciiSafe(err.Error())
			return
		}
		ask.preview, ask.ready, ask.escalate = asciiSafe(p.line), true, p.escalate
		if ask.escalate {
			d.Height += 3 // the typed escalation's rows
		}
	})
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (b *Browser) deleteEntries(ents []listing.Entry, force bool) {
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	keys := make([]string, len(ents))
	for i, e := range ents {
		keys[i] = objKey(prefix, e.Name)
		if e.IsDir {
			keys[i] += "/"
		}
		if !isS3 {
			keys[i] = b.remotePath(e)
		}
	}
	b.runVerb(i18n.T("dirv.deleted"), func() error {
		if isS3 {
			_, err := b.svc.SourceDeleteSelection(src, bucket, keys, force)
			return err
		}
		_, err := b.svc.RemoteRemove(src, keys, force)
		return err
	})
}

// ── verbs: transfers ──────────────────────────────────────────────────────

// startJob seats a transfer row at the gesture and starts the service
// job off-loop. The row's ID lands with the start verdict, and the
// settle runs right then too (one fresh snapshot, then the re-list a
// landing job asks for) — a job that finished before its ID landed
// still settles its row, with or without a later nudge (the snapshot
// law).
func (b *Browser) startJob(label string, start func() (string, error)) *xferRow {
	x := &xferRow{Label: label}
	b.beginXfer(x)
	goValue(b.app, start, func(id string, err error) {
		if err != nil {
			x.Err = err.Error()
			b.flash(string(glCross)+" "+label+": "+x.Err, false)
			return
		}
		x.ID = id
		b.settled()
	})
	return x
}

func (b *Browser) promptUpload() {
	if !b.seated() {
		b.flash(i18n.T("tui.err.noSource"), false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash(i18n.T("tui.err.noBucket"), false)
		return
	}
	if b.refuseReadOnly(i18n.T("tui.verb.upload")) {
		return
	}
	cwd, _ := os.Getwd()
	b.promptInput(i18n.T("transfer.kindUpload"), i18n.T("tui.upload.label"), cwd+string(os.PathSeparator), func(p string) { b.upload(p) })
}

// uploadDest is where the u verb lands: the seated bucket/prefix, or
// the seated remote folder.
func (b *Browser) uploadDest() api.XferDest {
	if b.s3 {
		return api.XferDest{Kind: "s3", Source: b.sourceName(), Bucket: b.bucket, Dir: b.prefix}
	}
	return api.XferDest{Kind: "remote", Source: b.sourceName(), Dir: b.prefix}
}

// upload is the desktop's pre-check road: the destination is planned and
// probed off-loop; a clean destination starts at once, real collisions
// open the per-file dialog, a transfer too big to pre-check falls back
// to the whole-transfer question, and a pre-check that failed for a real
// reason names it — nothing is ever written silently over a collision.
func (b *Browser) upload(p string) {
	if b.refuseReadOnly(i18n.T("tui.verb.upload")) {
		return // the seat may have moved while the prompt was open
	}
	// A conflict preset from Settings (overwrite / skip / rename) is the
	// user's standing answer: no pre-check, no question — as on the desktop.
	if preset := b.conflictPreset(); preset != "" {
		b.startUpload(p, preset, nil)
		return
	}
	dest := b.uploadDest()
	goValue(b.app, func() ([]api.ConflictInfo, error) {
		return b.svc.CheckConflicts(nil, []string{p}, dest)
	}, func(cs []api.ConflictInfo, err error) {
		switch {
		case errors.Is(err, api.ErrConflictTooManyFiles), errors.Is(err, api.ErrConflictTooManyRows):
			b.promptConflict(i18n.T("transfer.kindUpload"), b.uploadDest().Dir, func(policy string) { b.startUpload(p, policy, nil) })
		case err != nil:
			b.flash(string(glCross)+" "+faceText(err), false)
		case len(cs) > 0:
			b.promptConflicts(cs, func(_ string, decisions map[string]string) { b.startUpload(p, api.PolicyOverwrite, decisions) })
		default:
			b.startUpload(p, api.PolicyOverwrite, nil)
		}
	})
}

func (b *Browser) startUpload(p, policy string, decisions map[string]string) {
	name := path.Base(strings.ReplaceAll(p, "\\", "/"))
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	b.startJob(string(glUp)+" "+name, func() (string, error) {
		if isS3 {
			return b.svc.Upload([]string{p}, bucket, prefix, policy, 0, decisions)
		}
		return b.svc.TransferCross(nil, []string{p}, api.XferDest{Kind: "remote", Source: src, Dir: prefix}, policy, 0, false, decisions, false)
	})
}

func (b *Browser) promptDownload() {
	var files []listing.Entry
	for _, e := range b.selectedEntries() {
		if !e.IsDir {
			files = append(files, e)
		}
	}
	if len(files) == 0 {
		b.flash(i18n.T("tui.download.noFile"), false)
		return
	}
	cwd, _ := os.Getwd()
	b.promptInput(i18n.T("transfer.kindDownload"), i18n.T("tui.download.label"), cwd, func(dir string) { b.download(files, dir) })
}

// downloadItems shapes the selection the way each engine's verb takes
// it: DownloadItem for the S3 download job (Key = the listing's full
// object key, Local = the file's own name — the service's DownloadRefs
// law: a file lands FLAT in the destination folder, and Local is a
// relative name under it, never a path), XferItem for a cross transfer
// out of a remote source (Key = the listing's anchored path). Pure —
// the seat's facts are parameters, so the worker never reads the face.
func downloadItems(src, bucket, prefix string, files []listing.Entry) ([]api.DownloadItem, []api.XferItem) {
	dl := make([]api.DownloadItem, len(files))
	xi := make([]api.XferItem, len(files))
	for i, e := range files {
		dl[i] = api.DownloadItem{Key: e.Key, Size: e.Size, Local: e.Name}
		key := e.Key
		if key == "" {
			key = cleanRemote(joinKey(strings.TrimPrefix(prefix, "/"), e.Name))
		}
		xi[i] = api.XferItem{Source: src, Bucket: bucket, Key: key, Size: e.Size, IsDir: e.IsDir}
	}
	return dl, xi
}

func (b *Browser) download(ents []listing.Entry, dir string) {
	src, bucket, prefix := b.sourceName(), b.bucket, b.prefix
	if preset := b.conflictPreset(); preset != "" {
		b.startDownload(ents, dir, preset, nil) // the standing answer: no pre-check, no question
		return
	}
	_, xi := downloadItems(src, bucket, prefix, ents)
	dest := api.XferDest{Kind: "local", Dir: dir}
	goValue(b.app, func() ([]api.ConflictInfo, error) {
		return b.svc.CheckConflicts(xi, nil, dest)
	}, func(cs []api.ConflictInfo, err error) {
		switch {
		case errors.Is(err, api.ErrConflictTooManyFiles), errors.Is(err, api.ErrConflictTooManyRows):
			b.promptConflict(i18n.T("transfer.kindDownload"), i18n.T("tui.conflict.theLocalFolder"), func(policy string) { b.startDownload(ents, dir, policy, nil) })
		case err != nil:
			b.flash(string(glCross)+" "+faceText(err), false)
		case len(cs) > 0:
			b.promptConflicts(cs, func(_ string, decisions map[string]string) {
				b.startDownload(ents, dir, api.PolicyOverwrite, decisions)
			})
		default:
			b.startDownload(ents, dir, api.PolicyOverwrite, nil)
		}
	})
}

func (b *Browser) startDownload(ents []listing.Entry, dir, policy string, decisions map[string]string) {
	label := string(glDown) + " " + ents[0].Name
	if len(ents) > 1 {
		label += fmt.Sprintf(" +%d", len(ents)-1)
	}
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	b.startJob(label, func() (string, error) {
		dl, xi := downloadItems(src, bucket, prefix, ents)
		if isS3 {
			return b.svc.Download(bucket, dl, dir, policy, 0, decisions)
		}
		return b.svc.TransferCross(xi, nil, api.XferDest{Kind: "local", Dir: dir}, policy, 0, false, decisions, false)
	})
}

// ── the conflict dialogs ───────────────────────────────────────────────────

// promptConflict is the whole-transfer fallback (the desktop's classic
// dialog): asked only when the per-file pre-check could not run — too
// many files to plan-and-probe. Cancel is the safe default; Skip keeps
// the occupants, Overwrite replaces them, Rename keeps both.
func (b *Browser) promptConflict(kind, target string, onPolicy func(string)) {
	if target == "" {
		target = i18n.T("tui.conflict.theDestination")
	}
	body := func(w int) []textLine { // the two sentences wrap to the box, never cut
		var rows []textLine
		for _, l := range wrapText(i18n.T("tui.conflict.notPrechecked"), w) {
			rows = append(rows, textLine{text: l, st: stWarn()})
		}
		for _, l := range wrapText(i18n.T("tui.conflict.hint"), w) {
			rows = append(rows, textLine{text: l, st: stDim()})
		}
		return rows
	}
	d := &Dialog{
		Title:  i18n.T("transfer.classicTitle", "kind", kind, "target", target),
		Width:  64,
		Height: 8,
		Measure: func(availW, _ int) (int, int) {
			return 64, len(body(min(64, max(availW-4, 20))-2)) + 6
		},
		Content: func(s *Screen, x, y, w, h int) {
			for i, l := range body(w) {
				if i >= h {
					break
				}
				s.Text(x, y+i, l.text, l.st)
			}
		},
		Buttons: []DialogButton{
			{Label: i18n.T("dlg.cancel"), Action: func() { b.app.PopModal() }},
			{Label: i18n.T("transfer.skip"), Action: func() { b.app.PopModal(); onPolicy(api.PolicySkip) }},
			{Label: i18n.T("transfer.overwrite"), Style: Style{Fg: theme.Danger}, Action: func() { b.app.PopModal(); onPolicy(api.PolicyOverwrite) }},
			{Label: i18n.T("transfer.rename"), Action: func() { b.app.PopModal(); onPolicy(api.PolicyRename) }},
		},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)
}

// conflictAsk is the per-file conflict dialog's payload: the rows, each
// one's action (overwrite by default — the desktop's default), the
// bulk-selection checks (every row checked), the cursor and the list's
// fold. Written on the loop goroutine only.
type conflictAsk struct {
	cs      []api.ConflictInfo
	actions []string
	checked []bool
	sel     int
	off     int
}

// conflictRows is how many file rows the dialog lists at once.
const conflictRows = 6

// promptConflicts is the desktop's per-file conflict dialog in the
// terminal's grammar: every colliding file is a row with both sides'
// size and time and its own action (o overwrite / s skip / r rename on
// the row under the cursor; O / S / R apply one action to the checked
// rows; Space toggles the cursor row's check, a toggles them all).
// Start answers every row's action keyed the way the engine's decision
// map reads it (the planned destination path) under the overwrite
// policy — exactly the desktop's { policy: 'overwrite', decisions } —
// and Cancel, the focused default, starts nothing.
func (b *Browser) promptConflicts(cs []api.ConflictInfo, onDecide func(policy string, decisions map[string]string)) {
	ask := &conflictAsk{cs: cs, actions: make([]string, len(cs)), checked: make([]bool, len(cs))}
	for i := range cs {
		ask.actions[i], ask.checked[i] = api.PolicyOverwrite, true
	}
	d := &Dialog{
		Title:  i18n.T("transfer.conflictTitle", "n", len(cs)),
		Width:  86,
		Height: conflictRows + 13,
		Data:   ask,
		Content: func(s *Screen, x, y, w, h int) {
			intro := wrapText(i18n.T("transfer.conflictIntro"), w)
			s.Text(x, y+1, intro[0], stWarn())
			if len(intro) > 1 {
				s.Text(x, y+2, intro[1], stWarn())
			}
			s.Text(x, y+3, truncateFits(i18n.T("tui.conflict.keysHint", "sep", string(glSep), "up", string(glUp), "down", string(glDown)), w), stDim())
			hy := y + 5
			s.Text(x, hy, "[x]", stDim())
			s.Text(x+5, hy, i18n.T("transfer.file"), stDim())
			s.Text(x+conflictNameW+5, hy, i18n.T("transfer.source"), stDim())
			s.Text(x+conflictNameW+conflictSideW+6, hy, i18n.T("transfer.destination"), stDim())
			s.Text(x+conflictNameW+2*conflictSideW+7, hy, i18n.T("tui.conflict.action"), stDim())
			s.HLine(x, hy+1, w, glHoriz, Style{Fg: theme.Border})
			ask.off = clampWindow(ask.off, ask.sel, len(ask.cs), conflictRows)
			for vi := range min(conflictRows, len(ask.cs)-ask.off) {
				ri := ask.off + vi
				if ri < 0 || ri >= len(ask.cs) {
					break
				}
				yy := hy + 2 + vi
				cf, st := ask.cs[ri], stPlain()
				if ri == ask.sel {
					s.FillRect(x, yy, w, 1, stSel())
					st = stSel()
				}
				mark := "[ ]"
				if ask.checked[ri] {
					mark = "[x]"
				}
				s.Text(x, yy, mark, st)
				s.Text(x+5, yy, truncateFits(cf.Key, conflictNameW), st)
				s.Text(x+conflictNameW+5, yy, conflictSide(cf.SrcSize, cf.SrcTime), st)
				s.Text(x+conflictNameW+conflictSideW+6, yy, conflictSide(cf.DstSize, cf.DstTime), st)
				ast := st
				if ask.actions[ri] == api.PolicyOverwrite {
					ast = Style{Fg: theme.Danger}
					if ri == ask.sel {
						ast = Style{Bg: theme.SelBg, Fg: theme.Danger}
					}
				}
				s.Text(x+conflictNameW+2*conflictSideW+7, yy, truncateFits(conflictLabel(ask.actions[ri]), w-conflictNameW-2*conflictSideW-7), ast)
			}
			s.Text(x, hy+2+conflictRows+1, conflictSummary(ask.actions), stPlain())
		},
		OnKey: func(k KeyEvent, _ *Dialog) bool {
			n := len(ask.cs)
			if k.Key == KeyRune && k.Mod == 0 {
				switch k.Rune {
				case 'o', 's', 'r':
					if ask.sel >= 0 && ask.sel < n {
						ask.actions[ask.sel] = conflictAction(k.Rune)
					}
					return true
				case 'O', 'S', 'R':
					act := conflictAction(k.Rune + ('a' - 'A'))
					for i := range ask.actions {
						if ask.checked[i] {
							ask.actions[i] = act
						}
					}
					return true
				case ' ':
					if ask.sel >= 0 && ask.sel < n {
						ask.checked[ask.sel] = !ask.checked[ask.sel]
					}
					return true
				case 'a':
					all := true
					for _, c := range ask.checked {
						if !c {
							all = false
						}
					}
					for i := range ask.checked {
						ask.checked[i] = !all
					}
					return true
				}
			}
			switch k.Key {
			case KeyUp:
				if n > 0 {
					ask.sel = max(ask.sel-1, 0)
				}
				return true
			case KeyDown:
				if n > 0 {
					ask.sel = min(ask.sel+1, n-1)
				}
				return true
			case KeyPgUp:
				if n > 0 {
					ask.sel = max(ask.sel-conflictRows, 0)
				}
				return true
			case KeyPgDn:
				if n > 0 {
					ask.sel = min(ask.sel+conflictRows, n-1)
				}
				return true
			}
			return false
		},
		Buttons: []DialogButton{
			{Label: i18n.T("dlg.cancel"), Action: func() { b.app.PopModal() }},
			{Label: i18n.T("transfer.start"), Style: Style{Fg: theme.Accent}, Action: func() {
				decisions := make(map[string]string, len(ask.cs))
				for i, cf := range ask.cs {
					decisions[cf.DecisionKey] = ask.actions[i]
				}
				b.app.PopModal()
				onDecide(api.PolicyOverwrite, decisions)
			}},
		},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)
}

// The conflict dialog's column widths: the file name, and each side's
// "size  time" cell.
const (
	conflictNameW = 28
	conflictSideW = 20
)

// conflictLabel is a policy's word on the dialog (the desktop's own
// labels: Overwrite, Skip, Rename).
func conflictLabel(policy string) string {
	switch policy {
	case api.PolicySkip:
		return i18n.T("transfer.skip")
	case api.PolicyRename:
		return i18n.T("transfer.rename")
	}
	return i18n.T("transfer.overwrite")
}

// conflictAction maps the dialog's key to a policy.
func conflictAction(r rune) string {
	switch r {
	case 'o':
		return api.PolicyOverwrite
	case 's':
		return api.PolicySkip
	}
	return api.PolicyRename
}

// conflictSide is one side of a colliding file: the size and the
// modification time ("" when the side could not say).
func conflictSide(size int64, rfc string) string {
	cell := humanBytes(size)
	if ts, err := time.Parse(time.RFC3339, rfc); err == nil {
		cell += " " + ts.Local().Format("01-02 15:04")
	}
	return cell
}

// conflictSummary counts the actions the way the desktop's summary line
// does: "N overwrite · N skip · N rename".
func conflictSummary(actions []string) string {
	n := map[string]int{}
	for _, a := range actions {
		n[a]++
	}
	return i18n.T("tui.conflict.summary", "sep", string(glSep),
		"ow", n[api.PolicyOverwrite], "owLabel", conflictLabel(api.PolicyOverwrite),
		"skip", n[api.PolicySkip], "skipLabel", conflictLabel(api.PolicySkip),
		"rename", n[api.PolicyRename], "renameLabel", conflictLabel(api.PolicyRename))
}

func (b *Browser) beginXfer(x *xferRow) {
	b.xfer = append(b.xfer, x)
	b.xferOn = true
	if b.xferSel < 0 {
		b.xferSel = len(b.xfer) - 1 // nothing selected: the newest row
	}
}

// ── verbs: copy and paste (S3 in-account) ────────────────────────────────

func (b *Browser) copyMarked() {
	if !b.s3 || b.bucket == "" {
		b.flash(i18n.T("tui.copy.needsBucket"), false)
		return
	}
	ents := b.selectedEntries()
	if len(ents) == 0 {
		b.flash(i18n.T("tui.err.nothingSelected"), false)
		return
	}
	b.clip = b.clip[:0]
	b.clipDir = b.prefix
	for _, e := range ents {
		// The desktop's clipboard carries the listing's own keys — a
		// folder's ends in "/", which is what the into-itself law and
		// the transfer's IsDir read.
		k := e.Key
		if k == "" {
			k = objKey(b.prefix, e.Name)
		}
		if e.IsDir && !strings.HasSuffix(k, "/") {
			k += "/"
		}
		b.clip = append(b.clip, clipEntry{bucket: b.bucket, key: k, name: e.Name})
	}
	b.flash(i18n.T("tui.copy.copied", "n", len(b.clip), "dash", string(glDash)), true)
}

// pasteInto copies the clipboard's objects into the seated bucket/prefix
// through the desktop's pre-check road: the destination is probed
// first, a clean one pastes at once, collisions open the per-file dialog
// and its decisions ride CopySelection per destination key.
func (b *Browser) pasteInto() {
	if len(b.clip) == 0 {
		b.flash(i18n.T("tui.paste.nothingCopied"), false)
		return
	}
	if !b.s3 || b.bucket == "" {
		b.flash(i18n.T("tui.paste.needsBucket"), false)
		return
	}
	if b.refuseReadOnly(i18n.T("tui.verb.paste")) {
		return
	}
	// The desktop's two refusals: a same-folder paste is a no-op (it
	// would spam renames), and a folder cannot be copied into itself or
	// its own subtree (Explorer rules — intoItself's grammar).
	normP := func(s string) string { return strings.TrimRight(strings.ReplaceAll(s, "\\", "/"), "/") }
	if b.clip[0].bucket == b.bucket && normP(b.clipDir) == normP(b.prefix) {
		b.flash(i18n.T("tui.paste.sameFolder"), false)
		return
	}
	d := normP(b.prefix)
	for _, c := range b.clip {
		if !strings.HasSuffix(c.key, "/") {
			continue // files contain nothing
		}
		p := normP(c.key)
		if d == p || strings.HasPrefix(d+"/", p+"/") {
			b.flash(i18n.T("tui.paste.intoItself"), false)
			return
		}
	}
	dstBucket, dstPrefix := b.bucket, b.prefix
	srcBucket := b.clip[0].bucket
	keys := make([]string, len(b.clip))
	items := make([]api.XferItem, len(b.clip))
	for i, c := range b.clip {
		keys[i] = c.key
		items[i] = api.XferItem{Source: "", Bucket: srcBucket, Key: c.key, IsDir: strings.HasSuffix(c.key, "/")}
	}
	if preset := b.conflictPreset(); preset != "" {
		b.runPaste(srcBucket, keys, dstBucket, dstPrefix, preset, nil) // the standing answer
		return
	}
	dest := api.XferDest{Kind: "s3", Source: b.sourceName(), Bucket: dstBucket, Dir: dstPrefix}
	goValue(b.app, func() ([]api.ConflictInfo, error) {
		return b.svc.CheckConflicts(items, nil, dest)
	}, func(cs []api.ConflictInfo, err error) {
		switch {
		case errors.Is(err, api.ErrConflictTooManyFiles), errors.Is(err, api.ErrConflictTooManyRows):
			b.promptConflict(i18n.T("transfer.kindTransfer"), "", func(policy string) { b.runPaste(srcBucket, keys, dstBucket, dstPrefix, policy, nil) })
		case err != nil:
			b.flash(string(glCross)+" "+faceText(err), false)
		case len(cs) > 0:
			b.promptConflicts(cs, func(_ string, decisions map[string]string) {
				b.runPaste(srcBucket, keys, dstBucket, dstPrefix, api.PolicyOverwrite, decisions)
			})
		default:
			b.runPaste(srcBucket, keys, dstBucket, dstPrefix, api.PolicyOverwrite, nil)
		}
	})
}

// runPaste is the paste itself (a worker road; CopySelection addresses
// the view source — the seated one).
func (b *Browser) runPaste(srcBucket string, keys []string, dstBucket, dstPrefix, policy string, decisions map[string]string) {
	goValue(b.app, func() (api.CopyResult, error) {
		return b.svc.CopySelection(srcBucket, keys, dstBucket, dstPrefix, false, policy, decisions)
	}, func(res api.CopyResult, err error) {
		if err != nil {
			b.fail(err)
			return
		}
		n := res.Copied + res.Moved
		msg := i18n.N("tui.paste.done", n)
		if res.Skipped > 0 || len(res.Errors) > 0 {
			msg += " " + i18n.T("tui.paste.partial", "dash", string(glDash), "skipped", res.Skipped, "failed", len(res.Errors))
			b.flash(string(glCross)+" "+msg, false)
		} else {
			b.flash(string(glCheck)+" "+msg, true)
		}
		b.reload()
	})
}

// ── properties and help ───────────────────────────────────────────────────

func (b *Browser) showProperties() {
	pe := b.selected()
	if pe == nil {
		b.flash(i18n.T("tui.err.nothingSelected"), false)
		return
	}
	e := *pe
	kind := i18n.T("type.file")
	if e.IsDir {
		kind = i18n.T("type.folder")
	}
	rows := [][2]string{
		{i18n.T("name"), e.Name},
		{i18n.T("search.kind"), kind},
		{i18n.T("size"), i18n.T("tui.props.bytes", "size", humanBytes(e.Size), "n", e.Size)},
		{i18n.T("tui.col.modified"), b.timeCell(e)},
		{i18n.T("class"), e.StorageClass},
		{i18n.T("col.etag"), e.ETag},
		{i18n.T("col.mode"), e.Mode},
		{i18n.T("tui.props.where"), b.crumb()},
	}
	d := &Dialog{
		Title:  i18n.T("tui.ctx.properties"),
		Width:  60,
		Height: 12,
		Content: func(s *Screen, x, y, w, _ int) {
			yy := y + 1
			for _, r := range rows {
				if r[1] == "" {
					continue
				}
				s.Text(x, yy, truncateFits(r[0], 14), stDim())
				s.Text(x+16, yy, truncateFits(r[1], w-16), stPlain())
				yy++
			}
		},
		Buttons:  []DialogButton{{Label: i18n.T("tui.btn.close"), Action: func() { b.app.PopModal() }}},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)

	// The service's stat fills in what a listing never carries (content
	// type, encryption) when it lands — the dialog is already honest
	// with the listing's own facts.
	isS3, src, bucket := b.s3, b.sourceName(), b.bucket
	key := objKey(b.prefix, e.Name)
	if e.IsDir {
		key += "/"
	}
	rp := b.remotePath(e)
	goValue(b.app, func() ([][2]string, error) {
		if isS3 {
			st, err := b.svc.SourceStatObject(src, bucket, key)
			if err != nil {
				return nil, err
			}
			var out [][2]string
			if st.ContentType != "" {
				out = append(out, [2]string{i18n.T("tui.props.contentType"), st.ContentType})
			}
			if st.SSE != "" {
				out = append(out, [2]string{i18n.T("tui.props.encryption"), st.SSE})
			}
			return out, nil
		}
		st, err := b.svc.RemoteStat(src, rp)
		if err != nil {
			return nil, err
		}
		if st.Mode == "" || st.Mode == e.Mode {
			return nil, nil
		}
		return [][2]string{{i18n.T("col.mode"), st.Mode}}, nil
	}, func(extra [][2]string, err error) {
		if err != nil || b.app.TopModal() != d {
			return
		}
		rows = append(rows, extra...)
		d.Height += len(extra)
	})
}

// ── shared input dialog ───────────────────────────────────────────────────

func (b *Browser) promptInput(title, label, initial string, apply func(string)) {
	ti := &TextInput{Placeholder: label, Focused: true}
	ti.SetValue(initial)
	commit := func() {
		v := strings.TrimSpace(ti.Value())
		if v == "" {
			return
		}
		b.app.PopModal()
		apply(v)
	}
	ti.OnSubmit = func(string) { commit() }
	d := &Dialog{
		Title:  title,
		Width:  max(StringWidth(initial)+16, 44),
		Height: 7,
		Data:   ti,
		Content: func(s *Screen, x, y, w, _ int) {
			s.Text(x, y+1, label, stDim())
			ti.SetRect(x, y+2, w, 1)
			ti.Draw(s)
		},
		OnKey: func(k KeyEvent, _ *Dialog) bool {
			switch k.Key {
			case KeyEsc:
				b.app.PopModal()
				return true
			case KeyEnter:
				commit()
				return true
			}
			return ti.HandleKey(k)
		},
		Buttons: []DialogButton{
			{Label: i18n.T("dlg.cancel"), Action: func() { b.app.PopModal() }},
			{Label: title, Action: func() { commit() }},
		},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)
}

// ── the bottom panels' verbs (the command bar's and the panels' own) ───────

// clearXfers drops the finished rows from the panel and the service's
// finished jobs with them (both instant registry operations).
func (b *Browser) clearXfers() {
	b.svc.ClearFinishedTransfers(nil)
	b.dropSettledXfers()
	if len(b.xfer) == 0 {
		b.xferOn = false
	}
	if b.panel == panelXfer && len(b.xfer) == 0 {
		b.panel = panelNone
	}
}

// dropSettledXfers removes the panel's settled rows (done, failed,
// canceled) and keeps the live ones.
func (b *Browser) dropSettledXfers() {
	kept := b.xfer[:0]
	for _, x := range b.xfer {
		if x.live() || x.ID == "" && !x.Done && x.Err == "" {
			kept = append(kept, x)
		}
	}
	b.xfer = kept
	b.xferSel = min(b.xferSel, len(b.xfer)-1)
}

// clearTasks drops the finished rows from the tasks panel and the
// service's finished jobs and tasks with them (ClearFinishedTasks prunes
// both managers — so the transfer rows whose jobs it dropped go too:
// a row whose job is gone cannot be retried and would be a dead one).
func (b *Browser) clearTasks() {
	b.svc.ClearFinishedTasks(nil)
	b.dropSettledXfers()
	if len(b.xfer) == 0 {
		b.xferOn = false // both managers emptied: the transfers panel goes with its rows
	}
	b.syncTasks()
	if len(b.tasks) == 0 && len(b.xfer) == 0 && b.panel == panelTasks {
		b.panel = panelNone
	}
}

// navigate follows a URI or a relative path.
func (b *Browser) navigate(target string) {
	if i := strings.Index(target, "://"); i > 0 {
		scheme, rest := target[:i], target[i+3:]
		if scheme == "s3" {
			if !b.s3 {
				b.flash(i18n.T("tui.cd.notS3"), false)
				return
			}
			bk, p, _ := strings.Cut(rest, "/")
			if p != "" && !strings.HasSuffix(p, "/") {
				p += "/" // prefix form — a bare s3://bucket lists its root
			}
			b.bucket, b.prefix = bk, p
			b.navReload()
			return
		}
		for si, src := range b.sources {
			if strings.EqualFold(src.Name, scheme) {
				// The seat without dial's own listing: the source's root
				// is never listed on the way to the directory, so the
				// history records the one location the command named.
				if !b.seatSource(si) {
					return
				}
				b.prefix = cleanRemote(rest)
				b.navReload()
				return
			}
		}
		b.flash(i18n.T("tui.cmd.unknownSource", "name", scheme), false)
		return
	}
	if b.s3 && b.bucket != "" {
		b.prefix = prefixForm(b.prefix, target) // prefix form already
	} else {
		b.prefix = cleanRemote(joinKey(strings.TrimPrefix(b.prefix, "/"), target))
	}
	b.navReload()
}

// clipboardText is the service's clipboard seam (called on a worker):
// the text is kept for a manual-copy dialog and published to the
// terminal on the loop as OSC 52 — the one clipboard road a pure-Go
// program has over SSH and tmux (terminals that ignore it lose nothing).
func (b *Browser) clipboardText(text string) {
	b.clipMu.Lock()
	b.clipText = text
	b.clipMu.Unlock()
	b.app.TryPost(AppMsg{Kind: MsgClip, Data: text})
}

// copiedText answers the last text the service put on the clipboard.
func (b *Browser) copiedText() string {
	b.clipMu.Lock()
	defer b.clipMu.Unlock()
	return b.clipText
}
