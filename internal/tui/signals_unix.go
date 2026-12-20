//go:build !windows

package tui

import (
	"os"
	"os/signal"
	"syscall"
)

// Terminal etiquette on unix: a dropped SSH session (SIGHUP), a
// supervisor's SIGTERM or a kill -INT end the loop like a user quit —
// the face's teardown runs, the terminal is restored, the exit code is
// 128+signo. Raw mode keeps ISIG off, so Ctrl+Z arrives as a key and
// the suspend is emulated: primary buffer + cooked mode, stop, then on
// continue raw mode + alternate screen + a full repaint.

// terminateSignals lists the signals that end the session gracefully.
func terminateSignals() []os.Signal {
	return []os.Signal{syscall.SIGHUP, syscall.SIGTERM, os.Interrupt}
}

// signalNumber is the signal's number for the 128+signo exit code.
func signalNumber(sig os.Signal) int {
	if s, ok := sig.(syscall.Signal); ok {
		return int(s)
	}
	return 0
}

// canSuspend: unix job control exists.
func (a *App) canSuspend() bool { return true }

// watchSignals routes the OS signals into the loop as AppMsgs; the
// signal goroutines only Post, the loop goroutine does terminal work.
func (a *App) watchSignals() {
	if a.watching {
		return
	}
	a.watching = true
	term := make(chan os.Signal, 2)
	signal.Notify(term, terminateSignals()...)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTSTP)
	cont := make(chan os.Signal, 1)
	signal.Notify(cont, syscall.SIGCONT)
	a.sigTstp = stop
	go func() {
		for sig := range term {
			a.Post(AppMsg{Kind: MsgSignal, Data: sig})
		}
	}()
	go func() {
		for range stop {
			a.Post(AppMsg{Kind: MsgSuspend})
		}
	}()
	go func() {
		for range cont {
			a.Post(AppMsg{Kind: MsgResume})
		}
	}()
	a.sigStop = func() {
		signal.Stop(term)
		signal.Stop(stop)
		signal.Stop(cont)
	}
}

// suspend hands the terminal back to the shell and stops the process;
// it returns only after the job is continued (fg), with the terminal
// re-seated. SIGTSTP is handed to its default action (stop) for the
// raise and re-notified afterwards so an external stop request keeps
// taking the restoring path.
func (a *App) suspend() {
	a.screen.End()
	a.term.Close()
	signal.Reset(syscall.SIGTSTP)
	_ = syscall.Kill(syscall.Getpid(), syscall.SIGTSTP)
	// Stopped here; the lines below run after SIGCONT.
	if a.sigTstp != nil {
		signal.Notify(a.sigTstp, syscall.SIGTSTP)
	}
	a.term.enterRaw()
	a.screen.Begin()
	a.screen.Invalidate()
}

// resume runs after a SIGCONT that did not come through suspend (a
// SIGSTOP): the terminal may have been used while we were away, so the
// next frame is a full repaint.
func (a *App) resume() {
	a.term.enterRaw()
	a.screen.Invalidate()
}
