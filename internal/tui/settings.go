package tui

import (
	"fmt"
	"slices"
	"strings"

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
// service's own stores (appsettings.json, logsettings.json); the conflict
// preset and the glyph set are the terminal face's (tuiprefs.json).

// tuneStep is one entry of an engine-tuning choice: 0 = the default or
// auto (label "" — the caller's auto text stands in).
type tuneStep struct {
	v     int
	label string
}

// The desktop's TUNE_STEPS (frontend/js/settings.js), in its order.
var (
	stepListing = []tuneStep{{0, ""}, {10_000, "10 s"}, {30_000, "30 s"}, {60_000, "1 min"}, {120_000, "2 min"}, {300_000, "5 min"}}
	stepCompare = []tuneStep{{0, ""}, {60_000, "1 min"}, {300_000, "5 min"}, {900_000, "15 min"}, {1_800_000, "30 min"}}
	stepRetries = []tuneStep{{0, ""}, {1, "1"}, {2, "2"}, {3, "3"}, {5, "5"}, {8, "8"}}
	stepPart    = []tuneStep{{0, ""}, {5, "5 MiB"}, {8, "8 MiB"}, {16, "16 MiB"}, {32, "32 MiB"}, {64, "64 MiB"}}
	stepConc    = []tuneStep{{0, ""}, {1, "1"}, {2, "2"}, {4, "4"}, {5, "5"}, {8, "8"}, {16, "16"}}
	stepStall   = []tuneStep{{0, ""}, {5_000, "5 s"}, {10_000, "10 s"}, {30_000, "30 s"}, {60_000, "1 min"}}
)

// msLabel renders an off-step millisecond value ('45 s', '90 min') — a
// hand-edited appsettings.json can land between the curated steps, and the
// choice must still show the real stored value.
func msLabel(ms int) string {
	if ms%60_000 == 0 {
		return fmt.Sprintf("%d min", ms/60_000)
	}
	return fmt.Sprintf("%d s", (ms+500)/1000)
}

func plainLabel(v int) string { return fmt.Sprint(v) }

func partLabel(v int) string { return fmt.Sprintf("%d MiB", v) }

// logModes are the save-logs-to-file choices in their order; the index
// is the field's Choice. The labels are built per page — the ellipsis is
// the glyph set's own, which a saved preference or the locale may swap.
var logModes = []string{api.LogModeOff, api.LogModeDefault, api.LogModeCustom}

func logModeLabels() []string {
	return []string{"Off", "App settings folder", "Choose folder" + glyphEllipsis}
}

// logLevels are the three file-log levels in their order.
var logLevels = []string{api.LogInfo, api.LogWarn, api.LogError}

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
// leaves a page, draws its marker or saves), the live security status.
type settingsDlg struct {
	owner   *Browser
	pages   []settingsPage
	page    int
	dlg     *Dialog
	form    *Form
	keys    map[*Field]string
	steps   map[*Field][]tuneStep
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
			b.flash(string(glCross)+" "+err.Error(), false)
			return
		}
		b.openSettings(ld)
	})
}

// openSettings seats the dialog over the snapshot the service answered.
func (b *Browser) openSettings(ld settingsLoad) {
	st := &settingsDlg{
		owner:   b,
		keys:    map[*Field]string{},
		steps:   map[*Field][]tuneStep{},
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
	st.form.LabelW = 29 // the desktop's longest label whole: "Secure storage (data at rest)"
	st.form.HintW = 84  // the sheet's nominal inner width (86 - the frame): a hint wraps, never cut
	st.pages = []settingsPage{
		{label: "Appearance", build: (*settingsDlg).pageAppearance},
		{label: "File transfers", build: (*settingsDlg).pageTransfers},
		{label: "Network", build: (*settingsDlg).pageNetwork},
		{label: "Transfer engine", build: (*settingsDlg).pageEngine},
		{label: "Logging", build: (*settingsDlg).pageLogging},
		{label: "Security", build: (*settingsDlg).pageSecurity},
	}
	dlg := &Dialog{Title: "Settings", Width: 86, Data: st}
	st.dlg = dlg
	dlg.OnCancel = st.close
	dlg.Content = st.draw
	dlg.ContentMouse = st.mouse
	dlg.Buttons = []DialogButton{
		{Label: "Reset to defaults", Action: st.reset},
		{Label: "Cancel", Action: st.close},
		{Label: "Save", Action: st.save},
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

// draw paints the tab strip, the page, and the status line (the unsaved
// marker, or the message a flip or a refused toggle left).
func (st *settingsDlg) draw(s *Screen, x, y, w, h int) {
	if h < 4 {
		return
	}
	// The tab strip: the active page bright, the rest dim.
	tx := x
	for i, p := range st.pages {
		if i == st.page {
			s.Text(tx, y, " "+p.label+" ", Style{Fg: theme.Accent}.Bold())
		} else {
			s.Text(tx, y, " "+p.label+" ", stDim())
		}
		tx += StringWidth(" "+p.label+" ") + 1
	}
	s.HLine(x, y+1, w, glHoriz, Style{Fg: theme.Border})
	st.form.SetRect(x, y+2, w, h-3)
	st.form.Draw(s)
	// The status line: a verdict or the staged note; else the unsaved
	// marker; else how the pages turn.
	msg, stl := st.status, stWarn()
	if st.note {
		stl = stDim()
	}
	if msg == "" {
		if !st.fold().same(st.base) {
			msg, stl = string(glDot)+" unsaved changes", stWarn()
		} else {
			msg, stl = string(glSwap)+" Alt or Ctrl + Left/Right turns the pages", stDim()
		}
	}
	s.Text(x, y+h-1, truncateFits(asciiSafe(msg), w), stl)
}

// mouse: a click on a tab names the page; everything else is the form's.
func (st *settingsDlg) mouse(m MouseEvent) bool {
	if m.Type == MousePress {
		box := Box{BaseWidget: st.dlg.BaseWidget}
		ix, iy, _, _ := box.Inner()
		if m.Y == iy {
			tx := ix
			for i, p := range st.pages {
				tw := StringWidth(" "+p.label+" ") + 1
				if m.X >= tx && m.X < tx+tw-1 {
					st.show(i)
					return true
				}
				tx += tw
			}
		}
	}
	return st.form.HandleMouse(m)
}

// ── pages ─────────────────────────────────────────────────────────────────

func (st *settingsDlg) pageAppearance() []*Field {
	fd := st.form.Choice("Glyphs", []string{"Auto (locale)", "Unicode", "ASCII (7-bit)"}, 0)
	switch st.draft.prefs.Glyphs {
	case appsettings.TUIGlyphsUTF8:
		fd.Choice = 1
	case appsettings.TUIGlyphsASCII:
		fd.Choice = 2
	}
	fd.Hint = "the ASCII set is for 7-bit terminals; under Auto the locale decides (S3B_TUI_ASCII / S3B_TUI_UTF8 override at boot)"
	st.keys[fd] = "glyphs"
	return []*Field{fd}
}

func (st *settingsDlg) pageTransfers() []*Field {
	fd := st.form.Choice("Conflict policy", []string{"Ask before every transfer", "Overwrite", "Skip existing", "Rename (keep both)"}, 0)
	switch st.draft.prefs.ConflictPolicy() {
	case appsettings.TUIConflictOverwrite:
		fd.Choice = 1
	case appsettings.TUIConflictSkip:
		fd.Choice = 2
	case appsettings.TUIConflictRename:
		fd.Choice = 3
	}
	fd.Hint = "applies to uploads, downloads and pastes; a preset never asks and never pre-checks"
	st.keys[fd] = "conflict"
	return []*Field{fd}
}

func (st *settingsDlg) pageNetwork() []*Field {
	fdL := st.tune("listTimeout", "Listing timeout", stepListing, st.draft.tun.ListingTimeoutMS, "Default", msLabel,
		"how long a listing, stat or link generation may wait on a silent source before it is cut off; every page of data resets the clock")
	fdC := st.tune("compareTimeout", "Compare timeout", stepCompare, st.draft.tun.CompareTimeoutMS, "Default", msLabel,
		"time budget for one deep pane-to-pane compare walk")
	fdR := st.tune("retries", "S3 retry attempts", stepRetries, st.draft.tun.RetryAttempts, "Default", plainLabel,
		"retries the SDK performs per S3 request before the error surfaces")
	return []*Field{fdL, fdC, fdR}
}

func (st *settingsDlg) pageEngine() []*Field {
	fdP := st.tune("partSize", "Multipart part size", stepPart, st.draft.tun.PartSizeMiB, "Auto", partLabel,
		"part size for large transfers; Auto = SDK default (5 MiB)")
	fdC := st.tune("partsInFlight", "Parts in flight", stepConc, st.draft.tun.PartConcurrency, "Auto", plainLabel,
		"parts transferred concurrently per file; Auto = SDK default (5)")
	fdS := st.tune("stallAfter", "Stall threshold", stepStall, st.draft.tun.StallAfterMS, "Default", msLabel,
		"how long a transfer may sit without byte progress before it is flagged Stalled")
	return []*Field{fdP, fdC, fdS}
}

// tune seats one engine knob as a choice over its steps: 0 is the default
// or auto entry; an off-step stored value is appended so the choice shows
// the real number.
func (st *settingsDlg) tune(key, label string, steps []tuneStep, val int, auto string, fmtValue func(int) string, hint string) *Field {
	labels := make([]string, len(steps))
	sel, seen := 0, false
	for i, s := range steps {
		if s.label == "" {
			labels[i] = auto
		} else {
			labels[i] = s.label
		}
		if s.v == val {
			sel, seen = i, true
		}
	}
	if val > 0 && !seen {
		steps = append(slices.Clone(steps), tuneStep{v: val, label: fmtValue(val)})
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
	fdM := st.form.Choice("Save logs to file", logModeLabels(), mode)
	fdM.Hint = "where the log drawer lines (events.jsonl) are saved; the filters below gate only the file, never the drawer"
	var fdD *Field
	fdM.Changed = func(*Field) {
		fdD.Hidden = logModes[fdM.Choice] != api.LogModeCustom
		st.dlg.Height = st.rows() + 7
	}
	st.keys[fdM] = "logMode"
	fdD = st.form.Combo("Log folder", st.draft.logDir, nil)
	fdD.Hidden = mode != 2
	fdD.Hint = string(glDown) + " lists the folders beside the typed path; .. walks up"
	fdD.OnOpen, fdD.OnPick = listProfileFiles, pickProfilePath
	st.keys[fdD] = "logDir"
	fdLv := st.form.Multi("Log file: levels", logLevels, st.draft.levels, "All")
	st.keys[fdLv] = "levels"
	fdSc := st.form.Multi("Log file: areas", st.logOpts.AllScopes, st.draft.scopes, "All areas")
	fdSc.Hint = "applies only to the log file " + glDash + " the in-app log view is not affected"
	st.keys[fdSc] = "scopes"
	fdSrc := st.form.Multi("Log file: sources", st.logOpts.AllSources, st.draft.sources, "All sources")
	st.keys[fdSrc] = "sources"
	return []*Field{fdM, fdD, fdLv, fdSc, fdSrc}
}

func (st *settingsDlg) pageSecurity() []*Field {
	fdS := st.form.Toggle("Secure storage (data at rest)", st.sec.Enabled)
	// the requirement leads: a screen narrower than the sheet cuts the tail
	fdS.Hint = "needs the OS keyring and turns file logging off; encrypts the data-source store, keeps temp workspaces inside the config folder and clears pre-signed URLs from the clipboard"
	fdS.Changed = func(fd *Field) {
		if !st.sec.KeyringAvailable {
			fd.On = st.sec.Enabled // no keyring, no flip: the row stays on the on-disk truth
			st.status = "OS keyring unavailable " + glDash + " secure storage needs it"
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
		backend = "OS keyring unavailable"
	}
	return []*Field{
		fdS,
		st.form.Info("Secret store", backend),
		st.form.Info("Editor workspace", dash(st.sec.EditorDir)),
		st.form.Info("Transfer spool", dash(st.sec.SpoolDir)),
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
	st.status, st.note = "Applying"+glyphEllipsis, true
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
	return steps[fd.Choice].v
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
	st.status, st.note = "defaults staged "+glDash+" Save applies them", true
}

// close is Esc and Cancel: a dirty draft asks first, the desktop's
// confirm; Discard drops the draft, Cancel keeps the sheet open.
func (st *settingsDlg) close() {
	if !st.busy && st.dirty() {
		st.owner.promptConfirm("Unsaved changes", "Discard unsaved changes?", false, "Discard", func() {
			st.owner.app.PopModal()
		})
		return
	}
	st.owner.app.PopModal()
}

// save applies the draft: the terminal preferences, then the engine
// tuning, then the log-file preference — each only when it changed, all
// on one worker road; the glyph set follows the stored preference at
// once. A failed store toasts and the sheet is already closed (the
// stores that did land hold, as on the desktop).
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
			st.owner.flash(string(glCross)+" "+err.Error(), false)
			return
		}
		st.owner.prefs = stored
		st.owner.applyGlyphPrefs()
		st.owner.flash(string(glCheck)+" Settings saved", true)
	})
}

// conflictPreset answers the silent conflict preset ("" = ask — the
// per-transfer question runs), read at gesture time like the desktop.
func (b *Browser) conflictPreset() string { return b.prefs.ConflictPolicy() }

// applyGlyphPrefs seats the glyph set the stored preference asks for
// (the locale decides under Auto), composes the rail and the listing
// rows again under it (a row bakes its glyphs in when it is composed —
// the switch must reach a listing that already sits on the frame, marks
// surviving by key), re-seats a standing toast and repaints.
func (b *Browser) applyGlyphPrefs() {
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
