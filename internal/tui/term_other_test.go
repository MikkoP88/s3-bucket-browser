//go:build !windows

package tui

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// TestStdinWrapperOwnsFdZeroOnce pins the stdin choreography's
// ownership law: fd 0 is wrapped in ONE pollable *os.File per process,
// shared by every Terminal. The wrapper carries os.File's finalizer,
// and a finalizer closes the descriptor — so a wrapper per Terminal
// (the face boots many times in the test rig's process, each boot
// dropping its wrapper) meant the first collection released fd 0, the
// next descriptor drawn inherited the number, and the next collection
// closed THAT: the Linux -race gate watched the hermetic S3 listener
// die 21 ms after it answered its first dial, and every dial after it
// was "connection refused".
func TestStdinWrapperOwnsFdZeroOnce(t *testing.T) {
	ensureStdinOpen(t)
	first := openTerminal()
	second := openTerminal()
	if first.in != second.in {
		t.Errorf("every Terminal must share the one stdin wrapper — a dropped wrapper's finalizer closes fd 0")
	}
	// Drop both and collect: a descriptor drawn afterwards must survive
	// the collection. The per-Terminal wrapper released fd 0 here, the
	// listener below inherited the number, and the third Terminal's
	// wrapper closed it on its own collection.
	first, second = nil, nil
	collectFinalizers(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	third := openTerminal()
	if third.in == nil {
		t.Fatal("the Terminal must carry its stdin wrapper")
	}
	third = nil
	collectFinalizers(t)
	c, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("the listener must survive a dropped Terminal's collection: %v", err)
	}
	c.Close()
}

// stdinKeeper holds a /dev/null the test seated at fd 0 for the rest
// of the process (its own finalizer must never be the one closing 0).
var stdinKeeper *os.File

// ensureStdinOpen seats /dev/null at fd 0 when the runner left it
// closed, so the wrapper law is probed over a real descriptor.
func ensureStdinOpen(t *testing.T) {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Fstat(0, &st); err == nil {
		return
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if int(f.Fd()) != 0 {
		if err := syscall.Dup2(int(f.Fd()), 0); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return
	}
	stdinKeeper = f
}

// collectFinalizers runs GC until a sentinel allocated now is
// collected, then lets the queue ahead of it drain: every wrapper
// dropped before the sentinel has run its finalizer by then.
func collectFinalizers(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	runtime.SetFinalizer(new(byte), func(*byte) { close(done) })
	for range 200 {
		runtime.GC()
		select {
		case <-done:
			time.Sleep(20 * time.Millisecond)
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Fatal("the finalizer sentinel was never collected")
}
