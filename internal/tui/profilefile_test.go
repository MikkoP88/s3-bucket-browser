package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The profile file — the desktop's File menu verbs in the terminal's
// grammar, on the production boot wiring: the header's session marker
// and its tones, New's password law and its refusal over session sources
// (the service's whole message on the status line, the dialog kept under
// it), Save As adopting the session sources (the face's own password
// refusal before the service moves anything, the extension appended, the
// file on disk), Open's verdicts (a wrong password stays under the
// message; the right one seats the container), the path picker's list,
// and the close ladder over a dirty container and unsaved session
// sources.

// askOf answers the top dialog once it is the wanted one, with its form
// payload.
func askOf(t *testing.T, app *App, title string) (*Dialog, *formAsk) {
	t.Helper()
	m := waitModal(t, app, title)
	ask, ok := m.Data.(*formAsk)
	if !ok {
		t.Fatalf("the %q dialog's payload is %T", title, m.Data)
	}
	return m, ask
}

// waitAsk polls until the form's verb lands (busy clears).
func waitAsk(t *testing.T, app *App, ask *formAsk) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if !ask.busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the form's verb never landed")
}

// releaseProfileFile drops any open container before the rig's config
// dir goes away: the container's cross-process lock is an open handle on
// the lock file, and a held handle fails the dir's removal.
func releaseProfileFile(t *testing.T, svc *api.App) {
	t.Helper()
	t.Cleanup(func() { _ = svc.CloseProfileFile(true) })
}

// assertMarker pins the header's marker: its text, its row (the header)
// and its tone (a warning for anything unsaved, a fact otherwise).
func assertMarker(t *testing.T, app *App, b *Browser, want string, tone Style) {
	t.Helper()
	if got := b.pfMarker(); got != want {
		t.Fatalf("the marker must read %q, got %q (state %+v)", want, got, b.pf)
	}
	lines := draw(t, app, b)
	if y := FindText(lines, want); y != 0 {
		t.Fatalf("the marker %q must sit on the header row, found at %d:\n%s", want, y, strings.Join(lines, "\n"))
	}
	s := app.Screen()
	x := cellIndexOf(t, s, 0, want)
	if x < 0 {
		t.Fatalf("the marker %q has no cells on the header:\n%s", want, strings.Join(lines, "\n"))
	}
	if got := s.Cell(x, 0).Style; got != tone {
		t.Fatalf("the marker %q must paint in the %v tone, got %v", want, tone, got)
	}
}

func TestProfileFileSessionSources(t *testing.T) {
	app, b, svc, root := newLocalBrowser(t)
	releaseProfileFile(t, svc)
	waitRows(t, app, b, 4)
	cfg := os.Getenv("S3B_CONFIG")
	if cfg == "" {
		t.Fatal("the rig must point S3B_CONFIG at a scratch dir")
	}
	saved := filepath.Join(cfg, "profile"+profileFileExt)

	// Session-only sources: the header's marker says so — a warning, not
	// a fact.
	assertMarker(t, app, b, string(glDot)+" 1 unsaved source", stWarn())

	// New is refused while session sources exist: the service's own
	// message, wrapped whole on the status line, the dialog kept under
	// it, the session untouched.
	b.promptProfileNew()
	m, ask := askOf(t, app, "New profile file"+glyphEllipsis)
	if strings.Join(buttonLabels(m), ",") != "Cancel,Create" || labelsOf(ask.form.Fields) != "Name,Password,Repeat password" || m.focusBtn != -1 {
		t.Fatalf("New profile file: %v %s focus=%d", buttonLabels(m), labelsOf(ask.form.Fields), m.focusBtn)
	}
	if fd := ask.form.FocusedField(); fd == nil || fd.Label != "Name" || fd.Value() != "work" {
		t.Fatalf("the keys must open on the name with its default, got %v", fd)
	}
	app.handle(KeyEvent{Key: KeyTab})
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyTab})
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyEnter})
	if !ask.busy || ask.status != "Creating"+glyphEllipsis || ask.ok {
		t.Fatalf("Create in flight must rest the form under its note, got busy=%v %q ok=%v", ask.busy, ask.status, ask.ok)
	}
	// A resting form hears no key — Esc too: the verdict is a bounded
	// step away, and the typed values must outlive it.
	app.handle(KeyEvent{Key: KeyEsc})
	typeKeys(t, app, "zz")
	if app.TopModal() != m || ask.form.Fields[0].Value() != "work" {
		t.Fatal("a verb in flight must keep the dialog up and its fields as typed")
	}
	waitAsk(t, app, ask)
	refused := "1 unsaved session source(s) exist " + glDash + " save them first (Save profile file as" + glyphEllipsis + ") or close the session"
	if app.TopModal() != m || ask.ok || ask.busy || ask.status != refused {
		t.Fatalf("a refused New must stay on the status line with the dialog kept, got top=%v ok=%v busy=%v %q", app.TopModal(), ask.ok, ask.busy, ask.status)
	}
	// The message wraps (two rows at the dialog's width) and the dialog
	// grew with it: never cut into a lie.
	if len(ask.lines) != 2 || m.Height != ask.baseH+1 {
		t.Fatalf("a two-row status must grow the dialog one row, got %d lines height=%d base=%d", len(ask.lines), m.Height, ask.baseH)
	}
	if lines := draw(t, app, b); FindText(lines, "save them first") < 0 || FindText(lines, "or close the session") < 0 {
		t.Errorf("the service's whole message must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must close the refused dialog")
	}
	if b.pf.Open || b.pf.SourceCount != 1 {
		t.Fatalf("a refused New must leave the session as it was, got %+v", b.pf)
	}

	// Ctrl+S over session sources runs Save As (the desktop's fix for
	// "cannot save without creating New Profile first"): the destination
	// defaults to the config folder, and Save without a password is the
	// face's own refusal — before the service moves anything — with the
	// keys on the password and the dialog kept.
	b.saveProfile()
	m, ask = askOf(t, app, "Save profile file as"+glyphEllipsis)
	if strings.Join(buttonLabels(m), ",") != "Cancel,Save" || labelsOf(ask.form.Fields) != "Path,New password" {
		t.Fatalf("Save profile file as: %v %s", buttonLabels(m), labelsOf(ask.form.Fields))
	}
	if got := ask.form.Fields[0].Value(); got != saved {
		t.Fatalf("the destination must default to the config folder, got %q", got)
	}
	app.handle(KeyEvent{Key: KeyEnter}) // Path → New password
	app.handle(KeyEvent{Key: KeyEnter}) // submit
	if app.TopModal() != m || ask.ok || ask.busy || ask.status != "a password is required to encrypt the profile file" {
		t.Fatalf("a Save As without a password must be refused on the status line, got top=%v ok=%v busy=%v %q", app.TopModal(), ask.ok, ask.busy, ask.status)
	}
	if fd := ask.form.FocusedField(); fd == nil || fd.Label != "New password" {
		t.Fatalf("the refused Save As must seat the keys on the password, got %v", fd)
	}
	if st := svc.GetProfileFileState(); st.Open {
		t.Fatalf("a face refusal must move nothing in the service, got %+v", st)
	}
	// The password typed, Save lands: the file is on disk under its
	// default name, the header names the container (no dot — nothing is
	// unsaved), and the sources are the session's.
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyEnter})
	waitAsk(t, app, ask)
	if app.TopModal() != nil || !strings.Contains(b.toast, "Profile file saved: profile.s3bprofile") || !b.toastOk {
		t.Fatalf("Save As must close the dialog and say so, got top=%v toast=%q", app.TopModal(), b.toast)
	}
	want := api.ProfileFileState{Open: true, Name: "profile", Path: saved, SourceCount: 1}
	if b.pf != want {
		t.Fatalf("the marker state must be the saved container, got %+v want %+v", b.pf, want)
	}
	if data, err := os.ReadFile(saved); err != nil || len(data) == 0 {
		t.Fatalf("the profile file must be on disk: %v", err)
	}
	assertMarker(t, app, b, "profile: profile", stInfo())
	if srcs, err := svc.ListSources(); err != nil || len(srcs) != 1 || srcs[0].Name != "lab" {
		t.Fatalf("the saved container must hold the session's source, got %+v (%v)", srcs, err)
	}

	// Ctrl+S on the saved container saves in place.
	b.toast = ""
	b.saveProfile()
	waitToast(t, app, b, "Profile file saved")
	if !b.toastOk || b.pf.Dirty {
		t.Fatalf("an in-place save must land clean, got %q dirty=%v", b.toast, b.pf.Dirty)
	}

	// A source saved into the open container marks it dirty — the
	// header's dot — and Close asks first: Cancel (focused) and Esc keep
	// it; saved, Close needs no confirm and the container and its sources
	// go away together (the session was adopted into it).
	if err := svc.SaveSource(profile.Source{ID: "lab2", Name: "lab2", Type: profile.TypeLocal, LocalRoot: root}); err != nil {
		t.Fatal(err)
	}
	b.refreshSources()
	assertMarker(t, app, b, "profile: profile "+string(glDot), stWarn())
	b.closeProfile()
	m = waitModal(t, app, "Close profile file")
	if m.focusBtn != 0 || strings.Join(buttonLabels(m), ",") != "Cancel,Discard & close" {
		t.Fatalf("Close over a dirty container: %v focus=%d", buttonLabels(m), m.focusBtn)
	}
	if lines := draw(t, app, b); FindText(lines, "The profile file has unsaved changes.") < 0 || FindText(lines, "Close anyway and discard them?") < 0 {
		t.Errorf("the confirm must carry the desktop's message:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil || !b.pf.Open || !b.pf.Dirty || len(b.sources) != 2 {
		t.Fatal("Esc must keep the dirty container open")
	}
	b.toast = ""
	b.saveProfile()
	waitToast(t, app, b, "Profile file saved")
	b.toast = ""
	b.closeProfile()
	waitToast(t, app, b, "Profile file closed "+glDash+" back to local sources")
	if b.pf != (api.ProfileFileState{}) || app.TopModal() != nil || !b.toastOk {
		t.Fatalf("a clean close must leave no container and no dialog, got %+v top=%v toast=%q", b.pf, app.TopModal(), b.toast)
	}
	if len(b.sources) != 0 || b.seated() || len(b.grid.Rows) != 0 || b.loading {
		t.Fatalf("a closed container must leave an empty rail and no stale listing: sources=%d seated=%v rows=%d loading=%v", len(b.sources), b.seated(), len(b.grid.Rows), b.loading)
	}
	if lines := draw(t, app, b); FindText(lines, "alpha.txt") >= 0 || FindText(lines, "profile:") >= 0 {
		t.Errorf("nothing of the container may stay on the frame:\n%s", strings.Join(lines, "\n"))
	}

	// Open: the path defaults to the config folder; a wrong password is
	// the service's indistinguishable-by-design message on the status
	// line with the dialog kept and the typed path under it; the right
	// one seats the container and its listing.
	b.promptProfileOpen()
	m, ask = askOf(t, app, "Open profile file"+glyphEllipsis)
	if strings.Join(buttonLabels(m), ",") != "Cancel,Open" || labelsOf(ask.form.Fields) != "Path,Password" || ask.form.Fields[0].Value() != saved {
		t.Fatalf("Open profile file: %v %s %q", buttonLabels(m), labelsOf(ask.form.Fields), ask.form.Fields[0].Value())
	}
	app.handle(KeyEvent{Key: KeyTab})
	typeKeys(t, app, "wrong")
	app.handle(KeyEvent{Key: KeyEnter})
	waitAsk(t, app, ask)
	if app.TopModal() != m || ask.ok || ask.status != "wrong password or corrupted profile file" {
		t.Fatalf("a wrong password must stay on the status line, got top=%v ok=%v %q", app.TopModal(), ask.ok, ask.status)
	}
	if b.pf.Open {
		t.Fatal("a refused open must leave no container")
	}
	if lines := draw(t, app, b); FindText(lines, "wrong password or corrupted profile file") < 0 {
		t.Errorf("the refusal must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	for range len("wrong") {
		app.handle(KeyEvent{Key: KeyBackspace})
	}
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyEnter})
	waitAsk(t, app, ask)
	waitToast(t, app, b, "Opened: profile.s3bprofile")
	if app.TopModal() != nil || !b.toastOk {
		t.Fatalf("Open must close the dialog and say so, got top=%v toast=%q", app.TopModal(), b.toast)
	}
	want.SourceCount = 2
	if b.pf != want {
		t.Fatalf("the opened container must be the marker's truth, got %+v want %+v", b.pf, want)
	}
	waitRows(t, app, b, 4)
	if !b.seated() || b.sources[b.sel].Name != "lab" {
		t.Fatalf("Open must seat the container's first source, got %v sel=%d", b.sources, b.sel)
	}
	assertMarker(t, app, b, "profile: profile", stInfo())

	// Close with unsaved session sources asks too — the count is in the
	// message — and Discard & close clears them; nothing on disk moves.
	b.toast = ""
	b.closeProfile()
	waitToast(t, app, b, "Profile file closed")
	if err := svc.SaveSource(profile.Source{ID: "lab", Name: "lab", Type: profile.TypeLocal, LocalRoot: root}); err != nil {
		t.Fatal(err)
	}
	b.refreshSources()
	assertMarker(t, app, b, string(glDot)+" 1 unsaved source", stWarn())
	b.closeProfile()
	m = waitModal(t, app, "Close profile file")
	if m.focusBtn != 0 || strings.Join(buttonLabels(m), ",") != "Cancel,Discard & close" {
		t.Fatalf("Close over unsaved session sources: %v focus=%d", buttonLabels(m), m.focusBtn)
	}
	if lines := draw(t, app, b); FindText(lines, "There are 1 unsaved session source(s).") < 0 {
		t.Errorf("the confirm must count the unsaved sources:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyTab})
	b.toast = ""
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "Profile file closed "+glDash+" back to local sources")
	if b.pf != (api.ProfileFileState{}) || len(b.sources) != 0 {
		t.Fatalf("a forced close must clear the session sources, got %+v sources=%d", b.pf, len(b.sources))
	}
	if _, err := os.Stat(saved); err != nil {
		t.Fatalf("closing must touch nothing on disk: %v", err)
	}
}

func TestProfileFileNewSaveAsAndPicker(t *testing.T) {
	root := t.TempDir()
	seedFiles(t, root)
	app, b, svc := newTestBrowser(t, nil)
	releaseProfileFile(t, svc)
	cfg := os.Getenv("S3B_CONFIG")
	if cfg == "" {
		t.Fatal("the rig must point S3B_CONFIG at a scratch dir")
	}
	files := filepath.Join(cfg, "files")
	if err := os.MkdirAll(files, 0o755); err != nil {
		t.Fatal(err)
	}
	if b.pfMarker() != "" {
		t.Fatalf("a fresh session has nothing to mark, got %q", b.pfMarker())
	}

	// The password law: no password keeps the dialog with the keys on
	// Password; a mistyped repeat keeps it on Repeat password.
	b.promptProfileNew()
	m, ask := askOf(t, app, "New profile file"+glyphEllipsis)
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() != m || ask.ok || ask.status != "A password is required to encrypt the profile file" || ask.form.FocusedField() != ask.form.Fields[1] {
		t.Fatalf("an empty password must be refused on the status line with the keys on Password, got %q focus=%v", ask.status, ask.form.FocusedField())
	}
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyTab})
	typeKeys(t, app, "hunter3")
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() != m || ask.ok || ask.status != "Passwords do not match" || ask.form.FocusedField() != ask.form.Fields[2] {
		t.Fatalf("a mistyped repeat must be refused with the keys on Repeat password, got %q focus=%v", ask.status, ask.form.FocusedField())
	}
	if lines := draw(t, app, b); FindText(lines, "Passwords do not match") < 0 {
		t.Errorf("the refusal must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	for range len("hunter3") {
		app.handle(KeyEvent{Key: KeyBackspace})
	}
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyEnter})
	waitAsk(t, app, ask)
	waitToast(t, app, b, "Profile file created")
	if app.TopModal() != nil || !b.toastOk || b.pf != (api.ProfileFileState{Open: true, Name: "work"}) {
		t.Fatalf("Create must close the dialog, name the container and mark it, got top=%v toast=%q pf=%+v", app.TopModal(), b.toast, b.pf)
	}
	assertMarker(t, app, b, "profile: work", stInfo())

	// Ctrl+S on a never-saved container runs Save As: the default names
	// the container in the config folder, the extension is appended to a
	// typed path, and the file lands where the path says.
	b.toast = ""
	b.saveProfile()
	_, ask = askOf(t, app, "Save profile file as"+glyphEllipsis)
	if want := filepath.Join(cfg, "work"+profileFileExt); ask.form.Fields[0].Value() != want {
		t.Fatalf("Save As must default to the container's name in the config folder, got %q", ask.form.Fields[0].Value())
	}
	dst := filepath.Join(files, "team")
	ask.form.Fields[0].SetValue(dst)
	app.handle(KeyEvent{Key: KeyTab})
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyEnter})
	waitAsk(t, app, ask)
	waitToast(t, app, b, "Profile file saved: team.s3bprofile")
	if app.TopModal() != nil || !b.toastOk {
		t.Fatalf("Save As must close the dialog and say so, got top=%v toast=%q", app.TopModal(), b.toast)
	}
	team := dst + profileFileExt
	if data, err := os.ReadFile(team); err != nil || len(data) == 0 {
		t.Fatalf("the extension must be appended and the file written: %v", err)
	}
	want := api.ProfileFileState{Open: true, Name: "work", Path: team}
	if b.pf != want {
		t.Fatalf("Save As must keep the container's name and take the path, got %+v want %+v", b.pf, want)
	}
	assertMarker(t, app, b, "profile: work", stInfo())

	// A source saved into the container marks it dirty; Ctrl+S saves in
	// place and the dot goes.
	if err := svc.SaveSource(profile.Source{ID: "s1", Name: "s1", Type: profile.TypeLocal, LocalRoot: root}); err != nil {
		t.Fatal(err)
	}
	b.refreshSources()
	b.dial(0)
	waitRows(t, app, b, 4)
	assertMarker(t, app, b, "profile: work "+string(glDot), stWarn())
	b.toast = ""
	b.saveProfile()
	waitToast(t, app, b, "Profile file saved")
	assertMarker(t, app, b, "profile: work", stInfo())

	// The path picker: Down lists ".." and the *.s3bprofile files beside
	// the typed path (the lock file never shows), Enter seats a file whole
	// and a folder with its trailing separator, ".." walks up.
	b.promptProfileOpen()
	_, ask = askOf(t, app, "Open profile file"+glyphEllipsis)
	path := ask.form.Fields[0]
	path.SetValue(team)
	app.handle(KeyEvent{Key: KeyDown})
	if !path.drop || strings.Join(path.Choices, ",") != upDir+",team.s3bprofile" {
		t.Fatalf("the picker must list .. and the profile files beside the typed path, got drop=%v %v", path.drop, path.Choices)
	}
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(KeyEvent{Key: KeyEnter})
	if path.drop || path.Value() != team {
		t.Fatalf("Enter must seat the listed file whole, got drop=%v %q", path.drop, path.Value())
	}
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(KeyEvent{Key: KeyEnter}) // ".." — the parent, a folder
	if path.Value() != cfg+string(filepath.Separator) {
		t.Fatalf(".. must walk up to the parent folder, got %q", path.Value())
	}
	app.handle(KeyEvent{Key: KeyDown})
	if len(path.Choices) < 2 || path.Choices[0] != upDir || !slices.Contains(path.Choices, "files") {
		t.Fatalf("the config folder must list .. and its folder, got %v", path.Choices)
	}
	down := func() {
		for path.Choices[path.pick] != "files" {
			app.handle(KeyEvent{Key: KeyDown})
		}
	}
	down()
	app.handle(KeyEvent{Key: KeyEnter})
	if path.Value() != files+string(filepath.Separator) {
		t.Fatalf("a listed folder must seat with its trailing separator, got %q", path.Value())
	}
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(KeyEvent{Key: KeyEnter})
	if path.Value() != team {
		t.Fatalf("the file inside the folder must seat whole, got %q", path.Value())
	}
	app.handle(KeyEvent{Key: KeyTab})
	typeKeys(t, app, "hunter2")
	app.handle(KeyEvent{Key: KeyEnter})
	waitAsk(t, app, ask)
	waitToast(t, app, b, "Opened: team.s3bprofile")
	want.SourceCount = 1
	if app.TopModal() != nil || b.pf != want || !b.toastOk {
		t.Fatalf("Open must seat the saved container: top=%v pf=%+v want %+v toast=%q", app.TopModal(), b.pf, want, b.toast)
	}
	waitRows(t, app, b, 4)
	if !b.seated() || b.sources[b.sel].Name != "s1" {
		t.Fatalf("Open must seat the container's source, got %v", b.sources)
	}
}
