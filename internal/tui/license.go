package tui

import (
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/provenance"
	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
)

// ── the license gate (the setup phase) ─────────────────────────────────────

// Every fresh install boots behind the desktop's own gate (dialogs.js,
// the first-launch license gate): the product, the four terms, the
// license line and the copyright, and two answers. I accept records the
// acceptance through the service (face "tui") and the gate lifts; I
// decline swaps it for the declined card, whose one verb is Exit. Neither
// card takes Esc — the question has no cancel — and because a modal
// receives every key while it is up, the gate answers Ctrl+Q itself, on
// the same exit guard the face uses. A write that fails keeps the gate
// and says why; a write that lands but leaves the gate due re-arms
// I accept (the desktop's retry). The strings are the desktop's
// licgate.* keys, one text for both faces.

// licenseTerms are the gate's four terms, in the seated language (the
// dictionary's dash rides the glyph mapper, so an ASCII frame stays
// pure).
func licenseTerms() []string {
	return []string{
		i18n.T("licgate.term1"), i18n.T("licgate.term2"), i18n.T("licgate.term3"), i18n.T("licgate.term4"),
	}
}

// textLine is one styled line of a static dialog body; a line with a
// label draws the dim label first and the text after the label column.
type textLine struct {
	label string
	text  string
	st    Style
}

// aboutLabelW is the About page's label column.
const aboutLabelW = 12

// gateAsk is the license gate's payload: the state the body is built
// from, the body at the width the screen gave, the fold, the write in
// flight and the message a refused write left. Written on the loop
// goroutine only.
type gateAsk struct {
	st      api.LicenseState
	lines   []textLine
	builtAt int // the inner width the body was built at
	off     int
	total   int // the body's row count (the fold's bound)
	body    int // the rows the last draw showed
	busy    bool
	err     string
}

// gateWidth is the gate's nominal width; the body wraps to the width the
// screen gives (build) and folds under the arrows on a terminal without
// the room.
const gateWidth = 78

// build lays the body out at inner width w, in the seated language.
func (ask *gateAsk) build(w int) {
	st := ask.st
	body := w - 1
	ask.lines = []textLine{{text: st.Product, st: Style{Fg: theme.Accent}.Bold()}, {}}
	for _, l := range wrapText(i18n.T("licgate.intro"), body) {
		ask.lines = append(ask.lines, textLine{text: l, st: stPlain()})
	}
	ask.lines = append(ask.lines, textLine{})
	for _, term := range licenseTerms() {
		wrapped := wrapText(term, body-4)
		ask.lines = append(ask.lines, textLine{text: "  " + string(glDot) + " " + wrapped[0], st: stPlain()})
		for _, cont := range wrapped[1:] {
			ask.lines = append(ask.lines, textLine{text: "    " + cont, st: stPlain()})
		}
	}
	ask.lines = append(ask.lines, textLine{},
		textLine{text: i18n.T("licgate.licenseLine") + " " + st.License + " " + st.Version + ".", st: Style{Fg: theme.Accent}},
		textLine{text: i18n.T("tui.license.copyright", "year", st.Year, "holder", st.Holder), st: stDim()},
		textLine{})
}

// msgLines is the message a refused write or the write in flight leaves,
// wrapped to the width.
func (ask *gateAsk) msgLines(w int) ([]string, Style) {
	switch {
	case ask.err != "":
		return wrapText(asciiSafe(ask.err), w), stDanger()
	case ask.busy:
		return wrapText(i18n.T("tui.license.recording"), w), stDim()
	}
	return nil, stPlain()
}

// measure is the gate's box for a screen: the nominal 78 or what the
// screen gives, the body built at that width, the message's rows added —
// the rows this screen draws are the rows reserved (the screen's own
// height clamps the box; the body then folds).
func (ask *gateAsk) measure(availW, availH int) (int, int) {
	iw := min(gateWidth, max(availW-4, 20)) - 2 // the inner width the box will give
	ask.build(iw)
	ask.builtAt = iw
	msg, _ := ask.msgLines(iw)
	return gateWidth, len(ask.lines) + 6 + len(msg)
}

// foldKey folds the body under the arrows, Page Up / Down, Home and End
// when the screen gave it less room than its rows; a whole body answers
// nothing and the key falls through.
func (ask *gateAsk) foldKey(k KeyEvent) bool {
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
		step = -ask.total
	case KeyEnd:
		step = ask.total
	}
	if step == 0 || ask.total <= ask.body {
		return false
	}
	ask.off = max(0, min(ask.off+step, ask.total-ask.body))
	return true
}

// pushLicenseGate seats the first-launch gate over the face. The state
// is the one boot read off-loop (GetLicenseState touches the config
// store); the body is built here, on the loop, in the seated language.
func (b *Browser) pushLicenseGate(st api.LicenseState) {
	ask := &gateAsk{st: st, builtAt: gateWidth - 2}
	ask.build(gateWidth - 2)
	var dlg *Dialog
	dlg = &Dialog{
		Title:   i18n.T("licgate.title"),
		Width:   gateWidth,
		Height:  len(ask.lines) + 6,
		Data:    ask,
		Measure: ask.measure,
		OnKey: func(k KeyEvent, _ *Dialog) bool {
			if k.Key == KeyRune && k.Rune == 'q' && k.Mod == ModCtrl {
				b.requestQuit() // the quit key rides the exit guard, gate or not
				return true
			}
			return ask.foldKey(k)
		},
		ContentMouse: func(m MouseEvent) bool {
			switch m.Type {
			case MouseWheelUp:
				return ask.foldKey(KeyEvent{Key: KeyUp})
			case MouseWheelDown:
				return ask.foldKey(KeyEvent{Key: KeyDown})
			}
			return true
		},
		Content: func(s *Screen, x, y, w, h int) {
			if w != ask.builtAt {
				ask.build(w) // a resize between the layout and the draw
				ask.builtAt = w
			}
			msg, stl := ask.msgLines(w)
			room := h - len(msg)
			ask.total, ask.body = len(ask.lines), room
			ask.off = max(0, min(ask.off, ask.total-max(room, 0)))
			for i := 0; i < room && i+ask.off < ask.total; i++ {
				l := ask.lines[i+ask.off]
				s.Text(x, y+i, truncateFits(l.text, w), l.st)
			}
			if ask.total > room {
				s.TextRight(x+w-1, y+room-1, string(glDown), stDim())
			}
			for i, l := range msg {
				s.Text(x, y+h-len(msg)+i, l, stl)
			}
		},
		Buttons: []DialogButton{
			{Label: i18n.T("licgate.decline"), Action: func() {
				if ask.busy {
					return
				}
				if b.app.TopModal() == dlg {
					b.app.PopModal()
				}
				b.pushLicenseDeclined()
			}},
			{Label: i18n.T("licgate.accept"), Style: Style{Fg: theme.Accent}, Action: func() {
				if ask.busy {
					return
				}
				ask.busy, ask.err = true, ""
				svc := b.svc
				goValue(b.app, func() (api.LicenseState, error) {
					return svc.AcceptLicense("tui")
				}, func(after api.LicenseState, err error) {
					ask.busy = false
					switch {
					case err != nil:
						ask.err = i18n.T("tui.license.recordFailed", "err", err.Error())
					case after.Required:
						ask.err = i18n.T("tui.license.stillDue")
					default:
						if b.app.TopModal() == dlg {
							b.app.PopModal()
						}
						b.greetAfter = true // the greeting returns once this toast expires
						b.flash(i18n.T("tui.license.accepted"), true)
					}
				})
			}},
		},
	}
	dlg.focusBtn = 1 // I accept, the desktop's focused default
	b.app.PushModal(dlg)
}

// pushLicenseDeclined is the card a decline leaves: the face stays
// locked, the terms come back on the next launch, and Exit is the one
// verb — through the exit guard like every quit.
func (b *Browser) pushLicenseDeclined() {
	lines := wrapText(i18n.T("licgate.declinedMsg"), gateWidth-3)
	d := &Dialog{
		Title:  i18n.T("licgate.declinedTitle"),
		Width:  gateWidth,
		Height: len(lines) + 6,
		Measure: func(availW, availH int) (int, int) {
			iw := min(gateWidth, max(availW-4, 20)) - 2
			lines = wrapText(i18n.T("licgate.declinedMsg"), iw-1)
			return gateWidth, len(lines) + 6
		},
		OnKey: func(k KeyEvent, _ *Dialog) bool {
			if k.Key == KeyRune && k.Rune == 'q' && k.Mod == ModCtrl {
				b.requestQuit()
				return true
			}
			return false
		},
		Content: func(s *Screen, x, y, w, h int) {
			for i, l := range lines {
				if i >= h {
					break
				}
				s.Text(x, y+i, truncateFits(l, w), stWarn())
			}
		},
		Buttons: []DialogButton{{Label: i18n.T("licgate.exit"), Style: Style{Fg: theme.Danger}, Action: func() { b.requestQuit() }}},
	}
	b.app.PushModal(d)
}

// ── About / License ────────────────────────────────────────────────────────

// The desktop's License window (dialogs.js licenseDialog): three tabs —
// About s3b (the product, the version, the publisher, the license, the
// project), License (the copyright, the license and where its full text
// ships) and Third-party components (where the attribution inventory
// lives). A terminal has no links: the addresses are the text, and Copy
// URL puts the page's address on the clipboard (OSC 52) for a terminal
// that accepts it. The body wraps at draw time to the width the screen
// gave the window, and a page taller than the window folds under the
// arrow keys. The tab labels are built per draw, so the window answers a
// language switch without a reopen.

// aboutItem is one body item: a blank, a heading, a paragraph (wrapped
// at draw time) or a label/value pair.
type aboutItem struct {
	kind        int // 0 blank, 1 heading, 2 paragraph, 3 pair
	label, text string
	st          Style
}

// aboutAsk is the About window's payload: the page, the license record
// (AcceptedAt and Face arrive over a worker road), the fold and the last
// copy. Written on the loop goroutine only.
type aboutAsk struct {
	page   int
	st     api.LicenseState
	off    int
	total  int // the drawn page's row count (the fold's bound)
	body   int // the rows the last draw showed (a page within them does not fold)
	copied string
	dlg    *Dialog
}

// aboutPageNames are the tab labels in the desktop's order, in the
// seated language.
func aboutPageNames() []string {
	return []string{i18n.T("menu.aboutTitle"), i18n.T("menu.license"), i18n.T("tui.about.thirdParty")}
}

// aboutHeight is the window's nominal height: the License page (the tallest) at
// the nominal width whole, the tab strip, the status line and the footer — no page
// folds on a terminal with the room; a shorter one folds under the arrows.
const aboutHeight = 16

// promptAbout opens the About/License window on the given page (0 About,
// 1 License, 2 Third-party components); the license record rides in
// from the config store over a worker road.
func (b *Browser) promptAbout(page int) {
	ask := &aboutAsk{page: max(page, 0)}
	d := &Dialog{
		Title:  i18n.T("menu.aboutTitle"),
		Width:  gateWidth,
		Height: aboutHeight,
		Data:   ask,
	}
	ask.dlg = d
	d.Content = func(s *Screen, x, y, w, h int) { ask.draw(s, x, y, w, h, b) }
	d.OnKey = func(k KeyEvent, _ *Dialog) bool { return ask.key(k) }
	d.ContentMouse = ask.mouse
	d.Buttons = []DialogButton{
		{Label: i18n.T("menu.copyUrl"), Action: func() { ask.copy(b) }},
		{Label: i18n.T("tui.btn.close"), Action: func() { b.app.PopModal() }},
	}
	d.OnCancel = func() { b.app.PopModal() }
	d.focusBtn = 1
	b.app.PushModal(d)
	svc := b.svc
	goValue(b.app, func() (api.LicenseState, error) { return svc.GetLicenseState(), nil }, func(st api.LicenseState, _ error) {
		ask.st = st
	})
}

// items builds the current page.
func (a *aboutAsk) items(b *Browser) []aboutItem {
	heading := Style{Fg: theme.Accent}.Bold()
	accent := Style{Fg: theme.Accent}
	switch a.page {
	case 1:
		return []aboutItem{
			{kind: 1, text: provenance.Product, st: heading},
			{kind: 2, text: i18n.T("tui.license.copyright", "year", provenance.Year, "holder", provenance.HolderFull)},
			{kind: 2, text: i18n.T("tui.about.licensed", "name", provenance.LicenseName, "version", provenance.LicenseVersion)},
			{kind: 2, text: provenance.LicenseURL, st: accent},
			{kind: 2, text: i18n.T("tui.about.source", "repo", provenance.Repo)},
			{},
			{kind: 2, text: a.acceptLine(), st: stDim()},
		}
	case 2:
		return []aboutItem{
			{kind: 1, text: i18n.T("tui.about.thirdParty"), st: heading},
			{kind: 2, text: i18n.T("tui.about.thirdPartyBody")},
		}
	}
	version := b.version
	if version == "" {
		version = "?"
	}
	return []aboutItem{
		{kind: 1, text: provenance.Product, st: heading},
		{},
		{kind: 3, label: i18n.T("tui.about.version"), text: "v" + strings.TrimPrefix(version, "v")},
		{kind: 3, label: i18n.T("menu.aboutPublisher"), text: provenance.Holder},
		{kind: 3, label: i18n.T("menu.aboutLicense"), text: provenance.LicenseName + " " + provenance.LicenseVersion},
		{kind: 3, label: i18n.T("menu.aboutUrl"), text: "https://" + provenance.Repo, st: accent},
	}
}

// acceptLine names the recorded acceptance when there is one.
func (a *aboutAsk) acceptLine() string {
	if !a.st.Accepted {
		return i18n.T("tui.about.notAccepted")
	}
	if a.st.AcceptedAt == "" {
		return i18n.T("tui.about.acceptedNoTime")
	}
	face := i18n.T("tui.about.faceDesktop")
	switch a.st.Face {
	case "tui":
		face = i18n.T("tui.about.faceTerminal")
	case "cli":
		face = i18n.T("tui.about.faceCli")
	}
	return i18n.T("tui.about.acceptedOn", "at", a.st.AcceptedAt, "face", face)
}

// url is the address Copy URL offers: the license text on the License
// page, the project everywhere else.
func (a *aboutAsk) url() string {
	if a.page == 1 {
		return provenance.LicenseURL
	}
	return "https://" + provenance.Repo
}

// draw paints the tab strip, the page and the status line.
func (a *aboutAsk) draw(s *Screen, x, y, w, h int, b *Browser) {
	if h < 4 {
		return
	}
	tx := x
	for i, p := range aboutPageNames() {
		if i == a.page {
			s.Text(tx, y, " "+p+" ", Style{Fg: theme.Accent}.Bold())
		} else {
			s.Text(tx, y, " "+p+" ", stDim())
		}
		tx += StringWidth(" "+p+" ") + 1
	}
	s.HLine(x, y+1, w, glHoriz, Style{Fg: theme.Border})
	body := h - 3
	rows := a.rows(b, w)
	a.total, a.body = len(rows), body
	a.off = max(0, min(a.off, len(rows)-body)) // a pure viewport: the fold stays inside
	for vi := range min(body, len(rows)-a.off) {
		r := rows[a.off+vi]
		if r.label != "" {
			s.Text(x, y+2+vi, r.label, stDim())
			s.Text(x+aboutLabelW, y+2+vi, truncateFits(r.text, w-aboutLabelW), r.st)
			continue
		}
		s.Text(x, y+2+vi, truncateFits(r.text, w), r.st)
	}
	msg, stl := a.copied, stOk()
	if a.copied == "" && len(rows) > body {
		msg, stl = i18n.N("tui.about.more", len(rows)-body, "up", string(glUp), "down", string(glDown)), stDim()
	}
	s.Text(x, y+h-1, truncateFits(msg, w), stl)
}

// rows lays the page out at width w: paragraphs wrap, pairs put the
// dim label and the value on one row.
func (a *aboutAsk) rows(b *Browser, w int) []textLine {
	var out []textLine
	for _, it := range a.items(b) {
		switch it.kind {
		case 0:
			out = append(out, textLine{})
		case 1, 2:
			for _, l := range wrapText(it.text, w-1) {
				out = append(out, textLine{text: l, st: it.st})
			}
		case 3:
			out = append(out, textLine{label: it.label, text: truncateFits(it.text, w-aboutLabelW), st: it.st})
		}
	}
	return out
}

// key: Alt/Ctrl+Left/Right turn the pages; the arrows fold a page that
// overflows.
func (a *aboutAsk) key(k KeyEvent) bool {
	if (k.Key == KeyLeft || k.Key == KeyRight) && (k.Mod == ModAlt || k.Mod == ModCtrl) {
		a.copied = ""
		n := len(aboutPageNames())
		if k.Key == KeyLeft {
			a.page = (a.page - 1 + n) % n
		} else {
			a.page = (a.page + 1) % n
		}
		a.off = 0
		return true
	}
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
	}
	if step == 0 || a.total <= a.body {
		return false // nothing folded: the page is whole on the frame
	}
	a.off = max(0, min(a.off+step, a.total-a.body))
	return true
}

// mouse: a click on a tab names the page; the wheel folds.
func (a *aboutAsk) mouse(m MouseEvent) bool {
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
		for i, p := range aboutPageNames() {
			tw := StringWidth(" "+p+" ") + 1
			if m.X >= tx && m.X < tx+tw-1 {
				a.page, a.off, a.copied = i, 0, ""
				return true
			}
			tx += tw
		}
	}
	return true
}

// copy puts the page's address on the clipboard (the service's seam:
// the in-process buffer and OSC 52) and says so.
func (a *aboutAsk) copy(b *Browser) {
	a.copied = i18n.T("tui.about.copied", "url", a.url())
	b.clipboardText(a.url())
}
