package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/appsettings"
)

// The Settings sheet's pins: the desktop's draft model in the terminal's
// grammar — nothing applies until Save, a dirty draft gates Esc and
// Cancel behind the confirm, Reset stages the defaults, the page turns
// never lose an edit, the three stores (tuiprefs.json, appsettings.json,
// logsettings.json) land only when they changed, and the glyph set and
// the conflict preset follow the stored truth at once.

// settingsSheet opens the Settings sheet and answers its dialog and
// payload once the service's snapshot landed (the dialog opens from a
// worker's verdict). The glyph set is package state a saved preference
// flips: every sheet test restores it.
func settingsSheet(t *testing.T, app *App, b *Browser) (*Dialog, *settingsDlg) {
	t.Helper()
	t.Cleanup(func() { setGlyphSet(false) })
	b.promptSettings()
	m := waitModal(t, app, i18n.T("settings.title")) // the seated language's title
	return m, m.Data.(*settingsDlg)
}

// openSettingsPage is settingsSheet seated on one page (the sweep's
// per-page frames).
func openSettingsPage(t *testing.T, app *App, b *Browser, page int) *settingsDlg {
	t.Helper()
	_, st := settingsSheet(t, app, b)
	st.show(page)
	return st
}

// closeSheet takes down every modal — the sheet, and the discard confirm
// a dirty sheet opened under it.
func closeSheet(app *App) {
	for app.TopModal() != nil {
		app.PopModal()
	}
}

// fieldOf answers the page's field with the label.
func fieldOf(t *testing.T, st *settingsDlg, label string) *Field {
	t.Helper()
	for _, fd := range st.form.Fields {
		if fd.Label == label {
			return fd
		}
	}
	t.Fatalf("the %q page has no %q field: %s", st.pages[st.page].label, label, labelsOf(st.form.Fields))
	return nil
}

// saveByKeys walks the keys off the fields onto Reset, Cancel and Save
// and presses Enter — the ring a user rides.
func saveByKeys(t *testing.T, app *App, m *Dialog, st *settingsDlg) {
	t.Helper()
	st.owner.toast = "" // an earlier verdict still stands in the rig (no tick expires it)
	for st.form.FocusedField() != nil {
		app.handle(KeyEvent{Key: KeyTab})
	}
	for m.focusBtn != len(m.Buttons)-1 {
		app.handle(KeyEvent{Key: KeyTab})
	}
	app.handle(KeyEvent{Key: KeyEnter})
}

func prefsPath(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("S3B_CONFIG")
	if dir == "" {
		t.Fatal("the rig must point S3B_CONFIG at a scratch dir")
	}
	return filepath.Join(dir, "tuiprefs.json")
}

func TestSettingsSheetGrammar(t *testing.T) {
	app, b, svc, root := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	if lines := draw(t, app, b); FindText(lines, string(glFolder)+" docs") < 0 || FindText(lines, string(typeBadges["local"].Glyph)+" lab") < 0 {
		t.Fatalf("the seated listing must draw the Unicode glyphs before the switch:\n%s", strings.Join(lines, "\n"))
	}
	if got := svc.GetTUISettings(); got != appsettings.DefaultTUI() {
		t.Fatalf("a fresh install must open on the default preferences, got %+v", got)
	}
	if got := svc.GetTuning(); got != appsettings.Default() {
		t.Fatalf("a fresh install must open on the default tuning, got %+v", got)
	}

	// ── open: the keys on the first field, the draft clean ──────────────
	m, st := settingsSheet(t, app, b)
	if got := strings.Join(buttonLabels(m), ","); got != "Reset to defaults,Cancel,Save" {
		t.Fatalf("buttons = %s", got)
	}
	if m.focusBtn != -1 || st.form.FocusedField() == nil {
		t.Fatalf("the keys must start on the first field (focusBtn=%d)", m.focusBtn)
	}
	fd := st.form.FocusedField()
	if fd.Label != "Language" || fd.Kind != FieldChoice || st.keys[fd] != "lang" || fd.ChoiceText() != "Auto (locale)" || len(fd.Choices) != 16 {
		t.Fatalf("the first field is not the language row: %+v", fd)
	}
	// Tab: the glyph set is the page's second field.
	app.handle(KeyEvent{Key: KeyTab})
	if fd = st.form.FocusedField(); fd.Label != "Glyphs" || fd.Kind != FieldChoice || st.keys[fd] != "glyphs" || fd.ChoiceText() != "Auto (locale)" {
		t.Fatalf("the second field is not the glyph set: %+v", fd)
	}
	if len(st.pages) != 7 || st.page != 0 || st.pages[0].label != "Appearance" || st.pages[6].label != "Security" {
		t.Fatalf("pages = %+v (page %d)", st.pages, st.page)
	}
	lines := draw(t, app, b)
	for _, want := range []string{"Settings", " Appearance ", "File transfers", "Network", "Transfer engine", "Deleting", "Logging", "Security", "Alt or Ctrl + Left/Right", "Language", "Glyphs", "Auto (locale)", "S3B_TUI_ASCII"} {
		if FindText(lines, want) < 0 {
			t.Errorf("the sheet is missing %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if FindText(lines, "unsaved changes") >= 0 || st.dirty() {
		t.Fatalf("a freshly opened sheet is clean:\n%s", strings.Join(lines, "\n"))
	}

	// ── page turns: Alt/Ctrl + Left/Right, wrapping; a plain arrow is
	// the field's own ───────────────────────────────────────────────────
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if st.page != 1 || st.form.FocusedField() == nil || st.form.FocusedField().Label != "Conflict policy" {
		t.Fatalf("Alt+Right must turn to File transfers (page=%d, focus=%v)", st.page, st.form.FocusedField())
	}
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModCtrl})
	if st.page != 0 {
		t.Fatalf("Ctrl+Left must turn back (page=%d)", st.page)
	}
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	if st.page != len(st.pages)-1 {
		t.Fatalf("Alt+Left off the first page must wrap to the last (page=%d)", st.page)
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if st.page != 0 {
		t.Fatalf("Alt+Right off the last page must wrap to the first (page=%d)", st.page)
	}
	app.handle(KeyEvent{Key: KeyTab}) // Language → Glyphs
	app.handle(KeyEvent{Key: KeyRight})
	if st.page != 0 || st.form.FocusedField().ChoiceText() != "Unicode" {
		t.Fatalf("a plain Right is the choice's cycle, not a page turn (page=%d, %q)", st.page, st.form.FocusedField().ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyLeft}) // back to Auto — the draft is clean again

	// A click on a tab names its page.
	_, dy, _, _ := m.Rect()
	draw(t, app, b)
	x := cellIndexOf(t, app.Screen(), dy+1, "File transfers")
	if x < 0 {
		t.Fatalf("the File transfers tab is not on the frame:\n%s", strings.Join(draw(t, app, b), "\n"))
	}
	app.handle(MouseEvent{Type: MousePress, X: x, Y: dy + 1})
	if st.page != 1 {
		t.Fatalf("a click on the tab must open its page (page=%d)", st.page)
	}

	// ── a dirty draft: the marker, the page turns keep the edit, Esc and
	// Cancel gate behind the confirm ────────────────────────────────────
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt}) // back to Appearance
	app.handle(KeyEvent{Key: KeyTab})               // Language → Glyphs
	app.handle(KeyEvent{Key: KeyRight})             // Unicode
	app.handle(KeyEvent{Key: KeyRight})             // ASCII (7-bit)
	if !st.dirty() {
		t.Fatal("a cycled choice must dirty the draft")
	}
	if lines = draw(t, app, b); FindText(lines, string(glDot)+" unsaved changes") < 0 {
		t.Fatalf("the status line must mark the unsaved draft:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	app.handle(KeyEvent{Key: KeyTab}) // the page's first field is the language again
	if fd = st.form.FocusedField(); fd.ChoiceText() != "ASCII (7-bit)" {
		t.Fatalf("a page turn lost the edit: %q", fd.ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyEsc})
	c := waitModal(t, app, "Unsaved changes")
	if c.focusBtn != 0 || strings.Join(buttonLabels(c), ",") != "Cancel,Discard" {
		t.Fatalf("the unsaved-changes confirm must focus Cancel, got focus=%d buttons=%v", c.focusBtn, buttonLabels(c))
	}
	if lines = draw(t, app, b); FindText(lines, "Discard unsaved changes?") < 0 {
		t.Fatalf("the confirm must name the question:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyEnter}) // Cancel: the sheet stays
	if app.TopModal() != m || !st.dirty() {
		t.Fatalf("Cancel must keep the sheet and its draft (top=%v dirty=%v)", app.TopModal(), st.dirty())
	}
	app.handle(KeyEvent{Key: KeyEsc})
	waitModal(t, app, "Unsaved changes")
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter}) // Discard
	if app.TopModal() != nil {
		t.Fatalf("Discard must close the sheet (top=%v)", app.TopModal())
	}
	if got := svc.GetTUISettings(); got != appsettings.DefaultTUI() {
		t.Fatalf("a discarded draft must never reach the store, got %+v", got)
	}
	if _, err := os.Stat(prefsPath(t)); !os.IsNotExist(err) {
		t.Fatalf("a discarded draft must not write tuiprefs.json (stat err=%v)", err)
	}

	// ── Save: three pages, three stores, one worker road ────────────────
	m, st = settingsSheet(t, app, b)
	app.handle(KeyEvent{Key: KeyTab})   // Language → Glyphs
	app.handle(KeyEvent{Key: KeyRight}) // Unicode
	app.handle(KeyEvent{Key: KeyRight}) // ASCII (7-bit)
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd.ChoiceText() != "Ask before every transfer" {
		t.Fatalf("a fresh install asks before every transfer, got %q", fd.ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyRight}) // Overwrite
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	for _, want := range []struct {
		label, text string
	}{{"Listing timeout", "30 s"}, {"Compare timeout", "5 min"}, {"S3 retry attempts", "3"}} {
		if fd = fieldOf(t, st, want.label); fd.ChoiceText() != want.text {
			t.Errorf("%s shows %q, want the default %q", want.label, fd.ChoiceText(), want.text)
		}
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd.Label != "Multipart part size" || fd.ChoiceText() != "Auto" {
		t.Fatalf("the engine page starts on the part size: %+v", fd)
	}
	for range 3 {
		app.handle(KeyEvent{Key: KeyRight}) // Auto → 5 → 8 → 16 MiB
	}
	if fd.ChoiceText() != "16 MiB" {
		t.Fatalf("part size = %q, want 16 MiB", fd.ChoiceText())
	}
	// The Deleting page: the desktop's page in the terminal — of its three
	// switches the typed word is the one the Delete Window honors; the
	// other two are the face's own laws, said aloud as an info row. The
	// switch is the page's first field, so the keys land on it.
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if st.pages[st.page].label != "Deleting" || st.form.FocusedField() == nil || st.form.FocusedField().Label != `Require typing "delete"` {
		t.Fatalf("Alt+Right off the engine page must open Deleting on its switch (page=%s focus=%v)", st.pages[st.page].label, st.form.FocusedField())
	}
	if fd = st.form.FocusedField(); fd.Kind != FieldToggle || fd.On || st.keys[fd] != "delTyped" || fd.Hint == "" {
		t.Fatalf("the typed-delete switch rests off under its hint: %+v", fd)
	}
	if len(st.form.Fields) != 2 || st.form.Fields[1].Kind != FieldInfo || st.form.Fields[1].Label != "Delete window" || st.form.Fields[1].Text != "always used" {
		t.Fatalf("the Deleting page is the switch and the window's law: %s", labelsOf(st.form.Fields))
	}
	if lines = draw(t, app, b); FindText(lines, "always used") < 0 || FindText(lines, "every delete asks") < 0 || FindText(lines, `delete without prompting`) < 0 {
		t.Errorf("the Deleting page must carry the window's law whole:\n%s", strings.Join(lines, "\n"))
	}
	if FindText(lines, "50") < 0 {
		t.Errorf("the switch's hint must name the escalation threshold:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: ' '}) // Space: the word guards every confirmation
	if fd = st.form.FocusedField(); !fd.On || !st.dirty() {
		t.Fatal("Space on the typed-delete switch must stage it")
	}
	b.grid.Marks[2] = true // beta.bin: a mark must survive the glyph recompose
	saveByKeys(t, app, m, st)
	if m.focusBtn != 2 {
		t.Fatalf("saveByKeys must land on Save (focus=%d)", m.focusBtn)
	}
	if app.TopModal() != nil {
		t.Fatal("Save must close the sheet before the stores are written")
	}
	toast := waitToast(t, app, b, "Settings saved")
	if !b.toastOk {
		t.Fatalf("a saved sheet is a success toast: %q", toast)
	}
	want := appsettings.TUIPrefs{Conflict: appsettings.TUIConflictOverwrite, Glyphs: appsettings.TUIGlyphsASCII, DelTyped: true}
	if got := svc.GetTUISettings(); got != want {
		t.Fatalf("stored prefs = %+v, want %+v", got, want)
	}
	if b.prefs != want || b.conflictPreset() != "overwrite" {
		t.Fatalf("the face must read the stored truth at once: %+v preset=%q", b.prefs, b.conflictPreset())
	}
	if !glyphASCII || glyphEllipsis != "..." {
		t.Fatalf("the glyph set must follow the stored preference at once (ascii=%v ellipsis=%q)", glyphASCII, glyphEllipsis)
	}
	// … and it must reach the listing that already sits on the face: a row
	// bakes its glyphs in when it is composed, so the switch composes the
	// rail and the grid again (marks survive by key) — the TUI-20 frame
	// stayed half Unicode (the badge, the folder, the dash) under ASCII
	// borders until it did.
	lines = draw(t, app, b)
	assertPureASCII(t, "the frame after the ASCII switch", lines)
	for _, want := range []string{"> docs", "# lab", "-  20"} {
		if FindText(lines, want) < 0 {
			t.Errorf("the recomposed frame is missing %q", want)
		}
	}
	for _, stale := range []string{"▸", "—", "▣", "◈"} {
		if FindText(lines, stale) >= 0 {
			t.Errorf("the recomposed frame still carries %q:\n%s", stale, strings.Join(lines, "\n"))
		}
	}
	if !b.grid.Marks[2] || len(b.grid.Rows) != 4 || b.grid.Sel != 0 {
		t.Fatalf("the recompose must keep the listing's marks and selection: marks=%v rows=%d sel=%d", b.grid.Marks, len(b.grid.Rows), b.grid.Sel)
	}
	if !strings.HasPrefix(b.toast, "* Settings saved") {
		t.Fatalf("the standing toast must land in the new set too: %q", b.toast)
	}
	wantTun := appsettings.Default()
	wantTun.PartSizeMiB = 16
	if got := svc.GetTuning(); got != wantTun || appsettings.Load() != wantTun {
		t.Fatalf("stored tuning = %+v / %+v, want %+v", got, appsettings.Load(), wantTun)
	}
	if ls := svc.GetLogSettings(); ls.Mode != api.LogModeOff {
		t.Fatalf("an untouched log page must not write the log settings: %+v", ls)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("S3B_CONFIG"), "logsettings.json")); !os.IsNotExist(err) {
		t.Fatalf("an untouched log page must not write logsettings.json (stat err=%v)", err)
	}

	// The sheet reopens on the stored truth on every page, and a Save with
	// nothing changed writes nothing and says nothing.
	m, st = settingsSheet(t, app, b)
	app.handle(KeyEvent{Key: KeyTab}) // Language → Glyphs
	if fd = st.form.FocusedField(); fd.ChoiceText() != "ASCII (7-bit)" || st.dirty() {
		t.Fatalf("the sheet must reopen on the stored glyphs: %q dirty=%v", fd.ChoiceText(), st.dirty())
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd.ChoiceText() != "Overwrite" {
		t.Fatalf("the sheet must reopen on the stored conflict policy: %q", fd.ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd.ChoiceText() != "16 MiB" {
		t.Fatalf("the sheet must reopen on the stored part size: %q", fd.ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd.Kind != FieldToggle || !fd.On || st.dirty() {
		t.Fatalf("the sheet must reopen on the stored typed-delete switch: %+v dirty=%v", fd, st.dirty())
	}
	m.Buttons[2].Action() // Save on an unchanged draft
	if app.TopModal() != nil || b.toast != toast {
		t.Fatalf("an unchanged Save must close quietly (top=%v toast=%q)", app.TopModal(), b.toast)
	}

	// ── Reset stages the defaults; Save applies them, the glyph set
	// follows ────────────────────────────────────────────────────────────
	m, st = settingsSheet(t, app, b)
	app.handle(KeyEvent{Key: KeyTab})   // Language → Glyphs
	app.handle(KeyEvent{Key: KeyRight}) // Unicode → dirty
	app.handle(KeyEvent{Key: KeyTab})   // off the field: Reset to defaults
	if m.focusBtn != 0 {
		t.Fatalf("Tab off the last field must land on Reset (focus=%d)", m.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyEnter})
	if st.status != "defaults staged "+glDash+" Save applies them" || !st.note || st.busy {
		t.Fatalf("Reset must stage the defaults with a note: status=%q note=%v", st.status, st.note)
	}
	if fd = st.form.FocusedField(); fd == nil || fd.ChoiceText() != "Auto (locale)" || !st.dirty() {
		t.Fatalf("Reset must show the defaults as a dirty draft with the keys back on the page: %v dirty=%v", fd, st.dirty())
	}
	if m.focusBtn != -1 {
		t.Fatalf("Reset must seat the keys on the page's first field (button focus=%d)", m.focusBtn)
	}
	if lines = draw(t, app, b); FindText(lines, "defaults staged") < 0 || FindText(lines, "unsaved changes") >= 0 {
		t.Fatalf("the staged note replaces the unsaved marker:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd.ChoiceText() != "Ask before every transfer" {
		t.Fatalf("Reset must stage the defaults on every page: %q", fd.ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd.ChoiceText() != "Auto" {
		t.Fatalf("Reset must stage the default part size: %q", fd.ChoiceText())
	}
	saveByKeys(t, app, m, st)
	waitToast(t, app, b, "Settings saved")
	if got := svc.GetTUISettings(); got != appsettings.DefaultTUI() {
		t.Fatalf("Reset + Save must store the defaults, got %+v", got)
	}
	if got := svc.GetTuning(); got != appsettings.Default() {
		t.Fatalf("Reset + Save must store the default tuning, got %+v", got)
	}
	if glyphASCII || b.conflictPreset() != "" {
		t.Fatalf("under Auto the locale decides (the test env pins UTF-8): ascii=%v preset=%q", glyphASCII, b.conflictPreset())
	}

	// ── the conflict preset, read at gesture time ───────────────────────
	src := t.TempDir()
	p := filepath.Join(src, "alpha.txt")
	if err := os.WriteFile(p, []byte("REPLACED!"), 0o644); err != nil {
		t.Fatal(err)
	}
	occupant := filepath.Join(root, "alpha.txt")
	overwrite := func(policy string) {
		t.Helper()
		b.prefs.Conflict = policy
		b.upload(p)
		if app.TopModal() != nil {
			t.Fatalf("the %q preset must never open the question: %v", policy, app.TopModal())
		}
		x := waitXfer(t, app, b, len(b.xfer)-1)
		if x.Err != "" || !x.Done {
			t.Fatalf("the %q preset transfer verdict is wrong: %+v", policy, x)
		}
		waitRows(t, app, b, 4)
	}
	overwrite(appsettings.TUIConflictOverwrite)
	if data, _ := os.ReadFile(occupant); string(data) != "REPLACED!" {
		t.Fatalf("overwrite must replace the occupant, got %q", data)
	}
	if err := os.WriteFile(occupant, []byte("KEPT"), 0o644); err != nil {
		t.Fatal(err)
	}
	overwrite(appsettings.TUIConflictSkip)
	if data, _ := os.ReadFile(occupant); string(data) != "KEPT" {
		t.Fatalf("skip must keep the occupant, got %q", data)
	}
	// ask: the per-transfer question is back, Cancel its safe default.
	b.prefs.Conflict = ""
	b.upload(p)
	cm := waitModal(t, app, "1 file(s) already exist at the destination")
	if cm.focusBtn != 0 || strings.Join(buttonLabels(cm), ",") != "Cancel,Start" {
		t.Fatalf("ask must open the per-transfer question on Cancel: focus=%d %v", cm.focusBtn, buttonLabels(cm))
	}
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() != nil {
		t.Fatalf("Cancel must close the question (top=%v)", app.TopModal())
	}
	if data, _ := os.ReadFile(occupant); string(data) != "KEPT" {
		t.Fatalf("Cancel must keep the occupant, got %q", data)
	}
}

// TestBootSeatsStoredGlyphPrefs pins the boot law: a pinned glyph set
// outranks the locale (the seams are process-global — a second face can
// never boot beside a live one, so each leg boots on its own).
func TestBootSeatsStoredGlyphPrefs(t *testing.T) {
	for _, tc := range []struct {
		glyphs string
		ascii  bool
	}{{"", false}, {appsettings.TUIGlyphsUTF8, false}, {appsettings.TUIGlyphsASCII, true}} {
		t.Run("glyphs="+tc.glyphs, func(t *testing.T) {
			cfg := t.TempDir()
			testEnvAt(t, cfg) // S3B_TUI_UTF8=1: the locale says UTF-8 — only the preference can say ASCII
			if err := appsettings.SaveTUI(appsettings.TUIPrefs{Glyphs: tc.glyphs}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { setGlyphSet(false) })
			_, b, _ := bootBrowser(t, nil)
			if b.prefs.Glyphs != tc.glyphs || glyphASCII != tc.ascii {
				t.Fatalf("boot with glyphs=%q: prefs=%+v ascii=%v, want ascii=%v", tc.glyphs, b.prefs, glyphASCII, tc.ascii)
			}
		})
	}
}

// TestSettingsShowsStoredValues pins the tuning choices against a
// hand-edited appsettings.json: an off-step value is shown as itself
// (never snapped to a curated step, never hidden), and a curated value
// lands on its step.
func TestSettingsShowsStoredValues(t *testing.T) {
	off := appsettings.Tuning{ListingTimeoutMS: 45_000, CompareTimeoutMS: 300_000, RetryAttempts: 3, PartSizeMiB: 24, StallAfterMS: 120_000}
	app, b, svc, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	// A hand-edited appsettings.json under the running face: the sheet
	// reads the store when it opens, never a value cached at boot.
	if err := appsettings.Save(off); err != nil {
		t.Fatal(err)
	}
	if got := svc.GetTuning(); got != off {
		t.Fatalf("the service must read the hand-edited file: %+v", got)
	}
	_, st := settingsSheet(t, app, b)
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	fd := fieldOf(t, st, "Listing timeout")
	if fd.ChoiceText() != "45 s" || fd.Choice != len(fd.Choices)-1 || len(fd.Choices) != len(stepListing)+1 {
		t.Fatalf("the off-step listing timeout must show as itself: %q of %v", fd.ChoiceText(), fd.Choices)
	}
	if got := st.step(fd); got != 45_000 {
		t.Fatalf("the shown step folds back to %d, want 45000", got)
	}
	if fd = fieldOf(t, st, "Compare timeout"); fd.ChoiceText() != "5 min" || st.step(fd) != 300_000 {
		t.Fatalf("a curated value lands on its step: %q", fd.ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if fd = fieldOf(t, st, "Multipart part size"); fd.ChoiceText() != "24 MiB" || st.step(fd) != 24 {
		t.Fatalf("the off-step part size must show as itself: %q", fd.ChoiceText())
	}
	if fd = fieldOf(t, st, "Stall threshold"); fd.ChoiceText() != "2 min" || st.step(fd) != 120_000 {
		t.Fatalf("the off-step stall threshold must show as itself: %q", fd.ChoiceText())
	}
	// Saving the page untouched re-stores exactly what was stored.
	if d := st.fold(); d.tun != off {
		t.Fatalf("an untouched fold must equal the stored tuning: %+v", d.tun)
	}
	if st.dirty() {
		t.Fatal("an untouched sheet over a hand-edited file is clean")
	}
	for tc, want := range map[int]string{120_000: "2 min", 90_000: "90 s", 45_000: "45 s", 1_500: "2 s", 60_000: "1 min"} {
		if got := msLabel(tc); got != want {
			t.Errorf("msLabel(%d) = %q, want %q", tc, got, want)
		}
	}
}

// TestSettingsSecurityAndLogging pins the two live pages: Security's
// toggle needs the OS keyring (no keyring → the row snaps back with the
// reason; a failed flip names the failure and keeps the sheet), and the
// Logging page's folder row appears only under a custom folder, the
// tick-list fields fold into the draft, a custom mode without a folder
// is refused by the service with the sheet already closed (the desktop's
// own grammar), and the folder picker lists the folders beside the typed
// path.
func TestSettingsSecurityAndLogging(t *testing.T) {
	app, b, svc, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	m, st := settingsSheet(t, app, b)
	if st.sec.KeyringAvailable || st.sec.Enabled {
		t.Fatalf("S3B_NO_KEYRING=1 must report no keyring and a plaintext store: %+v", st.sec)
	}

	// Security: Space on the toggle flips it, the flip is refused without
	// a keyring, the row returns to the on-disk truth with the reason.
	for range 6 {
		app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	}
	if st.page != 6 || st.form.FocusedField() == nil || st.form.FocusedField().Label != "Secure storage (data at rest)" || st.form.FocusedField().Kind != FieldToggle {
		t.Fatalf("the Security page starts on the toggle (page=%d focus=%v)", st.page, st.form.FocusedField())
	}
	app.handle(key(' '))
	fd := st.form.FocusedField()
	if fd.On || st.status != "OS keyring unavailable "+glDash+" secure storage needs it" || st.note || st.busy {
		t.Fatalf("no keyring, no flip: on=%v status=%q note=%v busy=%v", fd.On, st.status, st.note, st.busy)
	}
	if lines := draw(t, app, b); FindText(lines, "OS keyring unavailable") < 0 || FindText(lines, "unsaved changes") >= 0 {
		t.Fatalf("the Security page must carry the reason and no draft marker:\n%s", strings.Join(lines, "\n"))
	}
	if f := fieldOf(t, st, "Secret store"); f.Kind != FieldInfo || f.Text != "OS keyring unavailable" {
		t.Errorf("Secret store = %+v, want the honest backend line", f)
	}
	// The workspace rows name the live seats (the service's own answer).
	for label, want := range map[string]string{"Editor workspace": st.sec.EditorDir, "Transfer spool": st.sec.SpoolDir} {
		if f := fieldOf(t, st, label); f.Kind != FieldInfo || f.Text != want || want == "" {
			t.Errorf("%s = %q, want %q", label, f.Text, want)
		}
	}
	// Info rows are stops on the walk; Space on one is inert.
	app.handle(KeyEvent{Key: KeyDown})
	if fd = st.form.FocusedField(); fd.Label != "Secret store" {
		t.Fatalf("Down must walk to the Secret store row: %q", fd.Label)
	}
	app.handle(key(' '))
	if st.form.FocusedField() != fd {
		t.Fatal("Space on an Info row must not walk")
	}

	// A failed flip: the service says no (no keyring under the switch),
	// the failure is the status line, the sheet stays, the toggle the
	// on-disk truth.
	st.sec.KeyringAvailable = true // the row's gate believes a keyring is there
	app.handle(KeyEvent{Key: KeyUp})
	app.handle(key(' '))
	if !st.busy || st.status != "Applying"+glyphEllipsis || !st.note {
		t.Fatalf("a flip is a live round-trip with a progress note: busy=%v status=%q note=%v", st.busy, st.status, st.note)
	}
	app.handle(key(' ')) // busy: a second flip never dials
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if !st.busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if st.busy || st.status == "" || st.note || app.TopModal() != m {
		t.Fatalf("a failed flip must name the failure and keep the sheet: busy=%v status=%q note=%v top=%v", st.busy, st.status, st.note, app.TopModal())
	}
	if !strings.Contains(st.status, "secure storage requires an OS keyring") {
		t.Fatalf("the status must carry the service's reason: %q", st.status)
	}
	if fd = fieldOf(t, st, "Secure storage (data at rest)"); fd.On {
		t.Fatal("a failed flip must leave the toggle on the on-disk truth")
	}
	if st.sec.KeyringAvailable || st.sec.Enabled {
		t.Fatalf("the page must re-sync the service's truth after a failed flip: %+v", st.sec)
	}
	if lines := draw(t, app, b); FindText(lines, "secure storage requires an OS keyring") < 0 {
		t.Fatalf("the failure must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	if sec := svc.GetSecureStorage(); sec.Enabled || sec.KeyringAvailable {
		t.Fatalf("nothing may have changed on disk: %+v", sec)
	}

	// Logging: the keys land on a visible row when the page turns (the
	// Security page's focused Info row is hidden work here), the folder
	// row appears only under a custom folder.
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	if fd = st.form.FocusedField(); fd == nil || fd.Label != "Save logs to file" || fd.ChoiceText() != "Off" {
		t.Fatalf("the Logging page must seat the keys on its first row: %v", fd)
	}
	dir := fieldOf(t, st, "Log folder")
	if !dir.Hidden {
		t.Fatal("the log folder row is hidden under Off")
	}
	h := m.Height
	app.handle(KeyEvent{Key: KeyRight}) // App settings folder
	if fd.ChoiceText() != "App settings folder" || !dir.Hidden || m.Height != h {
		t.Fatalf("the default folder names no row: %q hidden=%v h=%d", fd.ChoiceText(), dir.Hidden, m.Height)
	}
	app.handle(KeyEvent{Key: KeyRight}) // Choose folder…
	if fd.ChoiceText() != "Choose folder"+glyphEllipsis || dir.Hidden || m.Height != h+2 {
		t.Fatalf("a custom folder must show the folder row (with its hint) and grow the sheet: %q hidden=%v h=%d want %d", fd.ChoiceText(), dir.Hidden, m.Height, h+2)
	}
	if lines := draw(t, app, b); FindText(lines, "Log folder") < 0 {
		t.Fatalf("the folder row must paint:\n%s", strings.Join(lines, "\n"))
	}
	// Tab walks over the now-visible folder row to the levels.
	app.handle(KeyEvent{Key: KeyTab})
	if fd = st.form.FocusedField(); fd != dir {
		t.Fatalf("Tab must reach the folder row: %q", fd.Label)
	}
	app.handle(KeyEvent{Key: KeyTab})
	levels := fieldOf(t, st, "Log file: levels")
	if st.form.FocusedField() != levels {
		t.Fatalf("Tab must reach the levels row: %q", st.form.FocusedField().Label)
	}
	// The tick list: Down opens, Space ticks (the list stays open), Enter
	// closes with the ticks kept.
	app.handle(KeyEvent{Key: KeyDown})
	if !levels.drop || len(levels.shown) != len(logLevels) || levels.Picked != nil || levels.summary() != "All" {
		t.Fatalf("Down must open the levels list: drop=%v shown=%d picked=%v %q", levels.drop, len(levels.shown), levels.Picked, levels.summary())
	}
	app.handle(key(' ')) // tick info
	if len(levels.Picked) != 1 || levels.Picked[0] != api.LogInfo || !levels.drop {
		t.Fatalf("Space must tick and keep the list open: %v", levels.Picked)
	}
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(key(' ')) // tick warn
	app.handle(KeyEvent{Key: KeyEnter})
	if levels.drop || len(levels.Picked) != 2 || levels.summary() != "info, warn" {
		t.Fatalf("Enter must close with the ticks kept: drop=%v %q", levels.drop, levels.summary())
	}
	d := st.fold()
	if d.logMode != api.LogModeCustom || d.logDir != "" || len(d.levels) != 2 || d.scopes != nil || d.sources != nil {
		t.Fatalf("fold = %+v", d)
	}
	// A custom folder without a folder is refused by the service — the
	// sheet is closed and the failure is a toast, the desktop's grammar;
	// the stores hold.
	saveByKeys(t, app, m, st)
	got := waitToast(t, app, b, "choose a folder for the log file first")
	if b.toastOk {
		t.Fatalf("a refused save is a failure toast: %q", got)
	}
	if ls := svc.GetLogSettings(); ls.Mode != api.LogModeOff {
		t.Fatalf("a refused log save must leave the store as it was: %+v", ls)
	}

	// The folder picker: Down on the folder combo dials for the folders
	// beside the typed path and lists them; a picked folder joins the
	// typed path.
	custom := t.TempDir()
	if err := os.MkdirAll(filepath.Join(custom, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, st = settingsSheet(t, app, b)
	st.show(5)
	fd = st.form.FocusedField()
	app.handle(KeyEvent{Key: KeyRight})
	app.handle(KeyEvent{Key: KeyRight}) // Choose folder…: the row shows
	dir = fieldOf(t, st, "Log folder")
	if dir.Hidden || st.form.FocusedField() != fd {
		t.Fatalf("the folder row must be visible with the keys still on the mode: hidden=%v focus=%v", dir.Hidden, st.form.FocusedField())
	}
	dir.SetValue(custom)
	app.handle(KeyEvent{Key: KeyTab}) // the folder row
	app.handle(KeyEvent{Key: KeyDown})
	if !dir.drop || !strings.Contains(strings.Join(dir.Choices, ","), "logs") || len(dir.shown) < 2 {
		t.Fatalf("the folder picker must list the folders beside the path: drop=%v %v", dir.drop, dir.Choices)
	}
	app.handle(KeyEvent{Key: KeyDown}) // ".." → logs
	app.handle(KeyEvent{Key: KeyEnter})
	want := filepath.Join(custom, "logs") + string(filepath.Separator)
	if dir.Value() != want {
		t.Fatalf("a picked folder joins the typed path: %q, want %q", dir.Value(), want)
	}
	if d = st.fold(); d.logDir != want {
		t.Fatalf("the picked folder must fold into the draft: %q", d.logDir)
	}
	saveByKeys(t, app, m, st)
	waitToast(t, app, b, "Settings saved")
	ls := svc.GetLogSettings()
	if ls.Mode != api.LogModeCustom || filepath.Clean(ls.Dir) != filepath.Join(custom, "logs") || len(ls.Levels) != 0 {
		t.Fatalf("stored log settings = %+v", ls)
	}
}

// TestSettingsHintsWrapWhole pins the sheet's nothing-cut law at the
// battery's own 100x24: the desktop's longest label is whole on its row,
// and every hint on every page wraps inside the sheet — each wrapped row
// on the frame, no label of the sheet ending in the truncation marker.
// The law is the sheet's own words: a VALUE cell shows a window of a long
// value (a path the environment hands the face — the desktop's text input
// shows a window too), so the value column is outside it.
func TestSettingsHintsWrapWhole(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	app.screen.Resize(100, 24)
	app.resizeRoot()
	for page := range 7 {
		m, st := settingsSheet(t, app, b)
		st.show(page)
		lines := draw(t, app, b)
		_, dy, _, dh := m.Rect()
		sheet := lines[dy : dy+dh]
		if FindText(sheet, "Secure storage (data at rest)") < 0 && page == 6 {
			t.Errorf("the Security page must carry the desktop's whole label:\n%s", strings.Join(sheet, "\n"))
		}
		for _, fd := range st.form.Fields {
			if fd.Hidden || fd.Hint == "" {
				continue
			}
			for _, hl := range st.form.hintLines(fd) {
				if FindText(sheet, hl) < 0 {
					t.Errorf("%s: the hint row %q must be on the sheet whole:\n%s", st.pages[page].label, hl, strings.Join(sheet, "\n"))
				}
			}
		}
		vx := st.form.last[0] // the value column's screen x (the labels sit left of it)
		if vx <= 0 {
			t.Fatalf("%s: the form did not lay out its value column", st.pages[page].label)
		}
		for _, l := range sheet {
			if ellipsisCol(l) >= 0 && ellipsisCol(l) < vx {
				t.Errorf("%s: nothing of the sheet's own words may be cut, got %q", st.pages[page].label, l)
			}
		}
		closeSheet(app)
	}
}

// ellipsisCol answers the cell column of a frame line's truncation
// marker, -1 when the line carries none (a frame line's runes are its
// cells — PlainLines skips the zero-width ones).
func ellipsisCol(line string) int {
	for i, r := range line {
		if string(r) == glyphEllipsis {
			return i
		}
	}
	return -1
}

// TestSettingsInfoValueWindow pins the value side of that law: an info
// row carrying a path longer than its cell shows the cell's window with
// the truncation marker — never a wrapped or a clipped row — and the
// label beside it whole.
func TestSettingsInfoValueWindow(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	app.screen.Resize(100, 24)
	app.resizeRoot()
	_, st := settingsSheet(t, app, b)
	st.show(6)
	lines := draw(t, app, b)
	vx, vw := st.form.last[0], st.form.last[1]
	var fd *Field
	for _, f := range st.form.Fields {
		if f.Label == "Editor workspace" {
			fd = f
		}
	}
	if fd == nil || fd.Kind != FieldInfo || fd.Text == "" {
		t.Fatalf("the Security page must carry the Editor workspace info row: %+v", st.form.Fields)
	}
	row := -1
	for i, l := range lines {
		if strings.Contains(l, "Editor workspace") {
			row = i
		}
	}
	if row < 0 {
		t.Fatalf("the Editor workspace row must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	cells := []rune(lines[row])
	if c := ellipsisCol(lines[row]); c >= 0 && c < vx {
		t.Fatalf("the label must be whole left of the value column:\n%s", lines[row])
	}
	got := string(cells[min(vx+1, len(cells)):])
	if want := truncateFits(fd.Text, vw-2); !strings.HasPrefix(got, want) {
		t.Fatalf("the info value must be its cell's window: got %q, want %q", got, want)
	}
	// A path the environment made longer than the cell shows the marker;
	// a short one shows whole. Both are the law, so the pin follows the
	// cell: the window is exactly truncateFits' answer either way.
	if StringWidth(fd.Text) > vw-2 && !strings.Contains(got, glyphEllipsis) {
		t.Fatalf("a value longer than its cell must carry the truncation marker: %q", got)
	}
}

// TestBootSeatsStoredLanguage pins the boot's resolve order: the
// S3B_TUI_LANG override first, then the stored choice, then the locale —
// an unshipped override and an unshipped stored choice are ignored, and a
// session that says nothing answers the environment (English when the
// environment is silent too). The language is process state: every leg
// restores the ambient one.
func TestBootSeatsStoredLanguage(t *testing.T) {
	prev := i18n.Lang()
	t.Cleanup(func() { i18n.SetLang(prev) })
	for _, tc := range []struct {
		name, override, stored, locale, want string
	}{
		{"the override first", "sv", "de", "fi_FI.UTF-8", "sv"},
		{"the stored choice over the locale", "", "de", "fi_FI.UTF-8", "de"},
		{"auto follows the locale", "", "", "fi_FI.UTF-8", "fi"},
		{"an unshipped override is ignored", "xx", "de", "fi_FI.UTF-8", "de"},
		{"an unshipped stored choice follows the locale", "", "xx", "fi_FI.UTF-8", "fi"},
		{"nothing said is the environment's", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := t.TempDir()
			testEnvAt(t, cfg)
			for _, k := range []string{"S3B_TUI_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
				t.Setenv(k, "")
			}
			t.Setenv("S3B_TUI_LANG", tc.override)
			t.Setenv("LANG", tc.locale)
			if err := appsettings.SaveTUI(appsettings.TUIPrefs{Lang: tc.stored}); err != nil {
				t.Fatal(err)
			}
			_, b, _ := bootBrowser(t, nil)
			want := tc.want
			if want == "" {
				if want = i18n.Detect(); want == "" {
					want = "en"
				}
			}
			if i18n.Lang() != want {
				t.Fatalf("boot with override=%q stored=%q locale=%q: Lang() = %q, want %q", tc.override, tc.stored, tc.locale, i18n.Lang(), want)
			}
			if b.prefs.Lang != tc.stored {
				t.Fatalf("the face must carry the stored choice as stored: %+v", b.prefs)
			}
		})
	}
}

// TestSettingsLanguageSwitch pins the Language row: a staged choice
// applies nothing, Save switches the WHOLE face at once — the rail, the
// listing, the toast itself — and stores the choice, the next sheet shows
// it, and the way back is the same road. The boot override stands over
// the whole test: S3B_TUI_LANG decides the boot, never a saved choice
// (a Save that changed nothing visible would be the surprise).
func TestSettingsLanguageSwitch(t *testing.T) {
	prev := i18n.Lang()
	t.Cleanup(func() { i18n.SetLang(prev) })
	app, b, svc, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	t.Setenv("S3B_TUI_LANG", "sv") // after the boot: the override must not hold the row back
	labels, codes := langChoices()
	if codes[2] != "fi" {
		t.Fatalf("the third choice must be Finnish (the desktop's order): %v", codes)
	}
	m, st := settingsSheet(t, app, b)
	fd := st.form.FocusedField() // the Language row
	if fd.ChoiceText() != labels[0] {
		t.Fatalf("the Language row must open on Auto (nothing stored): %q", fd.ChoiceText())
	}
	for range 2 {
		app.handle(KeyEvent{Key: KeyRight}) // Auto → English → Suomi
	}
	if fd.ChoiceText() != labels[2] || !st.dirty() {
		t.Fatalf("the staged language = %q, want %q under a dirty draft", fd.ChoiceText(), labels[2])
	}
	if i18n.Lang() != "en" {
		t.Fatalf("nothing applies before Save: Lang() = %q", i18n.Lang())
	}
	saveByKeys(t, app, m, st)
	if app.TopModal() != nil {
		t.Fatal("Save must close the sheet before the stores are written")
	}
	if toast := waitToast(t, app, b, "Asetukset tallennettu"); !b.toastOk {
		t.Fatalf("the toast itself must answer the switch: %q ok=%v", toast, b.toastOk)
	}
	if i18n.Lang() != "fi" || b.prefs.Lang != "fi" || svc.GetTUISettings().Lang != "fi" {
		t.Fatalf("the face, the browser and the store must all say fi: lang=%q prefs=%+v store=%+v", i18n.Lang(), b.prefs, svc.GetTUISettings())
	}
	var onDisk appsettings.TUIPrefs
	if raw, err := os.ReadFile(prefsPath(t)); err != nil || json.Unmarshal(raw, &onDisk) != nil || onDisk.Lang != "fi" {
		t.Fatalf("tuiprefs.json must carry the choice: %v %s", err, raw)
	}
	lines := draw(t, app, b)
	for _, want := range []string{"Tietolähteet", "Objektit", "Nimi", "Koko", "Muokattu", string(glFolder) + " docs"} {
		if FindText(lines, want) < 0 {
			t.Errorf("the Finnish frame is missing %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	for _, stale := range []string{"Sources", "Objects", "Modified", "Settings saved"} {
		if FindText(lines, stale) >= 0 {
			t.Errorf("no English word may survive the switch (%q):\n%s", stale, strings.Join(lines, "\n"))
		}
	}
	// the next sheet shows the stored truth, and the way back is the same road
	m, st = settingsSheet(t, app, b)
	if fd = st.form.FocusedField(); fd.ChoiceText() != labels[2] {
		t.Fatalf("the reopened sheet must show the stored choice: %q", fd.ChoiceText())
	}
	app.handle(KeyEvent{Key: KeyLeft}) // Suomi → English
	saveByKeys(t, app, m, st)
	waitToast(t, app, b, "Settings saved")
	if i18n.Lang() != "en" || svc.GetTUISettings().Lang != "en" {
		t.Fatalf("the way back must land English everywhere: lang=%q store=%+v", i18n.Lang(), svc.GetTUISettings())
	}
}
