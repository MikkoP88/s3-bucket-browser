package tui

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/apitest"
	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/listing"
)

// The service-bridge laws: everything the face gets from pkg/api that is
// not a verb verdict — the job snapshot behind the transfer panel, the
// clipboard seam, the editor handoff, the event log ring, the listing
// stream's page grammar and the snapshot law the engine mailbox rides —
// pinned on the production wiring (boot's seams), on the test
// goroutine standing in for the loop.

// TestSyncXferLaws pins the job snapshot's projection into the panel
// rows: a running job only mirrors progress, a landing job (done,
// failed, canceled) re-lists the view — a failed transfer may have
// written some of its files — and a failure carries its voice; a job
// the snapshot no longer knows is history and stays as it last read.
func TestSyncXferLaws(t *testing.T) {
	b := &Browser{}
	one := &xferRow{ID: "j1", Label: glUp + " one.bin"}
	two := &xferRow{ID: "j2", Label: glUp + " two.bin"}
	gone := &xferRow{ID: "j3", Label: glUp + " three.bin", Sent: 5, Totl: 9}
	b.xfer = []*xferRow{one, two, gone}
	b.syncXfer([]api.JobInfo{
		{ID: "j1", Status: api.JobRunning, SentBytes: 40, TotalBytes: 100},
		{ID: "j2", Status: api.JobError, Error: "boom"},
		// j3 absent: cleared, or pruned — whatever it was, it is not live
	})
	if one.Sent != 40 || one.Totl != 100 || one.Done || one.Err != "" {
		t.Fatalf("a running job must only mirror progress: %+v", one)
	}
	if two.Err != "boom" || two.Done || two.Cancel {
		t.Fatalf("a failed job must name its error: %+v", two)
	}
	if b.toast != string(glCross)+" "+two.Label+": boom" || b.toastOk {
		t.Fatalf("a failed job must warn with its label: %q ok=%v", b.toast, b.toastOk)
	}
	if !b.reloadWanted {
		t.Fatal("a landing job must re-list the view")
	}
	if gone.Sent != 5 || gone.Totl != 9 || gone.Done || gone.Err != "" {
		t.Fatalf("a job absent from the snapshot is history, untouched: %+v", gone)
	}

	b.reloadWanted, b.toast = false, ""
	b.syncXfer([]api.JobInfo{{ID: "j1", Status: api.JobDone, SentBytes: 100, TotalBytes: 100}})
	if !one.Done || one.Sent != 100 || one.Cancel || one.Err != "" {
		t.Fatalf("a done job must land complete: %+v", one)
	}
	if !b.reloadWanted || b.toast != "" {
		t.Fatalf("a done job re-lists without a toast: wanted=%v toast=%q", b.reloadWanted, b.toast)
	}

	four := &xferRow{ID: "j4", Label: glDown + " four.bin"}
	five := &xferRow{ID: "j5", Label: glDown + " five.bin"}
	b.xfer = append(b.xfer, four, five)
	b.reloadWanted = false
	b.syncXfer([]api.JobInfo{{ID: "j4", Status: api.JobCanceled}, {ID: "j5", Status: api.JobError}})
	if !four.Done || !four.Cancel || four.Err != "" {
		t.Fatalf("a canceled job lands canceled, not failed: %+v", four)
	}
	if five.Err != i18n.En("transfer.stError") {
		t.Fatalf("an error with no message still names itself: %+v", five)
	}
	if !b.reloadWanted {
		t.Fatal("a canceled job re-lists too — it may have written some files")
	}
}

// TestClipboardSeam pins the clipboard road: the service's one call
// (ClipboardSetText — Copy URL, Copy As, presign) reaches the face's
// buffer AND the terminal's OSC 52 write, so a remote terminal with
// clipboard support receives the text and one without still has it
// in-process (copiedText, the dialog's source).
func TestClipboardSeam(t *testing.T) {
	app, b, svc := newTestBrowser(t, nil)
	buf := screenToBuffer(app)
	const text = "https://presigned.example/bkt/key?X-Amz-Signature=abc"
	if err := svc.ClipboardSetText(text); err != nil {
		t.Fatalf("ClipboardSetText: %v", err)
	}
	pumpEvents(t, app)
	if got := b.copiedText(); got != text {
		t.Fatalf("the in-process buffer must carry the text, got %q", got)
	}
	app.screen.out.Flush()
	want := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	if out := buf.String(); !strings.Contains(out, want) {
		t.Fatalf("OSC 52 write missing: want %q in %q", want, out)
	}
}

// ackParks stands in for the input goroutine's park acknowledgment: the
// rig never starts the reader, so without it every handoff would wait
// out parkTimeout for an ack that cannot come. Stop ends the acker.
func ackParks(app *App) (stop func()) {
	done := make(chan struct{})
	go func() {
		acked := map[*parkReq]bool{}
		for {
			select {
			case <-done:
				return
			default:
			}
			app.readerMu.Lock()
			p := app.readerPark
			app.readerMu.Unlock()
			// The reader acknowledges a park by CLOSING the channel — a
			// send would leave the loop's 2 s parkTimeout to elapse first.
			if p != nil && !acked[p] {
				acked[p] = true
				close(p.ack)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return func() { close(done) }
}

// pumpUntil pumps events until done closes (the worker blocks on the
// loop's reply; the test goroutine stands in for the loop) or the
// patience runs out.
func pumpUntil(t *testing.T, app *App, done <-chan struct{}, what string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case <-done:
			return
		case <-time.After(time.Millisecond):
		}
		pumpEvents(t, app)
		if time.Now().After(deadline) {
			t.Fatalf("%s never finished", what)
		}
	}
}

// TestEditorHelper is the child side of TestEditorHandoff: it runs as
// the "$EDITOR" the face spawns (this test binary, -test.run selecting
// only this test), records the staged path it was handed, writes an
// edit into the staged file, and exits — the testing framework's own
// PASS output never reaches the terminal the face handed over.
func TestEditorHelper(t *testing.T) {
	marker := os.Getenv("S3B_TUI_TEST_EDITOR")
	if marker == "" {
		t.Skip("the editor helper runs only as TestEditorHandoff's $EDITOR")
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		os.Exit(3)
	}
	os.Stdout, os.Stderr = devnull, devnull
	path := os.Args[len(os.Args)-1]
	if err := os.WriteFile(path, []byte("edited by helper"), 0o600); err != nil {
		os.Exit(2)
	}
	if err := os.WriteFile(marker, []byte(path), 0o600); err != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

// TestEditorHandoff pins the edit road end to end on the production
// wiring: the service's EditFile pulls the file, hands the staged path
// to the face's launcher, the loop leaves the alternate screen, parks
// the reader and runs $EDITOR with the terminal's stdio, re-enters and
// repaints, and the watcher pushes the editor's save back to the
// source — the desktop face's "keep remote up to date" law, through a
// terminal editor. The "Open with…" variant refuses honestly.
func TestEditorHandoff(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(exe, " \t") || strings.ContainsAny(os.TempDir(), " \t") {
		t.Skip("the $EDITOR grammar cannot carry spaces in a program path (strings.Fields)")
	}
	marker := filepath.Join(t.TempDir(), "editor-ran.txt")
	t.Setenv("S3B_TUI_TEST_EDITOR", marker)
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", exe+" -test.run=^TestEditorHelper$")

	app, _, svc, root := newLocalBrowser(t)
	stop := ackParks(app)
	defer stop()
	buf := screenToBuffer(app)

	target := api.EditTarget{Kind: "remote", Source: "lab", Key: "/alpha.txt"}
	var info api.EditInfo
	var werr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		info, werr = svc.EditFile(target, false) // the launcher blocks on the loop's reply
	}()
	pumpUntil(t, app, done, "the edit handoff")
	if werr != nil {
		t.Fatalf("EditFile: %v", werr)
	}
	if info.Source != "lab" || info.Kind != "remote" || !strings.HasSuffix(filepath.ToSlash(info.Local), "alpha.txt") {
		t.Fatalf("the session must name the source's file and its staged copy: %+v", info)
	}
	// The editor ran with the staged path and nothing else on the terminal.
	ran, err := os.ReadFile(marker)
	if err != nil || string(ran) != info.Local {
		t.Fatalf("the editor must be handed the staged path: marker=%q err=%v want=%q", ran, err, info.Local)
	}
	// The handoff left the alternate screen BEFORE the editor ran and
	// re-entered after, then repainted in full.
	app.screen.out.Flush()
	out := buf.String()
	if i, j := strings.Index(out, "\x1b[?1049l"), strings.Index(out, "\x1b[?1049h"); i < 0 || j < i {
		t.Fatalf("the handoff must leave the alternate screen and re-enter it, in that order: %q", out)
	}
	if !strings.Contains(out, "\x1b[2J") {
		t.Fatalf("the face must repaint in full after the handoff: %q", out)
	}
	if app.handoffActive {
		t.Fatal("the handoff flag must clear when the editor returns")
	}
	// The session is live, and the editor's save reaches the source.
	if sessions := svc.EditingFiles(); len(sessions) != 1 || sessions[0].Key != "/alpha.txt" {
		t.Fatalf("one edit session must be live: %+v", sessions)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(filepath.Join(root, "alpha.txt")); err == nil && string(data) == "edited by helper" {
			break
		}
		pumpEvents(t, app)
		time.Sleep(50 * time.Millisecond)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "alpha.txt")); string(data) != "edited by helper" {
		t.Fatalf("the editor's save must be pushed back to the source, got %q", data)
	}
	if err := svc.StopEditFile(target, false); err != nil {
		t.Fatalf("StopEditFile: %v", err)
	}
	if sessions := svc.EditingFiles(); len(sessions) != 0 {
		t.Fatalf("the session must end on stop: %+v", sessions)
	}

	// The chooser variant refuses; the resolution order and the honest
	// missing-editor error are pinned without a handoff.
	if err := launchEditor(app, "x", true); !errors.Is(err, errChooseAppDesktopOnly) {
		t.Fatalf("chooseApp must refuse honestly, got %v", err)
	}
	t.Setenv("VISUAL", "code --wait")
	if name, args := editorCommand(); name != "code" || strings.Join(args, " ") != "--wait" {
		t.Fatalf("$VISUAL leads and may carry arguments: %q %v", name, args)
	}
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "nano")
	if name, _ := editorCommand(); name != "nano" {
		t.Fatalf("$EDITOR follows: %q", name)
	}
	t.Setenv("EDITOR", "")
	if name, _ := editorCommand(); name != "vi" {
		t.Fatalf("vi is the default editor: %q", name)
	}
	t.Setenv("EDITOR", "s3b-no-such-editor-xyz")
	if err := runEditor("x"); err == nil || !strings.Contains(err.Error(), "not found (set $EDITOR)") {
		t.Fatalf("a missing editor must answer honestly, got %v", err)
	}
}

// TestEventLogRing pins the event log drawer's ring: the boot's own
// line seats it and it never grows past logRing (the oldest go).
func TestEventLogRing(t *testing.T) {
	app, b, _ := newTestBrowser(t, nil)
	pumpEvents(t, app)
	if len(b.logs) == 0 || !strings.Contains(b.logs[0].Message, "started") {
		t.Fatalf("the boot's log line must seat the ring, got %+v", b.logs)
	}
	for i := range 600 {
		app.PushEngine(EngineEvent{Name: api.EventLogLine, Data: []any{
			api.LogLine{Level: api.LogInfo, Scope: "test", Source: "lab", Message: fmt.Sprintf("line %d", i)},
		}})
	}
	pumpEvents(t, app)
	if len(b.logs) != logRing {
		t.Fatalf("the ring must cap at %d lines, got %d", logRing, len(b.logs))
	}
	if last := b.logs[len(b.logs)-1].Message; last != "line 599" {
		t.Fatalf("the newest line must be last, got %q", last)
	}
	if first := b.logs[0].Message; first != fmt.Sprintf("line %d", 600-logRing) {
		t.Fatalf("the oldest lines must go first, first=%q", first)
	}
}

// TestStreamPageLaws pins the streamed listing's page grammar: a page
// that outran its start verdict parks (and only in its own view), the
// verdict folds exactly its pages, a retired stream's late pages are
// dropped, an error page fails the listing honestly, and the helpers
// keep their bookkeeping exact.
func TestStreamPageLaws(t *testing.T) {
	_, b, _ := newTestBrowser(t, nil)
	b.s3, b.bucket, b.prefix = true, "bkt", "tui/"
	b.loading = true
	early := api.ListPage{Token: "t1", Bucket: "bkt", Prefix: "tui/", Entries: []listing.Entry{{Name: "a.txt"}}, Done: true}
	b.onListPage(early) // the stream emitted before the worker returned the token
	if len(b.pending) != 1 || len(b.grid.Rows) != 0 || !b.loading {
		t.Fatalf("an early page must park, not land: pending=%d rows=%d loading=%v", len(b.pending), len(b.grid.Rows), b.loading)
	}
	b.onListPage(api.ListPage{Token: "t1", Bucket: "other", Prefix: "", Done: true})
	b.onListPage(api.ListPage{Token: "t1", Bucket: "bkt", Prefix: "", Done: true})
	if len(b.pending) != 1 {
		t.Fatalf("a page of another view must never park: %d", len(b.pending))
	}
	// The verdict names the live stream: its pages fold and end the listing.
	b.listToken = "t1"
	for _, p := range b.pending {
		if p.Token == "t1" {
			b.foldPage(p)
		}
	}
	b.pending = nil
	if b.loading || b.listToken != "" || len(b.grid.Rows) != 1 || !strings.Contains(nameOf(b, 0), "a.txt") {
		t.Fatalf("the verdict must land the parked page: loading=%v token=%q rows=%s", b.loading, b.listToken, rowNames(b))
	}
	// A retired stream's late page is dropped even in the same view —
	// an error from the canceled listing must not fail the live one.
	before := b.toast
	b.retire("t9")
	b.loading = true
	b.onListPage(api.ListPage{Token: "t9", Bucket: "bkt", Prefix: "tui/", Done: true, Error: "context canceled"})
	if !b.loading || b.toast != before {
		t.Fatalf("a retired stream's page must be dropped: loading=%v toast=%q", b.loading, b.toast)
	}
	// A live error page fails honestly: the stale rows go, the toast names it.
	b.listToken = "t2"
	b.entries = []listing.Entry{{Name: "stale.txt"}}
	b.applyView()
	b.onListPage(api.ListPage{Token: "t2", Bucket: "bkt", Prefix: "tui/", Done: true, Error: "boom"})
	if b.loading || len(b.grid.Rows) != 0 || b.toast != string(glCross)+" boom" || b.toastOk {
		t.Fatalf("a live error page must fail the listing: loading=%v rows=%d toast=%q", b.loading, len(b.grid.Rows), b.toast)
	}
	// Bookkeeping: dropPending keeps other streams, retire keeps the
	// newest staleKeep tokens.
	b.pending = []api.ListPage{{Token: "a"}, {Token: "b"}}
	b.dropPending("a")
	if len(b.pending) != 1 || b.pending[0].Token != "b" {
		t.Fatalf("dropPending must keep other streams' pages: %+v", b.pending)
	}
	b.stale = nil
	for i := range staleKeep + 5 {
		b.retire(fmt.Sprintf("r%d", i))
	}
	if len(b.stale) != staleKeep || b.retired("r0") || b.retired("r4") || !b.retired(fmt.Sprintf("r%d", staleKeep+4)) {
		t.Fatalf("retire must keep the newest %d tokens: %d %v", staleKeep, len(b.stale), b.stale)
	}
	if b.retired("") {
		t.Fatal("the empty token is never retired")
	}
}

// TestNudgeSnapshotLaw pins the snapshot law: a burst of change nudges
// re-lists the view exactly once (one fresh listing per drain — a
// dropped nudge loses nothing, a burst costs one listing), and a nudge
// for another bucket or source is not this view's.
func TestNudgeSnapshotLaw(t *testing.T) {
	fake := apitest.NewFakeS3("bkt", "other")
	fake.Seed("bkt", "a.txt", "a")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 2)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)

	seq := b.listSeq
	for range 3 {
		app.PushEngine(EngineEvent{Name: api.EventS3Changed, Data: []any{map[string]string{"bucket": "bkt"}}})
	}
	// not this view: another bucket, another source
	app.PushEngine(EngineEvent{Name: api.EventS3Changed, Data: []any{map[string]string{"bucket": "other"}}})
	app.PushEngine(EngineEvent{Name: api.EventS3Changed, Data: []any{map[string]string{"source": "elsewhere", "bucket": "bkt"}}})
	app.PushEngine(EngineEvent{Name: api.EventRemoteChanged, Data: []any{map[string]string{"source": "elsewhere"}}})
	pumpEvents(t, app)
	waitRows(t, app, b, 1)
	if b.listSeq != seq+1 {
		t.Fatalf("a burst of three nudges must re-list exactly once: seq %d → %d", seq, b.listSeq)
	}
	// A burst with no event for this view costs nothing.
	app.PushEngine(EngineEvent{Name: api.EventS3Changed, Data: []any{map[string]string{"bucket": "other"}}})
	app.PushEngine(EngineEvent{Name: api.EventTransferUpdate, Data: []any{api.JobInfo{ID: "x", Status: api.JobRunning}}})
	pumpEvents(t, app)
	if b.listSeq != seq+1 {
		t.Fatalf("foreign nudges must not re-list: seq %d → %d", seq, b.listSeq)
	}
}

// TestHandoffAfterQuit pins the loop-closed contract: a handoff asked
// after Quit answers ErrLoopClosed instead of waiting forever.
func TestHandoffAfterQuit(t *testing.T) {
	app, _, _ := newTestBrowser(t, nil)
	app.Quit()
	if err := app.Handoff(func() error { return nil }); !errors.Is(err, ErrLoopClosed) {
		t.Fatalf("a handoff after quit must answer ErrLoopClosed, got %v", err)
	}
}
