package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/appsettings"
)

// ── Settings ──────────────────────────────────────────────────────────────
//
// The desktop's Settings sheet (F12, :settings) in the terminal's grammar:
// the categories the face has a real seat for, one page at a time behind
// a tab strip (Alt+Left/Right or Ctrl+Left/Right turns the pages, a click
// on a tab names it); a draft nothing applies until Save; Reset stages
// the defaults into the draft; a dirty draft gates Esc and Cancel behind
// the desktop's confirm. Security stays live, the desktop's one exception
// to the draft model: enabling secure storage is an operation with
// on-disk consequences and round-trips the service the moment it is
// flipped. The engine tuning and the log-file preference are the
// service's own stores (appsettings.json, logsettings.json); the
// language, the conflict preset, the glyph set and the typed-delete
// switch are the terminal face's (tuiprefs.json).

// The desktop's TUNE_STEPS (frontend/js/settings.js), in its order: 0 is
// the default or auto entry (the caller's auto word stands in); every
// other entry's label is its value in the seated language (msLabel,
// partLabel, plainLabel).
var (
	stepListing = []int{0, 10_000, 30_000, 60_000, 120_000, 300_000}
	stepCompare = []int{0, 60_000, 300_000, 900_000, 1_800_000}
	stepRetries = []int{0, 1, 2, 3, 5, 8}
	stepPart    = []int{0, 5, 8, 16, 32, 64}
	stepConc    = []int{0, 1, 2, 4, 5, 8, 16}
	stepStall   = []int{0, 5_000, 10_000, 30_000, 60_000}
)

// msLabel renders a millisecond value ('45 s', '90 min') — a hand-edited
// appsettings.json can land between the curated steps, and the choice
// must still show the real stored value.
func msLabel(ms int) string {
	if ms%60_000 == 0 {
		return i18n.T("tui.unit.minutes", "n", ms/60_000)
	}
	return i18n.T("tui.unit.seconds", "n", (ms+500)/1000)
}

func plainLabel(v int) string { return fmt.Sprint(v) }

func partLabel(v int) string { return i18n.T("tui.unit.mib", "n", v) }

// logModes are the save-logs-to-file choices in their order; the index
// is the field's Choice. The labels are built per page — the desktop's
// own words, their punctuation riding the glyph set and the language.
var logModes = []string{api.LogModeOff, api.LogModeDefault, api.LogModeCustom}

func logModeLabels() []string {
	return []string{i18n.T("settings.logOff"), i18n.T("settings.logDefault"), i18n.T("settings.logCustom")}
}

// logLevels are the three file-log levels in their order.
var logLevels = []string{api.LogInfo, api.LogWarn, api.LogError}

// langChoices are the Language row's choices: Auto, then every language
// the face ships under its native name (the desktop's own list and
// order), with the code each stands for.
func langChoices() (labels, codes []string) {
	labels, codes = []string{i18n.T("tui.settings.langAuto")}, []string{""}
	for _, l := range i18n.Langs() {
		labels = append(labels, l.Name)
		codes = append(codes, l.Code)
	}
	return labels, codes
}

// settingsSnap is the Settings state: the stored truth the dialog opened
// against, and the draft Save would apply (one shape, compared field by
// field).
type settingsSnap struct {
	prefs   appsettings.TUIPrefs
	tun     appsettings.Tuning
	logMode string
	logDir  string
	levels  []string
	scopes  []string
	sources []string
}

func (s settingsSnap) same(o settingsSnap) bool {
	return s.prefs == o.prefs && s.tun == o.tun && s.logMode == o.logMode && s.logDir == o.logDir &&
		slices.Equal(s.levels, o.levels) && slices.Equal(s.scopes, o.scopes) && slices.Equal(s.sources, o.sources)
}

// settingsLoad is what the service answers when the dialog opens (one
// worker road; the fields are built from the verdict, never from zeros a
// user could edit before the truth lands).
type settingsLoad struct {
	tun   appsettings.Tuning
	log   api.LogSettings
	sec   api.SecureStatus
	prefs appsettings.TUIPrefs
}

// settingsDlg is the Settings dialog's payload: the chassis, the current
// page's form, the field→draft-key map the fold reads, the stored truth
// (base), the draft (folded from the page's fields whenever the dialog
// leaves a page, draws its marker or saves), the live security status,
// and the language codes the Language row's choices stand for.
type settingsDlg struct {
	owner   *Browser
	pages   []settingsPage
	page    int
	dlg     *Dialog
	form    *Form
	keys    map[*Field]string
	steps   map[*Field][]int
	langs   []string
	base    settingsSnap
	draft   settingsSnap
	logOpts api.LogSettings
	sec     api.SecureStatus
	status  string
	note    bool // the status line is a progress note (dim), not a failure
	busy    bool
}

type settingsPage struct {
	label string
	build func(st *settingsDlg) []*Field
}

// promptSettings opens the Settings dialog once the service has answered
// the stored state.
func (b *Browser) promptSettings() {
	svc, prefs := b.svc, b.prefs
	goValue(b.app, func() (settingsLoad, error) {
		return settingsLoad{tun: svc.GetTuning(), log: svc.GetLogSettings(), sec: svc.GetSecureStorage(), prefs: prefs}, nil
	}, func(ld settingsLoad, err error) {
		if err != nil {
			b.flash(string(glCross)+" "+faceText(err), false)
			return
		}
		b.openSettings(ld)
	})
}

// openSettings seats the dialog over the snapshot the service answered.
func (b *Browser) openSettings(ld settingsLoad) {
	_, codes := langChoices()
	st := &settingsDlg{
		owner:   b,
		keys:    map[*Field]string{},
		steps:   map[*Field][]int{},
		langs:   codes,
		logOpts: ld.log,
		sec:     ld.sec,
	}
	st.base = settingsSnap{
		prefs: ld.prefs, tun: ld.tun,
		logMode: ld.log.Mode, logDir: ld.log.Dir,
		levels: slices.Clone(ld.log.Levels), scopes: slices.Clone(ld.log.Scopes), sources: slices.Clone(ld.log.Sources),
	}
	st.draft = st.base
	st.form = NewForm()
	st.form.LabelW = 0 // the page's longest label whole, whatever the language
	st.form.HintW = 84 // the sheet's nominal inner width (86 - the frame): a hint wraps, never cut
	st.pages = []settingsPage{
		{label: i18n.T("settings.appearance"), build: (*settingsDlg).pageAppearance},
		{label: i18n.T("settings.transfers"), build: (*settingsDlg).pageTransfers},
		{label: i18n.T("settings.network"), build: (*settingsDlg).pageNetwork},
		{label: i18n.T("settings.engineSection"), build: (*settingsDlg).pageEngine},
		{label: i18n.T("settings.delSection"), build: (*settingsDlg).pageDeleting},
		{label: i18n.T("settings.logging"), build: (*settingsDlg).pageLogging},
		{label: i18n.T("settings.secSection"), build: (*settingsDlg).pageSecurity},
	}
	dlg := &Dialog{Title: i18n.T("settings.title"), Width: 86, Data: st, Measure: st.measure}
	st.dlg = dlg
	dlg.OnCancel = st.close
	dlg.Content = st.draw
	dlg.ContentMouse = st.mouse
	dlg.Buttons = []DialogButton{
		{Label: i18n.T("settings.resetDefaults"), Action: st.reset},
		{Label: i18n.T("dlg.cancel"), Action: st.close},
		{Label: i18n.T("settings.save"), Action: st.save},
	}
	st.form.Attach(dlg)
	inner := dlg.OnKey
	dlg.OnKey = func(k KeyEvent, d *Dialog) bool {
		if st.pageKey(k) {
			return true
		}
		return inner(k, d)
	}
	st.show(0)
	st.form.TakeFocus(false) // the sheet opens with the keys on its first field, never on no button
	b.app.PushModal(dlg)
}

// show folds the current page into the draft and seats another page's
// fields from it (the fold at the top, the dialog sized to the page).
func (st *settingsDlg) show(page int) {
	st.draft = st.fold()
	st.page = (page + len(st.pages)) % len(st.pages)
	st.form.SetFields(st.pages[st.page].build(st))
	st.status, st.note = "", false
	st.dlg.Height = st.rows() + 7
}

// rows is the page's visible row count.
func (st *settingsDlg) rows() int {
	n := 0
	for _, fd := range st.form.Fields {
		if !fd.Hidden {
			n += st.form.rows(fd)
		}
	}
	return n
}

// pageKey turns the pages: Alt+Left/Right and Ctrl+Left/Right.
func (st *settingsDlg) pageKey(k KeyEvent) bool {
	if (k.Key != KeyLeft && k.Key != KeyRight) || (k.Mod != ModAlt && k.Mod != ModCtrl) {
		return false
	}
	if k.Key == KeyLeft {
		st.show(st.page - 1)
	} else {
		st.show(st.page + 1)
	}
	return true
}

// tabCell is one tab's place on the strip.
type tabCell struct {
	page, x, row, w int
}

// tabCells lays the tab strip out over the inner width: every tab whole,
// in order, on as many rows as the language and the width need (the strip
// wraps like a sentence — a tab is never cut, a page never unnamed).
func (st *settingsDlg) tabCells(w int) ([]tabCell, int) {
	var cells []tabCell
	tx, row := 0, 0
	for i, p := range st.pages {
		tw := StringWidth(" " + p.label + " ")
		if tx > 0 && tx+tw > w {
			tx, row = 0, row+1
		}
		cells = append(cells, tabCell{page: i, x: tx, row: row, w: tw})
		tx += tw + 1
	}
	return cells, row + 1
}

// measure is the sheet's box for a screen: the nominal 86 or what the
// screen gives, the hints wrapped to that width, the tab strip's rows
// added to the page's — the rows this screen draws are the rows reserved.
func (st *settingsDlg) measure(availW, availH int) (int, int) {
	w := min(86, max(availW-4, 20))
	st.form.fitHints(w - 2)
	_, trows := st.tabCells(w - 2)
	return 86, st.rows() + 7 + (trows - 1)
}

// draw paints the tab strip, the page, and the status line (the unsaved
// marker, or the message a flip or a refused toggle left).
func (st *settingsDlg) draw(s *Screen, x, y, w, h int) {
	if h < 4 {
		return
	}
	// The tab strip: the active page bright, the rest dim.
	cells, trows := st.tabCells(w)
	for _, c := range cells {
		if c.page == st.page {
			s.Text(x+c.x, y+c.row, " "+st.pages[c.page].label+" ", Style{Fg: theme.Accent}.Bold())
		} else {
			s.Text(x+c.x, y+c.row, " "+st.pages[c.page].label+" ", stDim())
		}
	}
	s.HLine(x, y+trows, w, glHoriz, Style{Fg: theme.Border})
	st.form.SetRect(x, y+trows+1, w, h-trows-2)
	st.form.Draw(s)
	// The status line: a verdict or the staged note; else the unsaved
	// marker; else how the pages turn.
	msg, stl := st.status, stWarn()
	if st.note {
		stl = stDim()
	}
	if msg == "" {
		if !st.fold().same(st.base) {
			msg, stl = string(glDot)+" "+i18n.T("tui.settings.unsaved"), stWarn()
		} else {
			msg, stl = string(glSwap)+" "+i18n.T("tui.settings.turnHint"), stDim()
		}
	}
	s.Text(x, y+h-1, truncateFits(asciiSafe(msg), w), stl)
}

// mouse: a click on a tab names the page; everything else is the form's.
func (st *settingsDlg) mouse(m MouseEvent) bool {
	if m.Type == MousePress {
		box := Box{BaseWidget: st.dlg.BaseWidget}
		ix, iy, iw, _ := box.Inner()
		cells, _ := st.tabCells(iw)
		for _, c := range cells {
			if m.Y == iy+c.row && m.X >= ix+c.x && m.X < ix+c.x+c.w {
				st.show(c.page)
				return true
			}
		}
	}
	return st.form.HandleMouse(m)
}

// ── pages ─────────────────────────────────────────────────────────────────

func (st *settingsDlg) pageAppearance() []*Field {
	labels, _ := langChoices()
	fdL := st.form.Choice(i18n.T("settings.language"), labels, 0)
	if i := slices.Index(st.langs, st.draft.prefs.Lang); i >= 0 {
		fdL.Choice = i
	}
	fdL.Hint = i18n.T("tui.settings.langHint")
	st.keys[fdL] = "lang"
	fd := st.form.Choice(i18n.T("tui.settings.glyphs"), []string{i18n.T("tui.settings.glyphAuto"), i18n.T("tui.settings.unicode"), i18n.T("tui.settings.ascii7")}, 0)
	switch st.draft.prefs.Glyphs {
	case appsettings.TUIGlyphsUTF8:
		fd.Choice = 1
	case appsettings.TUIGlyphsASCII:
		fd.Choice = 2
	}
	fd.Hint = i18n.T("tui.settings.glyphHint")
	st.keys[fd] = "glyphs"
	return []*Field{fdL, fd}
}

func (st *settingsDlg) pageTransfers() []*Field {
	fd := st.form.Choice(i18n.T("settings.conflict"), []string{i18n.T("settings.ask"), i18n.T("settings.overwrite"), i18n.T("settings.skip"), i18n.T("settings.rename")}, 0)
	switch st.draft.prefs.ConflictPolicy() {
	case appsettings.TUIConflictOverwrite:
		fd.Choice = 1
	case appsettings.TUIConflictSkip:
		fd.Choice = 2
	case appsettings.TUIConflictRename:
		fd.Choice = 3
	}
	fd.Hint = i18n.T("tui.settings.conflictHint")
	st.keys[fd] = "conflict"
	return []*Field{fd}
}

func (st *settingsDlg) pageNetwork() []*Field {
	fdL := st.tune("listTimeout", i18n.T("settings.listTimeout"), stepListing, st.draft.tun.ListingTimeoutMS, i18n.T("settings.defOpt"), msLabel,
		i18n.T("settings.listTimeoutHint"))
	fdC := st.tune("compareTimeout", i18n.T("settings.compareTimeout"), stepCompare, st.draft.tun.CompareTimeoutMS, i18n.T("settings.defOpt"), msLabel,
		i18n.T("settings.compareTimeoutHint"))
	fdR := st.tune("retries", i18n.T("settings.retryAttempts"), stepRetries, st.draft.tun.RetryAttempts, i18n.T("settings.defOpt"), plainLabel,
		i18n.T("settings.retryAttemptsHint"))
	return []*Field{fdL, fdC, fdR}
}

func (st *settingsDlg) pageEngine() []*Field {
	fdP := st.tune("partSize", i18n.T("settings.partSize"), stepPart, st.draft.tun.PartSizeMiB, i18n.T("settings.auto"), partLabel,
		i18n.T("settings.partSizeHint"))
	fdC := st.tune("partsInFlight", i18n.T("settings.partsInFlight"), stepConc, st.draft.tun.PartConcurrency, i18n.T("settings.auto"), plainLabel,
		i18n.T("settings.partsInFlightHint"))
	fdS := st.tune("stallAfter", i18n.T("settings.stallAfter"), stepStall, st.draft.tun.StallAfterMS, i18n.T("settings.defOpt"), msLabel,
		i18n.T("settings.stallAfterHint"))
	return []*Field{fdP, fdC, fdS}
}

// tune seats one engine knob as a choice over its steps: 0 is the default
// or auto entry; an off-step stored value is appended so the choice shows
// the real number.
func (st *settingsDlg) tune(key, label string, steps []int, val int, auto string, fmtValue func(int) string, hint string) *Field {
	labels := make([]string, len(steps))
	sel, seen := 0, false
	for i, s := range steps {
		if s == 0 {
			labels[i] = auto
		} else {
			labels[i] = fmtValue(s)
		}
		if s == val {
			sel, seen = i, true
		}
	}
	if val > 0 && !seen {
		steps = append(slices.Clone(steps), val)
		labels = append(labels, fmtValue(val))
		sel = len(steps) - 1
	}
	fd := st.form.Choice(label, labels, sel)
	fd.Hint = hint
	st.steps[fd], st.keys[fd] = steps, key
	return fd
}

func (st *settingsDlg) pageLogging() []*Field {
	mode := 0
	if i := slices.Index(logModes, st.draft.logMode); i >= 0 {
		mode = i
	}
	fdM := st.form.Choice(i18n.T("settings.logFile"), logModeLabels(), mode)
	fdM.Hint = i18n.T("tui.settings.logHint")
	var fdD *Field
	fdM.Changed = func(*Field) {
		fdD.Hidden = logModes[fdM.Choice] != api.LogModeCustom
		st.dlg.Height = st.rows() + 7
	}
	st.keys[fdM] = "logMode"
	fdD = st.form.Combo(i18n.T("tui.settings.logFolder"), st.draft.logDir, nil)
	fdD.Hidden = mode != 2
	fdD.Hint = i18n.T("tui.settings.folderHint", "down", string(glDown))
	fdD.OnOpen, fdD.OnPick = listProfileFiles, pickProfilePath
	st.keys[fdD] = "logDir"
	fdLv := st.form.Multi(i18n.T("settings.logLevels"), logLevels, st.draft.levels, i18n.T("log.all"))
	st.keys[fdLv] = "levels"
	fdSc := st.form.Multi(i18n.T("settings.logScopes"), st.logOpts.AllScopes, st.draft.scopes, i18n.T("tui.settings.allAreas"))
	fdSc.Hint = i18n.T("settings.logFilterHint")
	st.keys[fdSc] = "scopes"
	fdSrc := st.form.Multi(i18n.T("settings.logSources"), st.logOpts.AllSources, st.draft.sources, i18n.T("tui.settings.allSources"))
	st.keys[fdSrc] = "sources"
	return []*Field{fdM, fdD, fdLv, fdSc, fdSrc}
}

// pageDeleting seats the desktop's Deleting page. Of its three switches the
// terminal face carries the one the Delete Window can honor — the typed
// word on every delete confirmation — and says where the other two are:
// the window is this face's only delete dialog (there is no "always use
// the window" to turn off) and nothing deletes without it (no "delete
// without prompting" — the charter's call, a documented divergence).
func (st *settingsDlg) pageDeleting() []*Field {
	fd := st.form.Toggle(i18n.T("settings.delTypeConfirm"), st.draft.prefs.DelTyped)
	fd.Hint = i18n.T("tui.settings.typeHint")
	st.keys[fd] = "delTyped"
	win := st.form.Info(i18n.T("tui.settings.deleteWindow"), i18n.T("tui.settings.deleteAlways"))
	win.Hint = i18n.T("tui.settings.deleteHint")
	return []*Field{fd, win}
}

func (st *settingsDlg) pageSecurity() []*Field {
	fdS := st.form.Toggle(i18n.T("settings.secure"), st.sec.Enabled)
	// the requirement leads: a screen narrower than the sheet cuts the tail
	fdS.Hint = i18n.T("settings.secureHint")
	fdS.Changed = func(fd *Field) {
		if !st.sec.KeyringAvailable {
			fd.On = st.sec.Enabled // no keyring, no flip: the row stays on the on-disk truth
			st.status = i18n.T("tui.settings.keyringMissing")
			return
		}
		st.flipSecure(fd.On)
	}
	dash := func(p string) string {
		if p == "" {
			return glDash
		}
		return p
	}
	backend := st.sec.KeyringBackend
	if !st.sec.KeyringAvailable {
		backend = i18n.T("settings.secKeyringNone")
	}
	return []*Field{
		fdS,
		st.form.Info(i18n.T("settings.secKeyring"), backend),
		st.form.Info(i18n.T("settings.secEditor"), dash(st.sec.EditorDir)),
		st.form.Info(i18n.T("settings.secSpool"), dash(st.sec.SpoolDir)),
	}
}

// flipSecure round-trips the service at once (the desktop's live toggle)
// and re-syncs the security rows and the log draft from the answer —
// enabling turns file logging off, and that truth must never read as a
// dirty draft.
func (st *settingsDlg) flipSecure(on bool) {
	if st.busy {
		return
	}
	st.busy = true
	st.status, st.note = i18n.T("tui.progress.applying"), true
	svc := st.owner.svc
	goValue(st.owner.app, func() (settingsLoad, error) {
		sec, err := svc.SetSecureStorage(on)
		return settingsLoad{sec: sec, log: svc.GetLogSettings()}, err
	}, func(ld settingsLoad, err error) {
		st.busy = false
		st.sec = ld.sec // the service's truth either way (a flip that failed left the disk as it was)
		st.logOpts = ld.log
		st.resyncLog(ld.log)
		st.show(st.page) // the page is rebuilt from the truth; a failure is spoken after — show clears the line
		st.status, st.note = "", false
		if err != nil {
			st.status = err.Error()
		}
	})
}

// resyncLog folds the service's log-file truth into base AND draft (a
// security flip changes it underneath the draft).
func (st *settingsDlg) resyncLog(lg api.LogSettings) {
	for _, s := range []*settingsSnap{&st.base, &st.draft} {
		s.logMode, s.logDir = lg.Mode, lg.Dir
		s.levels, s.scopes, s.sources = slices.Clone(lg.Levels), slices.Clone(lg.Scopes), slices.Clone(lg.Sources)
	}
}

// ── the draft ─────────────────────────────────────────────────────────────

// fold answers the draft: the folded state plus whatever the current
// page's fields say now.
func (st *settingsDlg) fold() settingsSnap {
	d := st.draft
	for _, fd := range st.form.Fields {
		switch st.keys[fd] {
		case "lang":
			d.prefs.Lang = ""
			if fd.Choice >= 1 && fd.Choice < len(st.langs) {
				d.prefs.Lang = st.langs[fd.Choice]
			}
		case "conflict":
			d.prefs.Conflict = ""
			if fd.Choice >= 1 && fd.Choice <= 3 {
				d.prefs.Conflict = []string{"", appsettings.TUIConflictOverwrite, appsettings.TUIConflictSkip, appsettings.TUIConflictRename}[fd.Choice]
			}
		case "glyphs":
			d.prefs.Glyphs = ""
			if fd.Choice >= 1 && fd.Choice <= 2 {
				d.prefs.Glyphs = []string{"", appsettings.TUIGlyphsUTF8, appsettings.TUIGlyphsASCII}[fd.Choice]
			}
		case "delTyped":
			d.prefs.DelTyped = fd.On
		case "listTimeout":
			d.tun.ListingTimeoutMS = st.step(fd)
		case "compareTimeout":
			d.tun.CompareTimeoutMS = st.step(fd)
		case "retries":
			d.tun.RetryAttempts = st.step(fd)
		case "partSize":
			d.tun.PartSizeMiB = st.step(fd)
		case "partsInFlight":
			d.tun.PartConcurrency = st.step(fd)
		case "stallAfter":
			d.tun.StallAfterMS = st.step(fd)
		case "logMode":
			if fd.Choice >= 0 && fd.Choice < len(logModes) {
				d.logMode = logModes[fd.Choice]
			}
		case "logDir":
			d.logDir = strings.TrimSpace(fd.Value())
		case "levels":
			d.levels = picked(fd)
		case "scopes":
			d.scopes = picked(fd)
		case "sources":
			d.sources = picked(fd)
		}
	}
	return d
}

// step answers a tuning field's value.
func (st *settingsDlg) step(fd *Field) int {
	steps := st.steps[fd]
	if fd.Choice < 0 || fd.Choice >= len(steps) {
		return 0
	}
	return steps[fd.Choice]
}

// picked answers a multi field's ticked choices (a copy; empty = all).
func picked(fd *Field) []string {
	if len(fd.Picked) == 0 {
		return nil
	}
	return slices.Clone(fd.Picked)
}

// dirty reports whether the draft differs from what it opened against.
func (st *settingsDlg) dirty() bool { return !st.fold().same(st.base) }

// reset stages the defaults into the draft (nothing applies until Save).
func (st *settingsDlg) reset() {
	st.form.SetFields(nil) // the old fields must not fold back over the defaults
	st.draft = settingsSnap{prefs: appsettings.DefaultTUI(), tun: appsettings.Default(), logMode: api.LogModeOff}
	st.show(st.page)
	st.form.TakeFocus(false) // the sheet reads as freshly opened on its page
	st.status, st.note = i18n.T("tui.settings.defaultsStaged"), true
}

// close is Esc and Cancel: a dirty draft asks first, the desktop's
// confirm; Discard drops the draft, Cancel keeps the sheet open.
func (st *settingsDlg) close() {
	if !st.busy && st.dirty() {
		st.owner.promptConfirm(i18n.T("settings.unsavedTitle"), i18n.T("settings.unsavedMsg"), false, i18n.T("settings.discard"), func() {
			st.owner.app.PopModal()
		})
		return
	}
	st.owner.app.PopModal()
}

// save applies the draft: the terminal preferences, then the engine
// tuning, then the log-file preference — each only when it changed, all
// on one worker road; the language and the glyph set follow the stored
// preference at once. A failed store toasts and the sheet is already
// closed (the stores that did land hold, as on the desktop).
func (st *settingsDlg) save() {
	if st.busy {
		return
	}
	d := st.fold()
	st.owner.app.PopModal()
	if d.same(st.base) {
		return
	}
	base, svc := st.base, st.owner.svc
	logChanged := d.logMode != base.logMode || d.logDir != base.logDir || !slices.Equal(d.levels, base.levels) ||
		!slices.Equal(d.scopes, base.scopes) || !slices.Equal(d.sources, base.sources)
	goValue(st.owner.app, func() (appsettings.TUIPrefs, error) {
		var first error
		stored := d.prefs
		if d.prefs != base.prefs {
			if p, err := svc.SetTUISettings(d.prefs); err != nil {
				first = err
			} else {
				stored = p
			}
		}
		if d.tun != base.tun {
			if _, err := svc.SetTuning(d.tun.ListingTimeoutMS, d.tun.CompareTimeoutMS, d.tun.RetryAttempts, d.tun.PartSizeMiB, d.tun.PartConcurrency, d.tun.StallAfterMS); err != nil && first == nil {
				first = err
			}
		}
		if logChanged {
			if _, err := svc.SetLogSettings(d.logMode, d.logDir, d.levels, d.scopes, d.sources); err != nil && first == nil {
				first = err
			}
		}
		return stored, first
	}, func(stored appsettings.TUIPrefs, err error) {
		if err != nil {
			st.owner.flash(string(glCross)+" "+faceText(err), false)
			return
		}
		st.owner.prefs = stored
		st.owner.applyPrefs()
		st.owner.flash(string(glCheck)+" "+i18n.T("tui.settings.saved"), true)
	})
}

// conflictPreset answers the silent conflict preset ("" = ask — the
// per-transfer question runs), read at gesture time like the desktop.
func (b *Browser) conflictPreset() string { return b.prefs.ConflictPolicy() }

// applyPrefs seats what the stored preference asks for — the language
// (the locale decides under Auto) and the glyph set — and composes the
// rail and the listing rows again under it (a row bakes its words and
// glyphs in when it is composed — the switch must reach a face that
// already sits on the frame, marks surviving by key), re-seats a
// standing toast and repaints. Everything else on the face is composed
// per draw and answers the switch by itself.
func (b *Browser) applyPrefs() {
	// the saved choice seats the session whatever S3B_TUI_LANG said at
	// boot — the row is the live control; the override speaks again at
	// the next boot
	if code := i18n.ResolveSaved(b.prefs.Lang); code != i18n.Lang() {
		i18n.SetLang(code)
		b.titleTables()
	}
	if ascii, forced := b.prefs.GlyphsMode(); forced {
		setGlyphSet(ascii)
	} else {
		setGlyphSet(asciiWanted())
	}
	b.rebuildRail()
	if len(b.grid.Rows) > 0 {
		b.applyView()
	}
	if b.toast != "" {
		b.toast = asciiSafe(b.toastRaw)
	}
	b.app.Repaint()
}
