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

	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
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
)

// statusHintsLine is the status bar's key-hint strip, built from the
// active glyph set so the ASCII face stays pure ASCII.
func statusHintsLine() string {
	return " f1 help " + glSep + " f2 rename " + glSep + " f7 mkdir " + glSep + " del delete " + glSep +
		" u upload " + glSep + " d download " + glSep + " c copy " + glSep + " v paste " + glSep + " : cmd"
}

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

	toast   string
	toastOk bool
	toastT  time.Time

	xfer   []*xferRow
	xferOn bool
	clip   []clipEntry

	logs         []api.LogLine // the event log ring
	legacyN      int           // on-disk legacy source count; -1 until counted
	reloadWanted bool          // a change nudge or a landing job: re-list on settle

	clipMu   sync.Mutex
	clipText string // the OS-clipboard road's in-process buffer (OSC 52's twin)

	version string
}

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
	Done   bool
	Cancel bool
	Err    string
}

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
		version: version,
	}

	b.src = NewTable("Sources", Column{Title: "Source", Flex: true})
	b.src.OnActivate = func(r *Row) { b.pickSourceByRow(r) }

	b.grid = NewTable("Objects",
		Column{Title: "Name", Flex: true},
		Column{Title: "Size", Width: 10, Right: true},
		Column{Title: "Modified", Width: 16, Right: true},
	)
	b.grid.Multi = true
	b.grid.OnActivate = func(*Row) { b.openEntry() }
	b.grid.OnHeader = func(col int) { b.sortBy(col) }

	b.cmdIn = &TextInput{Prompt: ":"}
	b.cmdIn.OnSubmit = func(v string) { b.runCommand(v) }
	b.cmdIn.OnCancel = func() { b.cmdOpen = false }
	b.filterIn = &TextInput{Prompt: "/"}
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
	app.OnQuitHint = func() { b.flash("Ctrl+C again to quit", false) }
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
		b.flash(b.noSourcesHint(), false)
		goValue(app, legacySources, func(srcs []profile.Source, err error) {
			if err != nil {
				return // the hint stays; :import-legacy reports the error itself
			}
			b.legacyN = len(srcs)
			if len(b.sources) == 0 && strings.HasPrefix(b.toast, "No sources yet") {
				b.flash(b.noSourcesHint(), false)
			}
		})
	}
	return b
}

// noSourcesHint is the empty-rail greeting: what seats a source in this
// face, with the on-disk count once it is known.
func (b *Browser) noSourcesHint() string {
	if b.legacyN > 0 {
		return fmt.Sprintf("No sources yet %s :import-legacy seats %d source(s) from profiles.json", glDash, b.legacyN)
	}
	return "No sources yet " + glDash + " :import-legacy seats the profiles.json sources"
}

// Close retires the live listing (called once the loop exits).
func (b *Browser) Close() { b.cancelList() }

// ── drawing ───────────────────────────────────────────────────────────────

func (b *Browser) Draw(s *Screen) {
	if b.TooSmall() {
		s.Text(0, 0, "terminal too small", stDanger())
		s.Text(0, 1, fmt.Sprintf("need at least %dx%d", minCols, minRows), stDim())
		return
	}
	w, h := s.Size()
	xferH := 0
	if b.xferOn && len(b.xfer) > 0 {
		xferH = min(max(len(b.xfer)+3, 5), h/2)
	}
	bodyH := h - 2 - xferH

	// Header: identity, breadcrumb, version.
	s.Text(1, 0, " s3b ", stAccent().Bold())
	s.Text(7, 0, truncateFits(b.crumb(), w-StringWidth(" s3b ")-StringWidth(b.version)-10), stDim())
	s.TextRight(w-2, 0, b.version+" ", stDim())

	// Source rail + listing.
	railW := min(30, max(w/4, 18))
	b.src.SetRect(0, 1, railW, bodyH)
	b.src.Focused = b.pane
	b.src.Draw(s)

	b.grid.SetRect(railW, 1, w-railW, bodyH)
	b.grid.Focused = !b.pane
	b.grid.Title = "Objects"
	if b.loading {
		b.grid.Title = "Objects " + glSep + " loading" + glyphEllipsis
	} else if b.filter != "" {
		b.grid.Title = "Objects " + glSep + " " + b.filter
	}
	b.grid.Draw(s)

	// Transfer panel.
	if xferH > 0 {
		bx := Box{BaseWidget: BaseWidget{x: 0, y: h - 1 - xferH, w: w, h: xferH}, Title: "Transfers", Hint: "f8"}
		bx.Draw(s)
		ix, iy, iw, _ := bx.Inner()
		for i, xr := range b.xfer[:min(len(b.xfer), xferH-2)] {
			yy := iy + i
			st := stPlain()
			switch {
			case xr.Err != "":
				st = stDanger()
			case xr.Done:
				st = stOk()
			}
			label := truncateFits(xr.Label, iw/2)
			s.Text(ix, yy, label, st)
			barW := iw - StringWidth(label) - 16
			if barW > 4 && xr.Totl > 0 {
				drawProgress(s, ix+iw-barW-13, yy, barW, float64(xr.Sent)/float64(xr.Totl))
			}
			s.TextRight(ix+iw-2, yy, b.xferTail(xr), stDim())
		}
	}

	b.drawStatus(s, w, h)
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
		count = fmt.Sprintf("%d item%s ", n, plural(n))
	}
	if b.toast != "" && time.Since(b.toastT) < toastTTL {
		st := stWarn()
		if b.toastOk {
			st = stOk()
		}
		s.Text(1, y, truncateFits(b.toast, w-StringWidth(count)-2), st)
	} else {
		s.Text(0, y, truncateFits(statusHintsLine(), w-StringWidth(count)-1), stDim())
	}
	s.TextRight(w-2, y, count, stDim())
}

// xferTail paints the right edge of a transfer row: verdict or percent.
func (b *Browser) xferTail(x *xferRow) string {
	switch {
	case x.Err != "":
		return string(glCross) + " failed "
	case x.Cancel:
		return string(glCross) + " canceled "
	case x.Done:
		return string(glCheck) + " done "
	case x.Totl > 0:
		return fmt.Sprintf("%d%% ", int(float64(x.Sent)/float64(x.Totl)*100))
	}
	return ""
}

// activeInput answers the text input that should receive typing.
func (b *Browser) activeInput() *TextInput {
	if m := b.app.TopModal(); m != nil {
		if ti, ok := m.Data.(*TextInput); ok {
			return ti
		}
		if ask, ok := m.Data.(*deleteAsk); ok && ask.escalate {
			return ask.ti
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

func (b *Browser) HandleKey(k KeyEvent) bool {
	// Text-entry modes swallow typing (Tab stays inert inside a bar).
	if b.filtering || b.cmdOpen {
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

	switch k.Key {
	case KeyTab, KeyBacktab:
		b.pane = !b.pane
		return true
	case KeyEsc:
		if b.filter != "" {
			b.setFilter("")
			return true
		}
		return false
	case KeyF1:
		b.showHelp()
		return true
	case KeyF5:
		b.reload()
		return true
	case KeyF7:
		b.promptMkdir()
		return true
	case KeyF8:
		b.xferOn = !b.xferOn
		return true
	case KeyDelete:
		b.confirmDelete()
		return true
	case KeyF2:
		b.promptRename()
		return true
	case KeyEnter:
		if k.Mod == ModAlt {
			b.showProperties()
			return true
		}
	}

	if k.Key == KeyRune && k.Mod == 0 {
		switch k.Rune {
		case ':':
			b.cmdOpen = true
			b.cmdIn.SetValue("")
			return true
		case '/':
			b.filterPrev = b.filter
			b.filtering = true
			b.filterIn.SetValue(b.filter)
			return true
		case 'u':
			b.promptUpload()
			return true
		case 'd':
			b.promptDownload()
			return true
		case 'c':
			b.copyMarked()
			return true
		case 'v':
			b.pasteInto()
			return true
		case 'r':
			b.reload()
			return true
		}
	}

	b.src.Focused, b.grid.Focused = b.pane, !b.pane
	if b.pane {
		return b.src.HandleKey(k)
	}
	if k.Key == KeyBackspace {
		b.up()
		return true
	}
	return b.grid.HandleKey(k)
}

func (b *Browser) HandleMouse(m MouseEvent) bool {
	if b.src.HandleMouse(m) {
		return true
	}
	return b.grid.HandleMouse(m)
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
			Cells:      []string{string(bd.Glyph) + " " + src.Name + scope},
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

func (b *Browser) pickSourceByRow(r *Row) {
	if r == nil {
		return
	}
	if i, ok := r.Data.(int); ok && i != b.sel {
		b.dial(i)
	}
}

// dial seats a source: the view source for S3 (instant — the service
// remembers the name; every pinned verb dials its own client), the
// root for remote engines, then the first listing. Failures surface as
// listing errors: a dead endpoint is honest about the seat it names.
func (b *Browser) dial(i int) {
	if i < 0 || i >= len(b.sources) {
		return
	}
	src := b.sources[i]
	b.cancelList()
	b.s3, b.bucket, b.prefix = false, "", "/"
	b.setFilter("")

	switch src.Type {
	case profile.TypeS3:
		if err := b.svc.SetViewSource(src.Name); err != nil {
			b.dialed = false
			b.fail(fmt.Errorf("source %s: %w", src.Name, err))
			return
		}
		b.s3 = true
		b.bucket = src.Bucket
	}
	// The seat follows the dial: crumb() and the rail read b.sel.
	b.sel = i
	b.dialed = true
	b.src.Sel = i
	b.src.MoveSel(0)
	b.navReload()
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
			sb.WriteString(" " + glCrumb + " buckets")
		} else {
			sb.WriteString(" " + glCrumb + " s3://" + b.bucket)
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
		b.landListing(listResult{seq: seq, err: errors.New("no source selected")})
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

// navReload re-lists a CHANGED view from its top: dial, descent,
// ascent, :cd. The fold never survives a view change — an Off carried
// from the previous listing (bounds-clamped into a shorter universe)
// hides the new view's early rows — and neither does the selection: the
// new view seats its first row (applyView), never whatever row happens
// to carry the old index. reload() keeps both for same-view refreshes
// (F5, r, post-verb re-lists, the root refusal).
func (b *Browser) navReload() {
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
			b.toast = ""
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
		switch j.Status {
		case api.JobDone:
			x.Done, x.Sent = true, x.Totl
		case api.JobError:
			x.Err = j.Error
			if x.Err == "" {
				x.Err = "failed"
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
	b.flash(string(glCross)+" "+err.Error(), false)
}

func (b *Browser) flash(msg string, ok bool) {
	b.toast, b.toastOk, b.toastT = msg, ok, time.Now()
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

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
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

func (b *Browser) up() {
	if b.s3 {
		switch {
		case b.bucket == "":
			b.flash("already at the account root", false)
			b.reload() // same view — the refusal keeps the fold
			return
		case b.prefix == "":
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
			b.flash("at the source root", false)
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
			b.flash(string(glCross)+" "+err.Error(), false)
		} else {
			b.flash(string(glCheck)+" "+okMsg, true)
		}
		if b.seated() {
			b.reload()
		}
	})
}

func (b *Browser) promptMkdir() {
	b.promptInput("New folder", "folder name", "", func(name string) { b.mkdirAt(name) })
}

func (b *Browser) mkdirAt(name string) {
	if !b.seated() {
		b.flash("no source selected", false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash("pick a bucket first", false)
		return
	}
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	dir := cleanRemote(joinKey(strings.TrimPrefix(prefix, "/"), name))
	b.runVerb("folder "+name+" created", func() error {
		if isS3 {
			return b.svc.SourceCreateFolder(src, bucket, prefix, name)
		}
		return b.svc.RemoteMkdir(src, dir)
	})
}

func (b *Browser) promptRename() {
	e := b.selected()
	if e == nil {
		b.flash("nothing selected", false)
		return
	}
	b.promptInput("Rename", "new name", e.Name, func(name string) { b.renameEntry(*e, name) })
}

func (b *Browser) renameEntry(e listing.Entry, name string) {
	if !b.seated() {
		b.flash("no source selected", false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash("pick a bucket first", false)
		return
	}
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	oldKey := objKey(prefix, e.Name)
	if e.IsDir {
		oldKey += "/"
	}
	rp := b.remotePath(e)
	b.runVerb("renamed to "+name, func() error {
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
		b.flash("nothing selected", false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash("pick a bucket first", false)
		return
	}
	ask := &deleteAsk{ents: ents, ti: &TextInput{Placeholder: `type "delete"`}}
	shown := min(len(ents), 3)
	d := &Dialog{
		Title:  "Delete",
		Width:  64,
		Height: 7 + shown + boolInt(len(ents) > shown),
		Data:   ask,
		Content: func(s *Screen, x, y, w, _ int) {
			s.Text(x, y+1, truncateFits(fmt.Sprintf("Delete %d item(s)? This cannot be undone.", len(ents)), w), stPlain())
			for i := range shown {
				// a neutral bullet: the cross glyph is the error mark, and a
				// victim list reading like failures invites the wrong glance
				s.Text(x, y+2+i, truncateFits("  "+string(glDot)+" "+ents[i].Name, w), stDanger())
			}
			if len(ents) > shown {
				s.Text(x, y+2+shown, fmt.Sprintf("  %s and %d more", string(glyphEllipsis), len(ents)-shown), stDim())
			}
			yy := y + 3 + shown
			switch {
			case ask.err != "":
				s.Text(x, yy, truncateFits(string(glCross)+" "+ask.err, w), stWarn())
			case !ask.ready:
				s.Text(x, yy, "counting"+glyphEllipsis, stDim())
			default:
				s.Text(x, yy, truncateFits(ask.preview, w), stWarn())
			}
			if ask.escalate {
				s.Text(x, yy+2, `Type "delete" to confirm:`, stDanger())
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
			{Label: "Cancel", Action: func() { b.app.PopModal() }},
			{Label: "Delete", Style: Style{Fg: theme.Danger}, Action: func() {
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
				line: fmt.Sprintf("%d item(s) %s %d object(s), %d folder(s) %s %s",
					p.Count, sep, p.Objects, p.Folders, dash, humanBytes(p.Bytes)),
				escalate: p.RequiresL2,
			}, nil
		}
		p, err := b.svc.RemoteDeletePreview(src, keys)
		if err != nil {
			return deletePreview{}, err
		}
		line := fmt.Sprintf("%d file(s), %d folder(s) %s %s", p.Files, p.Folders, dash, humanBytes(p.Bytes))
		if len(p.Errors) > 0 {
			line += " " + sep + " " + fmt.Sprintf("%d path(s) unreadable", len(p.Errors))
		}
		return deletePreview{line: line, escalate: p.RequiresL2}, nil
	}, func(p deletePreview, err error) {
		if b.app.TopModal() == nil || b.app.TopModal().Data != ask {
			return // the user already walked away
		}
		if err != nil {
			ask.err = err.Error()
			return
		}
		ask.preview, ask.ready, ask.escalate = p.line, true, p.escalate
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
	b.runVerb("deleted", func() error {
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
		b.flash("no source selected", false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.flash("pick a bucket first", false)
		return
	}
	cwd, _ := os.Getwd()
	b.promptInput("Upload", "local file path", cwd+string(os.PathSeparator), func(p string) { b.upload(p) })
}

// uploadDest is where the u verb lands: the seated bucket/prefix, or
// the seated remote folder.
func (b *Browser) uploadDest() api.XferDest {
	if b.s3 {
		return api.XferDest{Kind: "s3", Source: b.sourceName(), Bucket: b.bucket, Dir: b.prefix}
	}
	return api.XferDest{Kind: "remote", Source: b.sourceName(), Dir: b.prefix}
}

func (b *Browser) upload(p string) {
	dest := b.uploadDest()
	goValue(b.app, func() ([]api.ConflictInfo, error) {
		return b.svc.CheckConflicts(nil, []string{p}, dest)
	}, func(cs []api.ConflictInfo, err error) {
		if err != nil {
			b.flash(string(glCross)+" "+err.Error(), false)
			return
		}
		if len(cs) > 0 {
			b.promptConflict(len(cs), func(policy string) { b.startUpload(p, policy) })
			return
		}
		b.startUpload(p, api.PolicyOverwrite)
	})
}

func (b *Browser) startUpload(p, policy string) {
	name := path.Base(strings.ReplaceAll(p, "\\", "/"))
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	b.startJob(string(glUp)+" "+name, func() (string, error) {
		if isS3 {
			return b.svc.Upload([]string{p}, bucket, prefix, policy, 0, nil)
		}
		return b.svc.TransferCross(nil, []string{p}, api.XferDest{Kind: "remote", Source: src, Dir: prefix}, policy, 0, false, nil, false)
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
		b.flash("select a file to download", false)
		return
	}
	cwd, _ := os.Getwd()
	b.promptInput("Download", "local directory", cwd, func(dir string) { b.download(files, dir) })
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
	_, xi := downloadItems(src, bucket, prefix, ents)
	dest := api.XferDest{Kind: "local", Dir: dir}
	goValue(b.app, func() ([]api.ConflictInfo, error) {
		return b.svc.CheckConflicts(xi, nil, dest)
	}, func(cs []api.ConflictInfo, err error) {
		if err != nil {
			b.flash(string(glCross)+" "+err.Error(), false)
			return
		}
		if len(cs) > 0 {
			b.promptConflict(len(cs), func(policy string) { b.startDownload(ents, dir, policy) })
			return
		}
		b.startDownload(ents, dir, api.PolicyOverwrite)
	})
}

func (b *Browser) startDownload(ents []listing.Entry, dir, policy string) {
	label := string(glDown) + " " + ents[0].Name
	if len(ents) > 1 {
		label += fmt.Sprintf(" +%d", len(ents)-1)
	}
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	b.startJob(label, func() (string, error) {
		dl, xi := downloadItems(src, bucket, prefix, ents)
		if isS3 {
			return b.svc.Download(bucket, dl, dir, policy, 0, nil)
		}
		return b.svc.TransferCross(xi, nil, api.XferDest{Kind: "local", Dir: dir}, policy, 0, false, nil, false)
	})
}

// promptConflict asks the conflict policy once for the whole transfer
// (per-file decisions are the A2 dialog): Cancel is the safe default,
// and nothing is ever overwritten silently.
func (b *Browser) promptConflict(n int, onPolicy func(string)) {
	d := &Dialog{
		Title:  "Conflict",
		Width:  64,
		Height: 8,
		Content: func(s *Screen, x, y, w, _ int) {
			s.Text(x, y+1, truncateFits(fmt.Sprintf("%d item(s) already exist at the destination.", n), w), stWarn())
			s.Text(x, y+2, "Skip keeps them, Overwrite replaces them, Rename keeps both.", stDim())
		},
		Buttons: []DialogButton{
			{Label: "Cancel", Action: func() { b.app.PopModal() }},
			{Label: "Skip", Action: func() { b.app.PopModal(); onPolicy(api.PolicySkip) }},
			{Label: "Overwrite", Style: Style{Fg: theme.Danger}, Action: func() { b.app.PopModal(); onPolicy(api.PolicyOverwrite) }},
			{Label: "Rename", Action: func() { b.app.PopModal(); onPolicy(api.PolicyRename) }},
		},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)
}

func (b *Browser) beginXfer(x *xferRow) {
	b.xfer = append(b.xfer, x)
	b.xferOn = true
}

// ── verbs: copy and paste (S3 in-account) ────────────────────────────────

func (b *Browser) copyMarked() {
	if !b.s3 || b.bucket == "" {
		b.flash("copy needs an S3 bucket", false)
		return
	}
	ents := b.selectedEntries()
	if len(ents) == 0 {
		b.flash("nothing selected", false)
		return
	}
	b.clip = b.clip[:0]
	for _, e := range ents {
		b.clip = append(b.clip, clipEntry{bucket: b.bucket, key: objKey(b.prefix, e.Name), name: e.Name})
	}
	b.flash(fmt.Sprintf("copied %d "+glDash+" v pastes into this folder", len(b.clip)), true)
}

func (b *Browser) pasteInto() {
	if len(b.clip) == 0 {
		b.flash("nothing copied", false)
		return
	}
	if !b.s3 || b.bucket == "" {
		b.flash("paste needs an S3 bucket", false)
		return
	}
	dstBucket, dstPrefix := b.bucket, b.prefix
	srcBucket := b.clip[0].bucket
	keys := make([]string, len(b.clip))
	for i, c := range b.clip {
		keys[i] = c.key
	}
	// CopySelection addresses the view source — the seated one.
	goValue(b.app, func() (api.CopyResult, error) {
		return b.svc.CopySelection(srcBucket, keys, dstBucket, dstPrefix, false, api.PolicyOverwrite, nil)
	}, func(res api.CopyResult, err error) {
		if err != nil {
			b.fail(err)
			return
		}
		n := res.Copied + res.Moved
		msg := fmt.Sprintf("pasted %d item(s)", n)
		if res.Skipped > 0 || len(res.Errors) > 0 {
			msg += fmt.Sprintf(" %s %d skipped, %d failed", glDash, res.Skipped, len(res.Errors))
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
		b.flash("nothing selected", false)
		return
	}
	e := *pe
	rows := [][2]string{
		{"Name", e.Name},
		{"Kind", map[bool]string{true: "folder", false: "file"}[e.IsDir]},
		{"Size", fmt.Sprintf("%s (%d bytes)", humanBytes(e.Size), e.Size)},
		{"Modified", b.timeCell(e)},
		{"Storage class", e.StorageClass},
		{"ETag", e.ETag},
		{"Mode", e.Mode},
		{"Where", b.crumb()},
	}
	d := &Dialog{
		Title:  "Properties",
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
		Buttons:  []DialogButton{{Label: "Close", Action: func() { b.app.PopModal() }}},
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
				out = append(out, [2]string{"Content type", st.ContentType})
			}
			if st.SSE != "" {
				out = append(out, [2]string{"Encryption", st.SSE})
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
		return [][2]string{{"Mode", st.Mode}}, nil
	}, func(extra [][2]string, err error) {
		if err != nil || b.app.TopModal() != d {
			return
		}
		rows = append(rows, extra...)
		d.Height += len(extra)
	})
}

func (b *Browser) showHelp() {
	keys := [][2]string{
		{"Tab", "switch source rail " + glSwap + " listing"},
		{"Enter", "open folder / file properties"},
		{"Backspace", "parent folder"},
		{"/", "filter"},
		{":", "command bar"},
		{"F2", "rename"},
		{"F7", "new folder"},
		{"Del", "delete"},
		{"Space / Ctrl+Click", "mark items"},
		{"c / v", "copy / paste (S3)"},
		{"u / d", "upload / download"},
		{"F8", "transfers panel"},
		{"Alt+Enter", "properties"},
		{"F5 / r", "refresh"},
		{"Ctrl+C " + glTimes + "2 " + glSep + " Ctrl+Q " + glSep + " :q", "quit"},
	}
	d := &Dialog{
		Title:  "Keys",
		Width:  54,
		Height: len(keys) + 6,
		Content: func(s *Screen, x, y, w, _ int) {
			for i, r := range keys {
				s.Text(x, y+1+i, truncateFits(r[0], 26), stAccent())
				s.Text(x+28, y+1+i, truncateFits(r[1], w-28), stPlain())
			}
		},
		Buttons:  []DialogButton{{Label: "Close", Action: func() { b.app.PopModal() }}},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)
}

// ── shared input dialog ───────────────────────────────────────────────────

func (b *Browser) promptInput(title, label, initial string, apply func(string)) {
	ti := &TextInput{Placeholder: label}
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
			{Label: "Cancel", Action: func() { b.app.PopModal() }},
			{Label: title, Action: func() { commit() }},
		},
		OnCancel: func() { b.app.PopModal() },
	}
	b.app.PushModal(d)
}

// ── command bar ───────────────────────────────────────────────────────────

func (b *Browser) runCommand(line string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}
	switch fields[0] {
	case "q", "quit", "exit":
		b.app.Quit()
	case "cd":
		if len(fields) < 2 {
			b.flash("usage: cd s3://bucket/prefix | NAME://dir | sub/dir", false)
			return
		}
		b.navigate(fields[1])
	case "mkdir":
		if len(fields) < 2 {
			b.flash("usage: mkdir NAME", false)
			return
		}
		b.mkdirAt(strings.Join(fields[1:], " "))
	case "rm":
		b.confirmDelete()
	case "refresh", "r":
		b.reload()
	case "sources":
		b.pane = true
	case "xfers":
		b.xferOn = !b.xferOn
	case "clear-xfers":
		b.clearXfers()
	case "import-legacy":
		b.importLegacy()
	case "help":
		b.showHelp()
	default:
		b.flash("unknown command: "+fields[0]+" "+glDash+" try :help", false)
	}
}

// clearXfers drops the finished rows from the panel and the service's
// finished jobs with them (both instant registry operations).
func (b *Browser) clearXfers() {
	kept := b.xfer[:0]
	for _, x := range b.xfer {
		if !x.Done && x.Err == "" {
			kept = append(kept, x)
		}
	}
	b.xfer = kept
	b.svc.ClearFinishedTransfers(nil)
	if len(b.xfer) == 0 {
		b.xferOn = false
	}
}

// navigate follows a URI or a relative path.
func (b *Browser) navigate(target string) {
	if i := strings.Index(target, "://"); i > 0 {
		scheme, rest := target[:i], target[i+3:]
		if scheme == "s3" {
			if !b.s3 {
				b.flash("the current source is not S3 — pick one first", false)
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
				b.dial(si) // dial seats the source itself
				b.prefix = cleanRemote(rest)
				b.navReload()
				return
			}
		}
		b.flash("unknown source: "+scheme, false)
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
