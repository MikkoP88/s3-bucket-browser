//go:build windows

package tui

import (
	"os"

	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// makeRaw switches the console into VT-input mode: unprocessed (Ctrl+C
// arrives as a key for the double-press quit grammar, not a signal),
// unechoed, and with quick-edit off so the mouse reports to the app
// instead of selecting console text. Clearing quick-edit requires
// EXTENDED_FLAGS to take effect.
func makeRaw(in *os.File) (func(), error) {
	h := windows.Handle(in.Fd())
	var old uint32
	if err := windows.GetConsoleMode(h, &old); err != nil {
		return nil, err
	}
	mode := old
	mode &^= windows.ENABLE_PROCESSED_INPUT |
		windows.ENABLE_LINE_INPUT |
		windows.ENABLE_ECHO_INPUT |
		windows.ENABLE_QUICK_EDIT_MODE
	mode |= windows.ENABLE_EXTENDED_FLAGS | windows.ENABLE_VIRTUAL_TERMINAL_INPUT
	if err := windows.SetConsoleMode(h, mode); err != nil {
		return nil, err
	}
	return func() { _ = windows.SetConsoleMode(h, old) }, nil
}

// The handoff's stdin choreography (Windows). A console read is a
// synchronous ReadConsoleW, and CancelIoEx on the console input handle
// cancels it (the read answers 0 bytes, no error — proven under ConPTY
// and conhost). A pipe cannot be woken that way: the reader parks
// cooperatively, the pending read stays pending, and the handoff
// proceeds after parkTimeout. The console mode itself is the terminal's
// cooked/blocking state already — there is no flag to yield.

// prepareStdin: nothing to prepare — os.Stdin reads the console as is.
func (t *Terminal) prepareStdin() {}

// wakeReader cancels the reader's pending console read.
func (t *Terminal) wakeReader() {
	t.woke.Store(true)
	if term.IsTerminal(int(t.in.Fd())) {
		_ = windows.CancelIoEx(windows.Handle(t.in.Fd()), nil)
	}
}

// afterResume: no deadline to clear on Windows.
func (t *Terminal) afterResume() {}

// yieldStdin / reclaimStdin: the console mode is the handoff's contract.
func (t *Terminal) yieldStdin()   {}
func (t *Terminal) reclaimStdin() {}
