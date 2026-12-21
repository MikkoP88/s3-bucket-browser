package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/apitest"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The source editor, the rail verbs and the remove ladder — on the
// production boot wiring: the editor's type pages, the name law, the Test
// and Pick verdicts over the hermetic S3, Save landing on the saved
// source, the new-bucket verb, remove re-homing under the one-root rule,
// and the read-only refusal for a source that is not the seat.

// editorOf answers the top dialog's editor payload.
func editorOf(t *testing.T, app *App) *sourceEdit {
	t.Helper()
	pumpEvents(t, app)
	m := app.TopModal()
	if m == nil {
		t.Fatal("the editor never opened")
	}
	ed, ok := m.Data.(*sourceEdit)
	if !ok {
		t.Fatalf("the top dialog is not a source editor: %q (%T)", m.Title, m.Data)
	}
	return ed
}

// waitEditor polls until the editor's dial lands (busy clears).
func waitEditor(t *testing.T, app *App, ed *sourceEdit) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if !ed.busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the editor's dial never landed")
}

func labelsOf(fields []*Field) string {
	out := make([]string, len(fields))
	for i, fd := range fields {
		out[i] = fd.Label
	}
	return strings.Join(out, ",")
}

// TestSourceEditorTypePages pins the editor's three type pages (the
// desktop's field set per engine), the title and footer grammar (Split
// on a legacy account-wide source only), and the name law — suggested
// from the connection details until typed.
func TestSourceEditorTypePages(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	waitRows(t, app, b, 4)

	b.addSource()
	m := app.TopModal()
	if m.Title != "Add data source" || strings.Join(buttonLabels(m), ",") != "Cancel,Test,Save" {
		t.Fatalf("a new source opens the Add editor with Cancel/Test/Save, got %q %v", m.Title, buttonLabels(m))
	}
	ed := m.Data.(*sourceEdit)
	if got := labelsOf(ed.form.Fields); got != "Name,Type,Bucket,Endpoint URL,Region,Access key ID,Secret access key,Session token,Path-style addressing,Skip TLS verify,Read-only,Accent color" {
		t.Fatalf("the S3 page's fields drifted:\n%s", got)
	}
	if lines := draw(t, app, b); FindText(lines, "Amazon S3 / S3-compatible") < 0 || FindText(lines, "the bucket this source opens") < 0 {
		t.Errorf("the S3 page must show the type and the bucket placeholder:\n%s", strings.Join(lines, "\n"))
	}
	if ed.form.FocusedField() != ed.fName {
		t.Fatalf("the keys must start on the Name field, got %v", ed.form.FocusedField())
	}
	// A verdict belongs to the page it was spoken on: cycling the Type
	// rebuilds the page and the old page's status line goes with it (the
	// no-bucket refusal must not hang over a local folder form).
	ed.setStatus("Bucket is required "+glDash+" an S3 data source is one bucket", false, false)
	ed.form.Focus(ed.fType)
	app.handle(KeyEvent{Key: KeyRight})
	if ed.status != "" || ed.ok || ed.dim || ed.typeOf() != profile.TypeSFTP || len(ed.form.Fields) != 9 {
		t.Fatalf("a type change must retire the old page's verdict with its fields, got %q type=%s fields=%d", ed.status, ed.typeOf(), len(ed.form.Fields))
	}
	if lines := draw(t, app, b); FindText(lines, "Bucket is required") >= 0 {
		t.Errorf("the stale refusal must leave the frame with the old page:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyLeft}) // back to the S3 page for the name law
	// The name law: suggested from the bucket, else the endpoint's host.
	ed.fBucket.SetValue("data-lake")
	ed.applySuggest()
	if ed.fName.Value() != "data-lake" || ed.nameTyped {
		t.Fatalf("the name must follow the bucket until typed, got %q", ed.fName.Value())
	}
	ed.fBucket.SetValue("")
	ed.fEndpoint.SetValue("https://s3.eu-north-1.amazonaws.com")
	ed.applySuggest()
	if ed.fName.Value() != "s3.eu-north-1.amazonaws.com" {
		t.Fatalf("the name must fall back to the endpoint's host, got %q", ed.fName.Value())
	}
	// A typed name stops the suggestion; clearing it re-enables it.
	ed.form.Focus(ed.fName)
	for range len([]rune(ed.fName.Value())) {
		app.handle(KeyEvent{Key: KeyBackspace})
	}
	typeKeys(t, app, "mine")
	if !ed.nameTyped || ed.fName.Value() != "mine" {
		t.Fatalf("typing a name must mark it typed, got %q typed=%v", ed.fName.Value(), ed.nameTyped)
	}
	ed.fBucket.SetValue("other")
	ed.applySuggest()
	if ed.fName.Value() != "mine" {
		t.Fatalf("a typed name must stop the suggestion, got %q", ed.fName.Value())
	}
	for range 4 {
		app.handle(KeyEvent{Key: KeyBackspace})
	}
	if ed.fName.Value() != "" || ed.nameTyped {
		t.Fatalf("clearing the name must re-enable the suggestion, got %q typed=%v", ed.fName.Value(), ed.nameTyped)
	}
	ed.applySuggest()
	if ed.fName.Value() != "other" {
		t.Fatalf("the suggestion must return once the name is empty, got %q", ed.fName.Value())
	}

	// A remote engine's page and its name law: "<host> - <dir>"; the
	// password paints masked.
	ed.fType.Choice = typeIndex(profile.TypeSFTP)
	ed.rebuild()
	if got := labelsOf(ed.form.Fields); got != "Name,Type,Host,Port,Username,Password,Start directory,Read-only,Accent color" {
		t.Fatalf("the SFTP page's fields drifted:\n%s", got)
	}
	ed.fHost.SetValue("files.example.com")
	ed.applySuggest()
	if ed.fName.Value() != "files.example.com" {
		t.Fatalf("the remote name must be the host alone until a directory is set, got %q", ed.fName.Value())
	}
	ed.fRoot.SetValue("/srv/share")
	ed.applySuggest()
	if ed.fName.Value() != "files.example.com - /srv/share" {
		t.Fatalf("the remote name must join host and start directory, got %q", ed.fName.Value())
	}
	ed.fPass.SetValue("hunter2")
	lines := draw(t, app, b)
	if FindText(lines, "hunter2") >= 0 || FindText(lines, strings.Repeat(string(glDot), 7)) < 0 {
		t.Errorf("the password field must paint masked:\n%s", strings.Join(lines, "\n"))
	}

	// The local page: no read-only flag (a local root is the user's own disk).
	ed.fType.Choice = typeIndex(profile.TypeLocal)
	ed.rebuild()
	if got := labelsOf(ed.form.Fields); got != "Name,Type,Folder,Accent color" {
		t.Fatalf("the local page's fields drifted:\n%s", got)
	}
	ed.fLocal.SetValue(filepath.Join(root, "docs"))
	ed.applySuggest()
	if ed.fName.Value() != "docs" {
		t.Fatalf("the local name must be the folder's last segment, got %q", ed.fName.Value())
	}

	// The edit grammar on a stored source: the title names it, the form
	// opens on the stored values, and a typed (stored) name is never
	// re-suggested.
	app.PopModal()
	b.editSource(b.sources[b.sel], true)
	m = app.TopModal()
	if m.Title != "Edit source "+glDash+" lab" || strings.Join(buttonLabels(m), ",") != "Cancel,Test,Save" {
		t.Fatalf("editing a stored local source: %q %v", m.Title, buttonLabels(m))
	}
	ed = m.Data.(*sourceEdit)
	if ed.fLocal.Value() != root || !ed.nameTyped {
		t.Fatalf("the editor must open on the stored source: %q typed=%v", ed.fLocal.Value(), ed.nameTyped)
	}
	if ed.fColor.ValueStyle(ed.fColor) == stPlain() {
		t.Fatal("the accent color row must paint in its own color")
	}
	ed.fLocal.SetValue(filepath.Join(root, "other"))
	ed.applySuggest()
	if ed.fName.Value() != "lab" {
		t.Fatalf("a stored name must never follow the fields, got %q", ed.fName.Value())
	}
	// Split is the legacy account-wide source's one better move only.
	app.PopModal()
	b.editSource(profile.Source{ID: "acct", Name: "acct", Type: profile.TypeS3}, true)
	if got := strings.Join(buttonLabels(app.TopModal()), ","); got != "Cancel,Split per bucket,Test,Save" {
		t.Fatalf("a legacy account-wide source offers Split, got %s", got)
	}
	app.PopModal()
	b.editSource(profile.Source{ID: "one", Name: "one", Type: profile.TypeS3, Bucket: "data"}, true)
	if got := strings.Join(buttonLabels(app.TopModal()), ","); got != "Cancel,Test,Save" {
		t.Fatalf("a bucket-scoped source never offers Split, got %s", got)
	}
	app.PopModal()
}

// TestSourceEditorTestPickAndSave pins the Test and Pick verdicts over the
// hermetic S3 and Save landing on the saved, seated source: Test fills
// the bucket list, Pick seats a bucket (and the name follows), a bucket
// that does not exist fails the test, Save without a bucket is refused
// on the status line with the keys on the bucket, and the saved source
// is the one the registry holds.
func TestSourceEditorTestPickAndSave(t *testing.T) {
	fake := apitest.NewFakeS3("alpha", "beta")
	fake.Seed("beta", "one.txt", "1")
	url := fake.Serve(t)
	app, b, svc := newTestBrowser(t, nil)

	b.addSource()
	ed := editorOf(t, app)
	// Save without a bucket: refused before any dial, the keys on the field.
	ed.save()
	if ed.status != "Bucket is required "+glDash+" an S3 data source is one bucket" || ed.form.FocusedField() != ed.fBucket || app.TopModal() == nil {
		t.Fatalf("an S3 source without a bucket must be refused on the status line, got %q focus=%v", ed.status, ed.form.FocusedField())
	}
	if lines := draw(t, app, b); FindText(lines, "Bucket is required") < 0 {
		t.Errorf("the refusal must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	// Test with no bucket typed: the account's bucket list — and Pick's list.
	ed.fEndpoint.SetValue(url)
	ed.fRegion.SetValue("us-east-1")
	ed.fAccess.SetValue("test")
	ed.fSecret.SetValue("test")
	ed.fPathStyle.On = true
	ed.test()
	if !ed.dim || !strings.HasPrefix(ed.status, "Testing") {
		t.Fatalf("a dial in flight must show the progress note, got %q", ed.status)
	}
	ed.test() // one dial at a time: a second Test while busy is ignored
	waitEditor(t, app, ed)
	if !ed.ok || !strings.Contains(ed.status, "2 bucket(s) visible") {
		t.Fatalf("the test must report the visible buckets, got ok=%v %q", ed.ok, ed.status)
	}
	if got := strings.Join(ed.fBucket.Choices, ","); got != "alpha,beta" {
		t.Fatalf("Test must fill the bucket list, got %q", got)
	}
	// A bucket that does not exist fails the bucket-scoped test.
	ed.fBucket.SetValue("gamma")
	ed.test()
	waitEditor(t, app, ed)
	if ed.ok || ed.dim || ed.status == "" {
		t.Fatalf("a missing bucket must fail the test, got ok=%v %q", ed.ok, ed.status)
	}
	// Pick: Down on the field lists the buckets; Enter seats the highlighted
	// one and the name follows.
	ed.form.Focus(ed.fBucket)
	ed.form.ShowDrop(ed.fBucket)
	if !ed.fBucket.drop || ed.fBucket.pick != 0 {
		t.Fatalf("Pick must open the bucket list on its first row, got drop=%v pick=%d", ed.fBucket.drop, ed.fBucket.pick)
	}
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(KeyEvent{Key: KeyEnter})
	if ed.fBucket.drop || ed.fBucket.Value() != "beta" || ed.fName.Value() != "beta" {
		t.Fatalf("Enter must seat the highlighted bucket and the name must follow, got %q name=%q", ed.fBucket.Value(), ed.fName.Value())
	}
	// Save: the source lands in the registry, the editor closes, the face
	// seats the saved source on its listing.
	ed.save()
	if !ed.busy || !strings.HasPrefix(ed.status, "Saving") {
		t.Fatalf("Save in flight must show its progress note, got %q", ed.status)
	}
	waitEditor(t, app, ed)
	if app.TopModal() != nil {
		t.Fatalf("Save must close the editor, got %q", app.TopModal().Title)
	}
	srcs, err := svc.ListSources()
	if err != nil || len(srcs) != 1 || srcs[0].Name != "beta" || srcs[0].Bucket != "beta" || srcs[0].Type != profile.TypeS3 {
		t.Fatalf("the saved source must be the registry's one source, got %+v (%v)", srcs, err)
	}
	waitRows(t, app, b, 1)
	if len(b.sources) != 1 || !b.seated() || b.sources[b.sel].Name != "beta" || !strings.Contains(b.toast, "Source saved") {
		t.Fatalf("Save must seat the saved source and say so: sources=%v toast=%q", b.sources, b.toast)
	}
	if rowNames(b) != "one.txt" {
		t.Fatalf("the saved source must list its bucket, got %s", rowNames(b))
	}
}

// TestSourceEditorFolderPickers pins the folder pickers: the local
// folder field lists the subfolders of the typed path with ".." on top,
// Enter joins, ".." walks up; a remote folder over an unreachable engine
// names the failure and keeps the editor open.
func TestSourceEditorFolderPickers(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	b.editSource(profile.Source{Type: profile.TypeLocal, LocalRoot: root, Color: sourceColors[0].Hex}, false)
	ed := editorOf(t, app)
	ed.form.Focus(ed.fLocal)
	app.handle(KeyEvent{Key: KeyDown}) // the combo's Down asks for the list (OnOpen dials)
	if !ed.busy || !strings.HasPrefix(ed.status, "Listing folders") {
		t.Fatalf("the picker's dial must show its progress note, got %q", ed.status)
	}
	waitEditor(t, app, ed)
	if !ed.fLocal.drop || strings.Join(ed.fLocal.Choices, ",") != "..,docs" {
		t.Fatalf("the local picker must list .. and the subfolders, got drop=%v %v", ed.fLocal.drop, ed.fLocal.Choices)
	}
	if !strings.HasPrefix(ed.status, "1 folder(s) under ") {
		t.Fatalf("the picker must say what it listed, got %q", ed.status)
	}
	app.handle(KeyEvent{Key: KeyDown})
	app.handle(KeyEvent{Key: KeyEnter})
	if want := filepath.Join(root, "docs"); ed.fLocal.Value() != want || ed.fName.Value() != "docs" {
		t.Fatalf("Enter must join the listed folder onto the typed path (and the name follows), got %q name=%q", ed.fLocal.Value(), ed.fName.Value())
	}
	// ".." walks up.
	app.handle(KeyEvent{Key: KeyDown})
	waitEditor(t, app, ed)
	if strings.Join(ed.fLocal.Choices, ",") != ".." {
		t.Fatalf("a folder without subfolders lists .. alone, got %v", ed.fLocal.Choices)
	}
	app.handle(KeyEvent{Key: KeyEnter})
	if ed.fLocal.Value() != root {
		t.Fatalf(".. must walk up to the parent, got %q", ed.fLocal.Value())
	}
	// A remote folder picker over an unreachable engine: the failure lands
	// on the status line in the failure tone, the editor stays.
	ed.fType.Choice = typeIndex(profile.TypeSFTP)
	ed.rebuild()
	ed.fHost.SetValue("127.0.0.1")
	ed.fPort.SetValue("1")
	ed.fUser.SetValue("u")
	ed.fPass.SetValue("x")
	ed.form.Focus(ed.fRoot)
	app.handle(KeyEvent{Key: KeyDown})
	waitEditor(t, app, ed)
	if ed.ok || ed.dim || ed.fRoot.drop || ed.status == "" {
		t.Fatalf("an unreachable engine must name its failure, got ok=%v drop=%v %q", ed.ok, ed.fRoot.drop, ed.status)
	}
	if lines := draw(t, app, b); FindText(lines, "sftp 127.0.0.1:1") < 0 {
		t.Errorf("the failure must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	// Test on the same engine: the same failure, the same tone.
	ed.test()
	waitEditor(t, app, ed)
	if ed.ok || ed.dim || ed.status == "" || app.TopModal() == nil {
		t.Fatalf("Test must fail on an unreachable engine and keep the editor, got %q", ed.status)
	}
}

// TestNewBucketOnAConnection pins the new-bucket dialog: the connection
// choice over the S3 sources, an empty name keeps the dialog with the
// keys on the name, Create lands off-loop, the bucket exists on the wire,
// its own bucket source is seated, and a read-only connection refuses
// the verb by name before any wire.
func TestNewBucketOnAConnection(t *testing.T) {
	fake := apitest.NewFakeS3("alpha")
	fake.Seed("alpha", "one.txt", "1")
	app, b, svc := newTestBrowser(t, seedS3(t, fake, "acct"))
	waitRows(t, app, b, 1)

	b.promptNewBucket("acct")
	m := app.TopModal()
	if m == nil || m.Title != "New bucket" || strings.Join(buttonLabels(m), ",") != "Cancel,Create" {
		t.Fatalf("New bucket: %v", m)
	}
	ask, ok := m.Data.(*bucketAsk)
	if !ok {
		t.Fatalf("the New bucket dialog's payload is %T", m.Data)
	}
	if labelsOf(ask.form.Fields) != "Connection,Bucket name" || ask.form.FocusedField() != ask.form.Fields[0] {
		t.Fatalf("the new-bucket form's fields drifted: %s", labelsOf(ask.form.Fields))
	}
	if lines := draw(t, app, b); FindText(lines, "S3 "+glSep+" acct") < 0 {
		t.Errorf("the connection row must name the source:\n%s", strings.Join(lines, "\n"))
	}
	// An empty name keeps the dialog, the keys on the name field.
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil || ask.form.FocusedField() != ask.form.Fields[1] {
		t.Fatal("Create without a name must keep the dialog and seat the keys on the name")
	}
	typeKeys(t, app, "newbucket")
	app.handle(KeyEvent{Key: KeyEnter}) // Enter on the last field submits
	waitToast(t, app, b, "Bucket newbucket created")
	if app.TopModal() != nil {
		t.Fatalf("Create must close the dialog, got %q", app.TopModal().Title)
	}
	srcs, err := svc.ListSources()
	if err != nil || len(srcs) != 2 {
		t.Fatalf("the bucket source must join the connection source, got %+v (%v)", srcs, err)
	}
	var seated bool
	for _, s := range srcs {
		if s.Name == "newbucket" && s.Bucket == "newbucket" {
			seated = true
		}
	}
	if !seated {
		t.Fatalf("the new bucket's own source must exist, got %+v", srcs)
	}
	if !fake.HasBucket("newbucket") || len(fake.Keys("newbucket")) != 0 {
		t.Fatalf("the bucket must exist on the wire and be empty, got bucket=%v keys=%v", fake.HasBucket("newbucket"), fake.Keys("newbucket"))
	}
	if !b.seated() || b.sources[b.sel].Name != "newbucket" {
		t.Fatalf("Create must seat the new bucket's source, got %v sel=%d", b.sources, b.sel)
	}

	// A read-only connection refuses the verb by name — before any wire.
	ro := apitest.S3Source("ro", fake.URL)
	ro.ID = "ro"
	ro.ReadOnly = true
	if err := svc.SaveSource(ro); err != nil {
		t.Fatal(err)
	}
	b.refreshSources()
	b.promptNewBucket("ro")
	m = app.TopModal()
	if ask, ok = m.Data.(*bucketAsk); !ok {
		t.Fatalf("the New bucket dialog's payload is %T", m.Data)
	}
	ask.form.Focus(ask.form.Fields[1])
	typeKeys(t, app, "zzz")
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() != m || !strings.Contains(b.toast, "ro is read-only "+glDash+" create bucket refused") {
		t.Fatalf("a read-only connection must refuse Create and keep the dialog, got top=%v toast=%q", app.TopModal(), b.toast)
	}
	if fake.HasBucket("zzz") {
		t.Fatal("a refused Create must touch no wire")
	}
}

// TestNewBucketNeedsAnS3Source pins the verb's precondition: no S3
// source, no dialog — the toast names what to do.
func TestNewBucketNeedsAnS3Source(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	b.promptNewBucket("")
	if app.TopModal() != nil || !strings.Contains(b.toast, "Add an S3 data source first") || b.toastOk {
		t.Fatalf("New bucket without an S3 source must say so, got toast=%q", b.toast)
	}
}

// TestRemoveSourceReHomes pins the remove ladder: the confirm's grammar
// (Cancel the safe default, Esc keeps), Remove lands off-loop, and the
// face re-homes under the one-root rule — the nearest live source, or an
// empty rail with nothing stale on screen.
func TestRemoveSourceReHomes(t *testing.T) {
	app, b, svc, root := newLocalBrowser(t)
	if err := svc.SaveSource(profile.Source{ID: "lab2", Name: "lab2", Type: profile.TypeLocal, LocalRoot: root}); err != nil {
		t.Fatal(err)
	}
	b.refreshSources()
	waitRows(t, app, b, 4)
	b.promptRemoveSource()
	m := waitModal(t, app, "Remove source lab?")
	if m.focusBtn != 0 || strings.Join(buttonLabels(m), ",") != "Cancel,Remove" {
		t.Fatalf("Remove is Cancel (focused) / Remove, got %v focus=%d", buttonLabels(m), m.focusBtn)
	}
	if lines := draw(t, app, b); FindText(lines, "Stored credentials will be deleted") < 0 {
		t.Errorf("the confirm must carry the desktop's message:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil || len(b.sources) != 2 {
		t.Fatal("Esc must keep the source")
	}
	b.promptRemoveSource()
	waitModal(t, app, "Remove source lab?")
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		srcs, _ := svc.ListSources()
		if len(srcs) == 1 && len(b.sources) == 1 && !b.loading {
			break
		}
		time.Sleep(time.Millisecond)
	}
	srcs, err := svc.ListSources()
	if err != nil || len(srcs) != 1 || srcs[0].Name != "lab2" || len(b.sources) != 1 || !b.seated() || b.sources[b.sel].Name != "lab2" {
		t.Fatalf("Remove must delete the source and re-home on the remaining one: %v %v (%v)", srcs, b.sources, err)
	}
	waitRows(t, app, b, 4)
	// The last source: an empty rail, no seat, nothing stale.
	b.promptRemoveSource()
	waitModal(t, app, "Remove source lab2?")
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && (len(b.sources) != 0 || b.seated()) {
		pumpEvents(t, app)
		time.Sleep(time.Millisecond)
	}
	if len(b.sources) != 0 || b.seated() || len(b.grid.Rows) != 0 || b.filter != "" || b.loading {
		t.Fatalf("removing the last source must leave an empty rail and no stale listing: sources=%v seated=%v rows=%d filter=%q loading=%v", b.sources, b.seated(), len(b.grid.Rows), b.filter, b.loading)
	}
	if lines := draw(t, app, b); FindText(lines, "No sources yet") < 0 || FindText(lines, "alpha.txt") >= 0 {
		t.Errorf("the empty rail must say so and the stale rows must be gone:\n%s", strings.Join(lines, "\n"))
	}
	if _, err := os.Stat(filepath.Join(root, "alpha.txt")); err != nil {
		t.Fatalf("removing a source must touch nothing on disk: %v", err)
	}
}

// TestReadOnlySourceRefusals pins the read-only law for a source that is
// not the seat: the refusal names the source and the verb, a writable
// source is never refused, and the editor of a local root carries no
// read-only flag (a local root is the user's own disk).
func TestReadOnlySourceRefusals(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	ro := profile.Source{ID: "ro", Name: "ro-bucket", Type: profile.TypeS3, Bucket: "data", ReadOnly: true,
		S3: &profile.Profile{Name: "ro-bucket", Endpoint: "http://127.0.0.1:1", Region: "us-east-1", AccessKeyID: "x", SecretKey: "y"}}
	b.toast = ""
	if !b.refuseReadOnlyFor(ro, "create bucket") || !strings.Contains(b.toast, "ro-bucket is read-only "+glDash+" create bucket refused") || b.toastOk {
		t.Fatalf("a read-only connection must refuse the verb by name, got %q", b.toast)
	}
	if lines := draw(t, app, b); FindText(lines, "create bucket refused") < 0 {
		t.Errorf("the refusal must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	b.toast = ""
	if b.refuseReadOnlyFor(profile.Source{Name: "rw"}, "create bucket") || b.toast != "" {
		t.Fatal("a writable connection must not be refused")
	}
	b.editSource(profile.Source{Type: profile.TypeLocal, LocalRoot: root, ReadOnly: true, Color: sourceColors[0].Hex}, false)
	ed := editorOf(t, app)
	for _, fd := range ed.form.Fields {
		if fd == ed.fRO {
			t.Fatal("the local page must not carry the read-only flag")
		}
	}
	// A stored read-only remote source shows the flag set.
	app.PopModal()
	b.editSource(profile.Source{ID: "s", Name: "s", Type: profile.TypeSFTP, Host: "h", ReadOnly: true}, true)
	ed = editorOf(t, app)
	if !ed.fRO.On {
		t.Fatal("a stored read-only remote source must show its flag set")
	}
}
