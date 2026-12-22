package appsettings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTUILoadDefaultsWhenFileMissing(t *testing.T) {
	isolate(t)
	got := LoadTUI()
	if got != DefaultTUI() {
		t.Fatalf("LoadTUI() = %+v, want defaults %+v", got, DefaultTUI())
	}
	if got.ConflictPolicy() != "" {
		t.Fatalf("a fresh install must ask: ConflictPolicy() = %q", got.ConflictPolicy())
	}
	if ascii, forced := got.GlyphsMode(); ascii || forced {
		t.Fatalf("a fresh install must let the locale decide: ascii=%v forced=%v", ascii, forced)
	}
}

func TestTUISaveLoadRoundTrip(t *testing.T) {
	isolate(t)
	want := TUIPrefs{Lang: "fi", Conflict: TUIConflictRename, Glyphs: TUIGlyphsASCII, DelTyped: true}
	if err := SaveTUI(want); err != nil {
		t.Fatal(err)
	}
	got := LoadTUI()
	if got != want {
		t.Fatalf("LoadTUI() = %+v, want %+v", got, want)
	}
	if got.ConflictPolicy() != TUIConflictRename {
		t.Fatalf("ConflictPolicy() = %q, want rename", got.ConflictPolicy())
	}
	if ascii, forced := got.GlyphsMode(); !ascii || !forced {
		t.Fatalf("GlyphsMode() = %v, %v; want ascii forced", ascii, forced)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("S3B_CONFIG"), "tuiprefs.json")); err != nil {
		t.Fatalf("the preference file must exist after SaveTUI: %v", err)
	}
}

func TestTUITornFileFallsBackToDefaults(t *testing.T) {
	dir := isolate(t)
	if err := os.WriteFile(filepath.Join(dir, "tuiprefs.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadTUI(); got != DefaultTUI() {
		t.Fatalf("torn file: LoadTUI() = %+v, want defaults", got)
	}
}

func TestTUINormalizeVetsEveryField(t *testing.T) {
	cases := []struct {
		in, want TUIPrefs
	}{
		// "ask" is stored as the default (empty) — one spelling per meaning
		{TUIPrefs{Conflict: "ask"}, TUIPrefs{}},
		// the known presets survive, trimmed and lower-cased
		{TUIPrefs{Conflict: " Overwrite ", Glyphs: "ASCII", Lang: " FI "}, TUIPrefs{Conflict: "overwrite", Glyphs: "ascii", Lang: "fi"}},
		// an unknown value is the default, never a surprise
		{TUIPrefs{Conflict: "replace-all", Glyphs: "unicode!"}, TUIPrefs{}},
		// a nonsense language code is dropped to detection
		{TUIPrefs{Lang: "this-is-not-a-language-code"}, TUIPrefs{}},
	}
	for _, c := range cases {
		if got := normalizeTui(c.in); got != c.want {
			t.Errorf("normalizeTui(%+v) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestTUIConflictPolicyAnswersOnlyRealPresets(t *testing.T) {
	for _, p := range []string{TUIConflictOverwrite, TUIConflictSkip, TUIConflictRename} {
		if got := (TUIPrefs{Conflict: p}).ConflictPolicy(); got != p {
			t.Errorf("ConflictPolicy(%q) = %q, want the preset itself", p, got)
		}
	}
	for _, p := range []string{"", "ask", "overwrite ", "OVERWRITE"} {
		if got := (TUIPrefs{Conflict: p}).ConflictPolicy(); got != "" {
			t.Errorf("ConflictPolicy(%q) = %q, want ask (the raw value never reaches a transfer)", p, got)
		}
	}
}
