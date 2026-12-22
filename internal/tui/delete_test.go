package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MikkoP88/s3-bucket-browser/internal/apitest"
	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
)

// The Delete Window's pins: the desktop's ladder in the terminal's grammar —
// the typed word the setting arms, Shift+Del's permanent preset on a
// versioned bucket (and its honest plain read where there is no history),
// every delete type's act on the wire, the execute-time gate behind the
// window, the bucket ladder, the read-only refusal, the ring law, the warn
// slot's fixed height, the fold on a short screen, and a count that fails.

// delBtn focuses the window's verb button (Backtab off Cancel).
func delBtn(ask *delAsk) {
	ask.dlg.focusBtn = 1
	ask.cur = -1
}

// radioLine answers the drawn row of a radio stop (its "(o)"/"( )" box and
// label), "" when it is folded off the frame.
func radioLine(lines []string, label string) string {
	for _, l := range lines {
		if strings.Contains(l, "(o) "+label) || strings.Contains(l, "( ) "+label) {
			return l
		}
	}
	return ""
}

// TestDeleteTypedSetting pins the Require-typing setting: with it on even a
// one-object delete demands the typed word — the window says so, the verb's
// button is unarmed until the word is whole (from the button and from the
// input), Enter on the input submits armed only, and the word routes into
// the input from a button too.
func TestDeleteTypedSetting(t *testing.T) {
	app, b, _, root := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	b.prefs.DelTyped = true
	walkTo(t, app, b, "alpha.txt")
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if !ask.typed || ask.l2 || ask.word != "delete" || ask.cur != 0 || ask.dlg.focusBtn != -1 {
		t.Fatalf("the setting must arm the typed word and seat the keys on the input, got %+v cur=%d focusBtn=%d", ask.stats, ask.cur, ask.dlg.focusBtn)
	}
	lines := draw(t, app, b)
	if FindText(lines, `Type "delete" to confirm:`) < 0 || FindText(lines, "Remote sources have no trash or versions") < 0 {
		t.Fatalf("the typed window must show the demand and the consequence:\n%s", strings.Join(lines, "\n"))
	}
	if ask.armed() {
		t.Fatal("a missing word must leave the verb unarmed")
	}
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil {
		t.Fatal("an unarmed Delete must keep the window")
	}
	if _, err := os.Stat(filepath.Join(root, "alpha.txt")); err != nil {
		t.Fatal("an unarmed Delete must touch nothing")
	}
	typeKeys(t, app, "dele") // the word routes into the input from the button
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil {
		t.Fatal("a partial word must refuse too")
	}
	if got := ask.ti.Value(); got != "dele" {
		t.Fatalf("the runes must land in the input, got %q", got)
	}
	typeKeys(t, app, "te")
	if !ask.armed() {
		t.Fatal("the whole word must arm the verb")
	}
	// Enter on the input submits (the desktop's input law).
	ask.take(0)
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "Deleted 1 item")
	if _, err := os.Stat(filepath.Join(root, "alpha.txt")); !os.IsNotExist(err) {
		t.Fatalf("the typed delete must remove the file, err=%v", err)
	}
	if !b.toastOk || !strings.HasPrefix(b.toast, string(glCheck)) {
		t.Fatalf("a clean delete toasts its line, got %q ok=%v", b.toast, b.toastOk)
	}
	// The setting off: the same delete arms without the word.
	waitRows(t, app, b, 3)
	b.prefs.DelTyped = false
	walkTo(t, app, b, "gamma.md")
	app.handle(KeyEvent{Key: KeyDelete})
	ask = waitReady(t, app)
	if ask.typed || len(ask.rows) != 3 { // the target, the stats, the consequence
		t.Fatalf("without the setting a small delete must carry no typed partition, got typed=%v rows=%d", ask.typed, len(ask.rows))
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must cancel the window")
	}
}

// versionedBrowser seats the hermetic S3 with versioning on and one key's
// timeline: two versions, a marker, a third version (the live one).
func versionedBrowser(t *testing.T) (*App, *Browser, *apitest.FakeS3) {
	t.Helper()
	fake := apitest.NewFakeS3("bkt")
	fake.SetVersioning("bkt", "Enabled")
	fake.AddVersion("bkt", "hist.txt", "one")
	fake.AddVersion("bkt", "hist.txt", "two")
	fake.AddMarker("bkt", "hist.txt")
	fake.AddVersion("bkt", "hist.txt", "three")
	fake.Seed("bkt", "plain.txt", "p")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 2)
	return app, b, fake
}

// TestDeleteShiftDelPreset pins Shift+Del: the desktop's permanent preset.
// Where the bucket keeps no history the window opens as a plain delete with
// the consequence said aloud (there is nothing to destroy permanently
// but the object); where it does, the three delete types are offered with
// the permanent one chosen and its warning in the slot, the arrows choose a
// type (the slot's height never moves — choosing never re-flows the window),
// and the act destroys every version and marker of the selection on the wire.
func TestDeleteShiftDelPreset(t *testing.T) {
	fake := apitest.NewFakeS3("flat")
	fake.Seed("flat", "a.txt", "a")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "flat")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	app.handle(ev("Shift+Del"))
	ask := waitReady(t, app)
	if len(ask.modes) != 0 || ask.mode != "" || ask.warnLine() != i18n.T("delw.noHistory") || ask.typed {
		t.Fatalf("a bucket without history must open Shift+Del as a plain delete with the consequence said, got modes=%v mode=%q warn=%q typed=%v", ask.modes, ask.mode, ask.warnLine(), ask.typed)
	}
	app.handle(KeyEvent{Key: KeyEsc})

	app, b, fake = versionedBrowser(t)
	walkTo(t, app, b, "hist.txt")
	app.handle(ev("Shift+Del"))
	ask = waitReady(t, app)
	if !ask.versioned || !slices.Equal(ask.modes, []string{delMarker, delKeep, delPermanent}) || ask.mode != delPermanent {
		t.Fatalf("Shift+Del must offer the three types on the permanent one, got modes=%v mode=%q", ask.modes, ask.mode)
	}
	if ask.warnLine() != i18n.T("delw.permWarn") || strings.Join(ask.stats, " ") != "1 object(s) "+string(glSep)+" 5 B" {
		t.Fatalf("the permanent choice must carry its warning over the stats, got warn=%q stats=%q", ask.warnLine(), ask.stats)
	}
	lines := draw(t, app, b)
	for _, want := range []string{"Delete type:", "(o) Delete permanently (all versions)", "( ) Delete (add delete marker)", "( ) Delete all except current version", i18n.T("delw.permWarn")} {
		if FindText(lines, want) < 0 {
			t.Fatalf("the versioned window must carry %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	// The arrows choose; the slot keeps its height whichever type is chosen.
	height := len(ask.rows)
	ask.take(0) // the keys on the marker radio
	app.handle(KeyEvent{Key: KeyLeft})
	if ask.cur != 2 || ask.mode != delPermanent {
		t.Fatalf("Left on the first radio must wrap to the last, got cur=%d mode=%q", ask.cur, ask.mode)
	}
	app.handle(KeyEvent{Key: KeyRight})
	if ask.cur != 0 || ask.mode != delMarker || ask.warnLine() != "" {
		t.Fatalf("Right must choose the marker type (no warning of its own), got cur=%d mode=%q warn=%q", ask.cur, ask.mode, ask.warnLine())
	}
	app.handle(KeyEvent{Key: KeyDown})
	if ask.cur != 1 || ask.mode != delKeep || ask.warnLine() != i18n.T("delw.keepWarn") {
		t.Fatalf("Down must choose keep-current with its warning, got cur=%d mode=%q warn=%q", ask.cur, ask.mode, ask.warnLine())
	}
	if len(ask.rows) != height {
		t.Fatalf("choosing a type must never resize the window: %d rows then %d", height, len(ask.rows))
	}
	lines = draw(t, app, b)
	if l := radioLine(lines, i18n.T("delm.keep")); !strings.Contains(l, "(o)") {
		t.Fatalf("the chosen type's radio must be filled, got %q", l)
	}
	if FindText(lines, i18n.T("delw.keepWarn")) < 0 || FindText(lines, i18n.T("delw.permWarn")) >= 0 {
		t.Fatalf("the slot must show the chosen type's warning alone:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyEnter}) // Enter on a radio is swallowed
	if app.TopModal() == nil || len(fake.Versions("bkt")) != 4 {
		t.Fatal("Enter on a radio must fire nothing")
	}
	// Back to the permanent preset and the act: every version and marker of
	// the key destroyed — the plain object beside it untouched.
	ask.take(0)
	app.handle(KeyEvent{Key: KeyLeft})
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "Destroyed 4 version(s)/marker(s) permanently")
	if ids := fake.VersionIDs("bkt", "hist.txt"); len(ids) != 0 || slices.Contains(fake.Keys("bkt"), "hist.txt") {
		t.Fatalf("the permanent act must destroy the key's whole timeline, got %v keys=%v", ids, fake.Keys("bkt"))
	}
	if keys := fake.Keys("bkt"); !slices.Equal(keys, []string{"plain.txt"}) {
		t.Fatalf("nothing beside the selection may go, got %v", keys)
	}
	waitRows(t, app, b, 1)
}

// TestDeleteKeepCurrent pins the keep-current type's act: the history goes,
// the current version stays as it is.
func TestDeleteKeepCurrent(t *testing.T) {
	app, b, fake := versionedBrowser(t)
	walkTo(t, app, b, "hist.txt")
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if ask.mode != delMarker || ask.typed || ask.cur != 0 {
		t.Fatalf("Del on a versioned bucket must open on the safe type with the keys on its radio, got mode=%q typed=%v cur=%d", ask.mode, ask.typed, ask.cur)
	}
	app.handle(KeyEvent{Key: KeyDown})
	if ask.mode != delKeep {
		t.Fatalf("Down must choose keep-current, got %q", ask.mode)
	}
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "Deleted the history of 3 item(s)") // the desktop's own line: n counts the versions
	if ids := fake.VersionIDs("bkt", "hist.txt"); !slices.Equal(ids, []string{"v4"}) {
		t.Fatalf("keep-current must destroy everything but the current version, got %v", ids)
	}
	if keys := fake.Keys("bkt"); !slices.Equal(keys, []string{"hist.txt", "plain.txt"}) {
		t.Fatalf("the live object must stay, got %v", keys)
	}
	if body, _ := fakeLive(t, fake, "bkt", "hist.txt"); body != "three" {
		t.Fatalf("the current version's bytes must be untouched, got %q", body)
	}
}

// TestDeleteMarkerAct pins the safe type's act: a plain delete on a
// versioned bucket writes a marker — the object leaves the listing, its
// history stays, and the toast says it is restorable.
func TestDeleteMarkerAct(t *testing.T) {
	app, b, fake := versionedBrowser(t)
	walkTo(t, app, b, "hist.txt")
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if ask.typed || ask.l2 {
		t.Fatalf("a one-object marker delete must arm without the word, got typed=%v l2=%v", ask.typed, ask.l2)
	}
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "Deleted 1 object(s) "+string(glDash)+" restorable from version history")
	if keys := fake.Keys("bkt"); slices.Contains(keys, "hist.txt") {
		t.Fatalf("the marker must take the object off the listing, got %v", keys)
	}
	vers := fake.Versions("bkt")
	if len(vers) != 5 || !vers[4].Marker || vers[4].Key != "hist.txt" {
		t.Fatalf("the history must grow a marker on top, got %+v", vers)
	}
	waitRows(t, app, b, 1)
}

// fakeLive reads one key's live bytes through the fake's own store.
func fakeLive(t *testing.T, fake *apitest.FakeS3, bucket, key string) (string, bool) {
	t.Helper()
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	s, ok := fake.Objects[bucket][key]
	return s, ok
}

// TestDeleteExecuteTimeGate pins the gate behind the window: the service
// re-counts at act time, and a selection that grew past the force threshold
// after the window opened is refused by name — nothing deleted.
func TestDeleteExecuteTimeGate(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "many/one.txt", "o")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if ask.typed || ask.l2 || strings.Join(ask.stats, " ") != "1 folder(s) "+string(glSep)+" 1 object(s) in all "+string(glSep)+" 1 B" {
		t.Fatalf("a one-object folder must arm plainly, got typed=%v l2=%v stats=%q", ask.typed, ask.l2, ask.stats)
	}
	// The world moves under the open window: 51 more objects land behind the
	// folder (a teammate's upload, a sync).
	for i := range 51 {
		fake.Seed("bkt", fmt.Sprintf("many/late%02d.txt", i), "l")
	}
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "typed confirmation (force) required to delete")
	if b.toastOk || !strings.HasPrefix(b.toast, string(glCross)) || !strings.Contains(b.toast, "53 object(s) selected") {
		t.Fatalf("the gate's refusal must land as a warn toast naming the count, got %q ok=%v", b.toast, b.toastOk)
	}
	if n := len(fake.Keys("bkt")); n != 52 {
		t.Fatalf("a refused act must delete nothing, got %d keys", n)
	}
	if len(fake.DeletedKeys()) != 0 {
		t.Fatalf("nothing may ride the delete wire, got %v", fake.DeletedKeys())
	}
	waitRows(t, app, b, 1)
}

// TestDeleteBucketLadder pins the bucket window: the bucket's own name is
// the typed word whatever the setting says (it can be typed while the count
// runs, but nothing fires before the count lands), a wrong word refuses,
// Cancel keeps the bucket, the act removes the bucket with everything in it
// and a source scoped to it with it — the seat stays the source it dialed —
// and an empty bucket is said empty.
func TestDeleteBucketLadder(t *testing.T) {
	fake := apitest.NewFakeS3("gone", "keep")
	fake.Seed("gone", "x.txt", "x")
	fake.Seed("gone", "y.txt", "yy")
	// The preview's status call (GET /bucket?versioning — its count LIST
	// rides list-type=2) parks on demand, saying so: a test that releases
	// a parked request must know it arrived (a release sent into an empty
	// channel waits forever).
	hold, release, parked := &atomic.Bool{}, make(chan struct{}), make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, k := apitest.SplitS3Path(r.URL.Path)
		if hold.Load() && r.Method == http.MethodGet && b != "" && k == "" && r.URL.Query().Get("list-type") == "" {
			parked <- struct{}{}
			<-release
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // registered second: runs first
	fake.Mu.Lock()
	fake.URL = srv.URL
	fake.Mu.Unlock()
	app, b, _ := newTestBrowser(t, func(svc *api.App) {
		lab := apitest.S3Source("acct", fake.URL) // the account source sorts first: the boot seats it
		lab.ID = "acct"
		if err := svc.SaveSource(lab); err != nil {
			t.Fatal(err)
		}
		g := apitest.S3Source("gone", fake.URL)
		g.ID, g.Bucket = "gone", "gone"
		if err := svc.SaveSource(g); err != nil {
			t.Fatal(err)
		}
	})
	waitRows(t, app, b, 2) // gone, keep
	if len(b.sources) != 2 || b.sourceName() != "acct" {
		t.Fatalf("the account source must be seated with the scoped source after it on the rail, got %d seated=%q", len(b.sources), b.sourceName())
	}

	// ── Cancel keeps the bucket ────────────────────────────────────────
	// (The count lands before the window is cancelled, so no preview of
	// this window is still in flight when the next one parks its call.)
	walkTo(t, app, b, "gone")
	app.handle(KeyEvent{Key: KeyDelete})
	m := waitModal(t, app, "Delete bucket gone")
	ask, ok := m.Data.(*delAsk)
	if !ok {
		t.Fatalf("the bucket ladder's payload: %T", m.Data)
	}
	if ask.kind != delBucket || !ask.typed || ask.word != "gone" || ask.target != "s3://gone" || ask.cur != -1 || m.focusBtn != 0 {
		t.Fatalf("the bucket window must demand the bucket's name from Cancel while it counts, got %+v cur=%d focusBtn=%d", ask, ask.cur, m.focusBtn)
	}
	if got := buttonLabels(m); !slices.Equal(got, []string{"Cancel", "Delete bucket"}) {
		t.Fatalf("the bucket window's buttons, got %v", got)
	}
	ask = waitReady(t, app)
	if ask.cur != 0 || ask.dlg.focusBtn != -1 || ask.armed() {
		t.Fatalf("the landed count must seat the keys on the typed input and leave the verb unarmed without the name, got cur=%d focusBtn=%d armed=%v", ask.cur, ask.dlg.focusBtn, ask.armed())
	}
	lines := draw(t, app, b)
	for _, want := range []string{`Type "gone" to confirm:`, "s3://gone", "2 object(s)", i18n.T("tui.delbucket.warnFull")} {
		if FindText(lines, want) < 0 {
			t.Fatalf("the bucket window must carry %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil || !fake.HasBucket("gone") || len(fake.Keys("gone")) != 2 {
		t.Fatal("Cancel must keep the bucket and everything in it")
	}

	// ── the ladder: the name typed while the count is away ────────────
	walkTo(t, app, b, "gone")
	hold.Store(true)
	app.handle(KeyEvent{Key: KeyDelete})
	ask = waitModal(t, app, "Delete bucket gone").Data.(*delAsk)
	<-parked                 // the count's wire call is away
	typeKeys(t, app, "gone") // the whole name while the count is away
	if got := ask.ti.Value(); got != "gone" {
		t.Fatalf("the name must land in the input while the window counts, got %q", got)
	}
	if ask.ready {
		t.Fatal("the window must still be counting")
	}
	if FindText(draw(t, app, b), "Counting") < 0 {
		t.Fatal("the counting line must be on the frame")
	}
	if ask.armed() {
		t.Fatal("the whole name before the count lands must arm nothing")
	}
	if ask.cur != -1 || ask.dlg.focusBtn != 0 {
		t.Fatalf("the keys must wait on Cancel while the count is away, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil || !fake.HasBucket("gone") || len(fake.DeletedKeys()) != 0 {
		t.Fatalf("nothing may fire before the count lands (top=%v has=%v deleted=%v ready=%v)", app.TopModal() != nil, fake.HasBucket("gone"), fake.DeletedKeys(), ask.ready)
	}
	hold.Store(false)
	release <- struct{}{} // the parked count call proceeds; the count lands
	ask = waitReady(t, app)
	if ask.cur != -1 || ask.dlg.focusBtn != 1 || !ask.armed() {
		t.Fatalf("the landed count must leave the keys where the user put them (the verb's button) and arm the whole name, got cur=%d focusBtn=%d armed=%v", ask.cur, ask.dlg.focusBtn, ask.armed())
	}
	if !ask.l2 || ask.warnLine() != i18n.T("tui.delbucket.warnFull") || !slices.Equal(ask.stats, []string{"2 object(s)"}) { // the preview counts; the desktop shows no bytes here
		t.Fatalf("a full bucket must show its count and the permanent consequence, got l2=%v warn=%q stats=%q", ask.l2, ask.warnLine(), ask.stats)
	}
	if FindText(draw(t, app, b), "Removes the bucket AND all of its contents") < 0 {
		t.Fatal("the consequence line must be on the frame")
	}
	// A wrong word refuses from the button: the input's own editing clears
	// the name, the verb keeps the window.
	ask.take(0) // the typed input (no radios in this window)
	app.handle(KeyEvent{Rune: 'u', Key: KeyRune, Mod: ModCtrl})
	if got := ask.ti.Value(); got != "" {
		t.Fatalf("Ctrl+U must clear the typed name, got %q", got)
	}
	if ask.armed() {
		t.Fatal("an emptied input must leave the verb unarmed")
	}
	typeKeys(t, app, "gon")
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil || !fake.HasBucket("gone") || len(fake.DeletedKeys()) != 0 {
		t.Fatalf("a partial name must refuse (top=%v has=%v deleted=%v value=%q armed=%v)", app.TopModal() != nil, fake.HasBucket("gone"), fake.DeletedKeys(), ask.ti.Value(), ask.armed())
	}
	typeKeys(t, app, "e") // from the button the runes still reach the input
	if !ask.armed() || ask.ti.Value() != "gone" {
		t.Fatalf("the whole name must arm the verb, got %q", ask.ti.Value())
	}
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "Bucket removed (2 object(s) emptied)")
	if fake.HasBucket("gone") || !slices.Equal(fake.DeletedBuckets, []string{"gone"}) {
		t.Fatalf("the bucket must be gone from the store, got deleted=%v", fake.DeletedBuckets)
	}
	// The scoped source left with its bucket; the seat stays the account
	// source; the listing re-listed without the bucket.
	if names := sourceNames(b); !slices.Equal(names, []string{"acct"}) {
		t.Fatalf("a source scoped to the removed bucket must leave the rail, got %v", names)
	}
	if b.sourceName() != "acct" || !b.seated() {
		t.Fatalf("the seat must stay the account source, got %q seated=%v", b.sourceName(), b.seated())
	}
	waitRows(t, app, b, 1)
	if got := rowNames(b); !strings.Contains(got, "keep") || strings.Contains(got, "gone") {
		t.Fatalf("the bucket list must re-list without the bucket, got %q", got)
	}

	// ── Enter on the focused Cancel while counting keeps the bucket ───
	walkTo(t, app, b, "keep")
	hold.Store(true)
	app.handle(KeyEvent{Key: KeyDelete})
	waitModal(t, app, "Delete bucket keep")
	<-parked
	app.handle(KeyEvent{Key: KeyEnter}) // Cancel is the focused button: Enter keeps
	hold.Store(false)
	release <- struct{}{} // the count lands into a window that walked away
	if app.TopModal() != nil || !fake.HasBucket("keep") {
		t.Fatal("Enter on Cancel while counting must keep the bucket and close the window")
	}

	// ── an empty bucket is said empty ──────────────────────────────────
	walkTo(t, app, b, "keep")
	app.handle(KeyEvent{Key: KeyDelete})
	ask = waitReady(t, app)
	if ask.l2 || ask.stats[0] != i18n.T("tui.delbucket.empty") || ask.warnLine() != i18n.T("tui.delbucket.warnEmpty") || !ask.typed {
		t.Fatalf("an empty bucket must be said empty and still demand its name, got %+v", ask.stats)
	}
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil {
		t.Fatal("the empty bucket's name is still the typed word")
	}
	typeKeys(t, app, "keep")
	app.handle(KeyEvent{Key: KeyEnter})
	waitToast(t, app, b, "Bucket removed (0 object(s) emptied)")
	if fake.HasBucket("keep") {
		t.Fatal("the empty bucket must be removed")
	}
	// The bucket list is empty now; the seat stands.
	if !b.seated() || b.sourceName() != "acct" {
		t.Fatalf("the seat must survive an emptied bucket list, got %q", b.sourceName())
	}
}

// sourceNames answers the rail's source names in order.
func sourceNames(b *Browser) []string {
	out := make([]string, len(b.sources))
	for i, s := range b.sources {
		out[i] = s.Name
	}
	return out
}

// TestDeleteBucketReadOnly pins the read-only law on the bucket list: Del on
// a bucket row of a read-only source refuses by name — no window opens.
func TestDeleteBucketReadOnly(t *testing.T) {
	fake := apitest.NewFakeS3("data")
	fake.Seed("data", "a.txt", "a")
	url := fake.Serve(t)
	app, b, _ := newTestBrowser(t, func(svc *api.App) {
		ro := apitest.S3Source("ro", url)
		ro.ID, ro.ReadOnly = "ro", true
		if err := svc.SaveSource(ro); err != nil {
			t.Fatal(err)
		}
	})
	waitRows(t, app, b, 1)
	app.handle(KeyEvent{Key: KeyDelete})
	if app.TopModal() != nil || !strings.Contains(b.toast, "ro is read-only "+string(glDash)+" delete refused") || b.toastOk {
		t.Fatalf("a read-only source must refuse the bucket ladder by name, got modal=%v toast=%q", app.TopModal() != nil, b.toast)
	}
	// The menu's entry rests too.
	app.handle(key('m'))
	if app.menu == nil {
		t.Fatal("the context menu must open")
	}
	idx := -1
	for i, it := range app.menu.Items {
		if strings.HasPrefix(it.Label, "Delete bucket") {
			idx = i
			if !it.Disabled {
				t.Fatal("the bucket menu's delete entry must rest on a read-only source")
			}
		}
	}
	if idx < 0 {
		t.Fatalf("the bucket list's menu must carry the delete entry: %+v", app.menu.Items)
	}
	app.CloseMenu()
	if !fake.HasBucket("data") {
		t.Fatal("nothing may touch the bucket")
	}
}

// TestDeleteContextMenu pins the menu road to the window: Delete… on the
// listing's menu opens the Delete Window for the selected rows.
func TestDeleteContextMenu(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	walkTo(t, app, b, "beta.bin")
	app.handle(key('m'))
	idx := -1
	for i, it := range app.menu.Items {
		if strings.HasPrefix(it.Label, "Delete") && it.Accelerator == "Del" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("the menu must carry Delete… with its accelerator: %+v", app.menu.Items)
	}
	app.menu.sel = idx
	app.handle(KeyEvent{Key: KeyEnter})
	ask := waitReady(t, app)
	if ask.keys[0] != "/beta.bin" || app.menu != nil {
		t.Fatalf("the menu's Delete must open the window on the selected row (menu closed), got keys=%v menu=%v", ask.keys, app.menu)
	}
	app.handle(KeyEvent{Key: KeyEsc})
}

// TestDeleteRingLaw pins the key ring of a versioned typed window — the
// radio group is ONE stop (the desktop's tab law: Tab and Backtab leave it
// for the input or the buttons without choosing a type, and entering it
// lands the cursor on the chosen type; the arrows choose), the typed
// input sits between the group and Cancel, the footer's buttons close the
// ring, and Esc anywhere cancels.
func TestDeleteRingLaw(t *testing.T) {
	app, b, fake := versionedBrowser(t)
	b.prefs.DelTyped = true
	walkTo(t, app, b, "hist.txt")
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if ask.stops() != 4 || ask.cur != 3 || ask.mode != delMarker {
		t.Fatalf("three radios and the input make four stops with the keys on the input and the safe type chosen, got stops=%d cur=%d mode=%q", ask.stops(), ask.cur, ask.mode)
	}
	// The arrows choose; Tab off the input is Cancel, Backtab the chosen radio.
	app.handle(KeyEvent{Key: KeyTab})
	if ask.cur != -1 || ask.dlg.focusBtn != 0 {
		t.Fatalf("Tab off the input must seat Cancel, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyTab}) // the footer's own ring: Cancel -> Delete
	if ask.dlg.focusBtn != 1 {
		t.Fatalf("Tab from Cancel must seat Delete, got %d", ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyTab}) // off Delete: the content's first stop, the chosen radio
	if ask.cur != 0 || ask.dlg.focusBtn != -1 || ask.mode != delMarker {
		t.Fatalf("Tab off Delete must land on the chosen radio, got cur=%d focusBtn=%d mode=%q", ask.cur, ask.dlg.focusBtn, ask.mode)
	}
	// The chosen type survives the ring: keep-current picked by the arrows
	// stays chosen through the input, Cancel and Delete — the verb fires it.
	app.handle(KeyEvent{Key: KeyDown})
	if ask.cur != 1 || ask.mode != delKeep {
		t.Fatalf("Down must choose keep-current, got cur=%d mode=%q", ask.cur, ask.mode)
	}
	app.handle(KeyEvent{Key: KeyTab}) // the group -> the input
	if ask.cur != 3 || ask.mode != delKeep {
		t.Fatalf("Tab off the group must take the input and keep the choice, got cur=%d mode=%q", ask.cur, ask.mode)
	}
	app.handle(KeyEvent{Key: KeyUp}) // the input -> the group, on the chosen type
	if ask.cur != 1 || ask.mode != delKeep {
		t.Fatalf("Up off the input must land on the chosen radio, got cur=%d mode=%q", ask.cur, ask.mode)
	}
	app.handle(KeyEvent{Key: KeyLeft})
	if ask.cur != 0 || ask.mode != delMarker {
		t.Fatalf("Left must choose the marker type, got cur=%d mode=%q", ask.cur, ask.mode)
	}
	app.handle(KeyEvent{Key: KeyRight})
	if ask.cur != 1 || ask.mode != delKeep {
		t.Fatalf("Right must choose keep-current again, got cur=%d mode=%q", ask.cur, ask.mode)
	}
	app.handle(KeyEvent{Key: KeyRight})
	if ask.cur != 2 || ask.mode != delPermanent {
		t.Fatalf("Right must choose the permanent type, got cur=%d mode=%q", ask.cur, ask.mode)
	}
	// Backtab off the group is Delete, the choice kept; Enter on a radio
	// fires nothing.
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil || len(fake.Versions("bkt")) != 4 {
		t.Fatal("Enter on a radio must fire nothing")
	}
	app.handle(KeyEvent{Key: KeyBacktab})
	if ask.cur != -1 || ask.dlg.focusBtn != 1 || ask.mode != delPermanent {
		t.Fatalf("Backtab off the group must seat Delete and keep the choice, got cur=%d focusBtn=%d mode=%q", ask.cur, ask.dlg.focusBtn, ask.mode)
	}
	app.handle(KeyEvent{Key: KeyBacktab}) // Delete -> Cancel (the footer's ring)
	if ask.dlg.focusBtn != 0 {
		t.Fatalf("Backtab from Delete must seat Cancel, got %d", ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyBacktab}) // off Cancel: the content's last stop, the input
	if ask.cur != 3 || ask.dlg.focusBtn != -1 {
		t.Fatalf("Backtab off Cancel must take the input, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	// A non-typed versioned window: the group is both the first and the
	// last stop.
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil || len(fake.Versions("bkt")) != 4 {
		t.Fatal("Esc must cancel the window and delete nothing")
	}
	b.prefs.DelTyped = false
	app.handle(KeyEvent{Key: KeyDelete})
	ask = waitReady(t, app)
	if ask.stops() != 3 || ask.cur != 0 {
		t.Fatalf("without the typed word the three radios are the stops with the keys on the chosen one, got stops=%d cur=%d", ask.stops(), ask.cur)
	}
	app.handle(KeyEvent{Key: KeyTab}) // the group -> Cancel
	if ask.cur != -1 || ask.dlg.focusBtn != 0 {
		t.Fatalf("Tab off the group must seat Cancel, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyBacktab}) // Cancel -> the group
	if ask.cur != 0 || ask.dlg.focusBtn != -1 {
		t.Fatalf("Backtab off Cancel must take the chosen radio, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyBacktab}) // the group -> Delete
	if ask.cur != -1 || ask.dlg.focusBtn != 1 {
		t.Fatalf("Backtab off the group must seat Delete, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyTab}) // Delete -> the group
	if ask.cur != 0 || ask.dlg.focusBtn != -1 {
		t.Fatalf("Tab off Delete must take the chosen radio, got cur=%d focusBtn=%d", ask.cur, ask.dlg.focusBtn)
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil || len(fake.Versions("bkt")) != 4 {
		t.Fatal("Esc must cancel the window and delete nothing")
	}
}

// TestDeleteFoldLaw pins the fold on a short screen: a window whose rows
// outnumber its box shows the typed input when the keys are on the buttons
// (the word is the guard), the chosen radio with its hint when the keys are
// on it, and the wheel scrolls the rows one line at a time.
func TestDeleteFoldLaw(t *testing.T) {
	app, b, fake := versionedBrowser(t)
	b.prefs.DelTyped = true
	app.screen.Resize(70, 13)
	app.resizeRoot()
	walkTo(t, app, b, "hist.txt")
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	draw(t, app, b)
	h := ask.height()
	if n := len(ask.rows); n <= h || h < 3 {
		t.Fatalf("the short screen must fold the window: %d rows in %d", n, h)
	}
	// The keys landed on the input: the fold shows the tail — the demand
	// and the input on the frame, the target's headline not.
	lines := draw(t, app, b)
	if FindText(lines, `Type "delete" to confirm:`) < 0 || FindText(lines, "s3://bkt/hist.txt") >= 0 {
		t.Fatalf("a typed window with the keys on the input must show the typed partition:\n%s", strings.Join(lines, "\n"))
	}
	// The keys on the first radio: its rows travel into the window.
	ask.take(0)
	lines = draw(t, app, b)
	if l := radioLine(lines, i18n.T("delm.marker")); l == "" || FindText(lines, i18n.T("delm.markerHint")) < 0 {
		t.Fatalf("the focused radio and its hint must be on screen (fold=%d):\n%s", ask.fold, strings.Join(lines, "\n"))
	}
	if FindText(lines, `Type "delete" to confirm:`) >= 0 {
		t.Fatalf("a window of %d rows cannot hold both the radio and the input:\n%s", h, strings.Join(lines, "\n"))
	}
	// The keys on the buttons of a typed window: the tail again (the input).
	delBtn(ask)
	draw(t, app, b)
	if ask.fold != len(ask.rows)-h {
		t.Fatalf("with the keys on the buttons a typed window must show its tail, got fold=%d want %d", ask.fold, len(ask.rows)-h)
	}
	// The wheel scrolls the fold, clamped to the rows.
	app.screen.mouse = true
	_, by, bw, bh := ask.dlg.Rect()
	wheel := func(typ MouseType) { app.handle(MouseEvent{Type: typ, X: bw / 2, Y: by + bh/2}) }
	wheel(MouseWheelUp)
	if ask.fold != len(ask.rows)-h-1 {
		t.Fatalf("a wheel notch up must scroll one row, got fold=%d", ask.fold)
	}
	for range len(ask.rows) {
		wheel(MouseWheelUp)
	}
	if ask.fold != 0 {
		t.Fatalf("the fold must clamp at the head, got %d", ask.fold)
	}
	for range len(ask.rows) {
		wheel(MouseWheelDown)
	}
	if ask.fold != len(ask.rows)-h {
		t.Fatalf("the fold must clamp at the tail, got %d", ask.fold)
	}
	// A wide screen again: everything fits, the fold is gone.
	app.screen.Resize(100, 24)
	app.resizeRoot()
	draw(t, app, b)
	if ask.fold != 0 || len(ask.rows) > ask.height() {
		t.Fatalf("a fitting window must show every row, got fold=%d rows=%d height=%d", ask.fold, len(ask.rows), ask.height())
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if !fake.HasBucket("bkt") || len(fake.Versions("bkt")) != 4 {
		t.Fatal("the fold law must delete nothing")
	}
}

// TestDeleteCountError pins a count that fails: the window says the error,
// the verb stays unarmed (Enter is a no-op), nothing is deleted, and Esc
// closes it.
func TestDeleteCountError(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	fake.Seed("bkt", "many/one.txt", "o")
	fake.Fault("LIST", "bkt", "many/", 3) // every retry of the preview's walk
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	fake.Fault("LIST", "bkt", "many/", 3) // re-armed after the listing's own walk
	app.handle(KeyEvent{Key: KeyDelete})
	ask := waitReady(t, app)
	if ask.err == "" || ask.ready || ask.armed() {
		t.Fatalf("a failed count must land as the window's error and never arm, got %+v", ask)
	}
	lines := draw(t, app, b)
	if FindText(lines, string(glCross)) < 0 || FindText(lines, "Counting") >= 0 || FindText(lines, `Type "delete"`) >= 0 {
		t.Fatalf("the failed window must show the error and no demand:\n%s", strings.Join(lines, "\n"))
	}
	delBtn(ask)
	app.handle(KeyEvent{Key: KeyEnter})
	if app.TopModal() == nil || len(fake.Keys("bkt")) != 1 || len(fake.DeletedKeys()) != 0 {
		t.Fatal("a failed count must keep the window and delete nothing")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must close the failed window")
	}
}

// TestDeleteNothingSelected pins the honest refusals before a window: an
// empty listing, no source seated.
func TestDeleteNothingSelected(t *testing.T) {
	fake := apitest.NewFakeS3("bkt")
	app, b, _ := newTestBrowser(t, seedS3(t, fake, "lab"))
	waitRows(t, app, b, 1)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 0)
	app.handle(KeyEvent{Key: KeyDelete})
	if app.TopModal() != nil || b.toast != i18n.T("tui.err.nothingSelected") || b.toastOk {
		t.Fatalf("Del over an empty listing must refuse, got modal=%v toast=%q", app.TopModal() != nil, b.toast)
	}
	// Back on the bucket list the rows are back: with the seat gone the
	// verb refuses before any window.
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 1)
	b.dialed = false
	b.toast = ""
	app.handle(KeyEvent{Key: KeyDelete})
	if app.TopModal() != nil || b.toast != i18n.T("tui.err.noSource") {
		t.Fatalf("Del with no source seated must refuse, got toast=%q", b.toast)
	}
}
