// keyring.go stores profile secrets in the OS keyring (Windows Credential
// Manager / macOS Keychain / Linux SecretService) instead of the profiles
// JSON (M5). When no keyring is available — headless boxes,
// test sandboxes, S3B_NO_KEYRING=1 — secrets transparently stay in the
// 0600 config file like before.
package profile

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

const keyringService = "s3b"

var (
	keyringOnce   sync.Once
	keyringUsable bool
)

// The probe bound. The keyring is an OPTIONAL integration: a host
// without one gets the plaintext store with its notice, and an
// encrypted store gets the honest ErrSecureNeedsKeyring. What it must
// never do is hold the boot: the Linux Secret Service answers through
// D-Bus calls with no timeout of their own — a locked collection waits
// for a prompt, and on a headless box nobody can see it. The probe
// therefore runs under a bound; a verdict that does not land in time
// is "no keyring". The default leaves a human time to answer a real
// prompt on a desktop; operators of headless fleets tighten it with
// S3B_KEYRING_PROBE_MS (or skip the keyring outright with
// S3B_NO_KEYRING=1).
const (
	keyringProbeDefault = 20 * time.Second
	keyringProbeEnv     = "S3B_KEYRING_PROBE_MS"
	keyringNoticeAfter  = 2 * time.Second
)

// keyringProbeTimeout answers the probe bound: S3B_KEYRING_PROBE_MS
// when it names a positive number of milliseconds, else the default.
func keyringProbeTimeout() time.Duration {
	v := os.Getenv(keyringProbeEnv)
	if v == "" {
		return keyringProbeDefault
	}
	ms, err := strconv.Atoi(v)
	if err != nil || ms <= 0 {
		return keyringProbeDefault
	}
	return time.Duration(ms) * time.Millisecond
}

// probeKeyring stores and deletes a throwaway entry — the verdict is
// whether both the OS keyring answered and the write landed.
func probeKeyring() bool {
	const probe = "s3b-keyring-probe"
	if err := keyring.Set(keyringService, probe, "x"); err != nil {
		return false
	}
	_ = keyring.Delete(keyringService, probe)
	return true
}

// keyringAvailable probes the OS keyring once and caches the verdict.
// S3B_NO_KEYRING=1 skips the keyring entirely (checked live so tests
// can toggle it). The probe runs on its own goroutine under the bound:
// a slow or silent keyring costs the bound, never the boot; a late
// answer never flips the verdict (the store has already been read on
// the strength of it).
func keyringAvailable() bool {
	if os.Getenv("S3B_NO_KEYRING") == "1" {
		return false
	}
	keyringOnce.Do(func() {
		bound := keyringProbeTimeout()
		done := make(chan bool, 1)
		go func() { done <- probeKeyring() }()
		notice := time.NewTimer(keyringNoticeAfter)
		defer notice.Stop()
		deadline := time.NewTimer(bound)
		defer deadline.Stop()
		for {
			select {
			case ok := <-done:
				keyringUsable = ok
				return
			case <-notice.C:
				// Invisible in the GUI; on a terminal it names the wait and
				// the switch — never a silent hang.
				fmt.Fprintln(os.Stderr, "s3b: waiting for the OS keyring to answer ("+keyringProbeEnv+" bounds the wait, S3B_NO_KEYRING=1 skips it)")
			case <-deadline.C:
				fmt.Fprintln(os.Stderr, "s3b: the OS keyring did not answer in time — continuing without it")
				keyringUsable = false
				return
			}
		}
	})
	return keyringUsable
}

// secretAccount is the keyring account name for a profile's secret kind
// ("secret" or "token").
func secretAccount(name, kind string) string {
	return "profiles/" + name + "/" + kind
}

// sourceSecretAccount is the keyring account for a source's secret kinds
// ("password", "s3secret", "s3token") — keyed by source ID so the entries
// live and die with the source, independent of any profile.
func sourceSecretAccount(id, kind string) string {
	return "sources/" + id + "/" + kind
}

// keyringPutAccount stores a secret under a full account name; an empty
// value deletes the entry.
func keyringPutAccount(account, value string) error {
	if value == "" {
		return keyring.Delete(keyringService, account)
	}
	return keyring.Set(keyringService, account, value)
}

// keyringPut stores a secret; an empty value deletes the entry.
func keyringPut(name, kind, value string) error {
	return keyringPutAccount(secretAccount(name, kind), value)
}

// keyringGet reads a secret; empty string when absent.
func keyringGet(name, kind string) (string, error) {
	v, err := keyring.Get(keyringService, secretAccount(name, kind))
	if errors.Is(err, keyring.ErrNotFound) {
		return "", nil
	}
	return v, err
}

// keyringDeleteAll removes both keyring entries of a profile.
func keyringDeleteAll(name string) {
	if !keyringAvailable() {
		// S3B_NO_KEYRING stores never wrote keyring entries — a delete
		// here would instead remove a GLOBAL same-named slot owned by a
		// DIFFERENT config dir (profile slots are keyed by name only)
		return
	}
	_ = keyring.Delete(keyringService, secretAccount(name, "secret"))
	_ = keyring.Delete(keyringService, secretAccount(name, "token"))
}

// sourceKeyringDeleteAll removes every keyring entry of a source.
func sourceKeyringDeleteAll(id string) {
	if !keyringAvailable() {
		// see keyringDeleteAll: no keyring, no entries to remove
		return
	}
	for _, kind := range []string{"password", "s3secret", "s3token"} {
		_ = keyring.Delete(keyringService, sourceSecretAccount(id, kind))
	}
}

// migrateSecretsToKeyring moves every plaintext secret in the store into
// the OS keyring (when available), blanking the JSON fields. Returns how
// many profiles were migrated; 0 when the keyring is unavailable.
func (s *Store) migrateSecretsToKeyring() int {
	if !keyringAvailable() {
		return 0
	}
	moved := 0
	for i := range s.Profiles {
		p := &s.Profiles[i]
		if p.SecretKey == "" && p.SessionToken == "" {
			continue
		}
		if err := keyringPut(p.Name, "secret", p.SecretKey); err != nil {
			continue
		}
		if p.SessionToken != "" {
			if err := keyringPut(p.Name, "token", p.SessionToken); err != nil {
				continue
			}
		}
		p.SecretKey = ""
		p.SessionToken = ""
		p.SecretInKeyring = true
		moved++
	}
	moved += s.migrateSourceSecretsToKeyring()
	return moved
}

// migrateSourceSecretsToKeyring moves source secrets (sftp/ftp password,
// embedded S3 credentials) into source-scoped keyring accounts.
func (s *Store) migrateSourceSecretsToKeyring() int {
	moved := 0
	for i := range s.Sources {
		src := &s.Sources[i]
		if src.ID == "" {
			continue // no stable account name until persisted with an ID
		}
		if src.Password != "" {
			if err := keyringPutAccount(sourceSecretAccount(src.ID, "password"), src.Password); err == nil {
				src.Password = ""
				src.PassInKeyring = true
				moved++
			}
		}
		if src.S3 == nil || (src.S3.SecretKey == "" && src.S3.SessionToken == "") {
			continue
		}
		ok := true
		if src.S3.SecretKey != "" {
			ok = keyringPutAccount(sourceSecretAccount(src.ID, "s3secret"), src.S3.SecretKey) == nil
		}
		if ok && src.S3.SessionToken != "" {
			ok = keyringPutAccount(sourceSecretAccount(src.ID, "s3token"), src.S3.SessionToken) == nil
		}
		if ok {
			src.S3.SecretKey = ""
			src.S3.SessionToken = ""
			src.S3.SecretInKeyring = true
			moved++
		}
	}
	return moved
}

// hydrateSecretsFromKeyring restores secrets for profiles flagged as
// keyring-stored (called right after loading the store).
func (s *Store) hydrateSecretsFromKeyring() {
	if !keyringAvailable() {
		return
	}
	for i := range s.Profiles {
		p := &s.Profiles[i]
		if !p.SecretInKeyring || p.SecretKey != "" {
			continue
		}
		if v, err := keyringGet(p.Name, "secret"); err == nil {
			p.SecretKey = v
		}
		if v, err := keyringGet(p.Name, "token"); err == nil {
			p.SessionToken = v
		}
	}
	for i := range s.Sources {
		src := &s.Sources[i]
		if src.PassInKeyring && src.Password == "" {
			if v, err := keyring.Get(keyringService, sourceSecretAccount(src.ID, "password")); err == nil {
				src.Password = v
			}
		}
		if src.S3 == nil || !src.S3.SecretInKeyring || src.S3.SecretKey != "" {
			continue
		}
		if v, err := keyring.Get(keyringService, sourceSecretAccount(src.ID, "s3secret")); err == nil {
			src.S3.SecretKey = v
		}
		if v, err := keyring.Get(keyringService, sourceSecretAccount(src.ID, "s3token")); err == nil {
			src.S3.SessionToken = v
		}
	}
}
