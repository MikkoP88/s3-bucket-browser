package tui

import (
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/apitest"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/listing"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The safety core's pins: every guard the desktop face gives its user
// has a twin here with its own hermetic test — the exit ladder (a busy
// exit asks, Cancel is the default, Exit anyway quits and the teardown
// cancels what was running), Ctrl+C never quits, read-only sources rest
// every write affordance, the transfers and tasks panels answer their
// verbs on live work, Esc cancels a listing in flight, bytes round-trip
// exactly, and the paste rides the same pre-check as an upload.

// holdFake wraps the hermetic endpoint so that, while hold is set, every
// request for (method, bucket, key) blocks until release — the rig's
// lever for catching a job mid-flight without a slow wire. The cleanup
// releases before the server closes, so a handler still held never
// parks the close.
func holdFake(t *testing.T, fake *apitest.FakeS3, method, bucket, key string, hold *atomic.Bool, release chan struct{}) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, k := apitest.SplitS3Path(r.URL.Path)
		if hold.Load() && r.Method == method && b == bucket && k == key && r.URL.Query().Get("list-type") == "" {
			<-release
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // registered second: runs first
	fake.Mu.Lock()
	fake.URL = srv.URL
	fake.Mu.Unlock()
}

// seedS3At seats one account-wide S3 source on an already-served URL.
func seedS3At(name, url string) func(svc *api.App) {
	return func(svc *api.App) {
		s := apitest.S3Source(name, url)
		s.ID = name
		if err := svc.SaveSource(s); err != nil {
			panic(err)
		}
	}
}

// cdS3 seats the face in an S3 prefix and waits for its listing.
func cdS3(t *testing.T, app *App, b *Browser, uri string, rows int) {
	t.Helper()
	enterCommand(t, app, "cd "+uri)
	waitRows(t, app, b, rows)
}

// waitJob polls the service's registry until predicate holds for some
// job — the face's rows land from the loop, the registry is the truth.
func waitJob(t *testing.T, app *App, b *Browser, what string, pred func(*api.JobInfo) bool) api.JobInfo {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		for _, j := range b.svc.ActiveTransfers() {
			if pred(&j) {
				return j
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("no job %s ever appeared: %+v", what, b.svc.ActiveTransfers())
	return api.JobInfo{}
}

// waitRow pumps until transfers row n carries its job id — the start
// verdict lands from the worker after the job is already visible in the
// registry, so a row caught by waitJob alone may still be unnamed.
func waitRow(t *testing.T, app *App, b *Browser, n int) *xferRow {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pumpEvents(t, app)
		if len(b.xfer) > n && b.xfer[n].ID != "" {
			return b.xfer[n]
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("transfers row %d never got its job id: %+v", n, b.xfer)
	return nil
}

// TestExitGuardRunningJob pins the ladder's first rung on real work: a
// transfer in flight makes every quit key ask, the dialog names the
// job, Cancel (Enter) keeps the session and the job, and Exit anyway
// quits — after which the teardown cancels the job (nothing keeps
// writing after the face is gone).
func TestExitGuardRunningJob(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "big.bin", strings.Repeat("b", 64<<10))
	hold := &atomic.Bool{}
	hold.Store(true)
	release := make(chan struct{})
	holdFake(t, fake, http.MethodGet, "bkt", "big.bin", hold, release)
	app, b, svc := newTestBrowser(t, seedS3At("lab", fake.URL))

	cdS3(t, app, b, "s3://bkt", 1)
	walkTo(t, app, b, "big.bin")
	e := b.selected()
	if e == nil || e.Name != "big.bin" {
		t.Fatalf("selection wrong: %+v", e)
	}
	dl := t.TempDir()
	b.download([]listing.Entry{*e}, dl)
	waitJob(t, app, b, "running", func(j *api.JobInfo) bool { return j.Status == api.JobRunning })
	reason := b.svc.ExitBusyReason()
	if !strings.HasPrefix(reason, "1 transfer job(s) still running") || !strings.Contains(reason, "download") {
		t.Fatalf("the exit ladder must name the running download, got %q", reason)
	}

	// q asks; Esc declines; the session and the job stay.
	app.handle(key('q'))
	m := waitModal(t, app, "Exit s3b")
	if got := strings.Join(buttonLabels(m), ","); got != "Cancel,Exit anyway" {
		t.Fatalf("exit guard buttons: %s", got)
	}
	if lines := draw(t, app, b); FindText(lines, "1 transfer job(s) still running") < 0 || FindText(lines, "Exit anyway?") < 0 {
		t.Fatalf("the exit guard must name the job: %q", lines)
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil || app.Quitting() {
		t.Fatal("Esc must decline the exit and keep the session")
	}
	waitJob(t, app, b, "still running after Cancel", func(j *api.JobInfo) bool { return j.Status == api.JobRunning })

	// Ctrl+Q asks the same question; Tab moves to Exit anyway; Enter takes it.
	app.handle(KeyEvent{Key: KeyRune, Rune: 'q', Mod: ModCtrl})
	waitModal(t, app, "Exit s3b")
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	if !app.Quitting() {
		t.Fatal("Exit anyway must quit")
	}

	// The teardown after the loop cancels the job.
	hold.Store(false)
	Teardown(svc, b)
	deadline := time.Now().Add(10 * time.Second)
	live := true
	for live && time.Now().Before(deadline) {
		live = false
		for _, j := range svc.ActiveTransfers() {
			if j.Status == api.JobRunning {
				live = true
			}
		}
		if live {
			time.Sleep(time.Millisecond)
		}
	}
	if live {
		t.Fatalf("the teardown must cancel the running job: %+v", svc.ActiveTransfers())
	}
	deadline = time.Now().Add(10 * time.Second)
	// The canceled download leaves nothing behind: the staged partial is
	// gone before the session is over (a delete-pending entry lingers
	// only while a scanner still holds it — the wait is for the listing).
	for time.Now().Before(deadline) {
		if ents, _ := os.ReadDir(dl); len(ents) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	ents, _ := os.ReadDir(dl)
	t.Fatalf("a canceled download must leave no partial behind: %v", ents)
}

// TestCtrlCNeverQuits pins the keymap parity: Ctrl+C is Copy in this
// face (the desktop's grammar), never a quit key — hammering it on a
// local source refuses the copy and the session stays; on an S3 bucket
// it copies the marked rows.
func TestCtrlCNeverQuits(t *testing.T) {
	ctrlC := KeyEvent{Key: KeyRune, Rune: 'c', Mod: ModCtrl}
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	app.handle(ctrlC)
	if b.toast != "copy needs an S3 bucket" || b.toastOk {
		t.Fatalf("Ctrl+C on a local source must refuse the copy, got %q ok=%v", b.toast, b.toastOk)
	}
	for range 5 {
		app.handle(ctrlC)
	}
	if app.Quitting() || app.TopModal() != nil {
		t.Fatal("Ctrl+C must never quit or ask")
	}

	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "a.txt", "a")
	fake.Seed("bkt", "b.txt", "b")
	app, b, _ = newTestBrowser(t, seedS3(t, fake, "lab"))
	cdS3(t, app, b, "s3://bkt", 2)
	walkTo(t, app, b, "a.txt")
	app.handle(KeyEvent{Key: KeyRune, Rune: ' '}) // mark
	walkTo(t, app, b, "b.txt")
	app.handle(KeyEvent{Key: KeyRune, Rune: ' '}) // mark
	app.handle(ctrlC)
	if app.Quitting() || app.TopModal() != nil {
		t.Fatal("Ctrl+C must never quit or ask (S3)")
	}
	if len(b.clip) != 2 || !b.toastOk || !strings.Contains(b.toast, "copied 2") {
		t.Fatalf("Ctrl+C must copy the two marked rows: clip=%d toast=%q ok=%v", len(b.clip), b.toast, b.toastOk)
	}
	if b.clip[0].key != "a.txt" || b.clip[1].key != "b.txt" || b.clipDir != "" {
		t.Fatalf("clipboard keys wrong: %+v", b.clip)
	}
}

// TestReadOnlySourceRefusesWrites pins the read-only law: the rail says
// so, every write verb refuses before any prompt opens (the source
// named), the context menu rests its write entries, and nothing lands
// on disk — while the reads (properties) keep working.
func TestReadOnlySourceRefusesWrites(t *testing.T) {
	root := t.TempDir()
	seedFiles(t, root)
	ro := func(svc *api.App) {
		if err := svc.SaveSource(profile.Source{ID: "lab", Name: "lab", Type: profile.TypeLocal, LocalRoot: root, ReadOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	app, b, _ := newTestBrowser(t, ro)
	waitRows(t, app, b, 4)
	if !b.readOnly() {
		t.Fatal("the seated source must read as read-only")
	}
	if FindText(draw(t, app, b), "read-only") < 0 {
		t.Fatal("the rail must tag the read-only source")
	}
	walkTo(t, app, b, "alpha.txt")

	legs := []struct {
		name  string
		press func()
		verb  string
	}{
		{"F7 new folder", func() { app.handle(KeyEvent{Key: KeyF7}) }, "new folder"},
		{"F2 rename", func() { app.handle(KeyEvent{Key: KeyF2}) }, "rename"},
		{"Del delete", func() { app.handle(KeyEvent{Key: KeyDelete}) }, "delete"},
		{"u upload", func() { app.handle(key('u')) }, "upload"},
		{"v paste", func() {
			b.clip = []clipEntry{{bucket: "x", key: "y", name: "y"}}
			b.s3 = true
			b.bucket = "x"
			app.handle(key('v'))
		}, "paste"},
	}
	for _, leg := range legs {
		leg.press()
		want := "lab is read-only " + glDash + " " + leg.verb + " refused"
		if b.toast != want || b.toastOk {
			t.Fatalf("%s: refusal = %q ok=%v, want %q", leg.name, b.toast, b.toastOk, want)
		}
		if app.TopModal() != nil {
			t.Fatalf("%s: no prompt may open on a read-only source, got %+v", leg.name, app.TopModal())
		}
		b.s3, b.bucket = false, ""
		b.clip = nil
	}
	enterCommand(t, app, "mkdir zed")
	if got := waitToast(t, app, b, "refused"); !strings.Contains(got, "read-only") {
		t.Fatalf(":mkdir must refuse too, got %q", got)
	}

	// The context menu rests its write entries.
	app.handle(key('m'))
	menu := app.menu
	if menu == nil {
		t.Fatal("'m' must open the context menu")
	}
	for _, it := range menu.Items {
		if !it.Disabled && (strings.HasPrefix(it.Label, "Rename") || strings.HasPrefix(it.Label, "Delete") ||
			strings.HasPrefix(it.Label, "Upload") || strings.HasPrefix(it.Label, "New folder") || strings.HasPrefix(it.Label, "Paste")) {
			t.Fatalf("write entry %q must be disabled on a read-only source", it.Label)
		}
	}
	if FindText(draw(t, app, b), "Properties") < 0 {
		t.Fatal("the menu must still paint its read entries")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.menu != nil {
		t.Fatal("Esc must close the menu")
	}
	// The service refuses the write on its own as well — the face's
	// refusal is the first word, never the only wall.
	if err := b.svc.RemoteMkdir("lab", "/zed"); err == nil {
		t.Fatal("the service must refuse a write on a read-only source")
	}
	if _, err := os.Stat(filepath.Join(root, "zed")); err == nil {
		t.Fatal("nothing may land on a read-only source")
	}
	// Reads stay: the properties dialog opens.
	app.handle(KeyEvent{Key: KeyF8})
	if m := app.TopModal(); m == nil || m.Title != "Properties" {
		t.Fatalf("reads must keep working on a read-only source, got %+v", app.TopModal())
	}
}

// TestTransferPanelVerbs pins the transfers panel on a job caught
// mid-flight: F3 and Tab reach it, the mouse seats its row, p pauses and
// resumes (the row says so at once), x cancels (the job settles
// canceled), r retries the unfinished items as a fresh job, C clears
// the finished rows — and nothing is asked twice.
func TestTransferPanelVerbs(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	hold := &atomic.Bool{}
	hold.Store(true)
	release := make(chan struct{})
	holdFake(t, fake, http.MethodPut, "bkt", "slow.bin", hold, release)
	app, b, _ := newTestBrowser(t, seedS3At("lab", fake.URL))
	cdS3(t, app, b, "s3://bkt", 0)

	up := filepath.Join(t.TempDir(), "slow.bin")
	if err := os.WriteFile(up, []byte(strings.Repeat("s", 32<<10)), 0o644); err != nil {
		t.Fatal(err)
	}
	b.upload(up)
	j := waitJob(t, app, b, "running", func(j *api.JobInfo) bool { return j.Status == api.JobRunning })
	x := waitRow(t, app, b, 0)
	if len(b.xfer) != 1 || x.ID != j.ID || !x.live() {
		t.Fatalf("the panel must mirror the running job: %+v", b.xfer)
	}
	if !b.xferOn {
		t.Fatal("a started transfer must bring its panel up")
	}
	if lines := draw(t, app, b); FindText(lines, "File transfers") < 0 || FindText(lines, "slow.bin") < 0 {
		t.Fatalf("transfers panel must paint the live row: %q", lines)
	}

	// Tab walks listing → rail → the panel; Backtab from the listing
	// lands on it too; a focused panel owns the navigation keys.
	app.handle(KeyEvent{Key: KeyTab})
	if b.panel != panelNone || !b.pane {
		t.Fatal("first Tab must go to the rail")
	}
	app.handle(KeyEvent{Key: KeyTab})
	if b.panel != panelXfer || b.pane {
		t.Fatal("second Tab must focus the transfers panel")
	}
	app.handle(KeyEvent{Key: KeyBacktab})
	app.handle(KeyEvent{Key: KeyBacktab})
	if b.panel != panelNone || b.pane {
		t.Fatal("Backtab ×2 must return to the listing")
	}
	app.handle(KeyEvent{Key: KeyBacktab})
	if b.panel != panelXfer {
		t.Fatal("Backtab from the listing must land on the transfers panel")
	}
	// The mouse seats a panel row and its focus.
	w, h := app.Screen().Size()
	rects, _ := b.panelRects(w, h)
	r, ok := rects[panelXfer]
	if !ok {
		t.Fatalf("the transfers panel has no rect: %+v", rects)
	}
	b.panel, b.pane = panelNone, true
	app.handle(MouseEvent{X: r[0] + 3, Y: r[1] + 1, Type: MousePress, Button: ButtonLeft})
	if b.panel != panelXfer || b.pane || b.xferSel != 0 {
		t.Fatalf("a press on the row must seat the panel: panel=%d pane=%v sel=%d", b.panel, b.pane, b.xferSel)
	}

	// p pauses — the registry flips at once and the row says so.
	app.handle(key('p'))
	if !b.xfer[0].Paused {
		t.Fatal("p must pause the selected running job")
	}
	pumpEvents(t, app)
	b.settled()
	if !b.xfer[0].Paused {
		t.Fatal("the job snapshot must read paused after p")
	}
	if lines := draw(t, app, b); FindText(lines, string(glVert)+string(glVert)) < 0 {
		t.Fatalf("a paused row must paint the pause bar: %q", lines)
	}
	app.handle(KeyEvent{Key: KeyEnter}) // Enter is pause/resume too
	if b.xfer[0].Paused {
		t.Fatal("Enter must resume the paused job")
	}
	// x cancels; the job settles canceled; the row says so.
	app.handle(key('x'))
	if !strings.HasPrefix(b.toast, "canceling") || !b.toastOk {
		t.Fatalf("x must toast the cancel, got %q", b.toast)
	}
	x = waitXfer(t, app, b, 0)
	if !x.Cancel || !x.settledFailed() {
		t.Fatalf("the canceled job must settle as canceled: %+v", x)
	}
	if strings.TrimSpace(xferTail(x)) != string(glCross)+" Canceled" {
		t.Fatalf("a canceled row must say so, got %q", xferTail(x))
	}
	// Nothing to retry on a row that did not fail: the refusal names it.
	app.handle(key('p'))
	if !strings.Contains(b.toast, "is not running") {
		t.Fatalf("p on a settled row must refuse, got %q", b.toast)
	}

	// r retries the unfinished items as a fresh job; the wire is open
	// again, so the retry lands and the fake holds the bytes.
	hold.Store(false)
	app.handle(key('r'))
	x2 := waitXfer(t, app, b, 1)
	if x2.Err != "" || !x2.Done || !strings.HasPrefix(x2.Label, "retry ") {
		t.Fatalf("the retry must run to done as its own row: %+v", x2)
	}
	if got := fake.Objects["bkt"]["slow.bin"]; got != strings.Repeat("s", 32<<10) {
		t.Fatalf("the retried upload must land the bytes, got %d bytes", len(got))
	}
	// C drops the finished rows and closes the empty panel.
	app.handle(key('C'))
	if len(b.xfer) != 0 || b.xferOn || b.panel != panelNone {
		t.Fatalf("C must clear the finished rows: rows=%d on=%v panel=%d", len(b.xfer), b.xferOn, b.panel)
	}
	// The uploads' readers close with their requests; Windows refuses to
	// remove a file a handle still holds, so let the last one go before
	// the TempDir cleanup.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := os.Remove(up); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the upload source stayed open past the finished jobs: %+v", b.xfer)
}

// TestTasksPanelVerbs pins the tasks panel: F6 opens it over the
// service's merged task list, a running job is a row, x cancels it by
// id, C clears the finished rows, and :tasks / :clear-tasks are the
// command-bar twins.
func TestTasksPanelVerbs(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	hold := &atomic.Bool{}
	hold.Store(true)
	release := make(chan struct{})
	holdFake(t, fake, http.MethodPut, "bkt", "slow.bin", hold, release)
	app, b, _ := newTestBrowser(t, seedS3At("lab", fake.URL))
	cdS3(t, app, b, "s3://bkt", 0)
	up := filepath.Join(t.TempDir(), "slow.bin")
	if err := os.WriteFile(up, []byte(strings.Repeat("s", 32<<10)), 0o644); err != nil {
		t.Fatal(err)
	}
	b.upload(up)
	j := waitJob(t, app, b, "running", func(j *api.JobInfo) bool { return j.Status == api.JobRunning })
	waitRow(t, app, b, 0)

	// F6 opens the panel with the merged list; the job is a row.
	app.handle(KeyEvent{Key: KeyF6})
	if !b.taskOn || len(b.tasks) != 1 || b.tasks[0].ID != j.ID {
		t.Fatalf("F6 must open the tasks panel over the merged list: on=%v tasks=%+v", b.taskOn, b.tasks)
	}
	if lines := draw(t, app, b); FindText(lines, "Running tasks") < 0 || FindText(lines, "slow.bin") < 0 {
		t.Fatalf("the tasks panel must paint the running job: %q", lines)
	}
	// Tab reaches it (listing → rail → transfers → tasks).
	for _, want := range []int{panelNone, panelXfer, panelTasks} {
		app.handle(KeyEvent{Key: KeyTab})
		if want == panelNone {
			if b.panel != panelNone || !b.pane {
				t.Fatalf("Tab must reach the rail first: panel=%d pane=%v", b.panel, b.pane)
			}
			continue
		}
		if b.panel != want {
			t.Fatalf("Tab must reach panel %d, got %d", want, b.panel)
		}
	}
	if b.taskSel != 0 {
		t.Fatalf("the panel's first row must be selected, got %d", b.taskSel)
	}
	// x cancels by id; the row settles canceled.
	app.handle(key('x'))
	if !strings.HasPrefix(b.toast, "canceling") {
		t.Fatalf("x must cancel the selected task, got %q", b.toast)
	}
	x := waitXfer(t, app, b, 0)
	if !x.Cancel {
		t.Fatalf("the canceled job must settle: %+v", x)
	}
	// The merged list: the job's row reads canceled, and the re-list a
	// landing job triggers is itself a running task row (the desktop's
	// Running tasks window lists listings too) — a live row the clear
	// must never touch.
	b.syncTasks()
	if row := taskByID(b.tasks, j.ID); row == nil || row.Status != api.TaskCanceled {
		t.Fatalf("the tasks row must read canceled: %+v", b.tasks)
	}
	if i := taskIndex(b.tasks, j.ID); i >= 0 {
		b.taskSel = i
	}
	if lines := draw(t, app, b); FindText(lines, string(glCross)+" Canceled") < 0 {
		t.Fatalf("a canceled task row must say so: %q", lines)
	}
	// x on a settled row refuses; C clears the finished rows (both
	// managers), the transfers panel goes with them, and the running
	// re-list stays — until it settles, and then the panel is empty.
	app.handle(key('x'))
	if !strings.Contains(b.toast, "is not running") {
		t.Fatalf("x on a settled task must refuse, got %q", b.toast)
	}
	app.handle(key('C'))
	if taskByID(b.tasks, j.ID) != nil || len(b.xfer) != 0 {
		t.Fatalf("C must clear the finished rows: tasks=%+v xfers=%+v", b.tasks, b.xfer)
	}
	for _, tk := range b.tasks {
		if tk.Status != api.TaskRunning && tk.Status != api.TaskQueued {
			t.Fatalf("C left a finished row behind: %+v", b.tasks)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(b.tasks) > 0 && time.Now().Before(deadline) {
		pumpEvents(t, app)
		b.syncTasks()
		time.Sleep(time.Millisecond)
	}
	if len(b.tasks) != 0 || b.xferOn {
		t.Fatalf("the settled re-list must leave an empty panel: tasks=%+v xferOn=%v", b.tasks, b.xferOn)
	}
	// The command-bar twins (a late s3:changed nudge may re-list the view
	// — a running row the clear never touches; only finished rows must go).
	enterCommand(t, app, "tasks")
	if b.taskOn {
		t.Fatal(":tasks must close the open panel")
	}
	enterCommand(t, app, "tasks")
	if !b.taskOn {
		t.Fatal(":tasks must open it again")
	}
	enterCommand(t, app, "clear-tasks")
	for _, tk := range b.tasks {
		if tk.Status != api.TaskRunning && tk.Status != api.TaskQueued {
			t.Fatalf(":clear-tasks must drop every finished row: %+v", b.tasks)
		}
	}
}

// taskByID answers the merged task row for a job id, nil when cleared.
func taskByID(tasks []api.TaskInfo, id string) *api.TaskInfo {
	for i := range tasks {
		if tasks[i].ID == id {
			return &tasks[i]
		}
	}
	return nil
}

// taskIndex answers the row's position in the merged list, -1 when absent.
func taskIndex(tasks []api.TaskInfo, id string) int {
	for i := range tasks {
		if tasks[i].ID == id {
			return i
		}
	}
	return -1
}

// TestEscCancelsListing pins the Esc ladder's first rung: a listing on
// the wire is retired and canceled by token, the face says so, and the
// late page lands nowhere (the sequence moved on).
func TestEscCancelsListing(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "late.txt", "l")
	hold := &atomic.Bool{}
	hold.Store(true)
	release := make(chan struct{})
	holdFake(t, fake, http.MethodGet, "bkt", "", hold, release)
	app, b, _ := newTestBrowser(t, seedS3At("lab", fake.URL))
	// The boot's listing is held too (the bucket list is GET / — not
	// held; the prefix listing is).
	deadline := time.Now().Add(10 * time.Second)
	for b.loading == false && time.Now().Before(deadline) {
		pumpEvents(t, app)
		time.Sleep(time.Millisecond)
	}
	if !b.loading {
		t.Fatal("the held listing must be in flight")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if b.loading {
		t.Fatal("Esc must retire the in-flight listing")
	}
	if b.toast != "listing canceled" || b.toastOk {
		t.Fatalf("Esc must say so, got %q", b.toast)
	}
	hold.Store(false)
	pumpEvents(t, app)
	time.Sleep(50 * time.Millisecond)
	pumpEvents(t, app)
	if len(b.grid.Rows) > 1 {
		t.Fatalf("a canceled listing's late page must land nowhere: %s", rowNames(b))
	}
}

// TestByteExactRoundTrip pins data integrity through the face's verbs on
// a binary body (every byte value, a megabyte): an upload lands the
// exact bytes at the S3 destination and a download brings back exactly
// what was seeded — through the planner, the SDK and the fake's wire.
func TestByteExactRoundTrip(t *testing.T) {
	body := make([]byte, 1<<20)
	rng := rand.New(rand.NewSource(7))
	rng.Read(body)
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "seeded.bin", string(body))
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	cdS3(t, app, b, "s3://bkt", 1)

	// Download: the seeded bytes come back exactly.
	walkTo(t, app, b, "seeded.bin")
	dl := t.TempDir()
	b.download([]listing.Entry{*b.selected()}, dl)
	if x := waitXfer(t, app, b, 0); x.Err != "" || !x.Done {
		t.Fatalf("download verdict: %+v", x)
	}
	got, err := os.ReadFile(filepath.Join(dl, "seeded.bin"))
	if err != nil || string(got) != string(body) {
		t.Fatalf("download must return the exact bytes: %v (got %d bytes)", err, len(got))
	}

	// Upload: a different body lands exactly.
	up := filepath.Join(t.TempDir(), "uploaded.bin")
	other := make([]byte, len(body))
	rng.Read(other)
	if err := os.WriteFile(up, other, 0o644); err != nil {
		t.Fatal(err)
	}
	b.upload(up)
	if x := waitXfer(t, app, b, 1); x.Err != "" || !x.Done {
		t.Fatalf("upload verdict: %+v", x)
	}
	if landed := fake.Objects["bkt"]["uploaded.bin"]; landed != string(other) {
		t.Fatalf("upload must land the exact bytes (got %d bytes, want %d)", len(landed), len(other))
	}
	// The clean upload never asked: no dialog opened (the destination was free).
	if app.TopModal() != nil {
		t.Fatalf("a clean destination must start silently, got %+v", app.TopModal())
	}
}

// TestPastePrecheckAndRefusals pins the paste on the desktop's pre-check
// road: a clean destination pastes at once, a collision opens the
// per-file dialog whose skip decision keeps the occupant, and the two
// refusals (same folder, a folder into itself) never reach the wire.
func TestPastePrecheckAndRefusals(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "src/a.txt", "NEW")
	fake.Seed("bkt", "src/sub/inner.txt", "i")
	fake.Seed("bkt", "dst/a.txt", "OLD")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))

	copyA := func() {
		cdS3(t, app, b, "s3://bkt/src/", 2)
		walkTo(t, app, b, "a.txt")
		app.handle(key('c'))
		if len(b.clip) != 1 || b.clip[0].key != "src/a.txt" {
			t.Fatalf("copy must seat a.txt on the clipboard: %+v", b.clip)
		}
	}
	copyA()
	// Same folder: refused, nothing moves.
	app.handle(key('v'))
	if b.toast != "Source and destination are the same" || b.toastOk {
		t.Fatalf("a same-folder paste must refuse, got %q", b.toast)
	}
	// Into dst/: a collision opens the per-file dialog; skip keeps OLD.
	cdS3(t, app, b, "s3://bkt/dst/", 1)
	b.toast = "" // the awaited verdict must be this paste's own
	app.handle(key('v'))
	waitModal(t, app, "1 file(s) already exist at the destination")
	app.handle(key('s'))
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	if got := waitToast(t, app, b, "pasted"); !strings.Contains(got, "skipped") {
		t.Fatalf("a skipped paste must say so, got %q", got)
	}
	if fake.Objects["bkt"]["dst/a.txt"] != "OLD" {
		t.Fatalf("the skip decision must keep the occupant, got %q", fake.Objects["bkt"]["dst/a.txt"])
	}
	// Overwrite: the per-file decision replaces.
	copyA()
	cdS3(t, app, b, "s3://bkt/dst/", 1)
	b.toast = "" // the awaited verdict must be this paste's own
	app.handle(key('v'))
	waitModal(t, app, "1 file(s) already exist at the destination")
	app.handle(KeyEvent{Key: KeyTab}) // Start with the default (overwrite)
	app.handle(KeyEvent{Key: KeyEnter})
	if got := waitToast(t, app, b, "pasted"); strings.Contains(got, "skipped") || strings.Contains(got, "failed") {
		t.Fatalf("an overwrite paste must copy, got %q", got)
	}
	if fake.Objects["bkt"]["dst/a.txt"] != "NEW" {
		t.Fatalf("the default overwrite decision must replace, got %q", fake.Objects["bkt"]["dst/a.txt"])
	}
	// A folder into itself: copy src/sub/ from src/, enter it, paste —
	// refused (Explorer rules), nothing moves.
	cdS3(t, app, b, "s3://bkt/src/", 2)
	walkTo(t, app, b, "sub")
	app.handle(key('c'))
	if len(b.clip) != 1 || b.clip[0].key != "src/sub/" {
		t.Fatalf("copy must seat the folder on the clipboard: %+v", b.clip)
	}
	app.handle(KeyEvent{Key: KeyEnter}) // into sub/
	waitRows(t, app, b, 1)
	if b.prefix != "src/sub/" {
		t.Fatalf("Enter must seat the folder: %q", b.prefix)
	}
	before := len(fake.Keys("bkt"))
	app.handle(key('v'))
	if b.toast != "A folder cannot be moved or copied into itself" || b.toastOk {
		t.Fatalf("a folder into itself must refuse, got %q", b.toast)
	}
	if len(fake.Keys("bkt")) != before {
		t.Fatalf("a refused paste must never reach the wire: %v", fake.Keys("bkt"))
	}

	// A clean destination pastes at once — no dialog, the file lands.
	enterCommand(t, app, "cd s3://bkt/src/")
	waitRows(t, app, b, 2)
	fake.Seed("bkt", "src/b.txt", "b")
	app.handle(KeyEvent{Key: KeyF5})
	waitRows(t, app, b, 3)
	walkTo(t, app, b, "b.txt")
	app.handle(key('c')) // src/b.txt → paste into dst/ (free there)
	enterCommand(t, app, "cd s3://bkt/dst/")
	waitRows(t, app, b, 1)
	b.toast = "" // the awaited verdict must be this paste's own
	app.handle(key('v'))
	if got := waitToast(t, app, b, "pasted"); !b.toastOk || !strings.Contains(got, "pasted") {
		t.Fatalf("a clean paste must land at once, got %q ok=%v", got, b.toastOk)
	}
	if app.TopModal() != nil {
		t.Fatalf("a clean destination must never ask, got %+v", app.TopModal())
	}
	if fake.Objects["bkt"]["dst/b.txt"] != "b" {
		t.Fatalf("the clean paste must land the file: %v", fake.Keys("bkt"))
	}
}

// TestLogDrawerCommands pins the event log drawer's command-bar twins
// and the log ring's source: the service's own lines land in the ring.
func TestLogDrawerCommands(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	// A service verb writes a log line (the mkdir's "created").
	enterCommand(t, app, "mkdir logged")
	waitToast(t, app, b, "created")
	deadline := time.Now().Add(10 * time.Second)
	for len(b.logs) == 0 && time.Now().Before(deadline) {
		pumpEvents(t, app)
		time.Sleep(time.Millisecond)
	}
	if len(b.logs) == 0 {
		t.Fatal("the service's log lines must land in the ring")
	}
	if _, err := os.Stat(filepath.Join(root, "logged")); err != nil {
		t.Fatal(err)
	}
	enterCommand(t, app, "log")
	if !b.logOn || FindText(draw(t, app, b), "Event log") < 0 {
		t.Fatal(":log must open the drawer")
	}
	enterCommand(t, app, "log")
	if b.logOn {
		t.Fatal("a second :log must close it")
	}
	enterCommand(t, app, "clear-log")
	if len(b.logs) != 0 {
		t.Fatalf(":clear-log must empty the ring, got %d line(s)", len(b.logs))
	}
}
