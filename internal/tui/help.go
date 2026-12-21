package tui

import "github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"

// ── F1: the help sheet ──────────────────────────────────────────────────────
//
// Two pages over the two tables the face is built from: Keys (the key
// map, grouped by section — every line the dispatch answers, the
// desktop face's key named where the two differ) and Commands (the
// command bar's grammar). Nothing here is typed by hand: a key that
// works is a line on the sheet and a line on the sheet is a key that
// works, because both are keymap.go — keymap_test.go pins the identity
// from both ends. The body lays out at draw time to the width the screen
// gave the window and folds under the arrows; Alt/Ctrl+Left/Right (and a
// click on a tab) turn the pages. The tables' words are translation keys
// (tui.section.*, tui.key.*, tui.cmd.*): the sheet renders them in the
// seated language, and because the rows are built at every draw a
// language switch needs no reopen.

// helpRow is one line of the sheet: a section heading, a key/command with
// its action beside it, or a line under the action (a wrapped action, the
// desktop key, a note, an argument grammar).
type helpRow struct {
	kind int // helpBinding | helpHeading | helpNote
	keys string
	text string
	st   Style
}

const (
	helpBinding = iota
	helpHeading
	helpNote
)

// helpAsk is the sheet's payload: the page and the fold. Written on the
// loop goroutine only.
type helpAsk struct {
	page  int
	off   int
	total int // the drawn page's row count (the fold's bound)
	body  int // the rows the last draw showed (a page within them does not fold)
	dlg   *Dialog
}

// helpPageCount is the sheet's page count; helpPageNames are the tab
// labels in the seated language (page 0 Keys, page 1 Commands).
const helpPageCount = 2

func helpPageNames() []string {
	return []string{i18n.T("tui.help.keys"), i18n.T("tui.help.commands")}
}

// helpKeyW is the key/command column; the longest Keys line ("PgUp /
// PgDn / Home / End") fits whole.
const helpKeyW = 26

// showHelp opens the help sheet on the given page (0 Keys, 1 Commands).
// The window takes the height the screen has (a long sheet folds least
// on a tall terminal) up to helpMaxH.
const helpMaxH = 40

func (b *Browser) showHelp(page int) {
	ask := &helpAsk{page: max(0, min(page, helpPageCount-1))}
	sw, sh := b.app.Screen().Size()
	d := &Dialog{
		Title:  i18n.T("menu.help"),
		Width:  86,
		Height: min(max(sh-4, 5), helpMaxH),
		Data:   ask,
	}
	ask.dlg = d
	d.Content = func(s *Screen, x, y, w, h int) { ask.draw(s, x, y, w, h) }
	d.OnKey = func(k KeyEvent, _ *Dialog) bool { return ask.key(k) }
	d.ContentMouse = ask.mouse
	d.Buttons = []DialogButton{{Label: i18n.T("tui.btn.close"), Action: func() { b.app.PopModal() }}}
	d.OnCancel = func() { b.app.PopModal() }
	// The sheet is laid out the moment it opens, not only on the draw:
	// the loop draws at the end of an event batch, and a fold key that
	// lands in the same batch as the F1 (a fast hand, a pasted line, a
	// slow link) must find the page's geometry (measure).
	d.Layout(sw, sh)
	b.app.PushModal(d)
}

// rows lays the current page out at inner width w.
func (a *helpAsk) rows(w int) []helpRow {
	if a.page == 1 {
		return commandRows(w)
	}
	return keyRows(w)
}

// keyRows is the Keys page: the key map by section, in the sheet's
// reading order, each line's action wrapped to the action column with the
// desktop key (where the faces differ) and the note under it.
func keyRows(w int) []helpRow {
	var out []helpRow
	col := w - helpKeyW - 2
	out = append(out, wrapNote(i18n.T("tui.help.intro"), col)...) // the intro wraps like every note — never cut
	for _, sec := range sections() {
		out = append(out, helpRow{kind: helpHeading, text: sectionName(sec)})
		for i := range keymap {
			bd := &keymap[i]
			if bd.Section != sec {
				continue
			}
			lines := wrapText(bd.action(), col)
			out = append(out, helpRow{kind: helpBinding, keys: bd.keysLabel(), text: lines[0], st: stPlain()})
			for _, l := range lines[1:] {
				out = append(out, helpRow{kind: helpNote, text: l, st: stPlain()})
			}
			if bd.diverges() {
				out = append(out, wrapNote(i18n.T("tui.help.desktop", "key", bd.Desktop), col)...)
			}
			if bd.Note != "" {
				out = append(out, wrapNote(bd.note(), col)...)
			}
		}
	}
	return out
}

// commandRows is the Commands page: the command bar's table by section,
// every name and alias on the command's line, its argument grammar under.
func commandRows(w int) []helpRow {
	var out []helpRow
	col := w - helpKeyW - 2
	out = append(out, wrapNote(i18n.T("tui.help.commandIntro"), col)...)
	for _, sec := range commandSections {
		out = append(out, helpRow{kind: helpHeading, text: sectionName(sec)})
		for i := range commands {
			c := &commands[i]
			if c.Section != sec {
				continue
			}
			names := ":" + c.Name
			for _, al := range c.Aliases {
				names += " :" + al
			}
			lines := wrapText(c.what(), col)
			out = append(out, helpRow{kind: helpBinding, keys: names, text: lines[0], st: stPlain()})
			for _, l := range lines[1:] {
				out = append(out, helpRow{kind: helpNote, text: l, st: stPlain()})
			}
			if c.Args != "" {
				out = append(out, wrapNote(i18n.T("tui.help.argument", "grammar", c.Args), col)...)
			}
		}
	}
	return out
}

// wrapNote lays a dim note out at the action column.
func wrapNote(text string, col int) []helpRow {
	var out []helpRow
	for _, l := range wrapText(text, col) {
		out = append(out, helpRow{kind: helpNote, text: l, st: stDim()})
	}
	return out
}

// draw paints the tab strip, the fold and the status line.
func (a *helpAsk) draw(s *Screen, x, y, w, h int) {
	if h < 1 || w < 8 {
		return
	}
	tx := x
	for i, p := range helpPageNames() {
		if i == a.page {
			s.Text(tx, y, " "+p+" ", Style{Fg: theme.Accent}.Bold())
		} else {
			s.Text(tx, y, " "+p+" ", stDim())
		}
		tx += StringWidth(" "+p+" ") + 1
	}
	s.HLine(x, y+1, w, glHoriz, Style{Fg: theme.Border})
	if h < 3 {
		return
	}
	body := h - 3
	rows := a.rows(w)
	a.total, a.body = len(rows), body
	a.off = max(0, min(a.off, len(rows)-body)) // a pure viewport: the fold stays inside
	for vi := range min(body, len(rows)-a.off) {
		r := rows[a.off+vi]
		yy := y + 2 + vi
		switch r.kind {
		case helpHeading:
			s.Text(x, yy, truncateFits(r.text, w), Style{Fg: theme.Accent}.Bold())
		case helpBinding:
			s.Text(x, yy, truncateFits(r.keys, helpKeyW), stAccent())
			s.Text(x+helpKeyW+2, yy, truncateFits(r.text, w-helpKeyW-2), r.st)
		default:
			s.Text(x+helpKeyW+2, yy, truncateFits(r.text, w-helpKeyW-2), r.st)
		}
	}
	msg, stl := i18n.T("tui.help.pages"), stDim()
	if len(rows) > body {
		msg = i18n.T("tui.help.fold", "up", string(glUp), "down", string(glDown), "sep", string(glSep),
			"first", a.off+1, "last", min(a.off+body, len(rows)), "total", len(rows)) + " " + i18n.T("tui.help.pages")
	}
	s.Text(x, y+h-1, truncateFits(msg, w), stl)
}

// measure answers the page's row count and the rows the sheet shows —
// from the sheet's own geometry, so a fold key that lands before the
// first frame folds by the same facts the frame will show (the draw's
// own total and body stand in when the geometry is not there).
func (a *helpAsk) measure() (total, body int) {
	if a.dlg != nil {
		box := Box{BaseWidget: a.dlg.BaseWidget}
		if _, _, w, h := box.Inner(); w > 0 && h > 0 {
			// the content under the box's title and the button row, less
			// the tab strip, the rule and the status line
			if ch := h - 2; ch >= 3 {
				return len(a.rows(w)), ch - 3
			}
			return len(a.rows(w)), 0
		}
	}
	return a.total, a.body
}

// key: Alt/Ctrl+Left/Right turn the pages; the arrows, the page keys,
// Home and End fold a page that overflows.
func (a *helpAsk) key(k KeyEvent) bool {
	if (k.Key == KeyLeft || k.Key == KeyRight) && (k.Mod == ModAlt || k.Mod == ModCtrl) {
		if k.Key == KeyLeft {
			a.page = (a.page - 1 + helpPageCount) % helpPageCount
		} else {
			a.page = (a.page + 1) % helpPageCount
		}
		a.off = 0
		return true
	}
	total, body := a.measure()
	step := 0
	switch k.Key {
	case KeyUp:
		step = -1
	case KeyDown:
		step = 1
	case KeyPgUp:
		step = -5
	case KeyPgDn:
		step = 5
	case KeyHome:
		a.off = 0
		return total > body
	case KeyEnd:
		if total > body {
			a.off = total - body
			return true
		}
	}
	if step == 0 || total <= body {
		return false // nothing folded: the page is whole on the frame
	}
	a.off = max(0, min(a.off+step, total-body))
	return true
}

// mouse: a click on a tab names the page; the wheel folds.
func (a *helpAsk) mouse(m MouseEvent) bool {
	switch m.Type {
	case MouseWheelUp:
		return a.key(KeyEvent{Key: KeyUp})
	case MouseWheelDown:
		return a.key(KeyEvent{Key: KeyDown})
	case MousePress:
		if a.dlg == nil || m.Y < 0 {
			return true
		}
		box := Box{BaseWidget: a.dlg.BaseWidget}
		ix, iy, _, _ := box.Inner()
		if m.Y != iy {
			return true
		}
		tx := ix
		for i, p := range helpPageNames() {
			tw := StringWidth(" "+p+" ") + 1
			if m.X >= tx && m.X < tx+tw-1 {
				a.page, a.off = i, 0
				return true
			}
			tx += tw
		}
	}
	return true
}
