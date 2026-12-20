// keyring_probe_test.go — the bounded-probe pins: the keyring is an
// optional integration whose absence must never hold the boot. The
// mock provider answers at once, so these pin the parser, the bypass
// and the once-law; keyring_probe_linux_test.go pins the bound against
// a session bus that never answers.
package profile

import (
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

// resetProbe hands the next caller a fresh verdict — the Once is
// package state and the later secure tests expect it unfired.
func resetProbe() {
	keyringOnce = sync.Once{}
	keyringUsable = false
}

func TestKeyringProbeTimeoutEnv(t *testing.T) {
	cases := map[string]time.Duration{
		"":     keyringProbeDefault,
		"300":  300 * time.Millisecond,
		"1":    time.Millisecond,
		"abc":  keyringProbeDefault,
		"-5":   keyringProbeDefault,
		"0":    keyringProbeDefault,
		" 300": keyringProbeDefault,
	}
	for v, want := range cases {
		t.Setenv(keyringProbeEnv, v)
		if got := keyringProbeTimeout(); got != want {
			t.Errorf("keyringProbeTimeout() with %q = %v, want %v", v, got, want)
		}
	}
	t.Setenv(keyringProbeEnv, "")
	if keyringProbeDefault < keyringNoticeAfter {
		t.Errorf("the default bound (%v) must leave room for the notice (%v)", keyringProbeDefault, keyringNoticeAfter)
	}
}

// TestKeyringProbeBypassSkipsTheProbe pins S3B_NO_KEYRING=1: the
// verdict is false without firing the probe (a later call with the
// switch off still probes).
func TestKeyringProbeBypassSkipsTheProbe(t *testing.T) {
	t.Cleanup(resetProbe)
	keyring.MockInit()
	t.Setenv("S3B_NO_KEYRING", "1")
	if keyringAvailable() {
		t.Fatal("S3B_NO_KEYRING=1 must answer false")
	}
	t.Setenv("S3B_NO_KEYRING", "")
	if !keyringAvailable() {
		t.Fatal("with the switch off the probe must run (mock answers true)")
	}
}

// TestKeyringProbeSwitchBeatsCachedVerdict pins the precedence law:
// the env switch is checked live on every call — turning it on after
// a successful probe answers false at once (the bypass is never
// overruled by a cached verdict), and it never consumes the probe.
func TestKeyringProbeSwitchBeatsCachedVerdict(t *testing.T) {
	t.Cleanup(resetProbe)
	keyring.MockInit()
	t.Setenv("S3B_NO_KEYRING", "")
	if !keyringAvailable() {
		t.Fatal("mock keyring: the probe must succeed")
	}
	t.Setenv("S3B_NO_KEYRING", "1")
	if keyringAvailable() {
		t.Fatal("S3B_NO_KEYRING=1 must win over a cached true verdict")
	}
}

// TestKeyringProbeVerdictUnderShortBound: the mock answers at once
// under a short bound — a healthy keyring is never lost to the bound.
func TestKeyringProbeVerdictUnderShortBound(t *testing.T) {
	t.Cleanup(resetProbe)
	keyring.MockInit()
	t.Setenv("S3B_NO_KEYRING", "")
	t.Setenv(keyringProbeEnv, "500")
	if !keyringAvailable() {
		t.Fatal("a healthy keyring must be judged usable under a 500 ms bound")
	}
}
