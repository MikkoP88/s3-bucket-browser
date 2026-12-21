package tui

import (
	"fmt"
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/provenance"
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

// licenseTerms are the gate's four terms (built per call: the dash rides
// the active glyph set).
func licenseTerms() []string {
	return []string{
		"Internal use only " + glDash + " within your own organization.",
		"No distribution to third parties or as part of any external-facing offering.",
		"Notices, attribution and license marks must be preserved.",
		"The full license text is the authoritative version of these terms.",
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

// gateAsk is the license gate's payload: the body, the write in flight
// and the message a refused write left. Written on the loop goroutine
// only.
type gateAsk struct {
	lines []textLine
	busy  bool
	err   string
}

// gateWidth is the gate's nominal width; the body wraps to it.
const gateWidth = 78

// pushLicenseGate seats the first-launch gate over the face. The state
// is the one boot read off-loop (GetLicenseState touches the config
// store); the body is built here, on the loop, from the active glyph
// set.
func (b *Browser) pushLicenseGate(st api.LicenseState) {
	ask := &gateAsk{}
	body := gateWidth - 3
	ask.lines = []textLine{{text: st.Product, st: Style{Fg: theme.Accent}.Bold()}, {}}
	for _, l := range wrapText("Before the application unlocks, read the terms this software is distributed under.", body) {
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
		textLine{text: "Distributed under the " + st.License + " " + st.Version + ".", st: Style{Fg: theme.Accent}},
		textLine{text: fmt.Sprintf("Copyright (c) %s %s.", st.Year, st.Holder), st: stDim()},
		textLine{})
	var dlg *Dialog
	dlg = &Dialog{
		Title:  "License acceptance",
		Width:  gateWidth,
		Height: len(ask.lines) + 6,
		Data:   ask,
		OnKey: func(k KeyEvent, _ *Dialog) bool {
			if k.Key == KeyRune && k.Rune == 'q' && k.Mod == ModCtrl {
				b.requestQuit() // the quit key rides the exit guard, gate or not
				return true
			}
			return false
		},
		Content: func(s *Screen, x, y, w, h int) {
			for i, l := range ask.lines {
				if i >= h-1 {
					break
				}
				s.Text(x, y+i, truncateFits(l.text, w), l.st)
			}
			msg, stl := "", stPlain()
			switch {
			case ask.err != "":
				msg, stl = asciiSafe(ask.err), stDanger()
			case ask.busy:
				msg, stl = "Recording the acceptance"+glyphEllipsis, stDim()
			}
			if msg != "" {
				s.Text(x, y+h-1, truncateFits(msg, w), stl)
			}
		},
		Buttons: []DialogButton{
			{Label: "I decline", Action: func() {
				if ask.busy {
					return
				}
				if b.app.TopModal() == dlg {
					b.app.PopModal()
				}
				b.pushLicenseDeclined()
			}},
			{Label: "I accept", Style: Style{Fg: theme.Accent}, Action: func() {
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
						ask.err = "Could not record the acceptance: " + err.Error()
					case after.Required:
						ask.err = "The acceptance was written but the gate is still due " + glDash + " accept again"
					default:
						if b.app.TopModal() == dlg {
							b.app.PopModal()
						}
						b.greetAfter = true // the greeting returns once this toast expires
						b.flash("License accepted "+glDash+" the face is unlocked", true)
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
	lines := wrapText("The application cannot start without accepting the license. You can review the terms again on the next launch.", gateWidth-3)
	d := &Dialog{
		Title:  "License declined",
		Width:  gateWidth,
		Height: len(lines) + 6,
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
		Buttons: []DialogButton{{Label: "Exit", Style: Style{Fg: theme.Danger}, Action: func() { b.requestQuit() }}},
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
// arrow keys.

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

// aboutPages are the tab labels, in the desktop's order.
var aboutPages = []string{"About s3b", "License", "Third-party components"}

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
		Title:  "About s3b",
		Width:  gateWidth,
		Height: aboutHeight,
		Data:   ask,
	}
	ask.dlg = d
	d.Content = func(s *Screen, x, y, w, h int) { ask.draw(s, x, y, w, h, b) }
	d.OnKey = func(k KeyEvent, _ *Dialog) bool { return ask.key(k) }
	d.ContentMouse = ask.mouse
	d.Buttons = []DialogButton{
		{Label: "Copy URL", Action: func() { ask.copy(b) }},
		{Label: "Close", Action: func() { b.app.PopModal() }},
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
			{kind: 2, text: fmt.Sprintf("Copyright (c) %s %s.", provenance.Year, provenance.HolderFull)},
			{kind: 2, text: "Licensed under " + provenance.LicenseName + " " + provenance.LicenseVersion + ". The full license text is published by the Polyform Project and ships as LICENSE in the repository and release archives:"},
			{kind: 2, text: provenance.LicenseURL, st: accent},
			{kind: 2, text: "Source code and releases: https://" + provenance.Repo},
			{},
			{kind: 2, text: a.acceptLine(), st: stDim()},
		}
	case 2:
		return []aboutItem{
			{kind: 1, text: "Third-party components", st: heading},
			{kind: 2, text: "This product includes third-party software licensed under Apache-2.0, MIT, BSD-2-Clause, BSD-3-Clause and ISC terms " + glDash + " among them the AWS SDK for Go, Wails, Cobra, go-keyring, pkg/sftp, jlaffaye/ftp and their dependencies. The complete attribution inventory (every direct dependency with its license, plus the full pinned module graph) ships in the NOTICE file next to the binary and in the release SBOM."},
		}
	}
	version := b.version
	if version == "" {
		version = "?"
	}
	return []aboutItem{
		{kind: 1, text: provenance.Product, st: heading},
		{},
		{kind: 3, label: "Version", text: "v" + strings.TrimPrefix(version, "v")},
		{kind: 3, label: "Publisher", text: provenance.Holder},
		{kind: 3, label: "License", text: provenance.LicenseName + " " + provenance.LicenseVersion},
		{kind: 3, label: "Project", text: "https://" + provenance.Repo, st: accent},
	}
}

// acceptLine names the recorded acceptance when there is one.
func (a *aboutAsk) acceptLine() string {
	if !a.st.Accepted {
		return "Not accepted on this installation yet " + glDash + " the gate asks at the next launch"
	}
	if a.st.AcceptedAt == "" {
		return "Accepted (the record carries no time)"
	}
	face := a.st.Face
	switch face {
	case "tui":
		face = "terminal"
	case "cli":
		face = "command line"
	case "":
		face = "desktop"
	}
	return fmt.Sprintf("Accepted %s on the %s face", a.st.AcceptedAt, face)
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
	for i, p := range aboutPages {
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
		msg, stl = fmt.Sprintf("%s/%s more (%d rows)", string(glUp), string(glDown), len(rows)-body), stDim()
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
		if k.Key == KeyLeft {
			a.page = (a.page - 1 + len(aboutPages)) % len(aboutPages)
		} else {
			a.page = (a.page + 1) % len(aboutPages)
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
		for i, p := range aboutPages {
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
	a.copied = "Copied: " + a.url()
	b.clipboardText(a.url())
}
