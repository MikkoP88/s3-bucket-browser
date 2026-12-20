//go:build linux

// keyring_probe_linux_test.go — the headless-hang pin. On Linux the
// keyring is the Secret Service over the session bus, and every call
// go-keyring makes carries no timeout of its own; a collection waiting
// for an unlock prompt nobody can see blocks forever. These tests
// drive the real D-Bus client against a TCP endpoint that accepts the
// connection and never speaks (the hang in miniature) and against an
// unreachable bus address (the plain headless case), and pin the bound
// in both directions.
package profile

import (
	"net"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// silentBus listens on a loopback TCP port, accepts every connection
// and never writes a byte — a session bus that never answers.
type silentBus struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func startSilentBus(t *testing.T) *silentBus {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback TCP listener: %v", err)
	}
	sb := &silentBus{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			sb.mu.Lock()
			sb.conns = append(sb.conns, c) // held open, never answered
			sb.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		sb.mu.Lock()
		for _, c := range sb.conns {
			c.Close()
		}
		sb.mu.Unlock()
	})
	return sb
}

// TestKeyringProbeBoundOnLinux runs in source order: the unreachable
// bus first (godbus holds its session-bus lock across a dial, so a
// probe still hanging on the silent bus would otherwise block it).
func TestKeyringProbeBoundOnLinux(t *testing.T) {
	t.Cleanup(resetProbe)
	t.Setenv("S3B_NO_KEYRING", "")
	t.Setenv("DISPLAY", "")

	t.Run("unreachable bus fails fast on its own", func(t *testing.T) {
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing", "bus"))
		t.Setenv(keyringProbeEnv, "5000")
		resetProbe()
		start := time.Now()
		if keyringAvailable() {
			t.Fatal("an unreachable session bus must not be judged a keyring")
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Errorf("no bus cost %v — the probe must fail on its own, well inside the bound", el)
		}
	})

	sb := startSilentBus(t)
	t.Run("silent bus is cut off by the bound", func(t *testing.T) {
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "tcp:host=127.0.0.1,port="+strconv.Itoa(sb.ln.Addr().(*net.TCPAddr).Port))
		t.Setenv(keyringProbeEnv, "300")
		resetProbe()
		start := time.Now()
		if keyringAvailable() {
			t.Fatal("a bus that never answers must not be judged a keyring")
		}
		if el := time.Since(start); el < 300*time.Millisecond {
			t.Errorf("the verdict landed in %v, before the bound — the probe did not wait", el)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Errorf("a silent bus cost %v — the bound did not hold", el)
		}
		// A late answer never flips the verdict: the store was read on the
		// strength of it.
		time.Sleep(400 * time.Millisecond)
		if keyringAvailable() {
			t.Fatal("the verdict flipped after the bound")
		}
	})
}
