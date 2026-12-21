package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/MikkoP88/s3-bucket-browser/internal/provenance"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/appsettings"
)

// The license gate's store, pinned: a fresh install requires acceptance,
// the record carries the face that accepted (the terminal face is its own
// spelling — never folded into the desktop's), an unknown face is the
// desktop's, and the record only covers the exact license name+version it
// was given for (a bump re-runs the phase).

func TestLicenseGateFreshInstallRequiresAcceptance(t *testing.T) {
	newTestApp(t)
	st := New("test").GetLicenseState()
	if !st.Required || st.Accepted {
		t.Fatalf("fresh install: Required=%v Accepted=%v, want true/false", st.Required, st.Accepted)
	}
	if st.Product != provenance.Product || st.Holder != provenance.HolderFull || st.License != provenance.LicenseName {
		t.Fatalf("gate identity = %+v, want the compiled-in provenance", st)
	}
}

func TestAcceptLicenseRecordsTheFace(t *testing.T) {
	for _, tc := range []struct{ given, want string }{
		{"tui", "tui"}, {"gui", "gui"}, {"cli", "cli"},
		{"", "gui"}, {"web", "gui"}, {"TUI", "gui"}, // unknown spellings never mint a face
	} {
		app := newTestApp(t)
		st, err := app.AcceptLicense(tc.given)
		if err != nil {
			t.Fatalf("AcceptLicense(%q): %v", tc.given, err)
		}
		if st.Required || !st.Accepted {
			t.Errorf("AcceptLicense(%q): Required=%v Accepted=%v, want false/true", tc.given, st.Required, st.Accepted)
		}
		if st.Face != tc.want {
			t.Errorf("AcceptLicense(%q).Face = %q, want %q", tc.given, st.Face, tc.want)
		}
		rec := appsettings.LoadLicense()
		if !rec.Covers(provenance.LicenseName, provenance.LicenseVersion) {
			t.Errorf("AcceptLicense(%q): the stored record does not cover %s %s", tc.given, provenance.LicenseName, provenance.LicenseVersion)
		}
		if rec.Face != tc.want || rec.AcceptedAt == "" || rec.AcceptedBy == "" {
			t.Errorf("AcceptLicense(%q): stored record = %+v, want the face, the time and the account", tc.given, rec)
		}
	}
}

func TestLicenseRecordCoversOnlyItsOwnVersion(t *testing.T) {
	isolatedLicense(t)
	if err := appsettings.SaveLicense(appsettings.LicenseAcceptance{Accepted: true, License: provenance.LicenseName, Version: "0.0.0"}); err != nil {
		t.Fatal(err)
	}
	if st := New("test").GetLicenseState(); !st.Required {
		t.Fatalf("a record for another license version unlocked the gate: %+v", st)
	}
}

func TestAcceptLicenseFailureKeepsTheGateShut(t *testing.T) {
	app := newTestApp(t)
	// A directory sitting where license.json belongs makes the atomic
	// rename fail — the gate must stay shut and say so, never unlock on a
	// write that did not land.
	if err := os.MkdirAll(filepath.Join(os.Getenv("S3B_CONFIG"), "license.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := app.AcceptLicense("tui")
	if err == nil {
		t.Fatalf("AcceptLicense succeeded against a blocked path: %+v", st)
	}
	if !st.Required {
		t.Fatalf("a failed write unlocked the gate: %+v", st)
	}
}

func isolatedLicense(t *testing.T) {
	t.Helper()
	t.Setenv("S3B_CONFIG", t.TempDir())
}
