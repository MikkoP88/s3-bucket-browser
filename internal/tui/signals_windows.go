//go:build windows

package tui

import (
	"os"
	"os/signal"
	"syscall"
)

// Terminal etiquette on Windows: Ctrl+C (when stdin is not a raw
// console — a pipe) and the console close / logoff / shutdown events
// (delivered as SIGTERM by os/signal) end the loop like a user quit —
// the face's teardown runs, the console mode is restored, the exit
// code is 128+signo. There is no job control, so no suspend path.

// terminateSignals lists the signals that end the session gracefully.
func terminateSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

// signalNumber is the signal's number for the 128+signo exit code.
func signalNumber(sig os.Signal) int {
	switch sig {
	case syscall.SIGTERM:
		return int(syscall.SIGTERM)
	case os.Interrupt, syscall.SIGINT:
		return int(syscall.SIGINT)
	}
	return 0
}

// canSuspend: Windows consoles have no job control.
func (a *App) canSuspend() bool { return false }

// watchSignals routes the console events into the loop as MsgSignal;
// the signal goroutine only Posts, the loop goroutine restores.
func (a *App) watchSignals() {
	if a.watching {
		return
	}
	a.watching = true
	term := make(chan os.Signal, 2)
	signal.Notify(term, terminateSignals()...)
	go func() {
		for sig := range term {
			a.Post(AppMsg{Kind: MsgSignal, Data: sig})
		}
	}()
	a.sigStop = func() { signal.Stop(term) }
}

func (a *App) suspend() {}
func (a *App) resume()  {}
