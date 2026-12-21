package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/provenance"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/appsettings"
)

// The license gate, the declined card, the About/License window and
// Clear All — on the production boot wiring over a pipe-backed app.

// gateState answers the license state the service reports.
func gateState(required bool) api.LicenseState {
	return api.LicenseState{
		Required: required, Accepted: !required,
		Product: provenance.Product, Holder: provenance.HolderFull, Year: provenance.Year,
		License: provenance.LicenseName, Version: provenance.LicenseVersion,
		URL: provenance.LicenseURL, Repo: "https://" + provenance.Repo,
	}
}

// bootAt boots the production wiring over an existing config dir — the
// test env minus the license seed (the installation's own record, or
// the lack of one, is what the test is about).
func bootAt(t *testing.T, cfg string) (*App, *Browser, *api.App) {
	t.Helper()
	t.Setenv("S3B_CONFIG", cfg)
	t.Setenv("S3B_NO_KEYRING", "1")
	t.Setenv("S3B_TUI_SIZE", "100x30") // the gate's whole card fits
	t.Setenv("S3B_TUI_UTF8", "1")
	return bootBrowser(t, nil)
}

// freshInstall is the rig of an installation that never accepted the
// license: the production boot behind the gate.
func freshInstall(t *testing.T) (*App, *Browser, *api.App, string) {
	t.Helper()
	cfg := t.TempDir()
	app, b, svc := bootAt(t, cfg)
	return app, b, svc, cfg
}

// waitNoModal polls until the modal stack is empty (a worker's verdict
// lifts the gate).
func waitNoModal(t *testing.T, app *App) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if app.TopModal() == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the dialog never closed (top=%q)", app.TopModal().Title)
}

// waitGate polls until the gate's write lands (busy clears) and answers
// the gate — or fails when the gate lifted (the caller reads a verdict).
func waitGate(t *testing.T, app *App) *gateAsk {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		m := app.TopModal()
		if m == nil {
			t.Fatal("the gate lifted before the verdict was read")
		}
		if ask, ok := m.Data.(*gateAsk); ok && !ask.busy {
			return ask
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the acceptance write never landed")
	return nil
}

// waitRecord polls until the window's license record landed (the state
// rides in from the config store over a worker road).
func waitRecord(t *testing.T, app *App, ask *aboutAsk) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if ask.st.Accepted {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the license record never landed: %+v", ask.st)
}

// TestFreshInstallBootsBehindTheLicenseGate: boot seats the gate over
// the face — the desktop's card (product, intro, four terms, license
// line, copyright), I accept focused, Esc inert (the question has no
// cancel), Tab walking the two answers, nothing written, and the face
// beneath locked (its own keys never reach it).
func TestFreshInstallBootsBehindTheLicenseGate(t *testing.T) {
	app, b, svc, cfg := freshInstall(t)
	m := app.TopModal()
	if m == nil || m.Title != "License acceptance" {
		t.Fatalf("a fresh install must boot behind the gate, got %v", m)
	}
	if m.focusBtn != 1 || strings.Join(buttonLabels(m), ",") != "I decline,I accept" {
		t.Fatalf("the gate's buttons are [I decline][I accept] with I accept focused, got %v focus=%d", buttonLabels(m), m.focusBtn)
	}
	lines := draw(t, app, b)
	for _, want := range []string{
		"License acceptance",
		provenance.Product,
		"Before the application unlocks, read the terms this software is",
		string(glDot) + " Internal use only " + glDash + " within your own organization.",
		"No distribution to third parties",
		"Notices, attribution and license marks must be preserved.",
		"The full license text is the authoritative version",
		"Distributed under the " + provenance.LicenseName + " " + provenance.LicenseVersion + ".",
		"Copyright (c) " + provenance.Year + " " + provenance.HolderFull + ".",
	} {
		if FindText(lines, want) < 0 {
			t.Errorf("the gate must carry %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if st := svc.GetLicenseState(); !st.Required {
		t.Fatal("the service must still report the gate due before the acceptance")
	}
	if _, err := os.Stat(filepath.Join(cfg, "license.json")); !os.IsNotExist(err) {
		t.Fatalf("boot must not write an acceptance: stat err=%v", err)
	}
	// Esc never lifts the gate; Tab/Backtab walk the two answers.
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() == nil || app.TopModal().Title != "License acceptance" {
		t.Fatal("Esc must not lift the gate")
	}
	app.handle(KeyEvent{Key: KeyTab})
	if m.focusBtn != 0 {
		t.Fatalf("Tab must move the focus to I decline, got %d", m.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyBacktab})
	if m.focusBtn != 1 {
		t.Fatalf("Backtab must move the focus back to I accept, got %d", m.focusBtn)
	}
	// The face under the modal never sees a key: the command bar stays
	// closed and a filter never opens.
	app.handle(key(':'))
	app.handle(key('/'))
	if b.cmdOpen || b.filtering {
		t.Fatalf("a key must not reach the face under the gate (cmd=%v filter=%v)", b.cmdOpen, b.filtering)
	}
}

// TestLicenseGateAcceptUnlocksTheFace: Enter on I accept records the
// acceptance through the service (face "tui"), the gate lifts, the face
// underneath is the browser's own, the toast says so, and the next boot
// of the same installation is a plain boot.
func TestLicenseGateAcceptUnlocksTheFace(t *testing.T) {
	app, b, svc, cfg := freshInstall(t)
	app.handle(KeyEvent{Key: KeyEnter}) // I accept is focused
	waitNoModal(t, app)
	st := svc.GetLicenseState()
	if st.Required || !st.Accepted || st.Face != "tui" || st.AcceptedAt == "" {
		t.Fatalf("the acceptance must be recorded on the terminal face, got %+v", st)
	}
	rec := appsettings.LoadLicense()
	if !rec.Covers(provenance.LicenseName, provenance.LicenseVersion) || rec.Face != "tui" || rec.AcceptedBy == "" {
		t.Fatalf("license.json must carry the acceptance on the terminal face, got %+v", rec)
	}
	if data, err := os.ReadFile(filepath.Join(cfg, "license.json")); err != nil || !strings.Contains(string(data), `"face": "tui"`) {
		t.Fatalf("license.json must exist and name the face, got %q err=%v", data, err)
	}
	if !strings.Contains(b.toast, "License accepted") || !b.greetAfter {
		t.Fatalf("the toast must name the acceptance and owe the greeting, got %q greet=%v", b.toast, b.greetAfter)
	}
	// The boot's empty-rail greeting flashed behind the gate and the
	// acceptance replaced it: once that toast expires, the greeting returns
	// (once — it is a toast like any other) on a frame that follows.
	b.toastT = time.Now().Add(-toastTTL - time.Second)
	app.dirty = false
	b.onMsg(AppMsg{Kind: MsgTick})
	if b.greetAfter || !strings.HasPrefix(b.toast, "No sources yet") || !app.dirty {
		t.Fatalf("the greeting must return once the acceptance toast expires: greet=%v toast=%q dirty=%v", b.greetAfter, b.toast, app.dirty)
	}
	b.toastT = time.Now().Add(-toastTTL - time.Second)
	b.onMsg(AppMsg{Kind: MsgTick})
	if b.toast != "" {
		t.Fatalf("the returned greeting must expire like any toast, got %q", b.toast)
	}
	// The face is the browser's own again: a key lands.
	app.handle(key(':'))
	if !b.cmdOpen {
		t.Fatal("the command bar must open once the gate lifted")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app2, _, _ := bootAt(t, cfg); app2.TopModal() != nil {
		t.Fatalf("an accepted installation must boot without the gate, got %q", app2.TopModal().Title)
	}
}

// TestLicenseGateDeclineBlocksTheFace: I decline swaps the gate for the
// declined card — nothing is written, Esc is inert, Exit is the one
// verb and it rides the exit guard (a clean session quits).
func TestLicenseGateDeclineBlocksTheFace(t *testing.T) {
	app, _, svc, cfg := freshInstall(t)
	app.handle(KeyEvent{Key: KeyBacktab}) // I decline
	app.handle(KeyEvent{Key: KeyEnter})
	m := waitModal(t, app, "License declined")
	if got := strings.Join(buttonLabels(m), ","); got != "Exit" {
		t.Fatalf("the declined card's one verb is Exit, got %s", got)
	}
	if m.focusBtn != 0 {
		t.Fatalf("Exit must be the focused button, got %d", m.focusBtn)
	}
	lines := draw(t, app, nil)
	for _, want := range []string{"License declined", "cannot start without accepting the license", "next launch"} {
		if FindText(lines, want) < 0 {
			t.Errorf("the declined card must carry %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() == nil || app.TopModal().Title != "License declined" {
		t.Fatal("Esc must not dismiss the declined card")
	}
	if st := svc.GetLicenseState(); !st.Required || st.Accepted {
		t.Fatalf("a decline writes nothing, got %+v", st)
	}
	if _, err := os.Stat(filepath.Join(cfg, "license.json")); !os.IsNotExist(err) {
		t.Fatalf("a decline must not write license.json: stat err=%v", err)
	}
	app.handle(KeyEvent{Key: KeyEnter}) // Exit
	if !app.Quitting() {
		t.Fatal("Exit on the declined card must quit (a clean session, the exit guard's instant road)")
	}
}

// TestLicenseGateRefusedWriteKeepsAsking: a store that cannot be written
// (the record's path is a directory) keeps the gate up with the reason
// on its status line and both answers live; once the store can be
// written, the same I accept lands.
func TestLicenseGateRefusedWriteKeepsAsking(t *testing.T) {
	cfg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg, "license.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	app, _, svc := bootAt(t, cfg)
	app.handle(KeyEvent{Key: KeyEnter}) // I accept
	ask := waitGate(t, app)
	if ask.err == "" || !strings.HasPrefix(ask.err, "Could not record the acceptance") {
		t.Fatalf("a refused write must name itself on the gate, got %q", ask.err)
	}
	if st := svc.GetLicenseState(); !st.Required {
		t.Fatal("a refused write must leave the gate due")
	}
	m := app.TopModal()
	if m == nil || m.Title != "License acceptance" || m.focusBtn != 1 {
		t.Fatalf("the gate must stay with I accept still focused, got %v", m)
	}
	lines := draw(t, app, nil)
	if FindText(lines, "Could not record the acceptance") < 0 {
		t.Errorf("the status line must carry the refusal:\n%s", strings.Join(lines, "\n"))
	}
	// The store heals: the same answer lands.
	if err := os.Remove(filepath.Join(cfg, "license.json")); err != nil {
		t.Fatal(err)
	}
	app.handle(KeyEvent{Key: KeyEnter})
	waitNoModal(t, app)
	if st := svc.GetLicenseState(); st.Required {
		t.Fatal("the acceptance must land once the store can be written")
	}
}

// TestLicenseGateCtrlQRidesTheExitGuard: the quit key reaches the exit
// guard from behind the gate and the declined card — a clean session
// quits, a busy one would get the exit-confirm dialog on top.
func TestLicenseGateCtrlQRidesTheExitGuard(t *testing.T) {
	app, _, _, _ := freshInstall(t)
	ctrlQ := KeyEvent{Key: KeyRune, Rune: 'q', Mod: ModCtrl}
	app.handle(ctrlQ)
	if !app.Quitting() {
		t.Fatal("Ctrl+Q behind the gate must quit a clean session through the exit guard")
	}
	app2, _, _, _ := freshInstall(t)
	app2.handle(KeyEvent{Key: KeyBacktab})
	app2.handle(KeyEvent{Key: KeyEnter})
	waitModal(t, app2, "License declined")
	app2.handle(ctrlQ)
	if !app2.Quitting() {
		t.Fatal("Ctrl+Q on the declined card must quit a clean session through the exit guard")
	}
}

// TestAboutWindowMirrorsTheDesktop: :about opens the desktop's License
// window on its About page (the product, the version, the publisher,
// the license, the project), Alt+Right turns to License (the copyright,
// the license line, the full text's address, the source, the recorded
// acceptance on the terminal face) and Third-party components, the turn
// wraps, Copy URL puts the page's address on the clipboard, and Esc
// closes. :license opens the same window on its License page.
func TestAboutWindowMirrorsTheDesktop(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	b.runCommand("about")
	m := waitModal(t, app, "About s3b")
	ask := m.Data.(*aboutAsk)
	if ask.page != 0 || strings.Join(buttonLabels(m), ",") != "Copy URL,Close" {
		t.Fatalf(":about must open the window on About with [Copy URL][Close], got page=%d buttons=%v", ask.page, buttonLabels(m))
	}
	lines := draw(t, app, b)
	for _, want := range []string{provenance.Product, "v0.4.0-test", "Publisher", provenance.Holder, "PolyForm Internal Use License 1.0.0", "https://" + provenance.Repo, "Third-party components"} {
		if FindText(lines, want) < 0 {
			t.Errorf("the About page must carry %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	alt := func(k KeyCode) KeyEvent { return KeyEvent{Key: k, Mod: ModAlt} }
	app.handle(alt(KeyRight))
	if lines = draw(t, app, b); ask.page != 1 {
		t.Fatalf("Alt+Right must turn to the License page, got %d", ask.page)
	}
	for _, want := range []string{"Licensed under", provenance.LicenseURL, "Source code and releases: https://" + provenance.Repo, "Copyright (c) " + provenance.Year + " " + provenance.HolderFull + "."} {
		if FindText(lines, want) < 0 {
			t.Errorf("the License page must carry %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	waitRecord(t, app, ask) // the license record lands over a worker road
	if !strings.Contains(ask.acceptLine(), "on the terminal face") {
		t.Fatalf("the License page must name the terminal face's acceptance, got %q", ask.acceptLine())
	}
	// The License page is the tallest and fits the window whole on the
	// rig's 24 rows; a 19-row terminal clamps the window one row short of
	// it: the last row folds under the arrows and the wheel, and the status
	// line says so until it does.
	if ask.total > ask.body || FindText(lines, "more (") >= 0 {
		t.Fatalf("the License page must fit the window on 24 rows (total=%d body=%d)", ask.total, ask.body)
	}
	app.screen.Resize(100, 19)
	app.resizeRoot()
	if lines = draw(t, app, b); ask.total <= ask.body || FindText(lines, "more (") < 0 {
		t.Fatalf("the License page must fold at 100x19 (total=%d body=%d):\n%s", ask.total, ask.body, strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyDown})
	if lines = draw(t, app, b); ask.off != 1 || FindText(lines, "on the terminal face") < 0 {
		t.Fatalf("Down must fold the page to its last row (off=%d):\n%s", ask.off, strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyPgUp})
	if ask.off != 0 {
		t.Fatalf("PgUp must fold back to the top, got off=%d", ask.off)
	}
	dx, dy, dw, dh := m.Rect() // the wheel must land inside the window
	app.screen.mouse = true    // the rig's screen has no mouse tracking: seat it for the wheel
	app.handle(MouseEvent{Type: MouseWheelDown, X: dx + dw/2, Y: dy + dh/2})
	if draw(t, app, b); ask.off != 1 {
		t.Fatalf("the wheel must fold the page too, got off=%d", ask.off)
	}
	app.screen.Resize(100, 24) // the room back: the page whole again, the fold parked at its top
	app.resizeRoot()
	screenToBuffer(app)               // the copy's OSC 52 write belongs to the buffer, not the test host's stdout
	app.handle(KeyEvent{Key: KeyTab}) // Close is focused: Tab walks to Copy URL
	app.handle(KeyEvent{Key: KeyEnter})
	if got := b.copiedText(); got != provenance.LicenseURL {
		t.Fatalf("Copy URL on the License page must copy the license text's address, got %q", got)
	}
	if lines = draw(t, app, b); FindText(lines, "Copied: "+provenance.LicenseURL) < 0 {
		t.Errorf("the status line must name the copy:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(alt(KeyRight))
	if ask.page != 2 || ask.off != 0 {
		t.Fatalf("Alt+Right must turn to Third-party components from its top, got page=%d off=%d", ask.page, ask.off)
	}
	if lines = draw(t, app, b); FindText(lines, "Third-party components") < 0 || FindText(lines, "NOTICE file") < 0 || FindText(lines, "Copied:") >= 0 {
		t.Errorf("the third-party page must carry the attribution inventory's home and no stale copy:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyDown}) // a page that fits does not fold
	if ask.off != 0 {
		t.Fatalf("a page within the window must not fold, got off=%d", ask.off)
	}
	app.handle(alt(KeyRight))
	if ask.page != 0 {
		t.Fatalf("the turn must wrap back to About, got %d", ask.page)
	}
	app.handle(alt(KeyLeft))
	if ask.page != 2 {
		t.Fatalf("Alt+Left must turn back to Third-party components, got %d", ask.page)
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must close the window")
	}
	b.runCommand("license")
	m = waitModal(t, app, "About s3b")
	if m.Data.(*aboutAsk).page != 1 {
		t.Fatal(":license must open the window on its License page")
	}
	// The tab strip takes a click: the About tab (the frame lays the
	// window out first — the mouse speaks screen coordinates).
	draw(t, app, b)
	box := Box{BaseWidget: m.BaseWidget}
	ix, iy, _, _ := box.Inner()
	app.handle(MouseEvent{Type: MousePress, Button: ButtonLeft, X: ix + 1, Y: iy})
	if m.Data.(*aboutAsk).page != 0 {
		t.Fatal("a click on the About tab must turn to it")
	}
	// A click below the strip lands nowhere; the wheel folds the page.
	app.handle(MouseEvent{Type: MousePress, Button: ButtonLeft, X: ix + 1, Y: iy + 3})
	if m.Data.(*aboutAsk).page != 0 {
		t.Fatal("a click below the tab strip must not turn the page")
	}
}

// TestClearAllResetsTheWorkspace: :clear asks with the desktop's
// grammar (Clear All, the danger verb, Cancel focused, Esc keeps
// everything), and Clear returns the face to a freshly opened state —
// filter, marks, clipboard, panels and toast gone, the sources kept and
// the first one re-seated, live transfers kept running.
func TestClearAllResetsTheWorkspace(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	b.setFilter("alp")
	b.grid.Sel = 0
	b.grid.ToggleMark()
	b.clip = []clipEntry{{bucket: "b", key: "k", name: "k"}}
	b.clipDir = "/"
	b.xferOn = true
	b.xfer = []*xferRow{{ID: "j1", Label: glUp + " live.bin"}}
	b.logOn = true
	b.pane = true
	b.promptClearAll()
	m := waitModal(t, app, "Clear All"+glyphEllipsis)
	if m.focusBtn != 0 || strings.Join(buttonLabels(m), ",") != "Cancel,Clear" {
		t.Fatalf("Clear All is Cancel (focused) / Clear, got %v focus=%d", buttonLabels(m), m.focusBtn)
	}
	if lines := draw(t, app, b); FindText(lines, "Running transfers keep running") < 0 || FindText(lines, "saved settings and sources are kept") < 0 {
		t.Errorf("the confirm must carry the desktop's message:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyEsc}) // Cancel is Esc too
	if b.filter != "alp" || len(b.clip) != 1 || !b.xferOn || !b.pane {
		t.Fatal("Esc must keep the workspace exactly as it was")
	}
	b.promptClearAll()
	waitModal(t, app, "Clear All"+glyphEllipsis)
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter}) // Clear
	if app.TopModal() != nil {
		t.Fatal("Clear must close the confirm")
	}
	if b.filter != "" || b.filterIn.Value() != "" || b.filtering || len(b.grid.Marks) != 0 || len(b.clip) != 0 || b.clipDir != "" ||
		b.xferOn || b.taskOn || b.logOn || b.pane || b.panel != panelNone || b.cmdOpen {
		t.Fatalf("Clear must reset the workspace state: filter=%q marks=%v clip=%v pane=%v panel=%d", b.filter, b.grid.Marks, b.clip, b.pane, b.panel)
	}
	if b.copiedText() != "" {
		t.Fatalf("Clear must empty the clipboard buffer, got %q", b.copiedText())
	}
	if len(b.xfer) != 1 || b.xfer[0].ID != "j1" {
		t.Fatalf("Clear must keep the live transfer rows (the work keeps running), got %+v", b.xfer)
	}
	if len(b.sources) != 1 || !b.seated() || b.sources[b.sel].Name != "lab" {
		t.Fatalf("Clear must keep the sources and re-seat the first one: %v sel=%d", b.sources, b.sel)
	}
	waitRows(t, app, b, 4) // the listing re-seated under the cleared filter
	if !strings.Contains(b.toast, "Workspace cleared") {
		t.Fatalf("the toast must name the clear, got %q", b.toast)
	}
	if _, err := os.Stat(filepath.Join(root, "alpha.txt")); err != nil {
		t.Fatalf("Clear must touch nothing on disk: %v", err)
	}
	// The command bar is the road too.
	b.setFilter("alp")
	b.runCommand("clear")
	if m = waitModal(t, app, "Clear All"+glyphEllipsis); m == nil {
		t.Fatal(":clear must open the confirm")
	}
}
