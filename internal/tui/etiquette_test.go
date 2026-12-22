package tui

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// Terminal-etiquette pins: the face must behave in a bare CLI
// environment — a C/POSIX locale (ASCII glyphs), a terminal that is
// too small to lay out, a slow link (repaint cap), a terminal whose
// mouse tracking steals selection (S3B_TUI_MOUSE=0), a supervisor's
// signal (exit code 128+signo). Every pin drives the real routing
// chain; frames are read off the grid or out of a bytes.Buffer — never
// the test host's stdout.

func assertPureASCII(t *testing.T, what string, lines []string) {
	t.Helper()
	for i, l := range lines {
		for _, r := range l {
			if r >= 0x80 {
				t.Errorf("%s: line %d carries non-ASCII %q in ASCII mode: %q", what, i, r, l)
			}
		}
	}
}

// useGlyphSet switches the glyph set for the test and restores the
// default (UTF-8) set afterwards — the set is package state.
func useGlyphSet(t *testing.T, ascii bool) {
	t.Helper()
	setGlyphSet(ascii)
	t.Cleanup(func() { setGlyphSet(false) })
}

// screenToBuffer redirects the screen's writer into a buffer the test
// reads (Flush would otherwise reach the host's stdout) and answers it.
func screenToBuffer(app *App) *bytes.Buffer {
	var buf bytes.Buffer
	app.screen.out = bufio.NewWriter(&buf)
	return &buf
}

// TestGlyphSetRoundTrip pins both glyph tables: the ASCII set is pure
// ASCII with the expected single-cell forms, the UTF-8 set restores
// the exact design glyphs, and the badge table carries every engine
// type in both.
func TestGlyphSetRoundTrip(t *testing.T) {
	defer setGlyphSet(false)

	setGlyphSet(true)
	if !glyphASCII {
		t.Fatal("glyphASCII must report the ASCII set")
	}
	for name, r := range map[string]rune{
		"glTopLeft": glTopLeft, "glTopRight": glTopRight, "glBotLeft": glBotLeft, "glBotRight": glBotRight,
		"glHoriz": glHoriz, "glVert": glVert, "glCheck": glCheck, "glCross": glCross, "glDot": glDot,
		"glFolder": glFolder, "glMark": glMark,
	} {
		if r >= 0x80 || r < 0x20 {
			t.Errorf("ASCII set: %s = %q is not a printable ASCII rune", name, r)
		}
	}
	for name, s := range map[string]string{
		"glEllipsis": glyphEllipsis, "glSep": glSep, "glDash": glDash, "glCrumb": glCrumb,
		"glUp": glUp, "glDown": glDown, "glSwap": glSwap, "glTimes": glTimes,
	} {
		if s == "" {
			t.Errorf("ASCII set: %s is empty", name)
		}
		for _, r := range s {
			if r >= 0x80 || r < 0x20 {
				t.Errorf("ASCII set: %s = %q carries non-ASCII %q", name, s, r)
			}
		}
		if StringWidth(s) > 3 {
			t.Errorf("ASCII set: %s = %q is wider than the 3 cells an ellipsis may take", name, s)
		}
	}
	if n := len(progressRamp); n != 8 {
		t.Fatalf("ASCII progress ramp has %d steps, want 8", n)
	}
	for i, r := range progressRamp {
		if r >= 0x80 {
			t.Errorf("ASCII ramp step %d = %q is non-ASCII", i, r)
		}
	}
	for _, typ := range []string{"s3", "local", "sftp", "ftp", "webdav"} {
		bd, ok := typeBadges[typ]
		if !ok {
			t.Errorf("ASCII set: no badge for source type %q", typ)
			continue
		}
		if bd.Glyph >= 0x80 {
			t.Errorf("ASCII badge for %s = %q is non-ASCII", typ, bd.Glyph)
		}
	}

	setGlyphSet(false)
	if glyphASCII {
		t.Fatal("glyphASCII must report the UTF-8 set")
	}
	want := map[rune]rune{
		glTopLeft: '╭', glTopRight: '╮', glBotLeft: '╰', glBotRight: '╯',
		glHoriz: '─', glVert: '│', glCheck: '✓', glCross: '✗', glDot: '•',
		glFolder: '▸', glMark: '✓',
	}
	for got, exp := range want {
		if got != exp {
			t.Errorf("UTF-8 set: got %q, want %q", got, exp)
		}
	}
	if glyphEllipsis != "…" || glSep != "·" || glDash != "—" || glCrumb != "›" || glUp != "↑" || glDown != "↓" || glSwap != "↔" || glTimes != "×" {
		t.Errorf("UTF-8 set: string glyphs did not restore: %q %q %q %q %q %q %q %q", glyphEllipsis, glSep, glDash, glCrumb, glUp, glDown, glSwap, glTimes)
	}
	if len(progressRamp) != 8 || progressRamp[0] != '▏' || progressRamp[7] != '█' {
		t.Errorf("UTF-8 ramp did not restore: %q", string(progressRamp[:]))
	}
	for _, typ := range []string{"s3", "local", "sftp", "ftp", "webdav"} {
		if _, ok := typeBadges[typ]; !ok {
			t.Errorf("UTF-8 set: no badge for source type %q", typ)
		}
	}
}

// TestAsciiSafeMapsServicePunctuation pins the frame's boundary law: a
// service string's own punctuation (the em dash, the ellipsis, the arrow
// in a task label) lands in the seated glyph set — the ASCII set stays
// pure ASCII, UTF-8 is the identity.
func TestAsciiSafeMapsServicePunctuation(t *testing.T) {
	const svc = "1 unsaved session source(s) exist — save them first (Save profile file as…) → done • ✓ ✗ × › ↑ ↓ ↔ ‹ ·"
	useGlyphSet(t, false)
	if got := asciiSafe(svc); got != svc {
		t.Fatalf("UTF-8 must be the identity, got %q", got)
	}
	useGlyphSet(t, true)
	got := asciiSafe(svc)
	assertPureASCII(t, "service string", []string{got})
	if want := "1 unsaved session source(s) exist - save them first (Save profile file as...) -> done * * x x > ^ v <> < |"; got != want {
		t.Fatalf("ASCII mapping = %q, want %q", got, want)
	}
}

// TestAsciiWantedLocaleTable pins the locale rule: the first set of
// LC_ALL, LC_CTYPE, LANG decides — no UTF-8/UTF8 in its name means the
// ASCII glyph set; nothing set means UTF-8 (the modern default); the
// S3B_TUI_ASCII / S3B_TUI_UTF8 switches override the locale.
func TestAsciiWantedLocaleTable(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"nothing set", nil, false},
		{"LANG=C", map[string]string{"LANG": "C"}, true},
		{"LANG=POSIX", map[string]string{"LANG": "POSIX"}, true},
		{"LANG=en_US.ISO-8859-1", map[string]string{"LANG": "en_US.ISO-8859-1"}, true},
		{"LANG=en_US.UTF-8", map[string]string{"LANG": "en_US.UTF-8"}, false},
		{"LANG=C.utf8 (lowercase)", map[string]string{"LANG": "C.utf8"}, false},
		{"LC_ALL=C beats LANG=UTF-8", map[string]string{"LC_ALL": "C", "LANG": "en_US.UTF-8"}, true},
		{"LC_ALL=UTF-8 beats LANG=C", map[string]string{"LC_ALL": "en_US.UTF-8", "LANG": "C"}, false},
		{"LC_CTYPE=C beats LANG=UTF-8", map[string]string{"LC_CTYPE": "C", "LANG": "en_US.UTF-8"}, true},
		{"empty LC_ALL skipped", map[string]string{"LC_ALL": "", "LC_CTYPE": "", "LANG": "C"}, true},
		{"S3B_TUI_ASCII=1 forces ASCII", map[string]string{"S3B_TUI_ASCII": "1", "LANG": "en_US.UTF-8"}, true},
		{"S3B_TUI_UTF8=1 forces UTF-8", map[string]string{"S3B_TUI_UTF8": "1", "LC_ALL": "C"}, false},
		{"S3B_TUI_ASCII wins over S3B_TUI_UTF8", map[string]string{"S3B_TUI_ASCII": "1", "S3B_TUI_UTF8": "1"}, true},
		{"S3B_TUI_ASCII=0 is not a switch", map[string]string{"S3B_TUI_ASCII": "0", "LANG": "C"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// An empty value is what an unset variable looks like to the rule.
			for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG", "S3B_TUI_ASCII", "S3B_TUI_UTF8"} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if got := asciiWanted(); got != tc.want {
				t.Errorf("asciiWanted() with %v = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

// TestASCIIFramesArePureASCII draws the face in every chrome state —
// listing, loading, filter, command bar, help, properties, prompts,
// delete confirmation, transfers with a progress bar, toast, a wide
// breadcrumb — under the ASCII glyph set and reads every cell: no
// rune above 0x7F may reach a C/POSIX terminal.
func TestASCIIFramesArePureASCII(t *testing.T) {
	// The real boot path: S3B_TUI_ASCII=1 → NewApp seats the ASCII set.
	t.Setenv("S3B_TUI_ASCII", "1")
	app, b, _, root := newLocalBrowser(t)
	if !glyphASCII {
		t.Fatal("S3B_TUI_ASCII=1 must seat the ASCII glyph set at boot")
	}
	waitRows(t, app, b, 4)
	screenToBuffer(app) // the "about copied" state writes OSC 52: never to the test host's stdout

	// A long name exercises the "..." truncation marker in the grid.
	long := strings.Repeat("long-name-", 8) + ".txt"
	if err := os.WriteFile(filepath.Join(root, long), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.reload()
	waitRows(t, app, b, 5)

	states := []struct {
		name  string
		enter func()
		leave func()
		want  string // a text that must be on the frame (the state is real)
	}{
		{"listing", func() {}, func() {}, "alpha.txt"},
		{"loading", func() { b.loading = true }, func() { b.loading = false }, "Loading"},
		{"filter bar", func() {
			app.handle(key('/'))
			typeKeys(t, app, "alp")
		}, func() { app.handle(KeyEvent{Key: KeyEsc}) }, "alp"},
		{"filter applied", func() {
			b.setFilter("alp")
		}, func() { b.setFilter("") }, "alpha"},
		{"command bar", func() {
			app.handle(key(':'))
			typeKeys(t, app, "cd s3://bucket/prefix")
		}, func() { app.handle(KeyEvent{Key: KeyEsc}); b.cmdOpen = false }, "s3://bucket/prefix"},
		{"toast", func() { b.flash(fmt.Sprintf("copied %d %s v pastes into a folder", 3, glDash), true) }, func() { b.toast = "" }, "copied"},
		{"path crumb", func() { b.prefix = "/deep/nested/dir" }, func() { b.prefix = "/" }, "lab:///deep/nested/dir"},
		{"transfers", func() {
			b.xferOn = true
			b.xfer = []*xferRow{
				{Label: glUp + " " + long, Sent: 50, Totl: 100},
				{Label: glDown + " done.bin", Done: true},
				{Label: glUp + " fail.bin", Err: "boom"},
			}
		}, func() { b.xferOn = false; b.xfer = nil }, "File transfers"},
		{"help", func() { app.handle(KeyEvent{Key: KeyF1}) }, func() { app.PopModal() }, "Move the keys"},
		{"help, last fold", func() { app.handle(KeyEvent{Key: KeyF1}); app.handle(KeyEvent{Key: KeyEnd}) }, func() { app.PopModal() }, "Quit"},
		{"help, commands page", func() {
			app.handle(KeyEvent{Key: KeyF1})
			app.handle(KeyEvent{Key: KeyRight, Mod: ModCtrl})
		}, func() { app.PopModal() }, ":mkdir"},
		{"tasks panel", func() {
			b.taskOn = true
			b.tasks = []api.TaskInfo{{ID: "j1", Kind: "upload", Label: glUp + " " + long, Status: api.JobRunning, DoneUnits: 3, TotalUnits: 9,
				Phase: api.PhaseTransfer, Current: "x.bin", Speed: 2048, ElapsedMs: 1500}}
		}, func() { b.taskOn = false; b.tasks = nil }, "Running tasks"},
		{"event log drawer", func() {
			b.logOn = true
			b.logs = []api.LogLine{{Time: time.Now(), Level: api.LogError, Scope: "transfer", Source: "lab", Message: "the wire refused the request"}}
		}, func() { b.logOn = false; b.logs = nil }, "Event log"},
		{"context menu", func() { app.handle(key('m')) }, func() { app.CloseMenu() }, "Rename"},
		{"conflict dialog", func() {
			b.promptConflicts([]api.ConflictInfo{{Key: long, DecisionKey: "/" + long, SrcSize: 9, SrcTime: "2026-12-21T00:00:00Z",
				DstSize: 12, DstTime: "2026-12-20T00:00:00Z"}}, func(string, map[string]string) {})
		}, func() { app.PopModal() }, "already exist at the destination"},
		{"classic conflict", func() { b.promptConflict("upload", "the destination", func(string) {}) }, func() { app.PopModal() }, "pre-checked"},
		{"exit guard", func() { b.confirmExit("2 transfer(s) are running") }, func() { app.PopModal() }, "Exit anyway?"},
		{"read-only refusal", func() {
			b.flash(fmt.Sprintf("%s is read-only %s %s refused", "lab", glDash, "upload"), false)
		}, func() { b.toast = "" }, "read-only"},
		{"properties", func() {
			walkTo(t, app, b, "beta.bin") // a file: the full property table
			app.handle(KeyEvent{Key: KeyEnter, Mod: ModAlt})
		}, func() { app.PopModal() }, "4096 bytes"},
		{"rename prompt", func() { app.handle(KeyEvent{Key: KeyF2}) }, func() { app.PopModal() }, "Rename"},
		{"new folder prompt", func() { app.handle(KeyEvent{Key: KeyF7}) }, func() { app.PopModal() }, "folder"},
		// The delete dialog outlives its frame: the count lands off-loop,
		// so the rig rides it to the landed facts before walking away
		// (a worker left in flight would read a glyph set a later test
		// swaps).
		{"delete confirm", func() { app.handle(KeyEvent{Key: KeyDelete}) }, func() {}, "Counting"},
		{"delete counted", func() { waitReady(t, app) }, func() { app.PopModal() }, "1 object(s)"},
		// The setup phase and the windows the desktop's Help menu owns.
		{"license gate", func() { b.pushLicenseGate(gateState(true)) }, func() { app.PopModal() }, "I accept"},
		{"license gate busy", func() {
			b.pushLicenseGate(gateState(true))
			app.TopModal().Data.(*gateAsk).busy = true
		}, func() { app.PopModal() }, "Recording the acceptance"},
		{"license gate refused", func() {
			b.pushLicenseGate(gateState(true))
			app.TopModal().Data.(*gateAsk).err = "Could not record the acceptance: " + glDash + " the store is read-only"
		}, func() { app.PopModal() }, "read-only"},
		{"license declined", func() { b.pushLicenseDeclined() }, func() { app.PopModal() }, "next launch"},
		{"about window", func() { b.promptAbout(0) }, func() { app.PopModal(); pumpEvents(t, app) }, "Publisher"},
		{"license page", func() { b.promptAbout(1) }, func() { app.PopModal(); pumpEvents(t, app) }, "Licensed under"},
		{"third-party page", func() { b.promptAbout(2) }, func() { app.PopModal(); pumpEvents(t, app) }, "Third-party components"},
		{"about copied", func() {
			b.promptAbout(1)
			app.TopModal().Data.(*aboutAsk).copy(b)
		}, func() { app.PopModal(); pumpEvents(t, app) }, "Copied:"},
		{"clear all confirm", func() { b.promptClearAll() }, func() { app.PopModal() }, "freshly opened"},
		{"source editor s3", func() { b.editSource(profile.Source{Type: profile.TypeS3, Color: sourceColors[0].Hex}, false) }, func() { app.PopModal() }, "Endpoint URL"},
		{"source editor remote", func() {
			b.editSource(profile.Source{Type: profile.TypeSFTP, Host: strings.Repeat("long-host-", 5), Color: sourceColors[0].Hex}, false)
		}, func() { app.PopModal() }, "Start directory"},
		{"source editor local", func() {
			b.editSource(profile.Source{Type: profile.TypeLocal, LocalRoot: root, Color: sourceColors[0].Hex}, false)
		}, func() { app.PopModal() }, "Folder"},
		{"source editor type drop", func() {
			b.editSource(profile.Source{Type: profile.TypeS3, Color: sourceColors[0].Hex}, false)
			ed := app.TopModal().Data.(*sourceEdit)
			ed.form.Focus(ed.fType)
			ed.form.ShowDrop(ed.fType)
		}, func() { app.PopModal() }, "SFTP"},
		{"source editor refused", func() {
			b.editSource(profile.Source{Type: profile.TypeS3, Color: sourceColors[0].Hex}, false)
			app.TopModal().Data.(*sourceEdit).setStatus("Bucket is required "+glDash+" an S3 data source is one bucket", false, false)
		}, func() { app.PopModal() }, "Bucket is required"},
		{"remove source confirm", func() { b.promptRemoveSource() }, func() { app.PopModal() }, "Remove"},
		{"profile new", func() { b.promptProfileNew() }, func() { app.PopModal() }, "Repeat password"},
		{"profile open", func() { b.promptProfileOpen() }, func() { app.PopModal() }, "Password"},
		{"profile save as", func() { b.promptProfileSaveAs() }, func() { app.PopModal() }, "New password"},
		{"profile refused", func() {
			b.promptProfileNew()
			app.TopModal().Data.(*formAsk).setStatus("Passwords do not match "+glDash+" try again", false)
		}, func() { app.PopModal() }, "do not match"},
		{"profile busy", func() {
			b.promptProfileSaveAs()
			app.TopModal().Data.(*formAsk).start("Saving" + glyphEllipsis)
		}, func() { app.PopModal() }, "Saving"},
		// The settings sheet: every page, a refused flip, the unsaved
		// marker, a staged reset, the discard confirm.
		{"settings appearance", func() { openSettingsPage(t, app, b, 0) }, func() { closeSheet(app) }, "Glyphs"},
		{"settings transfers", func() { openSettingsPage(t, app, b, 1) }, func() { closeSheet(app) }, "Conflict policy"},
		{"settings network", func() { openSettingsPage(t, app, b, 2) }, func() { closeSheet(app) }, "Compare timeout"},
		{"settings engine", func() { openSettingsPage(t, app, b, 3) }, func() { closeSheet(app) }, "Multipart part size"},
		{"settings deleting", func() { openSettingsPage(t, app, b, 4) }, func() { closeSheet(app) }, "Require typing"},
		{"settings logging", func() { openSettingsPage(t, app, b, 5) }, func() { closeSheet(app) }, "Save logs to file"},
		{"settings logging custom", func() {
			st := openSettingsPage(t, app, b, 5)
			fieldOf(t, st, "Save logs to file").Choice = 2 // custom: the folder row and its picker hint
			st.show(5)
		}, func() { closeSheet(app) }, "lists the folders"},
		{"settings security", func() { openSettingsPage(t, app, b, 6) }, func() { closeSheet(app) }, "Secure storage"},
		{"settings security refused", func() {
			st := openSettingsPage(t, app, b, 6)
			fieldOf(t, st, "Secure storage (data at rest)").Changed(fieldOf(t, st, "Secure storage (data at rest)"))
		}, func() { closeSheet(app) }, "OS keyring unavailable"},
		{"settings unsaved", func() {
			st := openSettingsPage(t, app, b, 0)
			fieldOf(t, st, "Glyphs").Choice = 2
			st.show(0)
		}, func() { closeSheet(app) }, "unsaved changes"},
		{"settings reset staged", func() {
			openSettingsPage(t, app, b, 0).reset()
		}, func() { closeSheet(app) }, "defaults staged"},
		{"settings confirm discard", func() {
			st := openSettingsPage(t, app, b, 0)
			fieldOf(t, st, "Glyphs").Choice = 2
			st.close()
			waitModal(t, app, "Unsaved changes")
		}, func() { closeSheet(app) }, "Discard unsaved changes?"},
		// A service string carries its own punctuation (the em dash, the
		// ellipsis, the arrow): the frame maps it onto the seated set.
		{"service message toast", func() {
			b.flash("1 unsaved session source(s) exist — save them first (Save profile file as…) or close the session", false)
		}, func() { b.toast = "" }, "save them first"},
		{"service message log", func() {
			b.logOn = true
			b.logs = []api.LogLine{{Time: time.Now(), Level: api.LogWarn, Scope: "delete", Source: "lab",
				Message: "deleted 1 of 2 object(s) — s3://lab → s3://lab/backup…"}}
		}, func() { b.logOn = false; b.logs = nil }, "deleted 1 of 2"},
		{"error toast", func() { b.flash(string(glCross)+" "+strings.Repeat("the wire refused the request; ", 4), false) }, func() { b.toast = "" }, "the wire"},
	}
	for _, st := range states {
		st.enter()
		lines := draw(t, app, b)
		assertPureASCII(t, st.name, lines)
		if FindText(lines, st.want) < 0 {
			t.Errorf("%s: frame does not carry %q:\n%s", st.name, st.want, strings.Join(lines, "\n"))
		}
		st.leave()
	}
	// The source rail and status line ride every frame above; assert
	// them once explicitly so a future glyph has a named home.
	lines := draw(t, app, b)
	assertPureASCII(t, "source rail + status", lines)
	if FindText(lines, "lab") < 0 {
		t.Errorf("source rail missing the seeded source:\n%s", strings.Join(lines, "\n"))
	}
	if FindText(lines, "f1 help") < 0 {
		t.Errorf("status hints missing:\n%s", strings.Join(lines, "\n"))
	}
	if FindText(lines, "...") < 0 {
		t.Errorf("the long name should be truncated with the ASCII marker \"...\":\n%s", strings.Join(lines, "\n"))
	}
}

// TestTruncateFitsGlyphSets pins the width-aware truncation in both
// glyph sets: the result never exceeds max cells and, when truncated,
// ends in the set's marker.
func TestTruncateFitsGlyphSets(t *testing.T) {
	for _, ascii := range []bool{true, false} {
		useGlyphSet(t, ascii)
		marker := glyphEllipsis
		for _, tc := range []struct {
			s   string
			max int
		}{
			{"alpha.txt", 20}, {"alpha.txt", 9}, {"alpha.txt", 8}, {"alpha.txt", 3}, {"alpha.txt", 2}, {"alpha.txt", 1},
			{"documentation/readme.md", 14}, {"日本語ファイル.txt", 7}, {"a", 1}, {"", 5},
		} {
			got := truncateFits(tc.s, tc.max)
			if w := StringWidth(got); w > tc.max {
				t.Errorf("ascii=%v truncateFits(%q, %d) = %q is %d cells wide", ascii, tc.s, tc.max, got, w)
			}
			if StringWidth(tc.s) <= tc.max && got != tc.s {
				t.Errorf("ascii=%v truncateFits(%q, %d) = %q: a fitting string was changed", ascii, tc.s, tc.max, got)
			}
			if StringWidth(tc.s) > tc.max && tc.max >= StringWidth(marker) && !strings.HasSuffix(got, marker) {
				t.Errorf("ascii=%v truncateFits(%q, %d) = %q: truncated without the marker %q", ascii, tc.s, tc.max, got, marker)
			}
			for _, r := range got {
				if ascii && r >= 0x80 && !strings.ContainsRune(tc.s, r) {
					t.Errorf("ascii=%v truncateFits(%q, %d) = %q: a non-ASCII glyph was introduced", ascii, tc.s, tc.max, got)
				}
			}
		}
	}
}

// TestTinyTerminalDrawsSizeMessage pins the floor of the layout: below
// 40x8 nothing of the chrome is laid out — only the size message (and
// no menu or modal is painted over it), and no draw path panics at any
// size down to 1x1. At exactly 40x8 the face lays out again.
func TestTinyTerminalDrawsSizeMessage(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	msg, hint := "terminal too small", fmt.Sprintf("need at least %dx%d", minCols, minRows)
	clip := func(s string, w int) string {
		var sb strings.Builder
		for _, r := range s {
			if StringWidth(sb.String())+StringWidth(string(r)) > w {
				break
			}
			sb.WriteRune(r)
		}
		return sb.String()
	}
	for _, sz := range [][2]int{{20, 5}, {1, 1}, {39, 24}, {100, 7}, {40, 7}, {39, 8}, {minCols, minRows - 1}} {
		w, h := sz[0], sz[1]
		app.screen.Resize(w, h)
		app.resizeRoot()
		app.handle(KeyEvent{Key: KeyF1}) // a modal over a tiny screen must neither draw over nor panic
		if !b.TooSmall() {
			t.Fatalf("%dx%d: TooSmall must report true", w, h)
		}
		lines := draw(t, app, b)
		if lines[0] != clip(msg, w) {
			t.Errorf("%dx%d: line 0 = %q, want %q", w, h, lines[0], clip(msg, w))
		}
		if h < 2 {
			if len(lines) > 1 && lines[1] != "" {
				t.Errorf("%dx%d: line 1 = %q, want empty", w, h, lines[1])
			}
		} else if lines[1] != clip(hint, w) {
			t.Errorf("%dx%d: line 1 = %q, want %q", w, h, lines[1], clip(hint, w))
		}
		for i := 2; i < len(lines); i++ {
			if lines[i] != "" {
				t.Errorf("%dx%d: line %d = %q — nothing but the message may be painted", w, h, i, lines[i])
			}
		}
		app.PopModal()
	}
	app.screen.Resize(minCols, minRows)
	app.resizeRoot()
	lines := draw(t, app, b)
	if b.TooSmall() || FindText(lines, "terminal too small") >= 0 {
		t.Errorf("%dx%d must lay out the face:\n%s", minCols, minRows, strings.Join(lines, "\n"))
	}
	if FindText(lines, " s3b ") < 0 {
		t.Errorf("%dx%d must draw the header:\n%s", minCols, minRows, strings.Join(lines, "\n"))
	}
}

// TestRepaintCap pins the slow-link law: at most one flush per
// flushInterval unless the loop was idle. A burst of redraw requests
// paints one frame at once and coalesces the rest onto the timer — one
// more frame when it fires — never a frame per event.
func TestRepaintCap(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	screenToBuffer(app)

	app.dirty = true
	app.redraw() // idle loop: paints at once
	if got := app.screen.frame; got != 1 {
		t.Fatalf("first redraw from idle painted %d frames, want 1", got)
	}
	if app.dirty {
		t.Fatal("paint must clear the dirty flag")
	}

	// The burst: 1000 requests inside the interval — no frame, one
	// pending timer.
	for range 1000 {
		app.dirty = true
		app.redraw()
	}
	if app.screen.frame != 1 {
		t.Fatalf("burst painted %d frames, want 1 (the cap coalesces)", app.screen.frame)
	}
	if !app.dirty {
		t.Fatal("the burst must leave the screen dirty for the timer's paint")
	}
	if !app.flushPending {
		t.Fatal("the burst must arm the flush timer")
	}
	select {
	case <-app.flushTimer.C:
	case <-time.After(2 * time.Second):
		t.Fatal("the flush timer never fired")
	}
	app.flushPending = false
	if app.dirty {
		app.paint() // the loop's timer branch
	}
	if got := app.screen.frame; got != 2 {
		t.Fatalf("after the timer's paint the frame count is %d, want 2", got)
	}
	if app.dirty || app.flushPending {
		t.Fatal("the timer's paint must settle dirty and flushPending")
	}

	// An idle loop paints again at once (the cap never starves a frame).
	time.Sleep(flushInterval + 5*time.Millisecond)
	app.dirty = true
	app.redraw()
	if got := app.screen.frame; got != 3 {
		t.Fatalf("idle redraw painted frame %d, want 3", got)
	}
}

// TestCtrlLRepaintsEverything pins the user's repaint key: Ctrl+L
// clears the screen and the next flush re-emits every cell (a stray
// message from a background job, a torn frame over a slow link).
// TestRepaintEverything pins the full-repaint road (the desktop face's
// Ctrl+L, which the terminal face spends on the event log drawer — the
// repaint rides the command bar's :repaint): the screen is cleared, the
// damage diff dropped and the dirty flag raised, so the next loop pass
// paints every cell from the home cursor even when nothing else changed.
func TestRepaintEverything(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	buf := screenToBuffer(app)
	app.paint()
	full := buf.Len()
	if full == 0 {
		t.Fatal("the first frame emitted nothing")
	}
	buf.Reset()
	app.paint() // unchanged: only the SGR resets leave
	idle := buf.Len()

	buf.Reset()
	if app.dirty {
		t.Fatal("an idle painted screen must not be dirty")
	}
	enterCommand(t, app, "repaint")
	app.screen.out.Flush() // Invalidate writes through the bufio writer
	if !bytes.Contains(buf.Bytes(), []byte("\x1b[2J")) {
		t.Fatal(":repaint must clear the screen")
	}
	buf.Reset()
	app.paint()
	again := buf.Len()
	if again <= idle {
		t.Fatalf(":repaint: the next flush emitted %d bytes, the idle diff is %d — the screen was not repainted", again, idle)
	}
	if again < full/2 {
		t.Fatalf(":repaint: repaint emitted %d bytes, the full frame is %d", again, full)
	}
	if !bytes.Contains(buf.Bytes(), []byte("\x1b[1;1H")) {
		t.Fatal("a full repaint starts at the home cell")
	}
	// Repaint's contract on its own: a painted idle screen is clean, and
	// the call raises the flag the live loop redraws on (a queued key
	// already sets it, so the function is pinned in isolation here).
	if app.dirty {
		t.Fatal("an idle painted screen must not be dirty")
	}
	app.Repaint()
	if !app.dirty {
		t.Fatal("Repaint must raise the dirty flag — a live loop repaints on it")
	}
	app.paint() // consume that repaint so the drawer leg below starts clean
	buf.Reset()
	app.screen.out.Flush()
	buf.Reset()

	// Ctrl+L is the event log drawer in this face — it opens and closes
	// the drawer and never clears the screen.
	buf.Reset()
	app.handle(KeyEvent{Key: KeyRune, Rune: 'l', Mod: ModCtrl})
	app.screen.out.Flush()
	if !b.logOn {
		t.Fatal("Ctrl+L must open the event log drawer")
	}
	if bytes.Contains(buf.Bytes(), []byte("\x1b[2J")) {
		t.Fatal("Ctrl+L is not a repaint in this face")
	}
	if FindText(draw(t, app, b), "Event log") < 0 {
		t.Fatal("the open drawer must paint")
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: 'l', Mod: ModCtrl})
	if b.logOn {
		t.Fatal("a second Ctrl+L must close the drawer")
	}
	// Esc closes it too (the ladder's second rung).
	app.handle(KeyEvent{Key: KeyRune, Rune: 'l', Mod: ModCtrl})
	app.handle(KeyEvent{Key: KeyEsc})
	if b.logOn {
		t.Fatal("Esc must close the event log drawer")
	}
}

// TestTryPostDropsWhenFull pins the lossy nudge path: TryPost never
// blocks — on a full queue it answers false, and the event is gone,
// never queued behind the burst. A bare App (no Browser seated): the
// face's listing goroutine posts into the same queue, and on a fast
// filesystem it lands mid-test and takes a slot the count expects free.
func TestTryPostDropsWhenFull(t *testing.T) {
	t.Setenv("S3B_TUI_SIZE", "100x24")
	app, err := NewApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.term.Close)
	if !app.TryPost(AppMsg{Kind: MsgTick}) {
		t.Fatal("TryPost on an empty queue must succeed")
	}
	<-app.events
	const cap = 256 // the queue's capacity (NewApp)
	for i := range cap {
		if !app.TryPost(AppMsg{Kind: MsgTick}) {
			t.Fatalf("TryPost %d failed before the queue was full", i)
		}
	}
	if app.TryPost(AppMsg{Kind: MsgTick}) {
		t.Fatal("TryPost on a full queue must answer false")
	}
	if len(app.events) != cap {
		t.Fatalf("a dropped TryPost must not enter the queue: len = %d", len(app.events))
	}
	<-app.events
	if !app.TryPost(AppMsg{Kind: MsgTick}) {
		t.Fatal("TryPost must succeed again after one slot freed")
	}
}

// TestMouseOff pins S3B_TUI_MOUSE=0 end to end: Begin/End never
// announce tracking, and a report that arrives anyway is dropped at
// the loop — the face never sees it (the control run proves the same
// press selects a row when tracking is on).
func TestMouseOff(t *testing.T) {
	t.Setenv("S3B_TUI_MOUSE", "0")
	app, b, _, _ := newLocalBrowser(t)
	if app.screen.mouse {
		t.Fatal("S3B_TUI_MOUSE=0 must turn tracking off")
	}
	buf := screenToBuffer(app)
	app.screen.Begin()
	app.screen.End()
	out := buf.String()
	for _, seq := range []string{"?1003", "?1006", "?1005"} {
		if strings.Contains(out, seq) {
			t.Errorf("mouse-off Begin/End emitted %q", seq)
		}
	}
	for _, seq := range []string{"\x1b[?1049h", "\x1b[?1049l", "\x1b[?25l", "\x1b[?25h", "\x1b[?1004h"} {
		if !strings.Contains(out, seq) {
			t.Errorf("Begin/End missing the session sequence %q", seq)
		}
	}

	waitRows(t, app, b, 4)
	draw(t, app, b) // the layout lands in Draw; before it the grid has no rect
	_, iy, _, _ := b.grid.InnerRect()
	x, _, _, _ := b.grid.Rect()
	press := MouseEvent{Type: MousePress, X: x + 2, Y: iy + 2 + 2} // the third row
	if b.grid.rowAtY(press.Y) != 2 {
		t.Fatalf("rig: the press must aim at row 2, rowAtY says %d", b.grid.rowAtY(press.Y))
	}
	app.handle(press)
	if b.grid.Sel != 0 {
		t.Fatalf("mouse-off: a press reached the grid (Sel = %d)", b.grid.Sel)
	}
	app.handle(MouseEvent{Type: MouseWheelDown, X: x + 2, Y: iy + 2})
	if b.grid.Off != 0 {
		t.Fatalf("mouse-off: a wheel reached the grid (Off = %d)", b.grid.Off)
	}

	// Control: tracking on → the same press selects.
	t.Setenv("S3B_TUI_MOUSE", "")
	app2, b2, _, _ := newLocalBrowser(t)
	if !app2.screen.mouse {
		t.Fatal("tracking must default to on")
	}
	waitRows(t, app2, b2, 4)
	draw(t, app2, b2)
	_, iy2, _, _ := b2.grid.InnerRect()
	x2, _, _, _ := b2.grid.Rect()
	app2.handle(MouseEvent{Type: MousePress, X: x2 + 2, Y: iy2 + 2 + 2})
	if b2.grid.Sel != 2 {
		t.Fatalf("control: the press should select row 2, got Sel = %d", b2.grid.Sel)
	}
	buf2 := screenToBuffer(app2)
	app2.screen.Begin()
	if !strings.Contains(buf2.String(), "?1003h") {
		t.Fatal("control: Begin must announce mouse tracking")
	}
}

// TestSignalExitCodes pins the shell convention the entry point
// applies: 128+signo for a signal exit, 0 for nil, 1 for any other
// error, and a wrapped SignalExit still answers its code.
func TestSignalExitCodes(t *testing.T) {
	if got := ExitCode(nil); got != 0 {
		t.Errorf("ExitCode(nil) = %d", got)
	}
	if got := ExitCode(errors.New("boom")); got != 1 {
		t.Errorf("ExitCode(boom) = %d", got)
	}
	if got := ExitCode(&SignalExit{Signal: syscall.SIGTERM}); got != 143 {
		t.Errorf("SIGTERM exit = %d, want 143", got)
	}
	if got := ExitCode(&SignalExit{Signal: os.Interrupt}); got != 130 {
		t.Errorf("SIGINT exit = %d, want 130", got)
	}
	if got := ExitCode(fmt.Errorf("run: %w", &SignalExit{Signal: syscall.SIGTERM})); got != 143 {
		t.Errorf("wrapped SIGTERM exit = %d, want 143", got)
	}
	if (&SignalExit{Signal: syscall.SIGTERM}).Error() == "" {
		t.Error("SignalExit.Error must describe the signal")
	}
}

// TestTooSmallSizeOverrideFallsBack pins the pipe-run geometry floor:
// S3B_TUI_SIZE below the layout floor is not honored (a 1x1 override
// would boot into the size message forever) — the default stands.
func TestTooSmallSizeOverrideFallsBack(t *testing.T) {
	for _, v := range []string{"1x1", "19x5", "20x4", "0x0", "abc", "100", "100x", "x5"} {
		t.Setenv("S3B_TUI_SIZE", v)
		if w, h, ok := sizeOverride(); ok {
			t.Errorf("S3B_TUI_SIZE=%q accepted as %dx%d", v, w, h)
		}
	}
	t.Setenv("S3B_TUI_SIZE", "20x5")
	if w, h, ok := sizeOverride(); !ok || w != 20 || h != 5 {
		t.Errorf("S3B_TUI_SIZE=20x5 = %dx%d ok=%v", w, h, ok)
	}
}
