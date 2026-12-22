// tuiprefs.go: the terminal face's preference bindings — the knobs the
// desktop keeps in its WebView's localStorage (language, the conflict
// preset, the glyph set) persisted for a face that has no such store
// (tuiprefs.json, see pkg/core/appsettings). The desktop never calls
// these; the TUI reads them at boot and writes them from its Settings.
package api

import (
	"fmt"

	"github.com/MikkoP88/s3-bucket-browser/pkg/core/appsettings"
)

// GetTUISettings returns the terminal face's persisted preferences,
// normalized (a torn or hand-edited file never seats a surprise).
func (a *App) GetTUISettings() appsettings.TUIPrefs { return appsettings.LoadTUI() }

// SetTUISettings persists the preferences and returns the stored truth.
func (a *App) SetTUISettings(p appsettings.TUIPrefs) (appsettings.TUIPrefs, error) {
	if err := appsettings.SaveTUI(p); err != nil {
		return appsettings.LoadTUI(), err
	}
	stored := appsettings.LoadTUI()
	conflict := stored.ConflictPolicy()
	if conflict == "" {
		conflict = appsettings.TUIConflictAsk
	}
	lang := stored.Lang
	if lang == "" {
		lang = "auto"
	}
	glyphs := stored.Glyphs
	if glyphs == "" {
		glyphs = "auto"
	}
	typed := "off"
	if stored.DelTyped {
		typed = "on"
	}
	a.emitLog(LogInfo, "settings", fmt.Sprintf("terminal preferences saved: language %s · conflict policy %s · glyphs %s · typed delete %s", lang, conflict, glyphs, typed))
	return stored, nil
}
