// tuiprefs.go: the terminal face's own persisted preferences (tuiprefs.json
// in the config dir). The desktop keeps its knobs in the WebView's
// localStorage; a terminal has no such store, so the TUI's preferences
// live beside appsettings.json under the same laws — read per call (tests
// with isolated config dirs see changes at once), normalized on load and
// on save so a hand-edited file can never seat an unknown value.
package appsettings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/pkg/core/atomicfile"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// TUIPrefs is the terminal face's persisted preference set.
//
//	Lang      "" = detect from the locale, else a language code the TUI
//	          ships (en, fi, sv, de, fr, es, pt, it, nl, pl, ru, tr, zh,
//	          ja, ko)
//	Conflict "" or "ask" = the per-transfer question (the desktop default);
//	          overwrite / skip / rename = the silent preset every transfer
//	          takes instead of the question (never a pre-check either)
//	Glyphs   "" = auto (the locale decides), "utf8" = the Unicode set,
//	          "ascii" = the 7-bit set
//	DelTyped false = the Delete Window demands its typed word only where
//	          the count escalated or the verb names it (the desktop's L2
//	          law); true = the desktop's "Require typing delete" setting —
//	          every delete confirmation types the word
type TUIPrefs struct {
	Lang     string `json:"lang,omitempty"`
	Conflict string `json:"conflict,omitempty"`
	Glyphs   string `json:"glyphs,omitempty"`
	DelTyped bool   `json:"delTyped,omitempty"`
}

// The values Conflict and Glyphs may take ("" and the ask/auto defaults
// included); anything else normalizes to the default.
const (
	TUIConflictAsk       = "ask"
	TUIConflictOverwrite = "overwrite"
	TUIConflictSkip      = "skip"
	TUIConflictRename    = "rename"
	TUIGlyphsUTF8        = "utf8"
	TUIGlyphsASCII       = "ascii"
)

// DefaultTUI is the preference set a fresh install runs with.
func DefaultTUI() TUIPrefs { return TUIPrefs{} }

// ConflictPolicy answers the silent preset a transfer takes ("" = ask —
// the per-transfer question runs).
func (p TUIPrefs) ConflictPolicy() string {
	switch p.Conflict {
	case TUIConflictOverwrite, TUIConflictSkip, TUIConflictRename:
		return p.Conflict
	}
	return ""
}

// GlyphsASCII reports whether the preference pins the 7-bit glyph set;
// forced false when the preference pins UTF-8. The second return is
// false when the locale decides (the caller's own detection).
func (p TUIPrefs) GlyphsMode() (ascii, forced bool) {
	switch p.Glyphs {
	case TUIGlyphsASCII:
		return true, true
	case TUIGlyphsUTF8:
		return false, true
	}
	return false, false
}

// normalizeTui trims, lower-cases and vets every field against its
// vocabulary; an unknown value is the default (never a surprise).
func normalizeTui(p TUIPrefs) TUIPrefs {
	p.Lang = strings.ToLower(strings.TrimSpace(p.Lang))
	if len(p.Lang) > 16 {
		p.Lang = ""
	}
	p.Conflict = strings.ToLower(strings.TrimSpace(p.Conflict))
	p.Glyphs = strings.ToLower(strings.TrimSpace(p.Glyphs))
	switch p.Conflict {
	case "", TUIConflictAsk:
		p.Conflict = ""
	case TUIConflictOverwrite, TUIConflictSkip, TUIConflictRename:
	default:
		p.Conflict = ""
	}
	switch p.Glyphs {
	case "", TUIGlyphsUTF8, TUIGlyphsASCII:
	default:
		p.Glyphs = ""
	}
	return p
}

func tuiPath() (string, error) {
	dir, err := profile.DefaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tuiprefs.json"), nil
}

// LoadTUI reads the preferences; the defaults when the file is missing or
// unreadable — a torn file must never change a face's behavior silently.
func LoadTUI() TUIPrefs {
	p, err := tuiPath()
	if err != nil {
		return DefaultTUI()
	}
	var prefs TUIPrefs
	b, err := os.ReadFile(p)
	if err != nil || json.Unmarshal(b, &prefs) != nil {
		return DefaultTUI()
	}
	return normalizeTui(prefs)
}

// SaveTUI persists the preferences (0600, like appsettings.json),
// normalized.
func SaveTUI(p TUIPrefs) error {
	path, err := tuiPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(normalizeTui(p), "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(path, b, 0o600)
}
