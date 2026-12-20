package tui

import (
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"golang.org/x/term"
)

// Terminal owns stdin and its raw mode. When stdin is not a TTY (a
// pipe — the battery, or `echo keys | s3b tui`) raw mode is skipped
// entirely and the size comes from the S3B_TUI_SIZE override, because
// there is no real terminal to ask.
type Terminal struct {
	in      *os.File
	restore func()
	raw     bool
	w, h    int
	// woke marks the reader's pending read as woken by wakeReader (a
	// park): the reader treats the wake's empty or failed read as the
	// park signal, never as EOF.
	woke atomic.Bool
}

func openTerminal() *Terminal {
	t := &Terminal{in: os.Stdin}
	t.prepareStdin()
	t.w, t.h = t.probeSize()
	t.enterRaw()
	return t
}

// woken reports and clears the wake flag the reader's last read was
// sent under.
func (t *Terminal) woken() bool { return t.woke.Swap(false) }

// enterRaw puts a tty stdin into raw mode (idempotent; a pipe stays a
// pipe). Called again after a suspend so the resumed session keeps the
// key grammar (Ctrl+C as a key, no echo).
func (t *Terminal) enterRaw() {
	if t.raw || !term.IsTerminal(int(t.in.Fd())) {
		return
	}
	if restore, err := makeRaw(t.in); err == nil {
		t.restore, t.raw = restore, true
	}
}

// Close restores the console mode (idempotent).
func (t *Terminal) Close() {
	if t.restore != nil {
		t.restore()
		t.restore = nil
	}
	t.raw = false
}

// Size returns the last known geometry.
func (t *Terminal) Size() (int, int) { return t.w, t.h }

// sizeOverride names a pipe-run geometry: S3B_TUI_SIZE=WxH. A value
// that is malformed or below 20x5 is ignored (the default stands) —
// never a panic, never a 1x1 boot into the size message.
func sizeOverride() (int, int, bool) {
	v := os.Getenv("S3B_TUI_SIZE")
	if v == "" {
		return 0, 0, false
	}
	w, h, ok := strings.Cut(v, "x")
	if !ok {
		return 0, 0, false
	}
	cols, err1 := strconv.Atoi(w)
	rows, err2 := strconv.Atoi(h)
	if err1 != nil || err2 != nil || cols < 20 || rows < 5 {
		return 0, 0, false
	}
	return cols, rows, true
}

// probeSize asks the terminal, falling back to the override then a
// sane default for redirected runs.
func (t *Terminal) probeSize() (int, int) {
	if w, h, ok := sizeOverride(); ok {
		return w, h
	}
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		return 120, 30
	}
	return w, h
}

// pollSize re-probes and reports whether the geometry changed.
func (t *Terminal) pollSize() bool {
	w, h := t.probeSize()
	if w == t.w && h == t.h {
		return false
	}
	t.w, t.h = w, h
	return true
}
