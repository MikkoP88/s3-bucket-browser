package tui

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// ── the profile file ──────────────────────────────────────────────────────
//
// The desktop's File menu verbs (new / open / save / save as / close) in
// the terminal's grammar: one small form per verb where the desktop chains
// native prompts and pickers, the header carrying the session marker its
// status bar shows — "profile: NAME ●" for an open container (● = unsaved
// changes), "● N unsaved sources" for session-only sources. Every verb is
// the service's own; a dirty container or unsaved session sources are
// never discarded without the desktop's confirm.

// profileFileExt is the container's extension (the pickers' default).
const profileFileExt = ".s3bprofile"

// refreshPf re-reads the session marker (instant: a registry read).
func (b *Browser) refreshPf() { b.pf = b.svc.GetProfileFileState() }

// pfMarker is the header's session marker ("" = local sources, nothing
// to say).
func (b *Browser) pfMarker() string {
	switch {
	case b.pf.Open:
		name := b.pf.Name
		if name == "" {
			name = i18n.T("tui.pf.unnamed")
		}
		if b.pf.Dirty {
			return i18n.T("tui.pf.marker", "name", name) + " " + string(glDot)
		}
		return i18n.T("tui.pf.marker", "name", name)
	case b.pf.SourceCount > 0:
		return string(glDot) + " " + i18n.N("tui.pf.unsavedSources", b.pf.SourceCount)
	}
	return ""
}

// formAsk is a small modal form's payload: the fields and a status line a
// verdict speaks on. A verb that dials rests the form while it is in
// flight (busy) and keeps the dialog open on a failure — the typed values
// stay under the message that names what went wrong, and the dialog is
// closed only by a verdict that landed clean.
type formAsk struct {
	form   *Form
	dlg    *Dialog
	b      *Browser
	status string
	lines  []string // the status, wrapped to the dialog's width
	wrapW  int      // the width the status was wrapped at
	ok     bool
	busy   bool
	baseH  int // the dialog's height behind a one-line status
}

func (ask *formAsk) PasteTarget() *TextInput { return ask.form.PasteTarget() }

// statusMaxLines is the most rows a wrapped status may take (a longer
// message is cut at its last cell with the set's ellipsis).
const statusMaxLines = 3

// setStatus speaks on the status line: the message wraps — never cut into
// a lie — and the dialog grows one row per wrapped line.
func (ask *formAsk) setStatus(msg string, ok bool) {
	ask.status, ask.ok = asciiSafe(msg), ok
	ask.wrapW = 0 // re-wrap at the dialog's own width
	ask.rewrap(ask.dlg.Width - 3)
}

// rewrap wraps the status to width cells (the content's, when the
// terminal is narrower than the dialog's own width) and sizes the dialog.
func (ask *formAsk) rewrap(width int) {
	if width <= 0 || width == ask.wrapW {
		return
	}
	ask.wrapW = width
	ask.lines = wrapText(ask.status, width)
	if n := len(ask.lines); n > statusMaxLines {
		ask.lines = append(ask.lines[:statusMaxLines-1],
			truncateFits(strings.TrimSpace(ask.lines[statusMaxLines-1])+" "+glyphEllipsis, width))
	}
	ask.dlg.Height = ask.baseH + len(ask.lines) - 1
}

// live reports whether the dialog is still the one on top (a verdict
// that lands after the user walked away touches nothing).
func (ask *formAsk) live() bool { return ask.dlg != nil && ask.b.app.TopModal() == ask.dlg }

// close takes the dialog down — only a clean verdict calls it.
func (ask *formAsk) close() {
	if ask.live() {
		ask.b.app.PopModal()
	}
}

// start rests the form under a progress note — a verb is in flight.
func (ask *formAsk) start(note string) {
	ask.busy = true
	ask.setStatus(note, false)
}

// land is a verdict's common half: the form wakes, and an error speaks on
// the status line with the dialog kept open. It answers whether the verb
// landed clean.
func (ask *formAsk) land(err error) bool {
	ask.busy = false
	if err != nil {
		ask.setStatus(faceText(err), false)
		return false
	}
	return true
}

// promptForm opens a small modal form (the desktop's chained prompts and
// pickers as one dialog): build adds the fields, the okLabel button runs
// commit, which answers true once the dialog may close — a validation
// failure speaks on the status line and keeps it open, and a verb that
// dials rests the form (every key, Esc and the buttons with it) until its
// verdict: a failure speaks on the status line and keeps the dialog, a
// clean verdict closes it. Cancel and Esc close without running anything.
func (b *Browser) promptForm(title string, width int, okLabel string, build func(f *Form), commit func(f *Form, ask *formAsk) bool) {
	ask := &formAsk{b: b}
	f := NewForm()
	f.LabelW = 22       // the design's column in English; a longer label widens it (the language's longest whole)
	f.HintW = width - 2 // the dialog's nominal inner width: a hint wraps, never cut
	ask.form = f
	build(f)
	for _, fd := range f.Fields {
		f.LabelW = max(f.LabelW, StringWidth(fd.Label))
	}
	rows := 0
	for _, fd := range f.Fields {
		rows += f.rows(fd)
	}
	cancel := func() {
		if !ask.busy {
			b.app.PopModal()
		}
	}
	dlg := &Dialog{
		Title:        title,
		Width:        width,
		Height:       rows + 6,
		Data:         ask,
		Measure:      ask.measure,
		OnCancel:     cancel,
		ContentMouse: func(m MouseEvent) bool { return f.HandleMouse(m) },
		Content: func(s *Screen, x, y, w, h int) {
			if h < 3 {
				return
			}
			ask.rewrap(w - 1)
			f.SetRect(x, y, w, h-len(ask.lines)-1)
			f.Draw(s)
			st := stDanger()
			switch {
			case ask.busy:
				st = stDim()
			case ask.ok:
				st = stOk()
			}
			for i, l := range ask.lines {
				s.Text(x, y+h-len(ask.lines)+i, truncateFits(l, w), st)
			}
		},
		Buttons: []DialogButton{
			{Label: i18n.T("dlg.cancel"), Action: cancel},
			{Label: okLabel, Action: func() {
				if !ask.busy && commit(f, ask) {
					b.app.PopModal()
				}
			}},
		},
	}
	ask.dlg, ask.baseH = dlg, rows+6
	ask.rewrap(width - 3)
	f.Attach(dlg)
	inner := dlg.OnKey
	dlg.OnKey = func(k KeyEvent, d *Dialog) bool {
		if ask.busy {
			return true // a verb in flight: every key rests, Esc too
		}
		return inner(k, d)
	}
	b.app.PushModal(dlg)
}

// measure is the form's box for a screen: the nominal width or what the
// screen gives, the hints wrapped to that width and the status line's
// rows added — the rows this screen draws are the rows reserved.
func (ask *formAsk) measure(availW, availH int) (int, int) {
	w := min(ask.dlg.Width, max(availW-4, 20))
	ask.form.fitHints(w - 2)
	ask.rewrap(w - 3)
	return ask.dlg.Width, ask.form.Rows() + 6 + max(len(ask.lines)-1, 0)
}

// profileDir is where profile files live by default (the pickers' start).
func profileDir() string {
	dir, err := profile.DefaultDir()
	if err != nil {
		return ""
	}
	return dir
}

// promptProfileNew is File → New profile file: a name and a password
// (twice — the file is AES-256-GCM encrypted and a mistyped password
// would lock every source inside away).
func (b *Browser) promptProfileNew() {
	def := "work"
	b.promptForm(i18n.T("pf.new"), 72, i18n.T("tui.pf.create"), func(f *Form) {
		f.Text(i18n.T("name"), def).Hint = i18n.T("pf.nameLabel")
		f.Secret(i18n.T("tui.label.password"), "", i18n.T("pf.pwLabel"))
		f.Secret(i18n.T("pf.pwRepeat"), "", i18n.T("tui.pf.pwRepeatHint"))
	}, func(f *Form, ask *formAsk) bool {
		name := strings.TrimSpace(f.Fields[0].Value())
		pw, pw2 := f.Fields[1].Value(), f.Fields[2].Value()
		switch {
		case pw == "":
			ask.setStatus(i18n.T("tui.pf.pwRequired"), false)
			f.Focus(f.Fields[1])
			return false
		case pw != pw2:
			ask.setStatus(i18n.T("tui.pf.pwMismatch"), false)
			f.Focus(f.Fields[2])
			return false
		}
		ask.start(i18n.T("tui.progress.creating"))
		goValue(b.app, func() (struct{}, error) {
			return struct{}{}, b.svc.NewProfileFile(name, pw)
		}, func(_ struct{}, err error) {
			b.refreshPf() // the marker follows the service's truth either way
			if !ask.land(err) {
				return // the dialog stays: the service's message names what to do first
			}
			ask.close()
			b.flash(string(glCheck)+" "+i18n.T("pf.created"), true)
		})
		return false
	})
}

// promptProfileOpen is File → Open profile file: the path (typed — the
// terminal has no native picker; the default is the app's config folder)
// and the password. A wrong password and a corrupted file are
// indistinguishable by design (the service's own message).
func (b *Browser) promptProfileOpen() {
	def := profileDir()
	if def != "" {
		def = filepath.Join(def, "profile"+profileFileExt)
	}
	b.promptForm(i18n.T("pf.open"), 72, i18n.T("tui.btn.open"), func(f *Form) {
		fd := f.Combo(i18n.T("tui.pf.path"), def, nil)
		fd.Hint = i18n.T("tui.pf.pathHintOpen", "down", string(glDown), "ext", profileFileExt)
		fd.OnOpen, fd.OnPick = listProfileFiles, pickProfilePath
		f.Secret(i18n.T("tui.label.password"), "", i18n.T("tui.label.passwordPh"))
	}, func(f *Form, ask *formAsk) bool {
		p := strings.TrimSpace(f.Fields[0].Value())
		pw := f.Fields[1].Value()
		if p == "" {
			ask.setStatus(i18n.T("tui.pf.pathRequired"), false)
			f.Focus(f.Fields[0])
			return false
		}
		if pw == "" {
			ask.setStatus(i18n.T("tui.pf.pwNeeded"), false)
			f.Focus(f.Fields[1])
			return false
		}
		ask.start(i18n.T("tui.progress.opening"))
		goValue(b.app, func() (struct{}, error) {
			return struct{}{}, b.svc.OpenProfileFile(p, pw)
		}, func(_ struct{}, err error) {
			b.refreshPf() // the marker follows the service's truth either way
			if !ask.land(err) {
				return // a wrong password stays under the message; the typed path stays too
			}
			b.refreshSources()
			ask.close()
			if len(b.sources) > 0 {
				b.dial(0)
			} else {
				b.reHome()
			}
			b.flash(string(glCheck)+" "+i18n.T("pf.opened")+": "+filepath.Base(p), true)
		})
		return false
	})
}

// saveProfile is File → Save profile file (Ctrl+S): a never-saved
// container runs Save As; session-only sources run Save As too (the fix
// for "cannot save without creating New Profile first"); nothing to save
// is a silent no-op (the key is global).
func (b *Browser) saveProfile() {
	b.refreshPf()
	switch {
	case !b.pf.Open && b.pf.SourceCount == 0:
		return
	case !b.pf.Open || b.pf.Path == "":
		b.promptProfileSaveAs()
		return
	}
	goValue(b.app, func() (struct{}, error) {
		return struct{}{}, b.svc.SaveProfileFile()
	}, func(_ struct{}, err error) {
		if err != nil {
			b.flash(string(glCross)+" "+faceText(err), false)
			return
		}
		b.refreshPf()
		b.flash(string(glCheck)+" "+i18n.T("pf.saved"), true)
	})
}

// promptProfileSaveAs is File → Save profile file as: the destination
// path and an optional new password (empty keeps the current one).
func (b *Browser) promptProfileSaveAs() {
	b.refreshPf()
	if !b.pf.Open && b.pf.SourceCount == 0 {
		return
	}
	name := b.pf.Name
	if name == "" {
		name = "profile" // a file name, never shown as a word
	}
	def := name + profileFileExt
	if dir := profileDir(); dir != "" {
		def = filepath.Join(dir, def)
	}
	b.promptForm(i18n.T("pf.saveAs"), 72, i18n.T("settings.save"), func(f *Form) {
		fd := f.Combo(i18n.T("tui.pf.path"), def, nil)
		fd.Hint = i18n.T("tui.pf.pathHintSaveAs", "down", string(glDown))
		fd.OnOpen, fd.OnPick = listProfileFiles, pickProfilePath
		f.Secret(i18n.T("tui.pf.newPw"), "", i18n.T("tui.pf.newPwHint"))
	}, func(f *Form, ask *formAsk) bool {
		p := strings.TrimSpace(f.Fields[0].Value())
		if p == "" {
			ask.setStatus(i18n.T("tui.pf.destRequired"), false)
			f.Focus(f.Fields[0])
			return false
		}
		if !strings.HasSuffix(strings.ToLower(p), profileFileExt) {
			p += profileFileExt // the picker's default extension
		}
		pw := f.Fields[1].Value()
		if pw == "" && !b.pf.Open {
			// Session sources becoming a container: there is no current
			// password to keep, and the refusal is the face's own — before
			// the service moves anything.
			ask.setStatus(i18n.T("tui.pf.pwRequired"), false)
			f.Focus(f.Fields[1])
			return false
		}
		ask.start(i18n.T("tui.progress.saving"))
		goValue(b.app, func() (struct{}, error) {
			return struct{}{}, b.svc.SaveProfileFileAs(p, pw)
		}, func(_ struct{}, err error) {
			b.refreshPf() // the marker follows the service's truth either way
			if !ask.land(err) {
				return // the destination and the password stay under the message
			}
			ask.close()
			b.flash(string(glCheck)+" "+i18n.T("pf.saved")+": "+filepath.Base(p), true)
		})
		return false
	})
}

// closeProfile is File → Close profile file: a dirty container or unsaved
// session sources are discarded only through the desktop's confirm.
func (b *Browser) closeProfile() {
	b.refreshPf()
	if !b.pf.Open && b.pf.SourceCount == 0 {
		return
	}
	st := b.pf
	land := func(err error) {
		if err != nil {
			b.flash(string(glCross)+" "+faceText(err), false)
			return
		}
		b.refreshPf()
		b.refreshSources()
		b.reHome()
		b.flash(string(glCheck)+" "+i18n.T("pf.closed"), true)
	}
	goValue(b.app, func() (struct{}, error) {
		return struct{}{}, b.svc.CloseProfileFile(false)
	}, func(_ struct{}, err error) {
		if err == nil {
			land(nil)
			return
		}
		msg := i18n.T("tui.pf.dirtyCloseQ")
		if !st.Open {
			msg = i18n.N("tui.pf.unsavedSourcesQ", st.SourceCount)
		}
		b.promptConfirm(i18n.T("pf.close"), msg, true, i18n.T("tui.pf.discardClose"), func() {
			goValue(b.app, func() (struct{}, error) {
				return struct{}{}, b.svc.CloseProfileFile(true)
			}, func(_ struct{}, err error) { land(err) })
		})
	})
}

// profileFolder is the folder a picker lists for a typed path: the path
// itself when it names a folder (with or without its trailing separator),
// its parent otherwise (a file name, or a name not on disk yet — the
// save-as default). Nothing typed is the app's config folder.
func profileFolder(typed string) string {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		typed = profileDir()
	}
	if typed == "" {
		return ""
	}
	if info, err := os.Stat(typed); err == nil && info.IsDir() {
		return filepath.Clean(typed)
	}
	return filepath.Dir(typed)
}

// listProfileFiles fills the open dialog's path combo with the folders
// and *.s3bprofile files beside the typed path (the picker's list: a
// typed file shows its own folder, a typed folder its contents, ".."
// walks up — the same grammar as the source editor's folder pickers).
func listProfileFiles(fd *Field) {
	dir := profileFolder(fd.Value())
	if dir == "" {
		return
	}
	names := []string{upDir}
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			n := e.Name()
			if e.IsDir() || strings.HasSuffix(strings.ToLower(n), profileFileExt) {
				names = append(names, n)
			}
		}
	}
	fd.Choices = names
}

// pickProfilePath seats a listed row onto the typed path: a folder
// becomes the new base (trailing separator — the next open lists inside
// it), a file the whole path, ".." the parent.
func pickProfilePath(fd *Field, choice string) {
	base := profileFolder(fd.Value())
	if base == "" {
		return
	}
	if choice == upDir {
		base = filepath.Dir(base)
	} else {
		base = filepath.Join(base, choice)
	}
	if info, err := os.Stat(base); err != nil || info.IsDir() {
		base += string(filepath.Separator)
	}
	fd.SetValue(base)
}
