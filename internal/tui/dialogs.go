package tui

import (
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// ── shared dialog grammar ─────────────────────────────────────────────────

// wrapText word-wraps text to width cells: paragraphs split on newlines,
// words on spaces, a word longer than the width hard-cut at the cell
// boundary (a raw backend error is full of unbreakable tokens). The
// desktop's dialogs wrap the same way — the message is never truncated
// into a lie.
func wrapText(text string, width int) []string {
	if width < 8 {
		width = 8
	}
	var out []string
	for _, para := range strings.Split(text, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		line, lw := "", 0
		for _, word := range strings.Fields(para) {
			for ww := StringWidth(word); ww > width; ww = StringWidth(word) {
				// an unbreakable token: fill this line, then cut on cell
				// boundaries until the rest fits
				cut := width - lw
				if line != "" {
					cut-- // the joining space is on the line too
				}
				if cut <= 0 {
					out = append(out, line)
					line, lw = "", 0
					cut = width
				}
				runes := []rune(word)
				n, acc := 0, 0
				for n < len(runes) && acc+runeWidth(runes[n]) <= cut {
					acc += runeWidth(runes[n])
					n++
				}
				if n == 0 {
					n = 1
				}
				if line != "" {
					line += " "
					lw++ // the joining space is on the line: the line's width counts it
				}
				line += string(runes[:n])
				lw += acc
				word = string(runes[n:])
				out = append(out, line)
				line, lw = "", 0
			}
			if line == "" {
				line, lw = word, StringWidth(word)
			} else if lw+1+StringWidth(word) <= width {
				line, lw = line+" "+word, lw+1+StringWidth(word)
			} else {
				out = append(out, line)
				line, lw = word, StringWidth(word)
			}
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// wrapCells wraps one line to width cells without collapsing its
// whitespace — a target, a path or a key is a name, and the spaces inside
// it are part of it. The break prefers the last space that keeps the
// piece within the width (the space stays on the line it ends); a run
// longer than the width hard-cuts on cell boundaries. Every rune lands
// whole: a wide glyph never loses half to the cut.
func wrapCells(text string, width int) []string {
	if width < 8 {
		width = 8
	}
	var out []string
	for _, para := range strings.Split(text, "\n") {
		for StringWidth(para) > width {
			runes := []rune(para)
			n, acc, lastSpace := 0, 0, -1
			for n < len(runes) {
				rw := runeWidth(runes[n])
				if acc+rw > width {
					break
				}
				acc += rw
				n++
				if runes[n-1] == ' ' {
					lastSpace = n
				}
			}
			if n == 0 {
				n = 1 // a glyph wider than the whole width goes alone
			}
			if lastSpace > 0 {
				n = lastSpace
			}
			out = append(out, para[:len(string(runes[:n]))])
			para = para[len(string(runes[:n])):]
		}
		out = append(out, para)
	}
	return out
}

// confirmAsk carries a confirm dialog's wrapped message and its tone.
type confirmAsk struct {
	lines   []string
	danger  bool
	onOK    func()
	okLabel string
}

// promptConfirm is the desktop's confirm(): a title, a wrapped message,
// the danger tone when the verb destroys, Cancel focused (the safe
// default) and the verb's own label on the confirming button. Esc is
// Cancel.
func (b *Browser) promptConfirm(title, message string, danger bool, okLabel string, onOK func()) {
	const width = 72
	title, message = asciiSafe(title), asciiSafe(message) // a service string reaches the frame here
	ask := &confirmAsk{danger: danger, onOK: onOK, okLabel: okLabel, lines: wrapText(message, width-3)}
	cancel := func() { b.app.PopModal() }
	dlg := &Dialog{
		Title:    title,
		Width:    width,
		Height:   len(ask.lines) + 6,
		Data:     ask,
		OnCancel: cancel,
		Content: func(s *Screen, x, y, w, h int) {
			st := stPlain()
			if danger {
				st = Style{Fg: theme.Danger}
			}
			for i, l := range ask.lines {
				if i >= h {
					break
				}
				s.Text(x, y+i, truncateFits(l, w), st)
			}
		},
	}
	okStyle := Style{}
	if danger {
		okStyle = Style{Fg: theme.Danger}
	}
	dlg.Buttons = []DialogButton{
		{Label: i18n.T("dlg.cancel"), Action: cancel},
		{Label: okLabel, Action: func() {
			// Pop first: the verb may open its own dialog on top of a clean
			// stack, and a verb that fails must not leave this one asking.
			if b.app.TopModal() == dlg {
				b.app.PopModal()
			}
			onOK()
		}, Style: okStyle},
	}
	dlg.focusBtn = 0
	b.app.PushModal(dlg)
}
