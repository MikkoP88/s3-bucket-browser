package tui

import (
	"slices"
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/listing"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// ── the Delete Window ──────────────────────────────────────────────────────
//
// The desktop's delete window (frontend/js/dialogs.js deleteWindow) in the
// terminal's grammar — the one template every destructive confirmation
// is built on: the target headline, the counted stats, the delete types a
// versioned bucket offers (the safe marker delete first), the amber
// consequence line of the chosen type, and the typed partition. The
// window opens at once with Cancel focused while the service counts
// off-loop (count-then-act: nothing is armed until the count lands) and
// the facts grow it in place.
//
// The typed word is demanded when the desktop's Require-typing setting is
// on, when the count crossed the force threshold (the GUI's L2 — the
// terminal face keeps it as a typed escalation whatever the setting says,
// a documented divergence) or when the verb names its own word (the
// bucket's name). The confirmed window IS the force contract: a
// destructive type or an escalated count carries force to the service,
// which re-counts at act time behind the same gate (an act whose fresh
// count crossed the threshold without force is refused there, by name).

// The delete types the desktop's S3_DEL_MODES offer, by id.
const (
	delMarker    = ""            // the safe default: a delete marker, restorable
	delKeep      = "keepcurrent" // every noncurrent version and marker goes, the current stays
	delPermanent = "permanent"   // every version and marker destroyed
)

// delModeRow answers a delete type's label and hint — the desktop's own
// words, in the desktop's own order.
func delModeRow(code string) (label, hint string) {
	switch code {
	case delKeep:
		return i18n.T("delm.keep"), i18n.T("delm.keepHint")
	case delPermanent:
		return i18n.T("delm.perm"), i18n.T("delm.permHint")
	}
	return i18n.T("delm.marker"), i18n.T("delm.markerHint")
}

// delKind names which act a confirmed window runs.
type delKind int

const (
	delSelection delKind = iota // S3 objects under the chosen type, or remote paths
	delBucket                   // the bucket and everything in it
)

// delFacts is the count phase's verdict — numbers the loop composes into
// words (never words composed on a worker).
type delFacts struct {
	objects, folders int64
	total            int64 // S3: the walk total behind the folders (Count)
	bytes            int64
	unreadable       int  // remote paths the preview could not walk
	versioned        bool // S3: the bucket's versioning is Enabled
	remote           bool // a remote source: no history, no trash
	l2               bool // the count crossed the force threshold
	modes            []string
}

// delAsk is the Delete Window's payload. Written on the loop goroutine
// only (the count phase hands its verdict over goValue's channel).
type delAsk struct {
	kind   delKind
	target string // the headline: s3://bucket/key, NAME://bucket/prefix, NAME:/path, s3://bucket
	src    string // the seated source's name (the service verbs' handle)
	bucket string // S3: the bucket; "" = remote paths
	keys   []string

	// the facts the count phase lands
	stats     []string
	modes     []string // the delete types offered; more than one draws the radios
	versioned bool
	l2        bool
	typed     bool
	word      string
	err       string
	ready     bool

	mode  string // the chosen delete type
	warn  string
	cands []string

	// the key stops: the radios then the typed input; cur -1 = the
	// buttons hold the keys
	cur  int
	fold int // the first content row on screen (the rows fold when they outnumber the box)
	ti   *TextInput
	dlg  *Dialog

	lw   int      // the inner width the rows were laid out for
	rows []delRow // the laid-out content, top to bottom
}

// delRow is one painted content row. A radio row and the input row are
// key stops (stop names the stop; -1 = none); under marks a radio's own
// rows — its wrapped label's tail, its hint — that travel with it through
// the fold; in marks the input.
type delRow struct {
	text  string
	st    Style
	stop  int
	under bool
	in    bool
}

// confirmDelete opens the Delete Window for the marked rows (Del, :rm,
// the context menu; preset is the desktop's Shift+Del — the window opens
// on the permanent type where the bucket offers it). On the bucket list
// the marked row is a bucket: that ladder is the bucket window's own.
func (b *Browser) confirmDelete(preset string) {
	ents := b.selectedEntries()
	if len(ents) == 0 {
		b.flash(i18n.T("tui.err.nothingSelected"), false)
		return
	}
	if !b.seated() {
		b.flash(i18n.T("tui.err.noSource"), false)
		return
	}
	if b.s3 && b.bucket == "" {
		b.confirmDeleteBucket(ents[0])
		return
	}
	if b.refuseReadOnly(i18n.T("tui.verb.delete")) {
		return
	}
	isS3, src, bucket, prefix := b.s3, b.sourceName(), b.bucket, b.prefix
	name := b.sources[b.sel].Name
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
	// The desktop's headline: the one victim by name, a batch by its
	// place (a folder's key keeps its slash — it says what it is).
	target := "s3://" + bucket + "/" + keys[0]
	if len(ents) > 1 {
		target = name + "://" + bucket + "/" + prefix
	}
	if !isS3 {
		target = name + ":" + keys[0]
		if len(ents) > 1 {
			target = name + ":" + prefix
		}
		bucket = ""
	}
	ask := &delAsk{
		kind: delSelection, target: target, src: src, bucket: bucket, keys: keys, mode: preset,
		ti: &TextInput{Placeholder: i18n.T("tui.delete.typePlaceholder"), Focused: true},
	}
	d := b.pushDeleteWindow(ask, i18n.T("delw.title"), i18n.T("delw.go"))

	goValue(b.app, func() (delFacts, error) {
		if !isS3 {
			p, err := b.svc.RemoteDeletePreview(src, keys)
			if err != nil {
				return delFacts{}, err
			}
			return delFacts{objects: p.Files, folders: p.Folders, bytes: p.Bytes, unreadable: len(p.Errors), remote: true, l2: p.RequiresL2}, nil
		}
		p, err := b.svc.SourcePreviewDelete(src, bucket, keys)
		if err != nil {
			return delFacts{}, err
		}
		f := delFacts{objects: int64(p.Objects), folders: int64(p.Folders), total: int64(p.Count), bytes: p.Bytes, l2: p.RequiresL2}
		// The guard decides the delete types. A guard the service could not
		// read answers as no history: the consequence line then says the
		// truth it can vouch for (deletion is final) — overstated never
		// understated, the desktop's own conservative read.
		if g, err := b.svc.SourceGetBucketGuard(src, bucket); err == nil && g.Versioning == "Enabled" {
			f.versioned = true
			f.modes = []string{delMarker, delKeep, delPermanent}
		}
		return f, nil
	}, func(f delFacts, err error) {
		if b.app.TopModal() != d {
			return // the user already walked away
		}
		if err != nil {
			ask.err = asciiSafe(err.Error())
			ask.layout(d)
			b.app.Repaint()
			return
		}
		// The words are the loop's: the stats row, the single-type window's
		// consequence note, and the notes the warn slot reserves rows for
		// (the tallest of them — choosing a type never moves the window).
		ask.stats = selectionStats(f)
		ask.modes, ask.versioned, ask.l2 = f.modes, f.versioned, f.l2
		switch {
		case f.remote:
			ask.warn, ask.cands = i18n.T("tui.delete.remoteWarn"), []string{i18n.T("tui.delete.remoteWarn")}
		case len(f.modes) > 1:
			ask.cands = []string{i18n.T("delw.permWarn"), i18n.T("delw.keepWarn")}
		default:
			ask.cands = []string{i18n.T("delw.noHistory")}
		}
		if !slices.Contains(ask.modes, ask.mode) {
			ask.mode = ""
			if len(ask.modes) > 0 {
				ask.mode = ask.modes[0]
			}
		}
		ask.ready = true
		b.landDeleteFacts(ask, d)
	})
}

// selectionStats composes the window's stats row from the counts — the
// desktop's rows (the objects, the folders when there are any, the bytes
// when there are any) and, where folders stand in the selection, the walk
// total behind them: the typed escalation above the force threshold must
// read as a count (51 objects behind one folder row), never as "1 folder".
// A folder-only selection omits the zero objects count.
func selectionStats(f delFacts) []string {
	var parts []string
	if f.objects > 0 || f.folders == 0 {
		parts = append(parts, i18n.T("delw.objects", "n", f.objects))
	}
	if f.folders > 0 {
		parts = append(parts, i18n.T("delw.folders", "n", f.folders))
	}
	if f.total > f.objects {
		parts = append(parts, i18n.T("tui.delete.total", "n", f.total))
	}
	if f.bytes > 0 {
		parts = append(parts, humanBytes(f.bytes))
	}
	if f.unreadable > 0 {
		parts = append(parts, i18n.N("tui.delete.unreadable", f.unreadable))
	}
	return []string{strings.Join(parts, " "+string(glSep)+" ")}
}

// landDeleteFacts seats the landed facts: the typed partition the desktop's
// rules arm, the rows laid out again, and the keys where the desktop
// focuses them — the typed input, else the chosen delete type's radio (the
// preset Shift+Del opened on, else the safe first) — but only for a user
// who has not moved off Cancel meanwhile (the buttons stay theirs).
func (b *Browser) landDeleteFacts(ask *delAsk, d *Dialog) {
	ask.typed = ask.typed || b.prefs.DelTyped || ask.l2
	if ask.word == "" {
		ask.word = "delete" // the desktop's typedWord default
	}
	ask.layout(d)
	if n := ask.stops(); n > 0 && d.focusBtn == 0 {
		switch {
		case ask.typed:
			ask.take(len(ask.modes))
		case len(ask.modes) > 0:
			ask.take(ask.chosen())
		}
	}
	b.app.Repaint()
}

// confirmDeleteBucket is the desktop's deleteBucket ladder: the service
// counts the bucket (objects; versions and markers on a versioned one),
// the window names the bucket, the consequence and demands the bucket's
// own name as the typed word whatever the setting says, and the act
// removes a bucket-scoped source of that bucket with it (its root is
// gone).
func (b *Browser) confirmDeleteBucket(e listing.Entry) {
	if b.refuseReadOnly(i18n.T("tui.verb.delete")) {
		return
	}
	bucket, src := e.Name, b.sourceName()
	ask := &delAsk{
		kind: delBucket, target: "s3://" + bucket, src: src, bucket: bucket,
		typed: true, word: bucket,
		ti: &TextInput{Placeholder: bucket, Focused: true},
	}
	d := b.pushDeleteWindow(ask, i18n.T("tui.delbucket.title", "bucket", bucket), i18n.T("tui.delbucket.confirm"))
	goValue(b.app, func() (api.BucketDeletePreview, error) { return b.svc.PreviewBucketDelete(bucket) }, func(p api.BucketDeletePreview, err error) {
		if b.app.TopModal() != d {
			return
		}
		if err != nil {
			ask.err = asciiSafe(err.Error())
			ask.layout(d)
			b.app.Repaint()
			return
		}
		if p.RequiresL2 {
			ask.stats = []string{i18n.T("delw.objects", "n", p.ObjectCount)}
			if p.Versioned {
				ask.stats = append(ask.stats, i18n.T("ver.count", "n", p.VersionCount), i18n.T("mark.count", "n", p.DeleteMarkers))
			}
			ask.warn = i18n.T("tui.delbucket.warnFull")
		} else {
			ask.stats = []string{i18n.T("tui.delbucket.empty")}
			ask.warn = i18n.T("tui.delbucket.warnEmpty")
		}
		ask.cands = []string{ask.warn}
		ask.l2, ask.ready = p.RequiresL2, true
		b.landDeleteFacts(ask, d)
	})
}

// pushDeleteWindow opens the window over its payload: Cancel focused, the
// verb's button unarmed until the facts land and the typed word matches,
// Esc Cancel.
func (b *Browser) pushDeleteWindow(ask *delAsk, title, goLabel string) *Dialog {
	d := &Dialog{Title: title, Width: 80, Data: ask, Measure: ask.measure}
	ask.dlg = d
	ask.cur = -1
	cancel := func() { b.app.PopModal() }
	fire := func() {
		if !ask.armed() {
			return // unarmed: no count, no word, no delete
		}
		b.app.PopModal()
		b.deleteAct(ask)
	}
	d.Content = ask.draw
	d.ContentMouse = ask.mouse
	d.OnKey = ask.key
	d.OnCancel = cancel
	d.Buttons = []DialogButton{
		{Label: i18n.T("dlg.cancel"), Action: cancel},
		{Label: goLabel, Style: Style{Fg: theme.Danger}, Action: fire},
	}
	b.app.PushModal(d)
	return d
}

// armed reports whether the verb's button may fire: the count landed
// clean and the typed word, when the window demands one, is whole.
func (ask *delAsk) armed() bool {
	return ask.ready && ask.err == "" && (!ask.typed || strings.TrimSpace(ask.ti.Value()) == ask.word)
}

// warnLine is the amber consequence line of the chosen type: the
// destructive types' own notes, nothing for the safe default in a window
// that offers the choice (its radio hint already says it), and a
// single-type window's note — the caller's, or the no-history callout.
func (ask *delAsk) warnLine() string {
	if len(ask.modes) > 1 {
		switch ask.mode {
		case delPermanent:
			return i18n.T("delw.permWarn")
		case delKeep:
			return i18n.T("delw.keepWarn")
		}
		return ""
	}
	if ask.warn != "" {
		return ask.warn
	}
	return i18n.T("delw.noHistory")
}

// ── the act ────────────────────────────────────────────────────────────────

// deleteAct runs the confirmed window's act off-loop: the bucket (force —
// the window is the contract) with a bucket-scoped source of that bucket
// removed after it, an S3 selection through the chosen type's own API
// (a destructive type or an escalated count carries force), or the remote
// paths (force when the count escalated). The verdict reports like the
// desktop's reportDeleteResult: a partial failure names the count and the
// first errors, a clean act its own line; the view re-lists after.
func (b *Browser) deleteAct(ask *delAsk) {
	src, bucket, keys, mode, l2 := ask.src, ask.bucket, ask.keys, ask.mode, ask.l2
	if ask.kind == delBucket {
		seated := b.sourceName()
		b.runDelete(func() (api.DeleteResult, error) {
			res, err := b.svc.DeleteBucket(bucket, true)
			if err != nil {
				return res, err
			}
			// A source scoped to the bucket has no root any more: it leaves
			// the rail with it (the desktop's law) — the store write stays
			// on this worker road.
			if srcs, err := b.svc.ListSources(); err == nil {
				for _, s := range srcs {
					if s.Type == profile.TypeS3 && s.Bucket == bucket {
						if s.ID != "" {
							_ = b.svc.RemoveSource(s.ID)
						} else {
							_ = b.svc.RemoveSource(s.Name)
						}
					}
				}
			}
			return res, nil
		},
			func(n int) string { return i18n.T("tui.delbucket.done", "n", n) },
			func() { b.bucketGone(seated) })
		return
	}
	if bucket == "" {
		b.runDelete(func() (api.DeleteResult, error) {
			res, err := b.svc.RemoteRemove(src, keys, l2)
			if err != nil || res == nil {
				return api.DeleteResult{}, err
			}
			return api.DeleteResult{Deleted: res.Deleted, Errors: res.Errors}, nil
		}, func(n int) string { return i18n.T("tui.delete.doneRemote", "n", n) }, nil)
		return
	}
	force := mode != "" || l2
	switch mode {
	case delPermanent:
		b.runDelete(func() (api.DeleteResult, error) {
			return b.svc.SourceDeleteSelectionPermanent(src, bucket, keys, force)
		},
			func(n int) string { return i18n.T("tui.delete.donePermanent", "n", n) }, nil)
	case delKeep:
		b.runDelete(func() (api.DeleteResult, error) {
			return b.svc.SourceDeleteSelectionKeepCurrent(src, bucket, keys, force)
		},
			func(n int) string { return i18n.T("tui.delete.doneKeep", "n", n) }, nil)
	default:
		versioned := ask.versioned
		b.runDelete(func() (api.DeleteResult, error) { return b.svc.SourceDeleteSelection(src, bucket, keys, force) },
			func(n int) string {
				if versioned {
					return i18n.T("tui.delete.doneVersioned", "n", n)
				}
				return i18n.T("tui.delete.done", "n", n)
			}, nil)
	}
}

// bucketGone lands on the loop after a bucket left (its scoped sources
// removed on the worker road): the rail re-reads with the seated source
// kept by name, a seat whose source left re-homes, and the view re-lists
// (the bucket list without the bucket).
func (b *Browser) bucketGone(seated string) {
	b.refreshSources()
	if i := slices.IndexFunc(b.sources, func(s profile.Source) bool { return s.Name == seated }); i >= 0 && i != b.sel {
		// a removed row before the seat moved the indices: the seat stays
		// the source it dialed (no re-dial — the service re-creates the
		// client the removal invalidated)
		b.sel, b.src.Sel = i, i
		b.src.MoveSel(0)
	}
	if !b.seated() {
		b.reHome()
	}
}

// runDelete runs a confirmed delete off-loop and lands its verdict: a
// failure as a warn toast, a partial one naming the count and the first
// errors (the desktop's reportDeleteResult), a clean one its own line —
// and a fresh listing either way. after runs on success, before the
// re-list.
func (b *Browser) runDelete(act func() (api.DeleteResult, error), okLine func(n int) string, after func()) {
	goValue(b.app, act, func(res api.DeleteResult, err error) {
		switch {
		case err != nil:
			b.flash(string(glCross)+" "+faceText(err), false)
		case len(res.Errors) > 0:
			first := res.Errors
			if len(first) > 3 {
				first = first[:3]
			}
			b.flash(i18n.T("tui.delete.errors", "n", res.Deleted, "errors", strings.Join(first, "; ")), false)
		default:
			b.flash(string(glCheck)+" "+okLine(res.Deleted), true)
		}
		if err == nil && after != nil {
			after()
		}
		if b.seated() {
			b.reload()
		}
	})
}

// ── layout ─────────────────────────────────────────────────────────────────

// measure is the window's box for a screen: the nominal 80 or what the
// screen gives, the rows laid out for that width.
func (ask *delAsk) measure(availW, availH int) (int, int) {
	ask.layoutW(min(80, max(availW-4, 20)) - 2)
	return 80, len(ask.rows) + 4
}

// layout lays the rows out for the dialog's inner width (the box the
// dialog has, else the nominal).
func (ask *delAsk) layout(d *Dialog) {
	w := 80 - 2
	if _, _, dw, _ := d.Rect(); dw > 2 {
		w = dw - 2
	}
	ask.layoutW(w)
}

// txt is a plain content row (no key stop of its own).
func delTxt(text string, st Style) delRow { return delRow{text: text, st: st, stop: -1} }

// layoutW composes the content rows for an inner width: the target and
// the stats (whole, wrapped — a victim's name is never cut), the delete
// types with their hints, the consequence slot reserving the tallest of
// its notes so choosing a type never moves the window, and the typed
// partition. The rows fold from the top when they outnumber the box.
func (ask *delAsk) layoutW(w int) {
	w = max(w, 10)
	ask.lw = w
	ask.rows = ask.rows[:0]
	for _, l := range wrapCells(ask.target, w) {
		ask.rows = append(ask.rows, delTxt(l, Style{Fg: theme.Bright}))
	}
	switch {
	case ask.err != "":
		for _, l := range wrapText(string(glCross)+" "+ask.err, w) {
			ask.rows = append(ask.rows, delTxt(l, stWarn()))
		}
	case !ask.ready:
		ask.rows = append(ask.rows, delTxt(i18n.T("tasks.counting")+glyphEllipsis, stDim()))
	default:
		for _, s := range ask.stats {
			for _, l := range wrapCells(s, w) {
				ask.rows = append(ask.rows, delTxt(l, stPlain()))
			}
		}
	}
	if len(ask.modes) > 1 {
		ask.rows = append(ask.rows, delTxt(i18n.T("delw.modes"), stDim()))
		for i, m := range ask.modes {
			label, hint := delModeRow(m)
			ll := wrapText(label, w-4)
			ask.rows = append(ask.rows, delRow{text: ll[0], stop: i})
			for _, l := range ll[1:] { // a long label wraps under its radio, never cut
				ask.rows = append(ask.rows, delRow{text: "    " + l, st: stPlain(), stop: -1, under: true})
			}
			for _, hl := range wrapText(hint, w-4) {
				ask.rows = append(ask.rows, delRow{text: "    " + hl, st: stDim(), stop: -1, under: true})
			}
		}
	}
	if ask.ready && ask.err == "" {
		reserve := 1
		for _, c := range ask.cands {
			reserve = max(reserve, len(wrapText(c, w)))
		}
		note := wrapText(ask.warnLine(), w)
		for range reserve - len(note) {
			ask.rows = append(ask.rows, delTxt("", stWarn()))
		}
		for _, l := range note {
			ask.rows = append(ask.rows, delTxt(l, stWarn()))
		}
	}
	if ask.typed && ask.err == "" {
		ask.rows = append(ask.rows, delTxt(i18n.T("delw.typeWord", "word", ask.word), stDanger()))
		ask.rows = append(ask.rows, delRow{stop: len(ask.modes), in: true})
	}
}

// height is the content height the dialog gives the rows (its box minus
// the title, the footer and the rule between; the laid-out count before
// the box exists).
func (ask *delAsk) height() int {
	if ask.dlg != nil {
		if _, _, _, dh := ask.dlg.Rect(); dh > 4 {
			return dh - 4
		}
	}
	return len(ask.rows)
}

// anchor is the row that must stay on screen — the focused radio (with
// its hint rows after it) or the typed input — and how many rows it owns;
// -1 when the buttons hold the keys.
func (ask *delAsk) anchor() (row, n int) {
	switch {
	case ask.cur >= 0 && ask.cur < len(ask.modes):
		for i, r := range ask.rows {
			if r.stop == ask.cur {
				n = 1
				for j := i + 1; j < len(ask.rows) && ask.rows[j].under; j++ {
					n++
				}
				return i, n
			}
		}
	case ask.cur == len(ask.modes) && ask.typed:
		for i, r := range ask.rows {
			if r.in {
				return i, 1
			}
		}
	}
	return -1, 0
}

// clampFold keeps the drawn window of the rows (fold is its first row) on
// what matters when the rows outnumber the content height: everything when
// they fit; else the anchor row inside the window, and with the keys on
// the buttons the tail of a window that demands the word (the input is
// the guard) or the head of any other (the target and the counts).
func (ask *delAsk) clampFold() {
	n, h := len(ask.rows), ask.height()
	if n <= h {
		ask.fold = 0
		return
	}
	ask.fold = max(0, min(ask.fold, n-h))
	row, own := ask.anchor()
	if row < 0 {
		if ask.typed && ask.ready {
			ask.fold = n - h
		} else {
			ask.fold = 0
		}
		return
	}
	switch {
	case row < ask.fold:
		ask.fold = row
	case row+own > ask.fold+h:
		ask.fold = row + own - h
	}
	ask.fold = max(0, min(ask.fold, n-h))
}

// ── drawing ────────────────────────────────────────────────────────────────

// draw paints the rows through the fold: the focused stop highlighted, the
// radio of the chosen type filled, a radio's wrapped label under its row.
func (ask *delAsk) draw(s *Screen, x, y, w, h int) {
	if w != ask.lw {
		ask.layoutW(w)
	}
	ask.clampFold()
	for yy := 0; yy < h && ask.fold+yy < len(ask.rows); yy++ {
		r := ask.rows[ask.fold+yy]
		switch {
		case r.in:
			ask.ti.SetRect(x, y+yy, w, 1)
			focused := ask.cur == r.stop
			ask.ti.Focused = focused
			ask.ti.Style = stPlain()
			if focused {
				ask.ti.Style = Style{Fg: theme.Bright, Bg: theme.SelBg}
			}
			ask.ti.Draw(s)
		case r.stop >= 0:
			box := "( )"
			if ask.modes[r.stop] == ask.mode {
				box = "(o)"
			}
			st := stPlain()
			if ask.cur == r.stop {
				s.FillRect(x, y+yy, w, 1, stSel())
				st = stSel()
			}
			s.Text(x, y+yy, box+" "+r.text, st)
		default:
			s.Text(x, y+yy, r.text, r.st)
		}
	}
}

// ── keys ───────────────────────────────────────────────────────────────────

// stops is how many key stops the content has.
func (ask *delAsk) stops() int { return len(ask.modes) + boolInt(ask.typed) }

// take moves the keys to a stop — and onto a delete type's radio, chooses
// it (a radio group's cursor is its choice, the form's own law).
func (ask *delAsk) take(i int) {
	ask.cur = i
	if i >= 0 && i < len(ask.modes) {
		ask.mode = ask.modes[i]
	}
	ask.dlg.focusBtn = -1
	ask.clampFold()
}

// chosen is the chosen type's stop (the safe first when none is).
func (ask *delAsk) chosen() int { return max(slices.Index(ask.modes, ask.mode), 0) }

// enterStops hands the keys from the buttons into the content: forwards
// onto its first stop (the radio group, else the typed input), backwards
// onto its last (the typed input, else the radio group).
func (ask *delAsk) enterStops(dir int) {
	if dir > 0 {
		if len(ask.modes) > 0 {
			ask.take(ask.chosen())
		} else {
			ask.take(0)
		}
		return
	}
	if ask.typed {
		ask.take(len(ask.modes))
		return
	}
	ask.take(ask.chosen())
}

// walk moves the keys off a content stop, the desktop's own tab law: the
// radio group is ONE stop — Tab and Backtab leave it for the typed input
// or the buttons without choosing a type (the arrows choose; a user who
// picked keep-current must still be able to reach Delete) — and the typed
// input sits between the group and Cancel.
func (ask *delAsk) walk(dir int) {
	last := len(ask.dlg.Buttons) - 1
	if ask.cur < len(ask.modes) && ask.typed && dir > 0 { // the group, forwards: the input
		ask.take(len(ask.modes))
		return
	}
	if ask.cur == len(ask.modes) && dir < 0 && len(ask.modes) > 0 { // the input, backwards: the group
		ask.take(ask.chosen())
		return
	}
	ask.cur = -1
	if dir > 0 {
		ask.dlg.focusBtn = 0 // Cancel
	} else {
		ask.dlg.focusBtn = last // Delete
	}
}

// cycle moves the cursor and the choice through the delete types (a
// radio group's arrows select).
func (ask *delAsk) cycle(dir int) {
	if len(ask.modes) < 2 {
		return
	}
	ask.take((ask.chosen() + dir + len(ask.modes)) % len(ask.modes))
}

// key is the content's keys first: the stops' own grammar, the typed
// word landing in the input from the buttons too, and the ring law the
// form uses (Tab off the last button and Backtab off the first hand the
// keys to the content, and back). Esc with the keys on a stop is the
// dialog's cancel.
func (ask *delAsk) key(k KeyEvent, d *Dialog) bool {
	if ask.cur < 0 {
		// A user who Tabbed to a button and starts typing the word: the
		// runes land in the input (the word is the guard, routing to it
		// destroys nothing); the ring's own keys stay the chassis's.
		if ask.typed && ask.inputKey(k) {
			return ask.ti.HandleKey(k)
		}
		if ask.stops() > 0 && k.Key == KeyTab && d.focusBtn == len(d.Buttons)-1 {
			ask.enterStops(1)
			return true
		}
		if ask.stops() > 0 && k.Key == KeyBacktab && d.focusBtn <= 0 {
			ask.enterStops(-1)
			return true
		}
		return false
	}
	if ask.cur == len(ask.modes) && ask.typed { // the typed input
		switch k.Key {
		case KeyUp, KeyBacktab:
			ask.walk(-1)
			return true
		case KeyDown, KeyTab:
			ask.walk(1)
			return true
		case KeyEsc:
			return false
		case KeyEnter:
			// The desktop's input law: Enter submits — armed only.
			if ask.armed() {
				d.Buttons[len(d.Buttons)-1].Action()
			}
			return true
		}
		return ask.ti.HandleKey(k)
	}
	switch k.Key { // the radio group
	case KeyUp:
		ask.cycle(-1)
	case KeyDown:
		ask.cycle(1)
	case KeyLeft:
		ask.cycle(-1)
	case KeyRight:
		ask.cycle(1)
	case KeyTab:
		ask.walk(1)
	case KeyBacktab:
		ask.walk(-1)
	case KeyEsc:
		return false
	}
	return true
}

// inputKey reports whether the key is the typed word's own (a rune, the
// editing keys) — what the input takes when the buttons hold the keys.
func (ask *delAsk) inputKey(k KeyEvent) bool {
	if k.Key == KeyRune && k.Mod&(ModCtrl|ModAlt|ModMeta) == 0 {
		return true
	}
	switch k.Key {
	case KeyBackspace, KeyDelete, KeyHome, KeyEnd:
		return k.Mod == 0
	}
	return false
}

// mouse: a click on a radio chooses it, a click on the input focuses it,
// the wheel scrolls the rows through their fold.
func (ask *delAsk) mouse(m MouseEvent) bool {
	if m.Type == MouseWheelUp || m.Type == MouseWheelDown {
		n, h := len(ask.rows), ask.height()
		if n > h {
			if m.Type == MouseWheelUp {
				ask.fold = max(0, ask.fold-1)
			} else {
				ask.fold = min(ask.fold+1, n-h)
			}
		}
		return true
	}
	if m.Type != MousePress {
		return true
	}
	_, by, _, _ := ask.dlg.Rect()
	if m.Y <= by {
		return true
	}
	row := m.Y - by - 1
	if row < 0 || ask.fold+row >= len(ask.rows) || row >= ask.height() {
		return true
	}
	r := ask.rows[ask.fold+row]
	if r.in {
		ask.take(r.stop)
		return ask.ti.HandleMouse(m)
	}
	if r.stop >= 0 {
		ask.take(r.stop)
	}
	return true
}
