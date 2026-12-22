package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/apitest"
	"github.com/MikkoP88/s3-bucket-browser/internal/provenance"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/appsettings"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/listing"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The face's rig: the production wiring (boot — service, seams, browser)
// over a pipe-backed app at a fixed geometry. Sources are seated through
// the seed hook the way the service's own editor would seat them
// (SaveSource into the session registry) or through the hermetic S3
// endpoint (internal/apitest). The test never runs the loop: events are
// pumped by hand through app.handle — the worker verdicts (MsgGoDone)
// and the service's events (the engine mailbox) all land on the test
// goroutine, which stands in for the loop goroutine, exactly where the
// loop law says face state mutates. Frames are composed straight into the
// back grid (no Flush — nothing may reach the test host's stdout).

// testEnvAt points the profile store at cfg (S3B_CONFIG), keeps the OS
// keyring out of every test (S3B_NO_KEYRING), seats the pipe geometry,
// and pins the UTF-8 glyph set so frame assertions never ride the host's
// locale (S3B_TUI_ASCII still wins — its own test says so). The test
// installation has already accepted the license — a fresh one boots
// behind the first-launch gate, and license_test.go walks that road on
// its own.
func testEnvAt(t *testing.T, cfg string) {
	t.Helper()
	t.Setenv("S3B_CONFIG", cfg)
	t.Setenv("S3B_NO_KEYRING", "1")
	t.Setenv("S3B_TUI_SIZE", "100x24")
	t.Setenv("S3B_TUI_UTF8", "1")
	rec := appsettings.LicenseAcceptance{Accepted: true, License: provenance.LicenseName, Version: provenance.LicenseVersion,
		AcceptedAt: "2026-12-21T00:00:00Z", AcceptedBy: "test", Face: "tui"}
	if err := appsettings.SaveLicense(rec); err != nil {
		t.Fatalf("seed the license acceptance: %v", err)
	}
}

// testEnv is testEnvAt over a throwaway config dir.
func testEnv(t *testing.T) string {
	t.Helper()
	cfg := t.TempDir()
	testEnvAt(t, cfg)
	return cfg
}

// bootBrowser boots the production wiring with the seed hook and answers
// (app, browser, service). The teardown runs before any fixture the seed
// registered (Shutdown before the hermetic endpoint closes).
func bootBrowser(t *testing.T, seed func(svc *api.App)) (*App, *Browser, *api.App) {
	t.Helper()
	app, err := NewApp()
	if err != nil {
		t.Fatal(err)
	}
	svc, b := boot(app, "0.4.0-test", seed)
	app.resizeRoot()
	t.Cleanup(func() {
		Teardown(svc, b)
		app.term.Close()
	})
	return app, b, svc
}

// newTestBrowser is bootBrowser over a fresh config dir.
func newTestBrowser(t *testing.T, seed func(svc *api.App)) (*App, *Browser, *api.App) {
	t.Helper()
	testEnv(t)
	return bootBrowser(t, seed)
}

// seedLocal seats one local-root source in the session registry.
func seedLocal(t *testing.T, name, root string) func(svc *api.App) {
	t.Helper()
	return func(svc *api.App) {
		if err := svc.SaveSource(profile.Source{ID: name, Name: name, Type: profile.TypeLocal, LocalRoot: root}); err != nil {
			t.Fatalf("SaveSource(%s): %v", name, err)
		}
	}
}

// seedS3 seats one account-wide S3 source pointing at the hermetic
// endpoint (its buckets are whatever the fake holds).
func seedS3(t *testing.T, fake *apitest.FakeS3, name string) func(svc *api.App) {
	t.Helper()
	url := fake.Serve(t)
	return func(svc *api.App) {
		s := apitest.S3Source(name, url)
		s.ID = name
		if err := svc.SaveSource(s); err != nil {
			t.Fatalf("SaveSource(%s): %v", name, err)
		}
	}
}

// seedFiles writes the local fixture: three root files and one folder.
func seedFiles(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(rel string, n int) {
		data := strings.Repeat("x", n)
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("alpha.txt", 12)
	write("beta.bin", 4096)
	write("gamma.md", 100)
	write("docs/notes.txt", 30)
}

// newLocalBrowser is the local-root rig over a seeded fixture tree.
func newLocalBrowser(t *testing.T) (*App, *Browser, *api.App, string) {
	t.Helper()
	root := t.TempDir()
	seedFiles(t, root)
	app, b, svc := newTestBrowser(t, seedLocal(t, "lab", root))
	return app, b, svc, root
}

// pumpEvents drains every queued event through the real routing chain.
func pumpEvents(t *testing.T, app *App) {
	t.Helper()
	for {
		select {
		case ev := <-app.events:
			app.handle(ev)
		default:
			return
		}
	}
}

// waitRows polls until the listing settles (not loading) at n rows —
// engine listings and worker verdicts land from goroutines; the rig
// waits them out instead of sleeping.
func waitRows(t *testing.T, app *App, b *Browser, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if !b.loading && len(b.grid.Rows) == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("listing never settled at %d rows (now %d, loading=%v, toast=%q: %s)", n, len(b.grid.Rows), b.loading, b.toast, rowNames(b))
}

// waitToast polls until the toast carries sub (verbs land off-loop: the
// verdict crosses back as MsgGoDone).
func waitToast(t *testing.T, app *App, b *Browser, sub string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if strings.Contains(b.toast, sub) {
			return b.toast
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("toast never carried %q (now %q)", sub, b.toast)
	return ""
}

// waitReady polls the Delete Window until its count landed (or failed):
// the verb's button is unarmed until then, so every armed leg waits for it.
func waitReady(t *testing.T, app *App) *delAsk {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if m := app.TopModal(); m != nil {
			if ask, ok := m.Data.(*delAsk); ok && (ask.ready || ask.err != "") {
				return ask
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the delete count never landed")
	return nil
}

// waitLegacy polls until the off-loop legacy count lands (the boot
// counts profiles.json on a worker; -1 until then).
func waitLegacy(t *testing.T, app *App, b *Browser, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if b.legacyN == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the legacy count never landed at %d (now %d)", n, b.legacyN)
}

// waitModal polls until a dialog with the title is on top (a verdict
// that opens one lands off-loop).
func waitModal(t *testing.T, app *App, title string) *Dialog {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if m := app.TopModal(); m != nil && m.Title == title {
			return m
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the %q dialog never opened (top=%v)", title, app.TopModal())
	return nil
}

// buttonLabels answers a dialog's button labels in order.
func buttonLabels(d *Dialog) []string {
	out := make([]string, len(d.Buttons))
	for i := range d.Buttons {
		out[i] = d.Buttons[i].Label
	}
	return out
}

// rowNames answers the listing's row names, comma-joined.
func rowNames(b *Browser) string {
	var sb strings.Builder
	for i, r := range b.grid.Rows {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(strings.TrimSpace(r.Cells[0]))
	}
	return sb.String()
}

// nameOf answers one row's trimmed name (folders keep their glyph).
func nameOf(b *Browser, i int) string {
	return strings.TrimSpace(b.grid.Rows[i].Cells[0])
}

// draw paints the exact frame composition the loop paints (App.compose:
// root, then menu, then every modal over its backdrop — nothing over a
// too-small message) and answers the plain-text frame.
func draw(t *testing.T, app *App, b *Browser) []string {
	t.Helper()
	app.compose()
	return app.Screen().PlainLines()
}

func key(r rune) KeyEvent { return KeyEvent{Key: KeyRune, Rune: r} }

// cellIndexOf finds sub in a drawn row by scanning cells — a plain line
// carries byte offsets (the box borders are multi-byte runes), not
// columns, and mouse coordinates are columns.
func cellIndexOf(t *testing.T, s *Screen, y int, sub string) int {
	t.Helper()
	rs := []rune(sub)
	w, _ := s.Size()
	for x := 0; x+StringWidth(sub) <= w; x++ {
		match := true
		for j, r := range rs {
			if s.Cell(x+j, y).R != r {
				match = false
				break
			}
		}
		if match {
			return x
		}
	}
	return -1
}

// typeKeys sends rune keys through the full chain (command bar, filter,
// modal inputs all live on this road).
func typeKeys(t *testing.T, app *App, s string) {
	t.Helper()
	for _, r := range s {
		app.handle(key(r))
	}
}

// walkTo homes the listing, then moves the selection down with real
// Down keys until the wanted row is selected.
func walkTo(t *testing.T, app *App, b *Browser, name string) {
	t.Helper()
	app.handle(KeyEvent{Key: KeyHome})
	for range 60 {
		if r := b.grid.SelectedRow(); r != nil && strings.Contains(strings.TrimSpace(r.Cells[0]), name) {
			return
		}
		app.handle(KeyEvent{Key: KeyDown})
	}
	t.Fatalf("walkTo %q never landed (sel=%d rows=%s)", name, b.grid.Sel, rowNames(b))
}

// waitXfer polls until the transfer row reaches a verdict (rows are
// mirrored from the service's job snapshot on the loop goroutine only).
func waitXfer(t *testing.T, app *App, b *Browser, i int) *xferRow {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if i < len(b.xfer) && (b.xfer[i].Done || b.xfer[i].Err != "" || b.xfer[i].Cancel) {
			return b.xfer[i]
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("transfer row %d never finished: %+v", i, b.xfer)
	return nil
}

// enterCommand types one ':' command bar line and submits it.
func enterCommand(t *testing.T, app *App, line string) {
	t.Helper()
	app.handle(key(':'))
	typeKeys(t, app, line)
	app.handle(KeyEvent{Key: KeyEnter})
}

func TestBrowserLiveLocalFS(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)

	// ── boot: the source dials and the root listing lands ─────────────
	waitRows(t, app, b, 4)
	if got := rowNames(b); !strings.Contains(got, "docs") || !strings.Contains(got, "alpha.txt") {
		t.Fatalf("root listing wrong: %s", got)
	}
	if !strings.Contains(nameOf(b, 0), "docs") {
		t.Fatalf("folders must sort first, got %s", rowNames(b))
	}
	if b.grid.Rows[1].Cells[1] != "12 B" || b.grid.Rows[2].Cells[1] != "4.0 KiB" {
		t.Fatalf("sizes not humanized: %q %q", b.grid.Rows[1].Cells[1], b.grid.Rows[2].Cells[1])
	}
	if b.loading {
		t.Fatal("loading flag must clear once the listing lands")
	}
	if !b.seated() || b.s3 || b.prefix != "/" {
		t.Fatalf("the local source must be seated at its root: seated=%v s3=%v prefix=%q", b.seated(), b.s3, b.prefix)
	}
	lines := draw(t, app, b)
	if FindText(lines, "Objects") < 0 || FindText(lines, "Sources") < 0 {
		t.Fatalf("panels missing from frame: %q", lines[1])
	}
	if !strings.Contains(lines[0], "lab") || !strings.Contains(lines[0], "0.4.0-test") {
		t.Fatalf("header must carry source crumb and version: %q", lines[0])
	}
	if FindText(lines, "alpha.txt") < 0 {
		t.Fatal("listing rows missing from the drawn frame")
	}

	// ── pane toggle (Tab) ─────────────────────────────────────────────
	app.handle(KeyEvent{Key: KeyTab})
	draw(t, app, b) // Focused flags are a Draw-time projection of pane
	if !b.pane || !b.src.Focused || b.grid.Focused {
		t.Fatal("Tab must focus the source rail")
	}
	app.handle(KeyEvent{Key: KeyTab})
	draw(t, app, b)
	if b.pane || b.src.Focused || !b.grid.Focused {
		t.Fatal("second Tab must hand focus back to the listing")
	}

	// ── stale-seq guard: an out-of-date listing must never land ───────
	app.Post(AppMsg{Kind: MsgList, Data: listResult{seq: b.listSeq - 1,
		entries: []listing.Entry{{Name: "STALE-ROW", IsDir: true}}}})
	pumpEvents(t, app)
	if strings.Contains(rowNames(b), "STALE-ROW") {
		t.Fatal("a stale-seq listing landed over the live one")
	}
	if FindText(draw(t, app, b), "STALE-ROW") >= 0 {
		t.Fatal("stale row leaked into the frame")
	}

	// ── descend into docs, back up, and the honest root refusal ───────
	walkTo(t, app, b, "docs")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	if !strings.Contains(rowNames(b), "notes.txt") {
		t.Fatalf("docs listing wrong: %s", rowNames(b))
	}
	if b.prefix != "/docs" {
		t.Fatalf("descent must seat the anchored remote path, got %q", b.prefix)
	}
	if !strings.Contains(draw(t, app, b)[0], "docs") {
		t.Fatal("crumb must follow the descent")
	}
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 4)
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 4)
	if b.toast != "at the source root" || b.toastOk {
		t.Fatalf("root up() must warn, got %q ok=%v", b.toast, b.toastOk)
	}

	// ── live filter, commit, and Esc's restore ────────────────────────
	app.handle(key('/'))
	typeKeys(t, app, "alp")
	if len(b.grid.Rows) != 1 || !strings.Contains(nameOf(b, 0), "alpha.txt") {
		t.Fatalf("live filter must narrow to alpha.txt, got %s", rowNames(b))
	}
	app.handle(KeyEvent{Key: KeyEnter})
	if b.filtering {
		t.Fatal("Enter must close the filter bar")
	}
	if b.filter != "alp" {
		t.Fatalf("committed filter must stick, got %q", b.filter)
	}
	if !strings.Contains(draw(t, app, b)[1], "alp") {
		t.Fatal("panel title must echo the filter")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if b.filter != "" || len(b.grid.Rows) != 4 {
		t.Fatalf("Esc must clear the filter, got %q rows=%s", b.filter, rowNames(b))
	}

	// ── sort by the Size header: click once big-first, again ascending ─
	lines = draw(t, app, b)
	hy := FindText(lines, "Size")
	if hy < 0 {
		t.Fatalf("no header row in frame: %q", lines[2])
	}
	hx := cellIndexOf(t, app.Screen(), hy, "Size")
	if hx < 0 {
		t.Fatalf("Size title not drawn on line %d", hy)
	}
	app.handle(MouseEvent{X: hx + 1, Y: hy, Type: MousePress, Button: ButtonLeft})
	order := rowNames(b)
	if !(strings.Contains(order, "beta.bin") && strings.Index(order, "beta.bin") < strings.Index(order, "gamma.md") &&
		strings.Index(order, "gamma.md") < strings.Index(order, "alpha.txt")) {
		t.Fatalf("size sort must run big-first: %s", order)
	}
	app.handle(MouseEvent{X: hx + 1, Y: hy, Type: MousePress, Button: ButtonLeft})
	order = rowNames(b)
	if !(strings.Index(order, "alpha.txt") < strings.Index(order, "gamma.md") &&
		strings.Index(order, "gamma.md") < strings.Index(order, "beta.bin")) {
		t.Fatalf("second size click must flip to ascending: %s", order)
	}

	// ── command bar: :mkdir zed writes a real folder and reloads ──────
	enterCommand(t, app, "mkdir zed")
	if got := waitToast(t, app, b, "zed"); !b.toastOk || !strings.Contains(got, "created") {
		t.Fatalf("mkdir must toast success, got %q ok=%v", got, b.toastOk)
	}
	waitRows(t, app, b, 5)
	if _, err := os.Stat(filepath.Join(root, "zed")); err != nil {
		t.Fatalf("mkdir must create the folder on disk: %v", err)
	}

	// ── F2 rename through the prompt dialog (the service's rename
	//    guard: the destination name is probed before anything moves) ──
	walkTo(t, app, b, "alpha.txt")
	app.handle(KeyEvent{Key: KeyF2})
	if m := app.TopModal(); m == nil || m.Title != "Rename" {
		t.Fatalf("F2 must open the Rename dialog, got %+v", app.TopModal())
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: 'u', Mod: ModCtrl}) // kill the prefilled name
	typeKeys(t, app, "renamed.txt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "renamed to")
	waitRows(t, app, b, 5)
	if !strings.Contains(rowNames(b), "renamed.txt") || strings.Contains(rowNames(b), "alpha.txt") {
		t.Fatalf("the listing must show the renamed file: %s", rowNames(b))
	}
	if _, err := os.Stat(filepath.Join(root, "alpha.txt")); !os.IsNotExist(err) {
		t.Fatal("rename must move the file on disk")
	}
	if st, err := os.Stat(filepath.Join(root, "renamed.txt")); err != nil || st.Size() != 12 {
		t.Fatalf("renamed file must keep its content: %v", err)
	}
	// A rename onto a taken name refuses — never a clobber — and the
	// refused verb leaves the listing honest (re-read, rows intact).
	walkTo(t, app, b, "renamed.txt")
	app.handle(KeyEvent{Key: KeyF2})
	app.handle(KeyEvent{Key: KeyRune, Rune: 'u', Mod: ModCtrl})
	typeKeys(t, app, "gamma.md")
	app.handle(KeyEvent{Key: KeyEnter})
	if got := waitToast(t, app, b, "exists"); b.toastOk {
		t.Fatalf("a rename onto an occupied name must refuse, got %q ok=%v", got, b.toastOk)
	}
	waitRows(t, app, b, 5)
	names := rowNames(b)
	if !strings.Contains(names, "renamed.txt") || !strings.Contains(names, "gamma.md") {
		t.Fatalf("the refused rename must leave both rows: %s", names)
	}
	if data, err := os.ReadFile(filepath.Join(root, "gamma.md")); err != nil || len(data) != 100 {
		t.Fatalf("the refused rename must leave the occupant intact: %v", err)
	}

	// ── Del: Cancel is honest, Delete really deletes ──────────────────
	walkTo(t, app, b, "renamed.txt")
	app.handle(KeyEvent{Key: KeyDelete})
	if m := app.TopModal(); m == nil || m.Title != "Delete" {
		t.Fatalf("Del must open the Delete Window, got %+v", app.TopModal())
	}
	lines = draw(t, app, b)
	if FindText(lines, "Counting") < 0 || FindText(lines, "lab:/renamed.txt") < 0 {
		t.Fatalf("the Delete Window must name its victim while it counts: %q", lines)
	}
	app.handle(KeyEvent{Key: KeyEnter}) // focused button is Cancel
	if app.TopModal() != nil {
		t.Fatal("Cancel must close the window while it counts")
	}
	pumpEvents(t, app) // the late count lands nowhere
	waitRows(t, app, b, 5)
	if _, err := os.Stat(filepath.Join(root, "renamed.txt")); err != nil {
		t.Fatalf("Cancel must leave the file on disk: %v", err)
	}
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if ask.typed || ask.l2 || len(ask.modes) != 0 || strings.Join(ask.stats, " ") != "1 object(s) "+string(glSep)+" 12 B" {
		t.Fatalf("a single file must arm without the typed word, got %+v", ask)
	}
	lines = draw(t, app, b)
	if FindText(lines, "1 object(s)") < 0 || FindText(lines, "no trash or versions") < 0 {
		t.Fatalf("the armed window must show the counted stats and the no-history note: %q", lines)
	}
	app.handle(KeyEvent{Key: KeyTab}) // focus → Delete
	app.handle(KeyEvent{Key: KeyEnter})
	if got := waitToast(t, app, b, "Deleted 1 item"); !b.toastOk {
		t.Fatalf("delete must toast success, got %q ok=%v", got, b.toastOk)
	}
	waitRows(t, app, b, 4)
	if _, err := os.Stat(filepath.Join(root, "renamed.txt")); !os.IsNotExist(err) {
		t.Fatal("Delete must remove the file from disk")
	}

	// ── upload: a real local file lands in the listing ────────────────
	up := filepath.Join(t.TempDir(), "up-source.txt")
	if err := os.WriteFile(up, []byte("payload-123"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.upload(up)
	x := waitXfer(t, app, b, 0)
	if x.Err != "" || !x.Done || !strings.Contains(x.Label, "up-source.txt") {
		t.Fatalf("upload verdict wrong: %+v", x)
	}
	waitRows(t, app, b, 5)
	if !strings.Contains(rowNames(b), "up-source.txt") {
		t.Fatalf("uploaded file must appear in the listing: %s", rowNames(b))
	}
	lines = draw(t, app, b)
	if FindText(lines, "File transfers") < 0 || FindText(lines, "up-source.txt") < 0 {
		t.Fatal("transfers panel must show the finished upload")
	}
	// F3 hides the transfers panel (F8 is the desktop's inspector key —
	// it opens the properties of the selected row instead).
	app.handle(KeyEvent{Key: KeyF3})
	if FindText(draw(t, app, b), "File transfers") >= 0 {
		t.Fatal("F3 must hide the transfers panel")
	}

	// ── download: the round trip returns the exact bytes ──────────────
	walkTo(t, app, b, "up-source.txt")
	e := b.selected()
	if e == nil || e.Name != "up-source.txt" {
		t.Fatalf("download selection wrong: %+v", e)
	}
	dl := filepath.Join(t.TempDir(), "dl")
	if err := os.MkdirAll(dl, 0o755); err != nil {
		t.Fatal(err)
	}
	b.download([]listing.Entry{*e}, dl)
	x = waitXfer(t, app, b, 1)
	if x.Err != "" || !x.Done {
		t.Fatalf("download verdict wrong: %+v", x)
	}
	got, err := os.ReadFile(filepath.Join(dl, "up-source.txt"))
	if err != nil || string(got) != "payload-123" {
		t.Fatalf("download round trip must preserve bytes: %q %v", got, err)
	}
	// A new transfer brings the hidden panel back: whoever hid it still
	// sees the next thing they started.
	if lines = draw(t, app, b); FindText(lines, "File transfers") < 0 || FindText(lines, "up-source.txt") < 0 {
		t.Fatalf("a new transfer must bring the transfers panel back: %q", lines)
	}
	// :clear-xfers drops the finished rows and closes the empty panel.
	enterCommand(t, app, "clear-xfers")
	if len(b.xfer) != 0 || b.xferOn {
		t.Fatalf("clear-xfers must empty the panel: %d rows, on=%v", len(b.xfer), b.xferOn)
	}

	// ── honest refusals: copy needs an S3 bucket ──────────────────────
	app.handle(key('c'))
	if b.toast != "copy needs an S3 bucket" || b.toastOk {
		t.Fatalf("local copy must be refused with a warning, got %q ok=%v", b.toast, b.toastOk)
	}
	app.handle(key('v'))
	if b.toast != "nothing copied" || b.toastOk {
		t.Fatalf("paste with an empty clipboard must refuse, got %q ok=%v", b.toast, b.toastOk)
	}

	// ── F8 and Alt+Enter: the inspector's facts ───────────────────────
	walkTo(t, app, b, "gamma.md")
	app.handle(KeyEvent{Key: KeyF8})
	if m := app.TopModal(); m == nil || m.Title != "Properties" {
		t.Fatalf("F8 must open Properties, got %+v", app.TopModal())
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must dismiss the properties modal")
	}
	app.handle(KeyEvent{Key: KeyEnter, Mod: ModAlt})
	if m := app.TopModal(); m == nil || m.Title != "Properties" {
		t.Fatalf("Alt+Enter must open Properties, got %+v", app.TopModal())
	}
	lines = draw(t, app, b)
	if FindText(lines, "gamma.md") < 0 || FindText(lines, "Size") < 0 {
		t.Fatalf("properties modal missing its rows: %v", lines)
	}
	app.handle(KeyEvent{Key: KeyEnter}) // Close
	if app.TopModal() != nil {
		t.Fatal("Close must dismiss the properties modal")
	}

	// ── F1 help ───────────────────────────────────────────────────────
	// The sheet is the key map itself (keymap_test.go pins the identity
	// from both ends); here: the first fold, the last fold and the
	// Commands page each carry their own text, and Esc closes.
	app.handle(KeyEvent{Key: KeyF1})
	if m := app.TopModal(); m == nil || m.Title != "Help" {
		t.Fatalf("F1 must open Help, got %+v", app.TopModal())
	}
	lines = draw(t, app, b)
	for _, want := range []string{"Navigate", "Back in the history", "Move the keys"} {
		if FindText(lines, want) < 0 {
			t.Fatalf("help sheet's first fold missing %q: %v", want, lines)
		}
	}
	app.handle(KeyEvent{Key: KeyEnd})
	lines = draw(t, app, b)
	if FindText(lines, "exit guard asks first") < 0 || FindText(lines, "Suspend the face") < 0 {
		t.Fatalf("help sheet's last fold missing the session's lines: %v", lines)
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModCtrl})
	lines = draw(t, app, b)
	if FindText(lines, ":cd") < 0 || FindText(lines, "Edit & transfer") < 0 || FindText(lines, ":mkdir") < 0 {
		t.Fatalf("help sheet's Commands page missing its first fold: %v", lines)
	}
	app.handle(KeyEvent{Key: KeyEnd})
	lines = draw(t, app, b)
	if FindText(lines, ":help") < 0 || FindText(lines, "Session") < 0 || FindText(lines, ":profile-close") < 0 {
		t.Fatalf("help sheet's Commands page missing its last fold: %v", lines)
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must close the help modal")
	}

	// ── error toasts ride the warn tone ───────────────────────────────
	app.Post(AppMsg{Kind: MsgError, Data: "engine exploded"})
	pumpEvents(t, app)
	if !strings.Contains(b.toast, "engine exploded") || b.toastOk {
		t.Fatalf("MsgError must warn, got %q ok=%v", b.toast, b.toastOk)
	}

	// ── :q asks first — the exit guard ────────────────────────────────
	// The local source is session-only (unsaved), so the ladder speaks
	// and the dialog names it; Cancel is the default button (Enter lands
	// on it) and keeps the loop alive, Tab + Enter takes Exit anyway.
	enterCommand(t, app, "q")
	m := app.TopModal()
	if m == nil || m.Title != "Exit s3b" {
		t.Fatalf(":q with an unsaved source must open the exit guard, got %+v", m)
	}
	if got := strings.Join(buttonLabels(m), ","); got != "Cancel,Exit anyway" {
		t.Fatalf("exit guard button order wrong: %q", got)
	}
	if lines = draw(t, app, b); FindText(lines, "1 session source(s) are unsaved") < 0 || FindText(lines, "Exit anyway?") < 0 {
		t.Fatalf("exit guard must name the reason: %v", lines)
	}
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() != nil {
		t.Fatal("Enter on the exit guard must land on Cancel and dismiss it")
	}
	select {
	case <-app.quit:
		t.Fatal("Cancel must keep the loop alive")
	default:
	}
	// q, Ctrl+Q and :q all ride the same guard.
	app.handle(key('q'))
	if app.TopModal() == nil || app.TopModal().Title != "Exit s3b" {
		t.Fatal("q must ride the exit guard too")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	app.handle(KeyEvent{Key: KeyRune, Rune: 'q', Mod: ModCtrl})
	if app.TopModal() == nil || app.TopModal().Title != "Exit s3b" {
		t.Fatal("Ctrl+Q must ride the exit guard too")
	}
	app.handle(KeyEvent{Key: KeyTab})   // focus → Exit anyway
	app.handle(KeyEvent{Key: KeyEnter}) // the only typed road to a busy exit
	select {
	case <-app.quit:
	default:
		t.Fatal("Exit anyway must quit the app")
	}
}

// TestBrowserRailSwitch pins the seat law the battery found: activating
// a rail row must dial the source AND seat b.sel — the crumb and the
// rail highlight name the source being browsed, not the one the face
// booted into (an account-wide dial once listed its buckets live under
// the previous source's name). The keyboard road is driven here — Tab
// to the rail, Down to the row, Enter to activate — the same
// OnActivate the rail's double-click fires.
func TestBrowserRailSwitch(t *testing.T) {
	rootA := t.TempDir()
	seedFiles(t, rootA)
	rootB := t.TempDir()
	if err := os.WriteFile(filepath.Join(rootB, "only-b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	app, b, _ := newTestBrowser(t, func(svc *api.App) {
		for _, s := range []profile.Source{
			{ID: "a", Name: "alpha-src", Type: profile.TypeLocal, LocalRoot: rootA},
			{ID: "b", Name: "beta-src", Type: profile.TypeLocal, LocalRoot: rootB},
		} {
			if err := svc.SaveSource(s); err != nil {
				t.Fatal(err)
			}
		}
	})

	waitRows(t, app, b, 4) // booted into alpha-src's listing
	if b.sel != 0 || b.src.Sel != 0 {
		t.Fatalf("boot must seat the first source: b.sel=%d rail.Sel=%d", b.sel, b.src.Sel)
	}
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	if !strings.Contains(rowNames(b), "only-b.txt") {
		t.Fatalf("rail activation must list the second source: %s", rowNames(b))
	}
	if b.sel != 1 || b.src.Sel != 1 {
		t.Fatalf("the seat must follow the dial: b.sel=%d rail.Sel=%d", b.sel, b.src.Sel)
	}
	if head := draw(t, app, b)[0]; !strings.Contains(head, "beta-src") {
		t.Fatalf("crumb must name the seated source: %q", head)
	}
	// Re-activating the seated row is a no-op dial — no flash, same listing.
	app.handle(KeyEvent{Key: KeyEnter})
	pumpEvents(t, app)
	waitRows(t, app, b, 1)
	if b.toast != "" {
		t.Fatalf("re-activating the seated source must not flash: %q", b.toast)
	}
	// A verb on the second seat addresses IT — the mkdir lands in rootB.
	app.handle(KeyEvent{Key: KeyTab}) // back to the listing
	enterCommand(t, app, "mkdir zed")
	waitToast(t, app, b, "created")
	if _, err := os.Stat(filepath.Join(rootB, "zed")); err != nil {
		t.Fatalf("a verb must address the seated source's root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rootA, "zed")); err == nil {
		t.Fatal("the verb must never land on the source the face booted into")
	}
}

// TestBrowserS3PrefixArithmetic pins the S3 prefix grammar against the
// hermetic endpoint: descent seats prefix FORM (trailing slash included
// — every descent that added its own slash sent key// to MinIO for a
// hard 400, XMinioInvalidObjectName; the battery found it), :cd's URI
// leg answers bucket + prefix, and the crumb prints the seat.
func TestBrowserS3PrefixArithmetic(t *testing.T) {
	fake := apitest.NewFakeS3("bkt", "other", "zeta")
	fake.Seed("bkt", "tui/sub/deep.txt", "d")
	fake.Seed("bkt", "tui/readme.md", "r")
	fake.Seed("bkt", "docs/a.txt", "a")
	fake.Seed("bkt", "readme.md", "m")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))

	// The account view: three bucket rows, no bucket seated.
	waitRows(t, app, b, 3)
	if b.bucket != "" {
		t.Fatalf("an account-wide source boots at the bucket view, got %q", b.bucket)
	}
	if head := draw(t, app, b)[0]; !strings.Contains(head, "Buckets") {
		t.Fatalf("the crumb must name the bucket view: %q", head)
	}
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 3) // docs/, tui/, readme.md
	if b.bucket != "bkt" || b.prefix != "" {
		t.Fatalf("entering a bucket must seat it bare, got %q %q", b.bucket, b.prefix)
	}
	walkTo(t, app, b, "tui")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 2) // sub/, readme.md
	if b.prefix != "tui/" {
		t.Fatalf("descent must seat prefix form, got %q", b.prefix)
	}
	walkTo(t, app, b, "sub")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	if b.prefix != "tui/sub/" {
		t.Fatalf("nested descent must stay single-slashed, got %q", b.prefix)
	}
	if !strings.Contains(rowNames(b), "deep.txt") {
		t.Fatalf("the nested listing must land, got %s", rowNames(b))
	}

	// :cd s3:// — the URI leg answers bucket + prefix, root when bare.
	enterCommand(t, app, "cd s3://bkt/docs")
	waitRows(t, app, b, 1)
	if b.bucket != "bkt" || b.prefix != "docs/" {
		t.Fatalf(":cd s3://bkt/docs must seat docs/, got %q %q", b.bucket, b.prefix)
	}
	enterCommand(t, app, "cd s3://bkt")
	waitRows(t, app, b, 3)
	if b.bucket != "bkt" || b.prefix != "" {
		t.Fatalf("bare :cd s3://bkt must list the root, got %q %q", b.bucket, b.prefix)
	}

	// :cd with a relative target rides the same prefix form.
	enterCommand(t, app, "cd docs")
	waitRows(t, app, b, 1)
	if b.prefix != "docs/" {
		t.Fatalf("relative :cd must seat docs/, got %q", b.prefix)
	}
	if head := draw(t, app, b)[0]; !strings.Contains(head, "s3://bkt/docs") {
		t.Fatalf("crumb must print the seated prefix: %q", head)
	}

	// Backspace climbs one level: docs/ → the bucket root → the account.
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 3)
	if b.prefix != "" {
		t.Fatalf("ascent must return to the bucket root, got %q", b.prefix)
	}
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 3)
	if b.bucket != "" {
		t.Fatalf("a second ascent must return to the bucket view, got %q", b.bucket)
	}
}

// TestS3DownloadLandsFlat pins the S3 download's destination law on the
// service's own grammar (the GUI's DownloadRefs): a file under any key
// lands FLAT in the chosen folder under its own name, through the d
// verb's typed destination too. The TUI once shipped the destination
// path in DownloadItem.Local, and the containment law nested the bytes
// under dest/C_/… while the job settled "done" (the TUI-08 walk) — the
// service now refuses an anchored Local outright, and this is the face's
// half of that pin.
func TestS3DownloadLandsFlat(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "tui/seed.txt", "tui-s3-seed")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "tui")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	e := b.selected()
	if e == nil || e.Name != "seed.txt" {
		t.Fatalf("the tui/ listing must seat seed.txt, got %+v rows=%s", e, rowNames(b))
	}
	dl := filepath.Join(t.TempDir(), "dl")
	if err := os.MkdirAll(dl, 0o755); err != nil {
		t.Fatal(err)
	}
	b.download([]listing.Entry{*e}, dl)
	x := waitXfer(t, app, b, 0)
	if x.Err != "" || !x.Done {
		t.Fatalf("S3 download verdict wrong: %+v", x)
	}
	got, err := os.ReadFile(filepath.Join(dl, "seed.txt"))
	if err != nil || string(got) != "tui-s3-seed" {
		t.Fatalf("the S3 download must land flat with exact bytes: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dl, "tui")); !os.IsNotExist(err) {
		t.Fatalf("the key's prefix must not nest under the destination: %v", err)
	}

	// The d verb's prompt feeds the same shaping: the typed destination
	// runs the same items and the file lands flat there too.
	dl2 := filepath.Join(t.TempDir(), "dl2")
	if err := os.MkdirAll(dl2, 0o755); err != nil {
		t.Fatal(err)
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: 'd'})
	waitModal(t, app, "Download")
	app.handle(KeyEvent{Key: KeyRune, Rune: 'u', Mod: ModCtrl})
	typeKeys(t, app, dl2)
	app.handle(KeyEvent{Key: KeyEnter})
	x = waitXfer(t, app, b, 1)
	if x.Err != "" || !x.Done {
		t.Fatalf("the prompted S3 download verdict wrong: %+v", x)
	}
	if got, err := os.ReadFile(filepath.Join(dl2, "seed.txt")); err != nil || string(got) != "tui-s3-seed" {
		t.Fatalf("the prompted S3 download must land flat with exact bytes: %q %v", got, err)
	}
}

// TestBrowserNavFoldReset pins the navigation fold law the battery
// found under the wheel: the fold (grid Off) survives same-view
// reloads — the 100M-object gesture — but every view change (descent,
// ascent, :cd) opens the new listing from its top, selection included. A
// fold carried at the wheel floor into a two-row descended listing
// bounds-clamped into hiding the child's first row entirely above the
// fold. Every leg carries the fold at an Off that bounds-clamping alone
// would keep, so the Off==0 asserts name the reset, not the clamp; and
// the same-view legs run on a listing long enough that no clamp could
// explain the fold surviving.
func TestBrowserNavFoldReset(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	for i := range 26 {
		fake.Objects[fmt.Sprintf("b%02d", i)] = map[string]string{}
	}
	for i := range 30 {
		fake.Seed("bkt", fmt.Sprintf("f%02d.txt", i), "x")
	}
	fake.Seed("bkt", "other.txt", "o")
	for _, n := range []string{"seed", "one", "two"} {
		fake.Seed("bkt", "tui/"+n+".txt", n)
	}
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))

	waitRows(t, app, b, 27) // the account view: bkt + b00..b25
	draw(t, app, b)         // the grid rect must be laid out for the clamp math
	walkTo(t, app, b, "bkt")

	// Descent: the fold carried at 5 must open the 32-row bucket at 0,
	// its selection at the first row — not at the index "bkt" had.
	b.grid.Off = 5
	app.handle(KeyEvent{Key: KeyEnter})
	if b.grid.Off != 0 || b.grid.Sel != -1 {
		t.Fatalf("descent must open the child at the top, Off=%d Sel=%d", b.grid.Off, b.grid.Sel)
	}
	waitRows(t, app, b, 32)
	if b.grid.Off != 0 || b.grid.Sel != 0 {
		t.Fatalf("the landed child must sit at the top, Off=%d Sel=%d", b.grid.Off, b.grid.Sel)
	}
	if !strings.Contains(nameOf(b, 0), "tui") {
		t.Fatalf("the first row must be the folder, got %s", rowNames(b))
	}

	// Into tui (3 rows): Off=5 would clamp to 2, so 0 names the reset.
	b.grid.Off = 5
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 3)
	if b.grid.Off != 0 {
		t.Fatalf("descent must open the child at the top, Off=%d", b.grid.Off)
	}

	// Ascent: the fold carried at 2 must open the parent at 0.
	b.grid.Off = 2
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 32)
	if b.grid.Off != 0 {
		t.Fatalf("ascent must open the parent at the top, Off=%d", b.grid.Off)
	}

	// :cd — the command-bar road resets too.
	b.grid.Off = 2
	enterCommand(t, app, "cd tui")
	waitRows(t, app, b, 3)
	if b.prefix != "tui/" {
		t.Fatalf(":cd must seat the target, got %q", b.prefix)
	}
	if b.grid.Off != 0 {
		t.Fatalf(":cd must open the target at the top, Off=%d", b.grid.Off)
	}

	// Same-view refreshes keep the fold AND the selection: F5, r,
	// :refresh on the 32-row bucket root — a streamed re-list must never
	// pass through an empty grid that clamps the fold to zero.
	enterCommand(t, app, "cd s3://bkt")
	waitRows(t, app, b, 32)
	b.grid.Off = 5
	b.grid.Sel = 7
	app.handle(KeyEvent{Key: KeyF5})
	waitRows(t, app, b, 32)
	if b.grid.Off != 5 || b.grid.Sel != 7 {
		t.Fatalf("F5 must keep the fold and the selection, Off=%d Sel=%d", b.grid.Off, b.grid.Sel)
	}
	app.handle(key('r'))
	waitRows(t, app, b, 32)
	if b.grid.Off != 5 {
		t.Fatalf("r must keep the fold, Off=%d", b.grid.Off)
	}
	enterCommand(t, app, "refresh")
	waitRows(t, app, b, 32)
	if b.grid.Off != 5 {
		t.Fatalf(":refresh must keep the fold, Off=%d", b.grid.Off)
	}

	// The account-root refusal is a same-view reload — the fold stays.
	enterCommand(t, app, "cd s3://")
	waitRows(t, app, b, 27)
	b.grid.Off = 5
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 27)
	if b.grid.Off != 5 || b.toast != "already at the account root" {
		t.Fatalf("the root refusal must keep the fold, Off=%d toast=%q", b.grid.Off, b.toast)
	}
}

// TestTuiObjectKeyLaw pins the object-key half of the key contract.
// Prefixes ride prefix form (descent, :cd — pinned above), but KEYS must
// not: an upload composed as "dir/name/" lands as a folder marker whose
// bytes hide behind a synthetic directory, and mkdir's marker doubled
// its slash outright. The battery's first S3 write walk (TUI-10) found
// the whole verb family composing slash-tailed keys; this rig pins the
// arithmetic and the one synchronous verb site, the live law rides
// MinIO in verify.mjs.
func TestTuiObjectKeyLaw(t *testing.T) {
	if got := objKey("tui/", "name.txt"); got != "tui/name.txt" {
		t.Fatalf("objKey must trim the prefix form, got %q", got)
	}
	if got := objKey("", "name.txt"); got != "name.txt" {
		t.Fatalf("objKey at the bucket root must stay bare, got %q", got)
	}
	if got := objKey("a/b/", "sub", "f.txt"); got != "a/b/sub/f.txt" {
		t.Fatalf("objKey must join clean, got %q", got)
	}
	if got := objKey("", ""); got != "" {
		t.Fatalf("objKey of nothing must be empty, got %q", got)
	}
	if got := prefixForm("tui/", "sub"); got != "tui/sub/" {
		t.Fatalf("prefixForm must answer exactly one trailing slash, got %q", got)
	}
	if got := prefixForm(""); got != "" {
		t.Fatalf("prefixForm of nothing must stay empty, got %q", got)
	}
	for in, want := range map[string]string{
		"/":         "/",
		"":          "/",
		"a\\b\\c":   "/a/b/c",
		"/a//b/../": "/a",
		"a/":        "/a",
	} {
		if got := cleanRemote(in); got != want {
			t.Errorf("cleanRemote(%q) = %q, want %q", in, got, want)
		}
	}
	// downloadItems composes what each engine's verb takes: the S3
	// download items carry the listing's own Key with the file's NAME
	// as the local override (the service's DownloadRefs law — a file
	// lands flat in the destination; a path in Local would nest under
	// it segment by segment, the containment law, and the TUI-08 walk
	// found the bytes under dest/C_/…/seed.txt), a remote cross
	// transfer the anchored path.
	dl, xi := downloadItems("lab", "bkt", "tui/", []listing.Entry{{Key: "tui/f.txt", Name: "f.txt", Size: 3}})
	if len(dl) != 1 || dl[0].Key != "tui/f.txt" || dl[0].Local != "f.txt" || dl[0].Size != 3 {
		t.Fatalf("S3 download items wrong: %+v", dl)
	}
	if len(xi) != 1 || xi[0].Source != "lab" || xi[0].Bucket != "bkt" || xi[0].Key != "tui/f.txt" {
		t.Fatalf("S3 cross items wrong: %+v", xi)
	}
	_, xi = downloadItems("lab", "", "/tui", []listing.Entry{{Name: "f.txt", Size: 3}})
	if len(xi) != 1 || xi[0].Key != "/tui/f.txt" {
		t.Fatalf("remote cross items must carry the anchored path, got %+v", xi)
	}

	// copyMarked composes clip keys through the real seat — the one
	// synchronous verb site, observable without a wire behind it.
	fake := apitest.NewFakeS3("bkt")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	b.bucket, b.prefix = "bkt", "tui/"
	b.entries = []listing.Entry{{Key: "tui/f.txt", Name: "f.txt"}}
	b.applyView()
	b.grid.Marks[0] = true
	pumpEvents(t, app)
	b.copyMarked()
	if len(b.clip) != 1 || b.clip[0].key != "tui/f.txt" || b.clip[0].bucket != "bkt" {
		t.Fatalf("copy must carry a slash-free object key, got %+v", b.clip)
	}
	if !b.toastOk || !strings.Contains(b.toast, "copied 1") {
		t.Fatalf("copy must toast the count, got %q", b.toast)
	}
}

// TestMarkSurvivalLaw pins the mark set across re-lists: a same-view
// re-list keeps the TRUE marks (by key — a listing landing mid-batch must
// not drop the batch, whatever the new listing's order) and never marks
// the selected row. The first A1 battery walk found the opposite:
// applyView read the batch through MarkedRows, whose selected-row
// fallback is the verbs' "acts on what you see" law, so every re-list
// marked the selection — and Del on a freshly selected row asked about
// the row selected before it, c copied the wrong file. A view change
// drops the batch with its rows.
func TestMarkSurvivalLaw(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	waitRows(t, app, b, 4) // docs, alpha.txt, beta.bin, gamma.md
	if got := b.grid.MarkedRows(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("an unmarked listing acts on the selected row only: %v", got)
	}
	app.handle(KeyEvent{Key: KeyF5}) // a re-list alone marks nothing
	waitRows(t, app, b, 4)
	if len(b.grid.MarkedRows()) != 1 || b.grid.MarkedRows()[0] != 0 || len(b.grid.Marks) != 0 {
		t.Fatalf("a re-list must not turn the selection into a mark: marks=%v rows=%v", b.grid.Marks, b.grid.MarkedRows())
	}
	// Space marks the selected row and advances — two marks: docs and
	// alpha.txt, the selection landing on beta.bin.
	app.handle(KeyEvent{Key: KeyRune, Rune: ' '})
	app.handle(KeyEvent{Key: KeyRune, Rune: ' '})
	if got := b.grid.MarkedRows(); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("two Space presses must mark two rows in order: %v", got)
	}
	// A file written outside the app lands between the marked files on the
	// next re-list: the batch survives BY KEY while its indexes move.
	if err := os.WriteFile(filepath.Join(root, "aaa.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	app.handle(KeyEvent{Key: KeyF5})
	waitRows(t, app, b, 5)
	if len(b.grid.Marks) != 2 || !b.grid.Marks[0] || !b.grid.Marks[2] {
		t.Fatalf("the batch must follow its keys (docs 0, alpha.txt 2): marks=%v rows=%s", b.grid.Marks, rowNames(b))
	}
	// A view change drops the batch: the descent lists docs alone.
	app.handle(KeyEvent{Key: KeyHome})
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	if len(b.grid.Marks) != 0 {
		t.Fatalf("a view change must drop the batch: marks=%v", b.grid.Marks)
	}
	// The law the walk pressed: back at the root with nothing marked, a
	// freshly selected row is Del's one victim — never the row selected
	// before it.
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 5)
	app.handle(KeyEvent{Key: KeyEnd}) // gamma.md
	if nameOf(b, b.grid.Sel) != "gamma.md" {
		t.Fatalf("End must seat the last row, got %q", nameOf(b, b.grid.Sel))
	}
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if len(ask.keys) != 1 || !strings.HasSuffix(ask.keys[0], "gamma.md") || !strings.HasSuffix(ask.target, "gamma.md") {
		t.Fatalf("Del must name the selected row, got %+v", ask)
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must close the window")
	}
}

func TestBrowserNoSources(t *testing.T) {
	app, b, _ := newTestBrowser(t, nil)
	if b.toast == "" || b.toastOk || !strings.Contains(b.toast, "No sources yet") {
		t.Fatalf("empty registry must greet with a hint, got %q ok=%v", b.toast, b.toastOk)
	}
	waitLegacy(t, app, b, 0) // an empty (absent) profiles.json counts 0: the hint stays generic
	if !strings.Contains(b.toast, "seats the profiles.json sources") || !strings.Contains(b.toast, ":source-new adds one") {
		t.Fatalf("a zero count must keep the generic hint (the editor first, the legacy import second), got %q", b.toast)
	}
	if FindText(draw(t, app, b), "No sources yet") < 0 {
		t.Fatal("the empty hint must reach the frame")
	}
	// Keying an engine verb with no source must refuse, not panic.
	app.handle(key('u'))
	if app.TopModal() != nil || b.toast != "no source selected" {
		t.Fatalf("upload prompt must not open without a source: modal=%v toast=%q", app.TopModal(), b.toast)
	}
	app.handle(KeyEvent{Key: KeyDelete})
	if app.TopModal() != nil || b.toast != "nothing selected" {
		t.Fatalf("delete must refuse with nothing selected: modal=%v toast=%q", app.TopModal(), b.toast)
	}
	// The legacy bridge is honest about an empty CLI-era store too.
	enterCommand(t, app, "import-legacy")
	if got := waitToast(t, app, b, "no legacy sources found in profiles.json"); b.toastOk {
		t.Fatalf("import with no legacy store must warn, got %q ok=%v", got, b.toastOk)
	}
	if len(b.sources) != 0 {
		t.Fatalf("nothing may be seated from an empty store, got %d", len(b.sources))
	}
}

// TestLegacyImport pins the bridge from the CLI era: the TUI never seeds
// profiles.json silently (the CLI did), the hint names the on-disk
// count, and :import-legacy seats every source in the SESSION registry
// (SaveSource) — the user saves to a profile file when ready.
func TestLegacyImport(t *testing.T) {
	root := t.TempDir()
	seedFiles(t, root)
	cfg := t.TempDir()
	blob, err := json.Marshal(map[string]any{
		"sources": []profile.Source{{ID: "lab", Name: "lab", Type: profile.TypeLocal, LocalRoot: root}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "profiles.json"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	testEnvAt(t, cfg)
	app, b, _ := bootBrowser(t, nil)

	waitLegacy(t, app, b, 1) // the count lands off-loop and re-words the hint
	if !strings.Contains(b.toast, "seats 1 source from profiles.json") || b.toastOk {
		t.Fatalf("the hint must name the on-disk count, got %q ok=%v", b.toast, b.toastOk)
	}
	if len(b.sources) != 0 {
		t.Fatal("profiles.json must never seat a source silently")
	}
	enterCommand(t, app, "import-legacy")
	got := waitToast(t, app, b, "imported 1 source")
	if !b.toastOk || !strings.Contains(got, "session only") {
		t.Fatalf("the import toast must say what happened and where, got %q ok=%v", got, b.toastOk)
	}
	waitRows(t, app, b, 4)
	if !b.seated() || len(b.sources) != 1 || b.sources[0].Name != "lab" {
		t.Fatalf("the import must seat the legacy source: seated=%v sources=%+v", b.seated(), b.sources)
	}
	if b.legacyN != 0 {
		t.Fatalf("a seated legacy source is no longer pending, got %d", b.legacyN)
	}
	// A second import re-saves the same source: same name, same seat.
	b.toast = ""
	enterCommand(t, app, "import-legacy")
	waitToast(t, app, b, "imported 1 source")
	waitRows(t, app, b, 4)
	if len(b.sources) != 1 {
		t.Fatalf("re-import must not duplicate, got %d", len(b.sources))
	}
}

// TestDeleteCountThenAct pins the Delete Window's ladder on real S3 wire:
// Delete stays unarmed until the service's count lands (no count, no
// delete), the armed window shows what would go, and above the force
// threshold the act needs the typed "delete" — the service's own L2 name
// (typed confirmation (force) required), demanded by the terminal face
// whatever the typing switch says — with the walk total legible as a count.
func TestDeleteCountThenAct(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "small.txt", "s")
	for i := range 51 {
		fake.Seed("bkt", fmt.Sprintf("many/f%02d.txt", i), "m")
	}
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 2) // many/, small.txt

	// Unarmed: Enter on Delete before the count lands is a no-op.
	walkTo(t, app, b, "small.txt")
	app.handle(KeyEvent{Key: KeyDelete})
	if lines := draw(t, app, b); FindText(lines, "Counting") < 0 || FindText(lines, "s3://bkt/small.txt") < 0 {
		t.Fatalf("the window must name its victim and say it counts until the preview lands: %q", lines)
	}
	app.handle(KeyEvent{Key: KeyTab}) // focus → Delete
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil {
		t.Fatal("an unarmed Delete must not close the window")
	}
	if len(fake.Keys("bkt")) != 52 {
		t.Fatalf("an unarmed Delete must delete nothing, got %d keys", len(fake.Keys("bkt")))
	}
	ask := waitReady(t, app)
	if ask.typed || ask.l2 || len(ask.modes) != 0 || strings.Join(ask.stats, " ") != "1 object(s) "+string(glSep)+" 1 B" {
		t.Fatalf("a single object must arm without the typed word, got %+v", ask)
	}
	app.handle(KeyEvent{Key: KeyEnter}) // focus still on Delete
	waitToast(t, app, b, "Deleted 1 object")
	waitRows(t, app, b, 1)
	if keys := fake.Keys("bkt"); len(keys) != 51 || keys[0] != "many/f00.txt" {
		t.Fatalf("the small delete must remove exactly small.txt, got %d keys", len(keys))
	}

	// L2: 51 objects behind one folder — the typed escalation, the walk
	// total read as a count.
	walkTo(t, app, b, "many")
	app.handle(KeyEvent{Key: KeyDelete})
	ask = waitReady(t, app)
	if !ask.l2 || !ask.typed || ask.word != "delete" ||
		strings.Join(ask.stats, " ") != "1 folder(s) "+string(glSep)+" 51 object(s) in all "+string(glSep)+" 51 B" {
		t.Fatalf("a 51-object folder must demand the typed escalation, got %+v", ask)
	}
	lines := draw(t, app, b)
	if FindText(lines, `Type "delete" to confirm:`) < 0 || FindText(lines, "51 object(s) in all") < 0 {
		t.Fatalf("the escalated window must show its counts and the typed demand: %q", lines)
	}
	// The landed facts seat the keys on the typed input; Backtab walks them
	// to Delete, whose Enter refuses while the word is missing.
	if ask.cur != len(ask.modes) || ask.dlg.focusBtn != -1 {
		t.Fatalf("the typed input must take the keys when the facts land, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyBacktab})
	if ask.cur != -1 || ask.dlg.focusBtn != 1 {
		t.Fatalf("Backtab off the input must seat Delete, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil || len(fake.Keys("bkt")) != 51 {
		t.Fatal("Delete without the typed word must refuse and keep the window")
	}
	typeKeys(t, app, "dele") // the word routes into the input from a button too
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil || len(fake.Keys("bkt")) != 51 {
		t.Fatal("a partial word must refuse too")
	}
	typeKeys(t, app, "te")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 0)
	if !b.toastOk || !strings.Contains(b.toast, "Deleted 52 object") {
		t.Fatalf("the typed L2 must toast the folder's count, got %q ok=%v", b.toast, b.toastOk)
	}
	if keys := fake.Keys("bkt"); len(keys) != 0 {
		t.Fatalf("the typed L2 must delete the folder's 51 objects, got %d left", len(keys))
	}
	// Both deletes rode the wire: small.txt, the 51 objects and the
	// folder's own marker key (delete-only marker inclusion — a no-op
	// on a store that never had one, a ghost-row cure on one that did).
	if del := fake.DeletedKeys(); len(del) != 53 {
		t.Fatalf("both deletes must ride the wire (53 keys), got %d: %v", len(del), del)
	}

	// The count-phase cancel: Esc while counting closes the window and
	// the late verdict lands nowhere.
	fake.Seed("bkt", "late.txt", "l")
	app.handle(KeyEvent{Key: KeyF5})
	waitRows(t, app, b, 1)
	app.handle(KeyEvent{Key: KeyDelete})
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must cancel the window while it counts")
	}
	pumpEvents(t, app)
	if len(fake.Keys("bkt")) != 1 {
		t.Fatal("a canceled window must never delete")
	}
}

// TestTransferConflictPolicy pins the desktop's per-file conflict dialog
// on a real local engine: a destination that already exists is never
// overwritten silently — the dialog lists every collision with both
// sides' facts and every row checked, Cancel is the safe default, o/s/r
// answer the row under the cursor, O/S/R answer the checked rows, and
// Start carries every row's decision to the wire (the occupant stays
// on skip, is replaced on overwrite, is kept beside the newcomer on
// rename).
func TestTransferConflictPolicy(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	src := t.TempDir()
	p := filepath.Join(src, "alpha.txt")
	if err := os.WriteFile(p, []byte("REPLACED!"), 0o644); err != nil {
		t.Fatal(err)
	}
	occupant := filepath.Join(root, "alpha.txt")
	const one = "1 file(s) already exist at the destination"

	// pick opens the dialog for p and answers it with the keys typed,
	// then Start (one Tab past the focused Cancel).
	pick := func(keys ...KeyEvent) {
		waitModal(t, app, one)
		for _, k := range keys {
			app.handle(k)
		}
		app.handle(KeyEvent{Key: KeyTab})
		app.handle(KeyEvent{Key: KeyEnter})
	}

	// Cancel: the safe default (the first button, where Enter lands) —
	// nothing moves. The conflict verdict lands off-loop, so every leg
	// waits for the dialog before keying.
	b.upload(p)
	m := waitModal(t, app, one)
	if got := strings.Join(buttonLabels(m), ","); got != "Cancel,Start" {
		t.Fatalf("the per-file conflict dialog is Cancel / Start, got %s", got)
	}
	lines := draw(t, app, b)
	for _, want := range []string{"These files already exist at the destination", "alpha.txt", "[x]", "Overwrite", "9 B", "12 B", "1 Overwrite " + glSep + " 0 Skip " + glSep + " 0 Rename"} {
		if FindText(lines, want) < 0 {
			t.Fatalf("conflict dialog missing %q: %q", want, lines)
		}
	}
	app.handle(KeyEvent{Key: KeyEnter}) // Cancel
	if app.TopModal() != nil || len(b.xfer) != 0 {
		t.Fatalf("Cancel must close the dialog and start nothing: modal=%v rows=%d", app.TopModal(), len(b.xfer))
	}
	pumpEvents(t, app)
	if data, _ := os.ReadFile(occupant); string(data) != strings.Repeat("x", 12) {
		t.Fatalf("Cancel must leave the occupant intact, got %q", data)
	}

	// s on the cursor row: skip — the transfer runs and keeps the occupant.
	b.upload(p)
	pick(key('s'))
	if lines = draw(t, app, b); FindText(lines, "0 Overwrite "+glSep+" 1 Skip") >= 0 {
		t.Fatal("the dialog must be closed once Start fired")
	}
	x := waitXfer(t, app, b, 0)
	if x.Err != "" || !x.Done {
		t.Fatalf("a skipped transfer still settles, got %+v", x)
	}
	waitRows(t, app, b, 4)
	if data, _ := os.ReadFile(occupant); string(data) != strings.Repeat("x", 12) {
		t.Fatalf("skip must keep the occupant, got %q", data)
	}

	// o: the only road that replaces.
	b.upload(p)
	pick(key('o'))
	x = waitXfer(t, app, b, 1)
	if x.Err != "" || !x.Done {
		t.Fatalf("overwrite transfer verdict wrong: %+v", x)
	}
	waitRows(t, app, b, 4)
	if data, _ := os.ReadFile(occupant); string(data) != "REPLACED!" {
		t.Fatalf("overwrite must replace the occupant, got %q", data)
	}

	// r: both stay.
	b.upload(p)
	pick(key('r'))
	x = waitXfer(t, app, b, 2)
	if x.Err != "" || !x.Done {
		t.Fatalf("rename transfer verdict wrong: %+v", x)
	}
	waitRows(t, app, b, 5)
	if data, _ := os.ReadFile(occupant); string(data) != "REPLACED!" {
		t.Fatalf("rename must keep the occupant, got %q", data)
	}
	if n := strings.Count(rowNames(b), "alpha"); n != 2 {
		t.Fatalf("rename must land a second alpha row, got %s", rowNames(b))
	}

	// Two collisions in one transfer: the capitals answer the checked
	// rows in bulk, the lowercase keys only the row under the cursor,
	// and each row's decision rides the wire on its own key.
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.MkdirAll(filepath.Join(root, "pair"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(src, "pair"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "pair", name), []byte("OLD-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "pair", name), []byte("NEW-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b.upload(filepath.Join(src, "pair"))
	const two = "2 file(s) already exist at the destination"
	if m = waitModal(t, app, two); m.focusBtn != 0 || strings.Join(buttonLabels(m), ",") != "Cancel,Start" {
		t.Fatalf("the conflict dialog's default must be Cancel (Enter alone starts nothing): focus=%d buttons=%v", m.focusBtn, buttonLabels(m))
	}
	lines = draw(t, app, b)
	for _, want := range []string{"pair/a.txt", "pair/b.txt", "2 Overwrite " + glSep + " 0 Skip " + glSep + " 0 Rename"} {
		if FindText(lines, want) < 0 {
			t.Fatalf("two-row conflict dialog missing %q: %q", want, lines)
		}
	}
	app.handle(key('S')) // every checked row → skip
	if lines = draw(t, app, b); FindText(lines, "0 Overwrite "+glSep+" 2 Skip "+glSep+" 0 Rename") < 0 {
		t.Fatalf("S must apply skip to the checked rows: %q", lines)
	}
	app.handle(KeyEvent{Key: KeyDown}) // cursor → b.txt
	app.handle(key('o'))               // only that row → overwrite
	if lines = draw(t, app, b); FindText(lines, "1 Overwrite "+glSep+" 1 Skip "+glSep+" 0 Rename") < 0 {
		t.Fatalf("o must answer the cursor row alone: %q", lines)
	}
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	x = waitXfer(t, app, b, 3)
	if x.Err != "" || !x.Done {
		t.Fatalf("two-row transfer verdict wrong: %+v", x)
	}
	waitRows(t, app, b, 6)
	if data, _ := os.ReadFile(filepath.Join(root, "pair", "a.txt")); string(data) != "OLD-a.txt" {
		t.Fatalf("the skipped row must keep its occupant, got %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "pair", "b.txt")); string(data) != "NEW-b.txt" {
		t.Fatalf("the overwrite row must be replaced, got %q", data)
	}
}

// A toast's time box ends on the tick — and the frame must follow it: an
// idle face redraws when the status line drops the toast (a cleared toast
// with no repaint would linger until the next key).
func TestToastExpiryRepaints(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	pumpEvents(t, app)
	b.flash("a note", true)
	b.toastT = time.Now().Add(-toastTTL - time.Second)
	app.dirty = false
	b.onMsg(AppMsg{Kind: MsgTick})
	if b.toast != "" || !app.dirty {
		t.Fatalf("the expired toast must clear and mark the frame dirty: toast=%q dirty=%v", b.toast, app.dirty)
	}
	b.flash("another", false)
	app.dirty = false
	b.onMsg(AppMsg{Kind: MsgTick}) // a live toast: nothing to repaint for
	if b.toast != "another" || app.dirty {
		t.Fatalf("a live toast must neither clear nor repaint: toast=%q dirty=%v", b.toast, app.dirty)
	}
}

// The resting status line of an EMPTY rail is the greeting — once any
// toast has expired the face still says how to seat a source; the key
// hints name verbs that would all refuse there (TUI-27: the language
// switch's own toast expired onto the hints). A face with a source keeps
// the hints — etiquette_test.go's sweep pins them.
func TestEmptyRailRestingStatusIsTheGreeting(t *testing.T) {
	app, b, _ := newTestBrowser(t, nil)
	pumpEvents(t, app)
	if len(b.sources) != 0 || !strings.HasPrefix(b.toast, "No sources yet") {
		t.Fatalf("a fresh session must greet on an empty rail: sources=%d toast=%q", len(b.sources), b.toast)
	}
	b.flash(string(glCheck)+" Settings saved", true) // any toast stands over the greeting for its time
	if lines := draw(t, app, b); FindText(lines, "Settings saved") < 0 {
		t.Fatalf("a live toast owns the status line:\n%s", strings.Join(lines, "\n"))
	}
	b.toastT = time.Now().Add(-toastTTL - time.Second)
	b.onMsg(AppMsg{Kind: MsgTick})
	if b.toast != "" {
		t.Fatalf("the toast must expire, got %q", b.toast)
	}
	lines := draw(t, app, b)
	if FindText(lines, "No sources yet") < 0 || FindText(lines, ":source-new adds one") < 0 || FindText(lines, "f1 help") >= 0 {
		t.Fatalf("an empty rail's resting status line must be the greeting, never the key hints:\n%s", strings.Join(lines, "\n"))
	}
	// the legacy count reaches the resting line live, with no re-flash
	b.legacyN = 3
	if lines = draw(t, app, b); FindText(lines, "3 sources from profiles.json") < 0 {
		t.Fatalf("the counted greeting must reach the resting line:\n%s", strings.Join(lines, "\n"))
	}
}
