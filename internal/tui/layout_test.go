package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The nothing-cut law in every language. Each window the face opens is
// rendered in each of the fifteen languages at the battery's 100x24 and
// at an 80-column terminal, and the frame must be honest:
//
//   - the box is whole inside the screen — its right border on every row
//     (content that overran the box paints over it), its left border on
//     every row, its title on the top border;
//   - every button the dialog owns is on its footer row (the chassis
//     drops the buttons that do not fit — a verb nobody can see is a verb
//     nobody can choose);
//   - every visible field's label is whole, and a hint the form wraps is
//     on the sheet row for row;
//   - no other line inside the box carries the truncation marker: the
//     face's own words are wrapped or the box is widened, never cut (the
//     states whose cells are windows by design — a path, a victim's name,
//     a table cell — are named in windowsBelow).
//
// The tests run in English (TestMain); a language seats its own after
// the boot (which seats the environment's language) and restores it.

// windows are the states whose value cells are windows of a longer
// value by design (the desktop's own text cells show a window too), and
// the one state whose ellipsis is its word's own (the Delete Window's
// "Counting…" line).
var windowsByDesign = map[string]bool{"properties": true, "conflict rows": true, "delete/counting": true}

// cellAt answers the rune painted at display column col of a frame line
// ("" past the end or in the right half of a wide rune).
func cellAt(line string, col int) string {
	x := 0
	for _, r := range line {
		w := runeWidth(r)
		if x == col {
			return string(r)
		}
		x += w
		if x > col {
			return ""
		}
	}
	return ""
}

// markerCell answers the display column of a frame line's truncation
// marker, -1 when it carries none.
func markerCell(line string) int {
	x := 0
	for _, r := range line {
		if string(r) == glyphEllipsis {
			return x
		}
		x += runeWidth(r)
	}
	return -1
}

// lineCells answers a frame line's display width.
func lineCells(line string) int { return StringWidth(line) }

// screenWidth answers the screen's width in cells (the plain lines are
// trimmed right, so the widest line is not the screen).
func screenWidth(app *App) int {
	w, _ := app.Screen().Size()
	return w
}

// checkBox pins a box-drawn widget (a dialog, a menu) whole on the frame;
// sw is the screen's width in cells.
func checkBox(t *testing.T, lang, name string, sw, x, y, w, h int, title string, lines []string) {
	t.Helper()
	if w < 2 || h < 2 {
		t.Fatalf("%s/%s: a box of %dx%d", lang, name, w, h)
	}
	if x < 0 || y < 0 || y+h > len(lines) {
		t.Errorf("%s/%s: the box at (%d,%d) %dx%d is off the %dx%d screen", lang, name, x, y, w, h, len(lines[0]), len(lines))
		return
	}
	for i := 0; i < h; i++ {
		row := lines[y+i]
		if lineCells(row) < x+w {
			t.Errorf("%s/%s: row %d ends before the box's right border: %q", lang, name, y+i, row)
			continue
		}
		wantL, wantR := glVert, glVert
		switch i {
		case 0:
			wantL, wantR = glTopLeft, glTopRight
		case h - 1:
			wantL, wantR = glBotLeft, glBotRight
		}
		if got := cellAt(row, x); got != string(wantL) {
			t.Errorf("%s/%s: row %d's left border is %q, want %q: %q", lang, name, y+i, got, wantL, row)
		}
		if got := cellAt(row, x+w-1); got != string(wantR) {
			t.Errorf("%s/%s: row %d's right border is %q, want %q (content overran the box): %q", lang, name, y+i, got, wantR, row)
		}
	}
	// A title carries no wrap: whole while the screen's widest box holds
	// it, cut with the marker past that (the screen's limit, named in the
	// docs) — never a box narrower than its title.
	if title != "" && !strings.Contains(lines[y], " "+title+" ") {
		if StringWidth(title)+6 <= max(sw-4, 20) {
			t.Errorf("%s/%s: the title %q is not whole on the top border: %q", lang, name, title, lines[y])
		} else if want := truncateFits(" "+title+" ", max(sw-4, 20)-4); !strings.Contains(lines[y], want) {
			t.Errorf("%s/%s: the cut title is not the chassis's own cut %q: %q", lang, name, want, lines[y])
		}
	}
}

// checkForm pins a form's words on the sheet: every visible label whole,
// every wrapped hint row on the frame.
func checkForm(t *testing.T, lang, name string, f *Form, sheet []string) {
	t.Helper()
	all := strings.Join(sheet, "\n")
	for _, fd := range f.Fields {
		if fd.Hidden {
			continue
		}
		if !strings.Contains(all, fd.Label) {
			t.Errorf("%s/%s: the label %q is not whole on the sheet:\n%s", lang, name, fd.Label, all)
		}
		if f.HintW > 0 {
			for _, hl := range f.hintLines(fd) {
				hl = strings.TrimSpace(hl)
				if hl != "" && !strings.Contains(all, hl) {
					t.Errorf("%s/%s: the hint row %q is not on the sheet whole:\n%s", lang, name, hl, all)
				}
			}
		}
	}
}

// checkDialog pins the top modal: the box, its buttons, its form, and no
// truncation marker in its own words.
func checkDialog(t *testing.T, lang, name string, app *App, lines []string) {
	t.Helper()
	m := app.TopModal()
	if m == nil {
		t.Fatalf("%s/%s: the dialog never opened", lang, name)
	}
	x, y, w, h := m.Rect()
	checkBox(t, lang, name, screenWidth(app), x, y, w, h, m.Title, lines)
	footer := ""
	if y+h-2 < len(lines) {
		footer = lines[y+h-2]
	}
	for _, bl := range buttonLabels(m) {
		if !strings.Contains(footer, " "+bl+" ") {
			t.Errorf("%s/%s: the button %q is not on the footer row %q (a %d-wide box)", lang, name, bl, footer, w)
		}
	}
	var f *Form
	switch d := m.Data.(type) {
	case *settingsDlg:
		f = d.form
	case *sourceEdit:
		f = d.form
	case *formAsk:
		f = d.form
	}
	sheet := lines[y : y+h]
	if f != nil {
		checkForm(t, lang, name, f, sheet)
	}
	if !windowsByDesign[name] {
		for i, l := range sheet {
			if i == 0 || i == len(sheet)-1 {
				continue // the borders
			}
			if c := markerCell(l); c >= 0 && (f == nil || c < f.last[0]) { // a form's value column is a window by design
				t.Errorf("%s/%s: row %d carries the truncation marker — the face's words are cut: %q", lang, name, y+i, l)
			}
		}
	}
}

// checkMenu pins the popup menu's box and its items' labels whole.
func checkMenu(t *testing.T, lang, name string, app *App, lines []string) {
	t.Helper()
	m := app.menu
	if m == nil {
		t.Fatalf("%s/%s: the menu never opened", lang, name)
	}
	x, y, w, h := m.Rect()
	checkBox(t, lang, name, screenWidth(app), x, y, w, h, "", lines)
	for i, it := range m.Items {
		if it.Separator {
			continue
		}
		if !strings.Contains(lines[y+1+i], it.Label) {
			t.Errorf("%s/%s: the item %q is cut: %q", lang, name, it.Label, lines[y+1+i])
		}
	}
}

// checkFace pins the standing face in the seated language: the rail's
// title and column head, the listing's title and column heads whole on
// the frame (the titles composed at a language switch), and the status
// line's item count whole at its right edge.
func checkFace(t *testing.T, lang string, app *App, b *Browser) {
	t.Helper()
	lines := draw(t, app, b)
	all := strings.Join(lines, "\n")
	for _, want := range []string{" " + i18n.T("search.scope") + " ", i18n.T("col.source"), i18n.T("objects"), i18n.T("col.name"), i18n.T("col.size"), i18n.T("tui.col.modified")} {
		if !strings.Contains(all, want) {
			t.Errorf("%s/the face: %q is not whole on the frame:\n%s", lang, want, all)
		}
	}
	if n := len(b.view); n > 0 {
		if want := strings.TrimSpace(i18n.N("tui.status.items", n)); !strings.HasSuffix(lines[len(lines)-1], want) {
			t.Errorf("%s/the status line: the count %q is not whole at the right edge: %q", lang, want, lines[len(lines)-1])
		}
	}
}

// everyWindow opens each window of the face in turn, checks it, and
// closes it — the list every language walks.
func everyWindow(t *testing.T, app *App, b *Browser, lang string) {
	t.Helper()
	check := func(name string) {
		t.Helper()
		checkDialog(t, lang, name, app, draw(t, app, b))
	}
	closeAll := func() {
		closeSheet(app)
		app.CloseMenu()
		b.xferOn, b.taskOn, b.logOn, b.cmdOpen = false, false, false, false
	}

	// ── Settings: six pages ────────────────────────────────────────────
	_, st := settingsSheet(t, app, b)
	for page := range st.pages {
		st.show(page)
		check(fmt.Sprintf("settings/%d", page))
	}
	// the unsaved-changes confirm over a dirty page (the glyph set cycled)
	st.show(0)
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyRight})
	app.handle(KeyEvent{Key: KeyEsc})
	check("settings/unsaved confirm")
	closeAll()

	// ── the source editor: every type page ─────────────────────────────
	for i, st := range sourceTypes {
		b.editSource(profile.Source{Type: st.Type}, false)
		ed := editorOf(t, app)
		ed.fType.Choice = i
		ed.rebuild()
		check("source editor/" + st.Type)
		closeAll()
	}

	// ── the license gate, the About window ─────────────────────────────
	b.pushLicenseGate(gateState(true))
	check("license gate")
	closeAll()
	b.pushLicenseDeclined()
	check("license declined")
	closeAll()
	for page := range 3 {
		b.promptAbout(page)
		check(fmt.Sprintf("about/%d", page))
		closeAll()
	}

	// ── the guards ─────────────────────────────────────────────────────
	b.confirmExit("1 session source(s) are unsaved") // the service's own text
	check("exit guard")
	closeAll()
	b.promptClearAll()
	check("clear all")
	closeAll()
	walkTo(t, app, b, "beta.bin")
	app.handle(KeyEvent{Key: KeyDelete})
	waitReady(t, app)
	check("delete")
	closeAll()

	// ── the Delete Window: every state it opens in ─────────────────────
	// hand-built payloads through the count's own landing road (the typed
	// partition, the keys' seat), the counting and the failed count through
	// the open road alone.
	delState := func(name, title, goLabel string, ask *delAsk) {
		t.Helper()
		d := b.pushDeleteWindow(ask, title, goLabel)
		ask.ready = true
		b.landDeleteFacts(ask, d)
		check(name)
		closeAll()
	}
	delTitle, delGo := i18n.T("delw.title"), i18n.T("delw.go")
	delInput := func() *TextInput {
		return &TextInput{Placeholder: i18n.T("tui.delete.typePlaceholder"), Focused: true}
	}
	delState("delete/plain", delTitle, delGo, &delAsk{target: "s3://lab/docs/report.pdf", keys: []string{"docs/report.pdf"}, ti: delInput(),
		stats: selectionStats(delFacts{objects: 1, bytes: 2048}), cands: []string{i18n.T("delw.noHistory")}})
	delState("delete/typed", delTitle, delGo, &delAsk{target: "s3://lab/docs/report.pdf", keys: []string{"docs/report.pdf"}, ti: delInput(), typed: true, word: "delete",
		stats: selectionStats(delFacts{objects: 1, bytes: 2048}), cands: []string{i18n.T("delw.noHistory")}})
	delState("delete/remote", delTitle, delGo, &delAsk{target: "lab:/srv/backup/db.dump", keys: []string{"/srv/backup/db.dump"}, ti: delInput(),
		stats: selectionStats(delFacts{objects: 1, bytes: 2048}), warn: i18n.T("tui.delete.remoteWarn"), cands: []string{i18n.T("tui.delete.remoteWarn")}})
	types := []string{delMarker, delKeep, delPermanent}
	for _, mode := range types {
		name := map[string]string{delMarker: "marker", delKeep: "keep", delPermanent: "permanent"}[mode]
		delState("delete/versioned/"+name, delTitle, delGo, &delAsk{target: "s3://lab/docs/report.pdf", keys: []string{"docs/report.pdf"}, ti: delInput(),
			stats: selectionStats(delFacts{objects: 1, bytes: 2048}), modes: types, versioned: true, mode: mode,
			cands: []string{i18n.T("delw.permWarn"), i18n.T("delw.keepWarn")}})
	}
	// the escalated count: the typed word demanded whatever the setting says,
	// the walk total behind a folder, unreadable paths named
	delState("delete/escalated", delTitle, delGo, &delAsk{target: "s3://lab/docs", keys: []string{"docs/", "notes.txt"}, ti: delInput(), typed: true, word: "delete", l2: true,
		stats: selectionStats(delFacts{objects: 1, folders: 1, total: 120, bytes: 5, unreadable: 2}), cands: []string{i18n.T("delw.noHistory")}})
	delState("delete/bucket", i18n.T("tui.delbucket.title", "bucket", "lab-bucket"), i18n.T("tui.delbucket.confirm"),
		&delAsk{kind: delBucket, target: "s3://lab-bucket", bucket: "lab-bucket", typed: true, word: "lab-bucket", l2: true, ti: &TextInput{Placeholder: "lab-bucket", Focused: true},
			stats: []string{i18n.T("delw.objects", "n", 3), i18n.T("ver.count", "n", 12), i18n.T("mark.count", "n", 2)},
			warn:  i18n.T("tui.delbucket.warnFull"),
			cands: []string{i18n.T("tui.delbucket.warnFull")}})
	// the bucket window while its count is away (the name typed into it)
	counting := &delAsk{kind: delBucket, target: "s3://lab-bucket", bucket: "lab-bucket", typed: true, word: "lab-bucket", ti: &TextInput{Placeholder: "lab-bucket", Focused: true}}
	b.pushDeleteWindow(counting, i18n.T("tui.delbucket.title", "bucket", "lab-bucket"), i18n.T("tui.delbucket.confirm"))
	typeKeys(t, app, "lab-bu")
	check("delete/counting")
	closeAll()
	// a failed count: the error in the window, the verb unarmed
	failed := &delAsk{target: "s3://lab/docs/report.pdf", keys: []string{"docs/report.pdf"}, ti: delInput(),
		err: asciiSafe("operation error S3: GetBucketVersioning, https response error StatusCode: 403, api error AccessDenied: Access Denied.")}
	d := b.pushDeleteWindow(failed, delTitle, delGo)
	failed.layout(d)
	check("delete/count failed")
	closeAll()

	// ── the conflicts ──────────────────────────────────────────────────
	b.promptConflict(i18n.T("tui.verb.upload"), "", func(string) {})
	check("classic conflict")
	closeAll()
	b.promptConflicts([]api.ConflictInfo{{Key: "alpha.txt", DecisionKey: "alpha.txt", SrcSize: 9, SrcTime: "2026-12-21T00:00:00Z",
		DstSize: 12, DstTime: "2026-12-20T00:00:00Z"}}, func(string, map[string]string) {})
	check("conflict rows")
	closeAll()

	// ── the profile file ───────────────────────────────────────────────
	b.promptProfileNew()
	check("profile new")
	closeAll()
	b.promptProfileOpen()
	check("profile open")
	closeAll()
	b.promptProfileSaveAs()
	check("profile save as")
	closeAll()

	// ── the prompts over the listing ───────────────────────────────────
	walkTo(t, app, b, "alpha.txt")
	b.promptRename()
	check("rename")
	closeAll()
	b.promptMkdir()
	check("new folder")
	closeAll()
	b.promptUpload()
	check("upload")
	closeAll()
	b.promptDownload()
	check("download")
	closeAll()
	app.handle(KeyEvent{Key: KeyEnter, Mod: ModAlt})
	check("properties")
	closeAll()
	b.promptRemoveSource()
	check("remove source")
	closeAll()
	b.promptNewBucket("")
	if app.TopModal() != nil {
		check("new bucket")
	}
	closeAll()

	// ── the help sheet, both pages ─────────────────────────────────────
	app.handle(KeyEvent{Key: KeyF1})
	ask := helpOf(t, app)
	check("help/keys")
	app.handle(KeyEvent{Key: KeyRight, Mod: ModCtrl})
	if ask.page != 1 {
		t.Fatalf("%s: Ctrl+Right must turn the help sheet to Commands", lang)
	}
	check("help/commands")
	closeAll()

	// ── the panels, the drawers, the bars ──────────────────────────────
	long := "long-name-long-name-long-name-long-name-long-name.bin"
	b.xferOn = true
	b.xfer = []*xferRow{{Label: glUp + " " + long, Sent: 50, Totl: 100}, {Label: glDown + " done.bin", Done: true}, {Label: glUp + " fail.bin", Err: "boom"}}
	b.taskOn = true
	b.tasks = []api.TaskInfo{{ID: "j1", Kind: "upload", Label: glUp + " " + long, Status: api.JobRunning, DoneUnits: 3, TotalUnits: 9,
		Phase: api.PhaseTransfer, Current: "x.bin", Speed: 2048, ElapsedMs: 1500}}
	b.logOn = true
	b.logs = []api.LogLine{{Level: api.LogError, Scope: "transfer", Source: "lab", Message: "the wire refused the request"}}
	panelLines := draw(t, app, b)
	b.xferOn, b.taskOn, b.logOn = false, false, false
	for _, title := range []string{i18n.T("tasks.title"), i18n.T("transfer.managerTitle"), i18n.T("tui.panel.log")} {
		if !strings.Contains(strings.Join(panelLines, "\n"), " "+title+" ") {
			t.Errorf("%s/the panels: the title %q is not whole on the frame:\n%s", lang, title, strings.Join(panelLines, "\n"))
		}
	}
	for _, want := range []string{taskVerb(&b.tasks[0]), taskPhase(&b.tasks[0])} {
		if want != "" && !strings.Contains(strings.Join(panelLines, "\n"), want) {
			t.Errorf("%s/the tasks panel: %q is not whole on the frame:\n%s", lang, want, strings.Join(panelLines, "\n"))
		}
	}

	// ── the menus ──────────────────────────────────────────────────────
	app.handle(key('m'))
	checkMenu(t, lang, "context menu", app, draw(t, app, b))
	app.CloseMenu()
	b.xferOn, b.xfer = true, []*xferRow{{ID: "j1", Label: glUp + " a.bin"}}
	b.xferSel = 0
	b.openPanelMenu(panelXfer, 2, 2)
	checkMenu(t, lang, "transfers menu", app, draw(t, app, b))
	app.CloseMenu()
	b.xferOn, b.xfer = false, nil
	b.openSourceMenu(2, 2)
	checkMenu(t, lang, "source menu", app, draw(t, app, b))
	app.CloseMenu()
}

func TestEveryLanguageLaysOut(t *testing.T) {
	for _, lang := range i18n.Codes() {
		for _, size := range [][2]int{{100, 24}, {80, 24}} {
			t.Run(fmt.Sprintf("%s/%d", lang, size[0]), func(t *testing.T) {
				app, b, _, _ := newLocalBrowser(t) // the boot seats the environment's language (English here)
				i18n.SetLang(lang)                 // the language seats after the boot (applyPrefs' road): nothing re-seats it under the sheet
				t.Cleanup(func() { i18n.SetLang("en") })
				b.titleTables() // the titles a language switch composes again (applyPrefs)
				b.rebuildRail()
				app.screen.Resize(size[0], size[1])
				app.resizeRoot()
				waitRows(t, app, b, 4)
				checkFace(t, lang, app, b)
				everyWindow(t, app, b, lang)
			})
		}
	}
}
