//go:build !windows

package tui

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// The unix signal-etiquette pins, driven with real signals against the
// test process: a termination signal routes into the loop as MsgSignal
// and leaves *SignalExit on the app with the 128+signo code; SIGTSTP
// and SIGCONT route as suspend/resume; a suspend cycle restores the
// terminal bytes-exact (End → stop → continue → Begin) — a stopped
// process cannot continue itself, so a detached sh sends the SIGCONT.

// endBytes is exactly what Screen.End writes in the default (mouse on)
// configuration: SGR reset, focus reporting off, mouse off in reverse
// order, caret back, primary buffer.
const endBytes = "\x1b[0m\x1b[?1004l\x1b[?1006l\x1b[?1003l\x1b[?25h\x1b[?1049l"

// beginBytes is exactly what Screen.Begin writes: alternate screen,
// caret off, mouse on, focus reporting on, SGR reset.
const beginBytes = "\x1b[?1049h\x1b[?25l\x1b[?1003h\x1b[?1006h\x1b[?1004h\x1b[0m"

// continueAfter spawns a detached sh that sends SIGCONT to this process
// after d and exits.
func continueAfter(t *testing.T, d time.Duration) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh: the SIGCONT helper cannot be spawned")
	}
	cmd := exec.Command(sh, "-c", `sleep "$1"; kill -s CONT "$2" 2>/dev/null; exit 0`, "sh",
		strconv.FormatFloat(d.Seconds(), 'f', 2, 64), strconv.Itoa(syscall.Getpid()))
	if err := cmd.Start(); err != nil {
		t.Fatalf("SIGCONT helper: %v", err)
	}
	go func() { _ = cmd.Wait() }()
}

// awaitMsg waits for one queued AppMsg of the wanted kind (the signal
// package delivers on its own goroutine) and answers it.
func awaitMsg(t *testing.T, app *App, kind string) AppMsg {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-app.events:
			m, ok := ev.(AppMsg)
			if !ok {
				continue
			}
			if m.Kind == kind {
				return m
			}
		case <-deadline:
			t.Fatalf("no %s message arrived", kind)
		}
	}
}

// watchSeats subscribes the test process and unsubscribes at the end
// (after that, a stray termination signal would kill the test binary).
func watchSeats(t *testing.T, app *App) {
	t.Helper()
	app.watchSignals()
	t.Cleanup(app.stopSignals)
}

func TestTerminateSignalTable(t *testing.T) {
	want := map[os.Signal]int{syscall.SIGHUP: 129, os.Interrupt: 130, syscall.SIGTERM: 143}
	seen := map[os.Signal]bool{}
	for _, s := range terminateSignals() {
		seen[s] = true
	}
	for s, code := range want {
		if !seen[s] {
			t.Errorf("terminateSignals() lacks %v", s)
		}
		if got := ExitCode(&SignalExit{Signal: s}); got != code {
			t.Errorf("exit code for %v = %d, want %d", s, got, code)
		}
	}
	if len(seen) != len(want) {
		t.Errorf("terminateSignals() = %v, want exactly the three termination signals", terminateSignals())
	}
	if ExitCode(&SignalExit{Signal: syscall.SIGWINCH}) != 128+int(syscall.SIGWINCH) {
		t.Error("a signal outside the table still answers 128+signo")
	}
}

// TestTerminateSignalRoutesToExit: a real SIGHUP against the process
// lands in the loop as MsgSignal; handled, it sets *SignalExit (code
// 129) and closes the quit channel — what Run returns.
func TestTerminateSignalRoutesToExit(t *testing.T) {
	app, _, _, _ := newLocalBrowser(t)
	watchSeats(t, app)
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	msg := awaitMsg(t, app, MsgSignal)
	if msg.Data != syscall.SIGHUP {
		t.Fatalf("MsgSignal carried %v, want SIGHUP", msg.Data)
	}
	app.handle(msg)
	if app.exit == nil || app.exit.Signal != syscall.SIGHUP {
		t.Fatalf("handled MsgSignal left exit = %v", app.exit)
	}
	if got := ExitCode(app.exit); got != 129 {
		t.Errorf("SIGHUP exit code = %d, want 129", got)
	}
	select {
	case <-app.quit:
	default:
		t.Fatal("a termination signal must close the quit channel")
	}
}

// TestSigTstpSigContRoute: an external SIGTSTP (caught, so the process
// keeps running) routes as MsgSuspend; a SIGCONT routes as MsgResume.
func TestSigTstpSigContRoute(t *testing.T) {
	app, _, _, _ := newLocalBrowser(t)
	watchSeats(t, app)

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTSTP); err != nil {
		t.Fatal(err)
	}
	awaitMsg(t, app, MsgSuspend)

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	awaitMsg(t, app, MsgResume)
}

// TestSuspendCycleRestoresTerminal: the real cycle — End bytes, stop,
// continue, Begin bytes, a full-repaint invalidate — for both entry
// roads: the Ctrl+Z key (raw mode keeps ISIG off, the loop emulates
// the suspend) and an external SIGTSTP routed as MsgSuspend.
func TestSuspendCycleRestoresTerminal(t *testing.T) {
	for _, road := range []string{"ctrl+z key", "external SIGTSTP"} {
		t.Run(road, func(t *testing.T) {
			app, _, _, _ := newLocalBrowser(t)
			if !app.canSuspend() {
				t.Fatal("unix must support suspend")
			}
			watchSeats(t, app)
			buf := screenToBuffer(app)

			continueAfter(t, 300*time.Millisecond)
			switch road {
			case "ctrl+z key":
				app.handle(KeyEvent{Key: KeyRune, Rune: 'z', Mod: ModCtrl})
			case "external SIGTSTP":
				if err := syscall.Kill(syscall.Getpid(), syscall.SIGTSTP); err != nil {
					t.Fatal(err)
				}
				app.handle(awaitMsg(t, app, MsgSuspend))
			}
			// Stopped in the shell, continued by the helper: back here the
			// terminal was handed over and re-seated, in that order.
			app.screen.out.Flush()
			if got := buf.String(); got != endBytes+beginBytes+"\x1b[2J\x1b[0m" {
				t.Errorf("suspend cycle wrote %q, want End + Begin + clear:\n  End   %q\n  Begin %q", got, endBytes, beginBytes)
			}
			if !app.dirty {
				t.Error("a suspend must leave the screen dirty (full repaint)")
			}
			// After the cycle SIGTSTP is re-notified: the next stop request
			// routes as MsgSuspend again, not to the default action.
			continueAfter(t, 300*time.Millisecond)
			if err := syscall.Kill(syscall.Getpid(), syscall.SIGTSTP); err != nil {
				t.Fatal(err)
			}
			awaitMsg(t, app, MsgSuspend)
		})
	}
}

// TestSigStopResumeInvalidates: SIGSTOP cannot be caught — the process
// simply stops; on SIGCONT the loop hears MsgResume, and resume()
// invalidates the diff (the terminal may have been used while away).
func TestSigStopResumeInvalidates(t *testing.T) {
	app, _, _, _ := newLocalBrowser(t)
	watchSeats(t, app)
	buf := screenToBuffer(app)

	continueAfter(t, 300*time.Millisecond)
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	// Stopped; continued by the helper's SIGCONT.
	msg := awaitMsg(t, app, MsgResume)
	app.handle(msg)
	app.screen.out.Flush()
	if got := buf.String(); got != "\x1b[2J\x1b[0m" {
		t.Errorf("resume wrote %q, want the clear-screen + SGR reset of a full repaint", got)
	}
	if !app.dirty {
		t.Error("resume must leave the screen dirty")
	}
}

// TestStopSignalsUnsubscribes pins the teardown: after stopSignals the
// subscriptions are gone (a later signal is not routed) and the stop
// hook is cleared.
func TestStopSignalsUnsubscribes(t *testing.T) {
	app, _, _, _ := newLocalBrowser(t)
	app.watchSignals()
	if app.sigStop == nil || !app.watching {
		t.Fatal("watchSignals must seat the stop hook")
	}
	app.watchSignals() // idempotent
	app.stopSignals()
	if app.sigStop != nil {
		t.Fatal("stopSignals must clear the hook")
	}
	pumpEvents(t, app) // the listing's own messages are not signals
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case ev := <-app.events:
			if m, ok := ev.(AppMsg); ok && (m.Kind == MsgSignal || m.Kind == MsgSuspend || m.Kind == MsgResume) {
				t.Fatalf("a signal was routed after stopSignals: %v", m)
			}
		case <-time.After(10 * time.Millisecond):
		}
	}
	// Re-arm and disarm again: the loop's idempotence law.
	app.watchSignals()
	app.stopSignals()
}
