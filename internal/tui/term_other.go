//go:build !windows

package tui

import (
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"
)

// makeRaw drops the tty into raw mode via x/term (unprocessed, unechoed
// — Ctrl+C arrives as a key for the double-press quit grammar).
func makeRaw(in *os.File) (func(), error) {
	state, err := term.MakeRaw(int(in.Fd()))
	if err != nil {
		return nil, err
	}
	return func() { _ = term.Restore(int(in.Fd()), state) }, nil
}

// The handoff's stdin choreography (unix). The reader must be parkable
// by deadline, which needs a pollable stdin: the fd is set non-blocking
// and wrapped in its own *os.File (os.Stdin was created before the flag
// existed, so it never learned to poll). The editor, by contrast,
// expects a blocking terminal — fd 0 is the same open file description
// in the child, so yieldStdin clears the flag for the handoff and
// reclaimStdin sets it again afterwards.

// prepareStdin makes stdin pollable so a pending read can be woken.
func (t *Terminal) prepareStdin() {
	t.in = pollableStdin()
}

// pollableStdin wraps fd 0 once per process. The wrapper carries the
// os.File finalizer, which closes fd 0 the moment the wrapper is
// dropped — a second wrapper would then, on its own collection, close
// whatever descriptor inherited the number (the test rig boots the face
// many times in one process, and the hermetic S3 listener drawn at fd 0
// answered every dial with "connection refused"). One wrapper, shared
// by every Terminal, is never collected: fd 0 stays open for the life
// of the process, exactly as os.Stdin is.
var (
	stdinOnce sync.Once
	stdinPoll *os.File
)

func pollableStdin() *os.File {
	stdinOnce.Do(func() {
		fd := int(os.Stdin.Fd())
		_ = syscall.SetNonblock(fd, true)
		stdinPoll = os.NewFile(uintptr(fd), "/dev/stdin")
	})
	return stdinPoll
}

// wakeReader wakes the reader's pending read with an expired deadline.
func (t *Terminal) wakeReader() {
	t.woke.Store(true)
	_ = t.in.SetReadDeadline(time.Now())
}

// afterResume clears the park's deadline.
func (t *Terminal) afterResume() { _ = t.in.SetReadDeadline(time.Time{}) }

// yieldStdin hands the terminal over blocking — what an editor expects.
func (t *Terminal) yieldStdin() { _ = syscall.SetNonblock(int(t.in.Fd()), false) }

// reclaimStdin takes the terminal back non-blocking for the poller.
func (t *Terminal) reclaimStdin() { _ = syscall.SetNonblock(int(t.in.Fd()), true) }
