package tui

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/MikkoP88/s3-bucket-browser/internal/apitest"
	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The key map's pins. keymap.go is one table and three faces read it —
// the dispatch (lookup), the F1 sheet and docs/tui.md — so the tests
// here prove the identity from every end: the table is whole (every line
// parses, has its verb, sits in a known section), the precedence is the
// grammar (a panel's r retries before the listing's r refreshes), the
// dispatch function compares no key of its own, the real chain reaches
// the lines for the keys this round added, the sheet and the docs carry
// every line, and the context menus read their accelerators off the same
// table. The command bar's table (commands.go), the navigation history
// (history.go) and the selection verbs ride along.

// keymapOwners is the exact set of lines the walk does not run — a
// line here is documented on the sheet and answered by its owner.
var keymapOwners = []string{"move", "jump", "open", "mark", "mouse-open", "mouse-mark", "mouse-menu", "mouse-wheel", "mouse-sort", "suspend"}

func inSlice(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ev builds an event by key name through the table's own grammar.
func ev(name string) KeyEvent {
	sp, ok := parseKey(name)
	if !ok {
		panic("unknown key name " + name)
	}
	return sp.event()
}

// TestKeymapTableInvariants pins the table's shape: unique IDs, every
// line on the sheet under a known section, every walkable line's verb
// seated and every one of its alternatives parseable (a key name the
// parser does not know would be a key the face silently never answers),
// the owner set exact, the sheet's sections the ordered list itself.
func TestKeymapTableInvariants(t *testing.T) {
	seen := map[string]bool{}
	var owners []string
	for i := range keymap {
		bd := &keymap[i]
		if bd.ID == "" || seen[bd.ID] {
			t.Fatalf("line %d: ID %q is empty or doubled", i, bd.ID)
		}
		seen[bd.ID] = true
		if bd.Keys == "" || bd.Action == "" || bd.Section == "" {
			t.Fatalf("%s: Keys, Action and Section are all required — a line off the sheet is a key nobody can learn: %+v", bd.ID, *bd)
		}
		if !inSlice(sectionOrder, bd.Section) {
			t.Errorf("%s: section %q is not in sectionOrder", bd.ID, bd.Section)
		}
		if bd.Owner != "" && bd.Run != nil {
			t.Errorf("%s: an owner line (owner %q) must not carry a verb", bd.ID, bd.Owner)
		}
		if bd.Owner == "" && bd.Run == nil {
			t.Errorf("%s: the walk answers this line but runs[%q] seats no verb", bd.ID, bd.ID)
		}
		if bd.Owner != "" {
			owners = append(owners, bd.ID)
			continue
		}
		alts := bd.alternatives()
		if got := len(parseKeys(bd.Keys)); got != len(alts) {
			t.Errorf("%s: every alternative must parse — %q gives %d of %d", bd.ID, bd.Keys, got, len(alts))
		}
		if got := accelerator(bd.ID); got != alts[0] {
			t.Errorf("%s: accelerator = %q, want the first alternative %q", bd.ID, got, alts[0])
		}
	}
	if got := strings.Join(owners, ","); got != strings.Join(keymapOwners, ",") {
		t.Fatalf("the owner lines changed: %s (want %s)", got, strings.Join(keymapOwners, ","))
	}
	for id := range runs {
		if !seen[id] {
			t.Errorf("runs[%q] names no line of the table", id)
		}
	}
	if got := strings.Join(sections(), ","); got != strings.Join(sectionOrder, ",") {
		t.Fatalf("the sheet's sections = %q, want the ordered list %q", got, strings.Join(sectionOrder, ","))
	}
}

// TestKeymapDivergences pins the desktop column: a line shows its
// desktop key only where the two faces answer different keys, and the
// three true divergences are named — everything else is the same key on
// both faces (the terminal's "c" beside the desktop's Ctrl+C, the
// properties' F8 beside the desktop's Alt+Enter included: a key the two
// faces share is no divergence, whatever else the desktop binds).
func TestKeymapDivergences(t *testing.T) {
	var diverging []string
	for i := range keymap {
		bd := &keymap[i]
		if bd.diverges() {
			diverging = append(diverging, bd.ID)
			if bd.Desktop == "" || inSlice(bd.alternatives(), bd.Desktop) {
				t.Errorf("%s: diverges() with desktop %q among its own keys %q", bd.ID, bd.Desktop, bd.Keys)
			}
			continue
		}
		if bd.Desktop != "" && !inSlice(bd.alternatives(), bd.Desktop) {
			t.Errorf("%s: desktop key %q is none of this line's keys %q — the sheet would not name the divergence", bd.ID, bd.Desktop, bd.Keys)
		}
	}
	if got := strings.Join(diverging, ","); got != "invert,new-folder,menu" {
		t.Fatalf("the divergences = %q", got)
	}
}

// TestKeymapKeysResolve pins the table's translated columns: every
// section, action, note and mouse line, every command's What and section
// and both section orders name a key the dictionaries carry (a key that
// resolves nowhere would print itself on the sheet), each in every
// language, and no column carries the prose itself — the English text is
// never a key.
func TestKeymapKeysResolve(t *testing.T) {
	need := func(where, key string) {
		t.Helper()
		if key == "" {
			return
		}
		if !i18n.Has(key) {
			t.Errorf("%s carries %q, a key no dictionary has", where, key)
			return
		}
		for _, c := range i18n.Codes() {
			i18n.SetLang(c)
			if got := i18n.T(key); got == key {
				t.Errorf("%s carries %q: prints itself in %s", where, key, c)
			}
		}
		i18n.SetLang("en")
		if got := i18n.T(key); got == key {
			t.Errorf("%s carries the prose %q, not a key", where, key)
		}
	}
	for i := range keymap {
		bd := &keymap[i]
		need(bd.ID+" Section", bd.Section)
		need(bd.ID+" Action", bd.Action)
		need(bd.ID+" Note", bd.Note)
		if bd.Owner == "mouse" {
			need(bd.ID+" Keys", bd.Keys)
		} else if i18n.Has(bd.Keys) {
			t.Errorf("%s: a key line's Keys %q is a translation key — the dispatch would never match it", bd.ID, bd.Keys)
		}
	}
	for _, sec := range sectionOrder {
		need("sectionOrder", sec)
	}
	for _, c := range commands {
		need(":"+c.Name+" What", c.What)
		need(":"+c.Name+" Section", c.Section)
	}
	for _, sec := range commandSections {
		need("commandSections", sec)
	}
}

// TestParseKey pins the key-name grammar: modifiers, the wire's names,
// Ctrl+<letter> as the lowercase rune the terminal delivers, Shift+Tab
// as Backtab, Space as the printable rune, a literal "+", and every
// name the grammar does not know refused (never matched silently). The
// wire's own aliases — Ctrl+I is Tab, Ctrl+J is Enter, Ctrl+H is
// Ctrl+Backspace — land in the table as the keys the terminal sends.
func TestParseKey(t *testing.T) {
	type want struct {
		key  KeyCode
		mod  Mod
		rune rune
		ok   bool
	}
	for _, tc := range []struct {
		in   string
		want want
	}{
		{"c", want{KeyRune, 0, 'c', true}},
		{"C", want{KeyRune, 0, 'C', true}},
		{":", want{KeyRune, 0, ':', true}},
		{"/", want{KeyRune, 0, '/', true}},
		{"Space", want{KeyRune, 0, ' ', true}},
		{"Ctrl+C", want{KeyRune, ModCtrl, 'c', true}},
		{"ctrl+Q", want{KeyRune, ModCtrl, 'q', true}},
		{"Ctrl++", want{KeyRune, ModCtrl, '+', true}},
		{"Ctrl+\\", want{KeyRune, ModCtrl, '\\', true}},
		{"Alt+Up", want{KeyUp, ModAlt, 0, true}},
		{"Alt+Left", want{KeyLeft, ModAlt, 0, true}},
		{"Alt+Enter", want{KeyEnter, ModAlt, 0, true}},
		{"Shift+Tab", want{KeyBacktab, 0, 0, true}},
		{"Tab", want{KeyTab, 0, 0, true}},
		{"Backtab", want{KeyBacktab, 0, 0, true}},
		{"Backspace", want{KeyBackspace, 0, 0, true}},
		{"Del", want{KeyDelete, 0, 0, true}},
		{"Esc", want{KeyEsc, 0, 0, true}},
		{"Enter", want{KeyEnter, 0, 0, true}},
		{"PgUp", want{KeyPgUp, 0, 0, true}},
		{"Home", want{KeyHome, 0, 0, true}},
		{"F1", want{KeyF1, 0, 0, true}},
		{"F12", want{KeyF12, 0, 0, true}},
		{"Meta+x", want{KeyRune, ModMeta, 'x', true}},
		{"Shift+A", want{KeyRune, ModShift, 'A', true}},
		{"Hyper+X", want{}},
		{"F13", want{}},
		{"Ctrl", want{}},
		{"", want{}},
	} {
		sp, ok := parseKey(tc.in)
		if ok != tc.want.ok || sp != (keySpec{key: tc.want.key, mod: tc.want.mod, rune: tc.want.rune}) {
			t.Errorf("parseKey(%q) = %+v, %v; want %+v, %v", tc.in, sp, ok, tc.want, tc.want.ok)
		}
	}
	if got := len(parseKeys("p / Enter / Space")); got != 3 {
		t.Errorf("parseKeys must split the alternatives: got %d", got)
	}
	if got := len(parseKeys("Click / Double-click")); got != 0 {
		t.Errorf("a mouse line names gestures, not keys: got %d specs", got)
	}
	// matches is exact on the modifier and the rune case.
	bd := binding("copy")
	for _, tc := range []struct {
		ev   KeyEvent
		want bool
	}{
		{KeyEvent{Key: KeyRune, Rune: 'c'}, true},
		{KeyEvent{Key: KeyRune, Rune: 'c', Mod: ModCtrl}, true},
		{KeyEvent{Key: KeyRune, Rune: 'C'}, false},
		{KeyEvent{Key: KeyRune, Rune: 'v', Mod: ModCtrl}, false},
		{KeyEvent{Key: KeyRune, Rune: 'c', Mod: ModAlt}, false},
	} {
		if got := bd.matches(tc.ev); got != tc.want {
			t.Errorf("copy matches %+v = %v", tc.ev, got)
		}
	}
	// The parent line answers Backspace and Alt+Up — never Alt+Backspace.
	parent := binding("parent")
	for _, tc := range []struct {
		ev   KeyEvent
		want bool
	}{
		{KeyEvent{Key: KeyBackspace}, true},
		{KeyEvent{Key: KeyUp, Mod: ModAlt}, true},
		{KeyEvent{Key: KeyBackspace, Mod: ModAlt}, false},
		{KeyEvent{Key: KeyUp}, false},
	} {
		if got := parent.matches(tc.ev); got != tc.want {
			t.Errorf("parent matches %+v = %v", tc.ev, got)
		}
	}
	// The wire's aliases reach the table as the keys the terminal sends:
	// Ctrl+I is Tab (the focus moves; the desktop's invert is "i" here),
	// Ctrl+J is Enter, and the desktop's Ctrl+N and Ctrl+Shift+N are one
	// key a terminal cannot tell apart — neither answers anything.
	_, b, _, _ := newLocalBrowser(t)
	for _, tc := range []struct {
		wire string
		id   string
	}{
		{"\x09", "focus"}, {"\x1b[Z", "focus"}, {"\x0a", ""}, {"\x0e", ""}, {"\x1b[1;2;5D", "" /* Alt+Shift+Left: no line */},
	} {
		b.pane, b.panel = false, panelNone
		events := feedAll(t, tc.wire)
		if len(events) != 1 {
			t.Fatalf("%q: the parser must answer one event, got %v", tc.wire, events)
		}
		k, ok := events[0].(KeyEvent)
		if !ok {
			t.Fatalf("%q: not a key event: %v", tc.wire, events[0])
		}
		id := ""
		if bd := b.lookup(k); bd != nil {
			id = bd.ID
		}
		if id != tc.id {
			t.Errorf("the wire's %q (%+v) answers %q, want %q", tc.wire, k, id, tc.id)
		}
	}
}

// keyContexts are the focus contexts a key can arrive in.
var keyContexts = []struct {
	name string
	seat func(b *Browser)
}{
	{"listing", func(b *Browser) { b.pane, b.panel = false, panelNone }},
	{"rail", func(b *Browser) { b.pane, b.panel = true, panelNone; b.src.Sel = 0 }},
	{"transfers panel", func(b *Browser) {
		b.pane, b.panel = false, panelXfer
		b.xferOn = true
		b.xfer = []*xferRow{{ID: "j1", Label: glUp + " a.bin"}}
		b.xferSel = 0
	}},
	{"tasks panel", func(b *Browser) {
		b.pane, b.panel = false, panelTasks
		b.taskOn = true
		b.tasks = []api.TaskInfo{{ID: "t1", Kind: "upload", Label: "a.bin", Status: api.JobRunning}}
		b.taskSel = 0
	}},
}

// TestKeymapPrecedence pins the grammar: in every focus context, the
// key names the line that answers it — the rail's verbs only on the
// rail, a panel's verbs only on the panel, the face's keys everywhere,
// and the keys no line owns (the widget's arrows, Ctrl+N, Ctrl+Z)
// answer nothing at the table.
func TestKeymapPrecedence(t *testing.T) {
	_, b, _, _ := newLocalBrowser(t)
	type want struct{ ctx, key, id string } // id "" = no line answers it
	cases := []want{
		{"listing", "q", "quit"}, {"listing", "Ctrl+Q", "quit"},
		{"listing", "a", ""}, {"listing", "e", ""}, {"listing", "t", ""}, {"listing", "n", ""}, {"listing", "x", ""}, {"listing", "p", ""}, {"listing", "C", ""},
		{"listing", "r", "refresh"}, {"listing", "Del", "delete"}, {"listing", "Shift+Del", "delete-permanent"},
		{"listing", "Enter", ""}, {"listing", "Space", ""}, {"listing", "Up", ""}, {"listing", "Down", ""}, {"listing", "PgDn", ""}, {"listing", "Home", ""}, {"listing", "End", ""},
		{"listing", "Ctrl+N", ""}, {"listing", "Ctrl+Z", ""}, {"listing", "Ctrl+P", ""},
		{"rail", "a", "source-add"}, {"rail", "e", "source-edit"}, {"rail", "t", "source-test"}, {"rail", "n", "source-new-bucket"},
		{"rail", "r", "source-reconnect"}, {"rail", "Del", "source-remove"}, {"rail", "Shift+Del", "delete-permanent"},
		{"rail", "m", "source-menu"}, {"rail", "F10", "source-menu"},
		{"rail", "x", ""}, {"rail", "p", ""}, {"rail", "C", ""}, {"rail", "Enter", ""},
		{"transfers panel", "r", "retry"}, {"transfers panel", "p", "pause-resume"}, {"transfers panel", "Enter", "pause-resume"},
		{"transfers panel", "Space", "pause-resume"}, {"transfers panel", "x", "cancel-job"}, {"transfers panel", "C", "clear-finished"},
		{"transfers panel", "Del", "clear-finished"}, {"transfers panel", "Up", ""}, {"transfers panel", "PgUp", ""}, {"transfers panel", "End", ""},
		{"tasks panel", "x", "cancel-job"}, {"tasks panel", "C", "clear-finished"}, {"tasks panel", "Del", "clear-finished"},
		{"tasks panel", "r", "refresh"}, {"tasks panel", "p", ""}, {"tasks panel", "Enter", ""}, {"tasks panel", "Space", ""},
	}
	// The face's keys answer the same in every context, except where a
	// context's own line takes the key first (the table's order).
	for _, pair := range [][2]string{
		{"c", "copy"}, {"Ctrl+C", "copy"}, {"v", "paste"}, {"Ctrl+V", "paste"}, {"Ctrl+A", "select-all"}, {"i", "invert"},
		{"u", "upload"}, {"Ctrl+U", "upload"}, {"d", "download"}, {"Ctrl+D", "download"}, {"Ctrl+S", "save-profile"}, {"Ctrl+L", "log"},
		{"Alt+Left", "back"}, {"Alt+Right", "forward"}, {"Backspace", "parent"}, {"Alt+Up", "parent"},
		{"/", "filter"}, {"Ctrl+F", "filter"}, {":", "command-bar"},
		{"Tab", "focus"}, {"Shift+Tab", "focus"}, {"Esc", "escape"},
		{"F1", "help"}, {"F3", "transfers"}, {"F5", "refresh"}, {"F6", "tasks"}, {"F7", "new-folder"},
		{"F8", "properties"}, {"Alt+Enter", "properties"}, {"F12", "settings"}, {"F2", "rename"},
		{"m", "menu"}, {"F10", "menu"}, {"q", "quit"}, {"Ctrl+Q", "quit"},
	} {
		for _, c := range keyContexts {
			id := pair[1]
			if id == "menu" && c.name == "rail" {
				id = "source-menu" // the rail's own menu takes m / F10 there
			}
			cases = append(cases, want{c.name, pair[0], id})
		}
	}
	for _, c := range cases {
		var ctx struct {
			name string
			seat func(b *Browser)
		}
		for _, k := range keyContexts {
			if k.name == c.ctx {
				ctx = k
			}
		}
		if ctx.seat == nil {
			t.Fatalf("unknown context %q", c.ctx)
		}
		b.pane, b.panel = false, panelNone
		b.xfer, b.xferOn, b.tasks, b.taskOn = nil, false, nil, false
		b.dialed, b.sel = true, 0
		ctx.seat(b)
		got := b.lookup(ev(c.key))
		id := ""
		if got != nil {
			id = got.ID
		}
		if id != c.id {
			t.Errorf("%s + %s: lookup = %q, want %q", c.ctx, c.key, id, c.id)
		}
	}
	// The bars sit before the walk: in a text-entry mode the face's own
	// keys never reach the table (the chain test below walks the real road).
	b.pane, b.panel = false, panelNone
	b.openCommandBar()
	if !b.cmdOpen || b.HandleKey(ev("q")) == false || b.lastAction == "quit" {
		t.Fatalf("the command bar must swallow q into its input: open=%v lastAction=%q", b.cmdOpen, b.lastAction)
	}
	if got := b.cmdIn.Value(); got != "q" {
		t.Fatalf("q must land in the bar's input: %q", got)
	}
	b.cmdOpen = false
}

// TestHandleKeyIsKeyLiteralFree pins the one-table law at the source:
// the dispatch function, the panel's navigation and the bars' entry
// compare no key of their own beyond the navigation set each is allowed,
// and the rail's old key switch stays gone — a key the face answers is a
// line in keymap.go, never a case someone added here.
func TestHandleKeyIsKeyLiteralFree(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]map[string]bool{
		"HandleKey":    {},
		"panelKeys":    {"KeyUp": true, "KeyDown": true, "KeyPgUp": true, "KeyPgDn": true, "KeyHome": true, "KeyEnd": true},
		"textEntryKey": {"KeyTab": true, "KeyBacktab": true, "KeyEnter": true},
	}
	keyIdent := regexp.MustCompile(`^Key[A-Z][A-Za-z0-9]*$`)
	found := map[string]bool{}
	callsLookup := false
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			recv, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			id, ok := recv.X.(*ast.Ident)
			if !ok || id.Name != "Browser" {
				continue
			}
			if fn.Name.Name == "railKeys" {
				t.Errorf("%s: railKeys is gone — the rail's keys are lines in keymap.go", name)
			}
			allow, watched := allowed[fn.Name.Name]
			if !watched {
				continue
			}
			found[fn.Name.Name] = true
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					if keyIdent.MatchString(x.Name) && !allow[x.Name] {
						t.Errorf("%s: %s compares %s itself — keymap.go owns the grammar (%s)", name, fn.Name.Name, x.Name, fset.Position(x.Pos()))
					}
				case *ast.BasicLit:
					if x.Kind == token.CHAR {
						t.Errorf("%s: %s carries the rune literal %s — a key comparison outside keymap.go (%s)", name, fn.Name.Name, x.Value, fset.Position(x.Pos()))
					}
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "lookup" {
						callsLookup = true
					}
				}
				return true
			})
		}
	}
	for name := range allowed {
		if !found[name] {
			t.Fatalf("%s is not a Browser method any more — the pin needs a new home", name)
		}
	}
	if !callsLookup {
		t.Fatal("HandleKey must walk the key map (b.lookup)")
	}
}

// TestKeymapDispatchesThroughTheChain drives the keys this round gave
// the face through the real chain (input event → modal → menu → root →
// lookup) and reads b.lastAction: the desktop's Ctrl grammar, the
// selection keys, the climb and history keys, and the Ctrl+N that a
// terminal cannot give a second window for.
func TestKeymapDispatchesThroughTheChain(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	screenToBuffer(app)
	last := func(want string) {
		t.Helper()
		if b.lastAction != want {
			t.Fatalf("lastAction = %q, want %q (toast %q)", b.lastAction, want, b.toast)
		}
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: 'f', Mod: ModCtrl})
	last("filter")
	if !b.filtering {
		t.Fatal("Ctrl+F must open the filter bar")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if b.filtering {
		t.Fatal("Esc must leave the filter bar")
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: 'a', Mod: ModCtrl})
	last("select-all")
	if len(b.grid.Marks) != 4 || !strings.Contains(b.toast, "marked 4 items") {
		t.Fatalf("Ctrl+A must mark every row: %d marks, toast %q", len(b.grid.Marks), b.toast)
	}
	app.handle(ev("i"))
	last("invert")
	if len(b.grid.Marks) != 0 || !strings.Contains(b.toast, "no marks") {
		t.Fatalf("i must invert the marks off: %d marks, toast %q", len(b.grid.Marks), b.toast)
	}
	// Ctrl+I is Tab on the wire: it moves the keys, it never inverts.
	app.handle(KeyEvent{Key: KeyTab})
	last("focus")
	if !b.pane {
		t.Fatal("Tab must move the keys to the rail")
	}
	app.handle(KeyEvent{Key: KeyBacktab})
	if b.pane || b.panel != panelNone {
		t.Fatal("Backtab must return the keys to the listing")
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: 'u', Mod: ModCtrl})
	last("upload")
	waitModal(t, app, "Upload")
	app.handle(KeyEvent{Key: KeyEsc})
	// A download names files: the selected row must be one.
	walkTo(t, app, b, "alpha.txt")
	app.handle(KeyEvent{Key: KeyRune, Rune: 'd', Mod: ModCtrl})
	last("download")
	waitModal(t, app, "Download")
	app.handle(KeyEvent{Key: KeyEsc})
	app.handle(KeyEvent{Key: KeyUp, Mod: ModAlt})
	last("parent")
	if b.prefix != "/" || !strings.Contains(b.toast, "at the source root") {
		t.Fatalf("Alt+Up at a local root must refuse by name: prefix %q toast %q", b.prefix, b.toast)
	}
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	last("back")
	if !strings.Contains(b.toast, "already at the first location") {
		t.Fatalf("Alt+Left at the first location must say so: %q", b.toast)
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	last("forward")
	if !strings.Contains(b.toast, "already at the latest location") {
		t.Fatalf("Alt+Right at the latest location must say so: %q", b.toast)
	}
	// The desktop's Ctrl+N (a new window) and Ctrl+Shift+N (a new folder,
	// which a terminal cannot tell from it): nothing answers, nothing opens.
	app.handle(KeyEvent{Key: KeyRune, Rune: 'n', Mod: ModCtrl})
	last("forward")
	app.handle(KeyEvent{Key: KeyRune, Rune: 'n', Mod: ModCtrl | ModShift})
	last("forward")
	if app.TopModal() != nil || app.menu != nil {
		t.Fatalf("Ctrl+N must open nothing: modal %+v menu %+v", app.TopModal(), app.menu)
	}
	// : opens the command bar from the table too; Esc closes it.
	app.handle(ev(":"))
	if !b.cmdOpen {
		t.Fatal(": must open the command bar")
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if b.cmdOpen {
		t.Fatal("Esc must close the command bar")
	}
	// A key no line owns falls to the widget: Home seats the first row.
	app.handle(KeyEvent{Key: KeyHome})
	if b.grid.Sel != 0 {
		t.Fatalf("Home must reach the grid: Sel=%d", b.grid.Sel)
	}
}

// helpOf answers the open sheet's payload.
func helpOf(t *testing.T, app *App) *helpAsk {
	t.Helper()
	d := app.TopModal()
	if d == nil || d.Title != i18n.T("menu.help") {
		t.Fatalf("the help sheet must be open, got %+v", d)
	}
	ask, ok := d.Data.(*helpAsk)
	if !ok {
		t.Fatalf("the sheet's payload must be a *helpAsk, got %T", d.Data)
	}
	return ask
}

// squash normalizes whitespace for a wrapped-text comparison.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// notesAfter answers the note rows under row i, joined (the wrapped
// action's continuation, the desktop key, the note).
func notesAfter(rows []helpRow, i int) string {
	var parts []string
	for j := i + 1; j < len(rows) && rows[j].kind == helpNote; j++ {
		parts = append(parts, rows[j].text)
	}
	return strings.Join(parts, " ")
}

// noteText is a line's notes as the sheet lays them under the action, read
// out of the English dictionary (the tests run in English; the columns
// carry keys).
func noteText(bd *Binding) string {
	s := ""
	if bd.diverges() {
		s += " " + i18n.En("tui.help.desktop", "key", bd.Desktop)
	}
	if bd.Note != "" {
		s += " " + i18n.English(bd.Note)
	}
	return s
}

// TestHelpSheetListsTheKeyMap pins the sheet against the table: every
// line of the key map is on the Keys page under its own section heading
// with its action, its desktop key where the faces differ and its note;
// every command (name and aliases) is on the Commands page with its
// argument grammar. The sheet cannot list a key that does not work,
// because it is generated from the same table the dispatch walks.
func TestHelpSheetListsTheKeyMap(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	app.handle(KeyEvent{Key: KeyF1})
	ask := helpOf(t, app)
	draw(t, app, b)
	box := Box{BaseWidget: app.TopModal().BaseWidget}
	_, _, iw, _ := box.Inner()
	rows := ask.rows(iw)
	if rows[0].kind != helpNote || !strings.Contains(rows[0].text, "Every key the face answers") {
		t.Fatalf("the Keys page must open with its intro: %+v", rows[0])
	}
	section := ""
	shown := map[string][]string{} // section → the key lines under it, in order
	var headings []string
	for i, r := range rows {
		switch r.kind {
		case helpHeading:
			section = r.text
			headings = append(headings, section)
			if _, dup := shown[section]; dup {
				t.Fatalf("section %q headed twice", section)
			}
			shown[section] = []string{}
		case helpBinding:
			if section == "" {
				t.Fatalf("a key line before any heading: %+v", r)
			}
			shown[section] = append(shown[section], r.keys)
			var bd *Binding
			for j := range keymap {
				if keymap[j].keysLabel() == r.keys && sectionName(keymap[j].Section) == section {
					bd = &keymap[j]
				}
			}
			if bd == nil {
				t.Fatalf("a sheet line names no table line: %+v", r)
			}
			if got, want := squash(r.text+" "+notesAfter(rows, i)), squash(bd.action()+noteText(bd)); got != want {
				t.Errorf("%s: the sheet says %q, the table says %q", bd.ID, got, want)
			}
		}
	}
	var wantHeadings []string
	for _, sec := range sections() {
		wantHeadings = append(wantHeadings, sectionName(sec))
		var want []string
		for i := range keymap {
			if keymap[i].Section == sec {
				want = append(want, keymap[i].keysLabel())
			}
		}
		if got := strings.Join(shown[sectionName(sec)], "|"); got != strings.Join(want, "|") {
			t.Errorf("section %q on the sheet = %q, want %q", sec, got, strings.Join(want, "|"))
		}
	}
	if strings.Join(headings, ",") != strings.Join(wantHeadings, ",") {
		t.Fatalf("the sheet's headings = %q, want %q", strings.Join(headings, ","), strings.Join(wantHeadings, ","))
	}

	// The Commands page.
	app.handle(KeyEvent{Key: KeyRight, Mod: ModCtrl})
	if ask.page != 1 {
		t.Fatalf("Ctrl+Right must turn to Commands: page %d", ask.page)
	}
	rows = ask.rows(iw)
	if rows[0].kind != helpNote || !strings.Contains(rows[0].text, "Type : then the command") {
		t.Fatalf("the Commands page must open with its intro: %+v", rows[0])
	}
	var cmdLines []string
	var cmdHeadings []string
	for i, r := range rows {
		if r.kind == helpHeading {
			cmdHeadings = append(cmdHeadings, r.text)
			continue
		}
		if r.kind != helpBinding {
			continue
		}
		cmdLines = append(cmdLines, r.keys)
		c := lookupCommand(strings.TrimPrefix(strings.SplitN(r.keys, " ", 2)[0], ":"))
		if c == nil {
			t.Fatalf("a command line names no command: %+v", r)
		}
		want := c.what()
		if c.Args != "" {
			want += " " + i18n.En("tui.help.argument", "grammar", c.Args)
		}
		if got := squash(r.text + " " + notesAfter(rows, i)); got != squash(want) {
			t.Errorf(":%s on the sheet = %q, the table says %q", c.Name, got, squash(want))
		}
	}
	var wantLines []string
	for _, c := range commands {
		l := ":" + c.Name
		for _, al := range c.Aliases {
			l += " :" + al
		}
		wantLines = append(wantLines, l)
	}
	if strings.Join(cmdLines, "|") != strings.Join(wantLines, "|") {
		t.Fatalf("the Commands page's lines = %q, want every command in table order %q", strings.Join(cmdLines, "|"), strings.Join(wantLines, "|"))
	}
	var wantCmdHeadings []string
	for _, sec := range commandSections {
		wantCmdHeadings = append(wantCmdHeadings, sectionName(sec))
	}
	if strings.Join(cmdHeadings, ",") != strings.Join(wantCmdHeadings, ",") {
		t.Fatalf("the Commands page's headings = %q, want %q", strings.Join(cmdHeadings, ","), strings.Join(wantCmdHeadings, ","))
	}
	app.handle(KeyEvent{Key: KeyEsc})
	if app.TopModal() != nil {
		t.Fatal("Esc must close the sheet")
	}
	// :help opens the sheet on its Commands page; the Close button closes.
	enterCommand(t, app, "help")
	if ask = helpOf(t, app); ask.page != 1 {
		t.Fatalf(":help must open the Commands page, got %d", ask.page)
	}
	d := app.TopModal()
	if got := strings.Join(buttonLabels(d), ","); got != "Close" {
		t.Fatalf("the sheet's buttons = %q", got)
	}
	d.Buttons[0].Action()
	if app.TopModal() != nil {
		t.Fatal("Close must close the sheet")
	}
}

// TestHelpSheetFoldAndPages pins the sheet's own grammar: the fold under
// the arrows, the page keys, Home and End; the pages under Alt/Ctrl +
// Left/Right (wrapping), a click on a tab and the wheel; a page that
// fits whole never folds; the sheet draws at the minimum size; and the
// Commands page is pure ASCII under the ASCII glyph set.
func TestHelpSheetFoldAndPages(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	// A fold key in the same batch as the F1 (the loop draws at the end
	// of a batch) folds by the sheet's own geometry, not the last frame's:
	// End lands on the last fold, Home back at the top, before any draw.
	app.handle(KeyEvent{Key: KeyF1})
	ask := helpOf(t, app)
	app.handle(KeyEvent{Key: KeyEnd})
	draw(t, app, b)
	if ask.total <= ask.body || ask.off != ask.total-ask.body || ask.off == 0 {
		t.Fatalf("End before the first frame must land on the last fold: total %d body %d off %d", ask.total, ask.body, ask.off)
	}
	app.handle(KeyEvent{Key: KeyHome})
	draw(t, app, b)
	if ask.off != 0 {
		t.Fatalf("Home must return to the top: off %d", ask.off)
	}
	app.handle(KeyEvent{Key: KeyEnd})
	draw(t, app, b)
	if ask.off != ask.total-ask.body {
		t.Fatalf("End must land on the last fold: off %d of %d-%d", ask.off, ask.total, ask.body)
	}
	if lines := draw(t, app, b); FindText(lines, "Suspend the face") < 0 || FindText(lines, "Alt/Ctrl+Left/Right: pages") < 0 {
		t.Fatalf("the last fold must carry the sheet's end and its status line:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyUp})
	draw(t, app, b)
	if ask.off != ask.total-ask.body-1 {
		t.Fatalf("Up must fold one row: off %d", ask.off)
	}
	app.handle(KeyEvent{Key: KeyPgUp})
	draw(t, app, b)
	if ask.off != ask.total-ask.body-6 {
		t.Fatalf("PgUp must fold five rows: off %d", ask.off)
	}
	app.handle(KeyEvent{Key: KeyDown})
	draw(t, app, b)
	if ask.off != ask.total-ask.body-5 {
		t.Fatalf("Down must fold one row back: off %d", ask.off)
	}
	app.handle(KeyEvent{Key: KeyHome})
	draw(t, app, b)
	if ask.off != 0 {
		t.Fatalf("Home must return to the top: off %d", ask.off)
	}
	// The pages wrap under Alt and Ctrl alike; the fold resets per page.
	for _, want := range []int{1, 0, 1} {
		app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
		if ask.page != want {
			t.Fatalf("Alt+Right must wrap the pages: page %d, want %d", ask.page, want)
		}
	}
	app.handle(KeyEvent{Key: KeyEnd})
	draw(t, app, b)
	if ask.off == 0 {
		t.Fatal("the Commands page must fold too")
	}
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModCtrl})
	if ask.page != 0 || ask.off != 0 {
		t.Fatalf("Ctrl+Left must return to Keys at the top: page %d off %d", ask.page, ask.off)
	}
	// The wheel folds; a click on a tab names the page.
	app.handle(KeyEvent{Key: KeyDown})
	draw(t, app, b)
	if ask.off != 1 {
		t.Fatalf("Down must fold one row: off %d", ask.off)
	}
	if !ask.mouse(MouseEvent{Type: MouseWheelUp}) {
		t.Fatal("the wheel must claim the event")
	}
	draw(t, app, b)
	if ask.off != 0 {
		t.Fatalf("a wheel notch up must fold back: off %d", ask.off)
	}
	d := app.TopModal()
	box := Box{BaseWidget: d.BaseWidget}
	ix, iy, _, _ := box.Inner()
	ask.mouse(MouseEvent{X: ix + 9, Y: iy, Type: MousePress, Button: ButtonLeft})
	if ask.page != 1 {
		t.Fatalf("a click on the Commands tab must name the page: %d", ask.page)
	}
	ask.mouse(MouseEvent{X: ix + 2, Y: iy, Type: MousePress, Button: ButtonLeft})
	if ask.page != 0 {
		t.Fatalf("a click on the Keys tab must name the page: %d", ask.page)
	}
	ask.mouse(MouseEvent{X: ix + 2, Y: iy + 5, Type: MousePress, Button: ButtonLeft})
	if ask.page != 0 {
		t.Fatalf("a click below the strip must not turn the page: %d", ask.page)
	}
	app.handle(KeyEvent{Key: KeyEsc})
	// A page that fits whole never folds.
	whole := &helpAsk{page: 0, total: 10, body: 20}
	for _, k := range []KeyEvent{{Key: KeyHome}, {Key: KeyEnd}, {Key: KeyUp}, {Key: KeyDown}, {Key: KeyPgDn}} {
		if whole.key(k) || whole.off != 0 {
			t.Fatalf("a whole page must refuse %v and keep its fold: off %d", k, whole.off)
		}
	}
	// The sheet draws at the minimum size (and never over the size message).
	app.screen.Resize(minCols, minRows)
	app.resizeRoot()
	draw(t, app, b)
	app.handle(KeyEvent{Key: KeyF1})
	if lines := draw(t, app, b); FindText(lines, "Keys") < 0 || FindText(lines, "Close") < 0 {
		t.Fatalf("the sheet must draw at %dx%d:\n%s", minCols, minRows, strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyDown})
	draw(t, app, b)
	app.PopModal()
	app.screen.Resize(100, 24)
	app.resizeRoot()
	// The Commands page is pure ASCII under the ASCII glyph set.
	useGlyphSet(t, true)
	app.handle(KeyEvent{Key: KeyF1})
	helpOf(t, app) // the sheet at the minimum size is the same Help sheet
	app.handle(KeyEvent{Key: KeyRight, Mod: ModCtrl})
	lines := draw(t, app, b)
	assertPureASCII(t, "help commands page", lines)
	if FindText(lines, ":cd") < 0 {
		t.Fatalf("the Commands page must draw under ASCII:\n%s", strings.Join(lines, "\n"))
	}
	app.handle(KeyEvent{Key: KeyEnd})
	assertPureASCII(t, "help commands page, last fold", draw(t, app, b))
	app.PopModal()
}

// writeTmp writes a fixture file (its folder made when missing).
func writeTmp(t *testing.T, root, rel string, n int) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(strings.Repeat("x", n)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCommandsTable pins the bar's grammar: every name and alias unique,
// every line seated with its verb and listed under a known section, an
// unknown name refused with the way out, the argument the rest of the
// line joined with one space (a path with spaces is what the user typed),
// :sources by name, and :refresh keeping the fold.
func TestCommandsTable(t *testing.T) {
	names := map[string]string{}
	for i := range commands {
		c := &commands[i]
		if c.run == nil {
			t.Errorf(":%s seats no verb", c.Name)
		}
		if !inSlice(commandSections, c.Section) {
			t.Errorf(":%s: section %q is not on the sheet", c.Name, c.Section)
		}
		for _, n := range append([]string{c.Name}, c.Aliases...) {
			if prev := names[n]; prev != "" {
				t.Errorf(":%s and :%s share the name %q", prev, c.Name, n)
			}
			names[n] = c.Name
			if lookupCommand(n) != c {
				t.Errorf("lookupCommand(%q) must answer :%s", n, c.Name)
			}
		}
	}
	for _, sec := range commandSections {
		any := false
		for i := range commands {
			if commands[i].Section == sec {
				any = true
			}
		}
		if !any {
			t.Errorf("command section %q is empty", sec)
		}
	}
	if lookupCommand("nope") != nil {
		t.Error("an unknown name must answer nil")
	}

	root := t.TempDir()
	seedFiles(t, root)
	writeTmp(t, root, "my docs/with space.txt", 1)
	app, b, _ := newTestBrowser(t, seedLocal(t, "lab", root))
	waitRows(t, app, b, 5)
	b.runCommand("")
	if b.toast != "" {
		t.Fatalf("an empty line must do nothing: %q", b.toast)
	}
	b.runCommand("nope x")
	if !strings.Contains(b.toast, "unknown command: nope") || !strings.Contains(b.toast, ":help") || b.toastOk {
		t.Fatalf("an unknown command must be refused with the way out: %q", b.toast)
	}
	b.toast = ""
	enterCommand(t, app, "cd my docs")
	waitRows(t, app, b, 1)
	if b.prefix != "/my docs" {
		t.Fatalf(":cd must take the rest of the line joined with one space: prefix %q", b.prefix)
	}
	enterCommand(t, app, "cd")
	if !strings.Contains(b.toast, "usage: cd") {
		t.Fatalf(":cd without an argument must say its usage: %q", b.toast)
	}
	enterCommand(t, app, "mkdir")
	if !strings.Contains(b.toast, "usage: mkdir NAME") {
		t.Fatalf(":mkdir without a name must say its usage: %q", b.toast)
	}
	enterCommand(t, app, "sources LAB")
	pumpEvents(t, app)
	waitRows(t, app, b, 5)
	if b.sourceName() != "lab" || !b.pane {
		t.Fatalf(":sources NAME must seat the source (case-insensitive) and focus the rail: %q pane=%v", b.sourceName(), b.pane)
	}
	enterCommand(t, app, "sources nope")
	if !strings.Contains(b.toast, "unknown source: nope") {
		t.Fatalf(":sources with an unknown name must say it: %q", b.toast)
	}
	app.handle(KeyEvent{Key: KeyTab}) // the rail's keys back to the listing
	if b.pane {
		t.Fatal("Tab must return the keys to the listing")
	}
	// :refresh keeps the fold (the F5 law), with no record in the history.
	for i := range 12 {
		writeTmp(t, root, fmt.Sprintf("f%02d.txt", i), 1)
	}
	b.reload()
	waitRows(t, app, b, 17)
	app.handle(KeyEvent{Key: KeyEnd})
	draw(t, app, b)
	if b.grid.Off == 0 {
		t.Fatal("the End key must fold the listing for the refresh check")
	}
	off, hist := b.grid.Off, len(b.hist)
	enterCommand(t, app, "refresh")
	waitRows(t, app, b, 17)
	if b.grid.Off != off || len(b.hist) != hist {
		t.Fatalf(":refresh must keep the fold and record nothing: Off %d→%d hist %d→%d", off, b.grid.Off, hist, len(b.hist))
	}
	// The bar's text entry: Enter runs the line and closes the bar.
	app.handle(ev(":"))
	if !b.cmdOpen {
		t.Fatal(": must open the bar")
	}
	typeKeys(t, app, "xfers")
	app.handle(KeyEvent{Key: KeyEnter})
	if b.cmdOpen || !b.xferOn {
		t.Fatalf("Enter must run the line and close the bar: open=%v xfers=%v", b.cmdOpen, b.xferOn)
	}
	if !strings.Contains(b.toast, "no transfers yet") {
		t.Fatalf(":xfers over an empty panel must say so: %q", b.toast)
	}
}

// TestEntryStale pins the history's staleness rule as a pure table: a
// source offers only the locations its scope can list.
func TestEntryStale(t *testing.T) {
	s3 := func(bucket string) profile.Source { return profile.Source{Type: profile.TypeS3, Bucket: bucket} }
	for _, tc := range []struct {
		name   string
		src    profile.Source
		bucket string
		stale  bool
	}{
		{"account-wide, bucket list", s3(""), "", false},
		{"account-wide, any bucket", s3(""), "data", false},
		{"bucket-scoped, its bucket", s3("data"), "data", false},
		{"bucket-scoped, the bucket list", s3("data"), "", true},
		{"bucket-scoped, another bucket", s3("data"), "other", true},
		{"local, no bucket", profile.Source{Type: profile.TypeLocal}, "", false},
		{"remote, no bucket", profile.Source{Type: profile.TypeSFTP}, "", false},
		{"local, a bucket", profile.Source{Type: profile.TypeLocal}, "data", true},
	} {
		if got := entryStale(tc.src, histEntry{src: "s", bucket: tc.bucket, prefix: "/"}); got != tc.stale {
			t.Errorf("%s: entryStale = %v", tc.name, got)
		}
	}
}

// TestNavigationHistory pins the desktop's Alt+Left / Alt+Right in the
// terminal's grammar: the boot seat recorded once, a refresh and a
// re-seat of the same place recording nothing, every descent and climb
// recorded, Back and Forward re-seating the place (its listing from the
// top) without recording, the ends answering aloud, a new place after
// going back truncating the forward stack, a typed source address
// recording the one place it named, a source that left dropping out of
// the walk (on refresh and on the walk itself), the bound, and Clear All
// starting the history over.
func TestNavigationHistory(t *testing.T) {
	root := t.TempDir()
	seedFiles(t, root)
	writeTmp(t, root, "extra/one.txt", 1)
	root2 := t.TempDir()
	seedFiles(t, root2)
	app, b, svc := newTestBrowser(t, func(s *api.App) {
		seedLocal(t, "lab", root)(s)
		seedLocal(t, "second", root2)(s)
	})
	waitRows(t, app, b, 5)
	hist := func(want ...histEntry) {
		t.Helper()
		if len(b.hist) != len(want) {
			t.Fatalf("history = %+v (at %d), want %+v", b.hist, b.histAt, want)
		}
		for i := range want {
			if b.hist[i] != want[i] {
				t.Fatalf("history = %+v (at %d), want %+v", b.hist, b.histAt, want)
			}
		}
	}
	at := func(want int) {
		t.Helper()
		if b.histAt != want {
			t.Fatalf("histAt = %d, want %d (history %+v)", b.histAt, want, b.hist)
		}
	}
	rootSeat := histEntry{src: "lab", bucket: "", prefix: "/"}
	docsSeat := histEntry{src: "lab", bucket: "", prefix: "/docs"}
	extraSeat := histEntry{src: "lab", bucket: "", prefix: "/extra"}
	secondSeat := histEntry{src: "second", bucket: "", prefix: "/docs"}
	if b.sourceName() != "lab" {
		t.Fatalf("the first source must be seated at boot: %q", b.sourceName())
	}
	hist(rootSeat)
	at(0)
	// A refresh records nothing.
	app.handle(KeyEvent{Key: KeyF5})
	pumpEvents(t, app)
	hist(rootSeat)
	// A descent records; the climb is a navigation and records too.
	walkTo(t, app, b, "docs")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	hist(rootSeat, docsSeat)
	at(1)
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 5)
	hist(rootSeat, docsSeat, rootSeat)
	at(2)
	// Back lands on the folder (its listing from the top) and records nothing.
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	waitRows(t, app, b, 1)
	hist(rootSeat, docsSeat, rootSeat)
	at(1)
	if b.prefix != "/docs" || b.grid.Off != 0 || b.grid.Sel != 0 {
		t.Fatalf("Back must re-seat the folder from its first row: prefix %q off %d sel %d", b.prefix, b.grid.Off, b.grid.Sel)
	}
	// The same place by typed address keeps the forward stack.
	enterCommand(t, app, "cd lab://docs")
	pumpEvents(t, app)
	hist(rootSeat, docsSeat, rootSeat)
	at(1)
	// The ends answer aloud.
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	waitRows(t, app, b, 5)
	at(0)
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	at(0)
	if !strings.Contains(b.toast, "already at the first location") {
		t.Fatalf("Back at the first location must say so: %q", b.toast)
	}
	for range 2 {
		app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	}
	waitRows(t, app, b, 5)
	at(2)
	if b.prefix != "/" {
		t.Fatalf("Forward must land back on the root: %q", b.prefix)
	}
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	at(2)
	if !strings.Contains(b.toast, "already at the latest location") {
		t.Fatalf("Forward at the latest location must say so: %q", b.toast)
	}
	// The Explorer law: a new place after going back truncates the forward
	// stack — the place Forward was holding is gone, and the end says so.
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	at(1)
	enterCommand(t, app, "cd lab://extra")
	waitRows(t, app, b, 1)
	hist(rootSeat, docsSeat, extraSeat)
	at(2)
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	if !strings.Contains(b.toast, "already at the latest location") {
		t.Fatalf("a new place after going back must cut the forward stack: %q", b.toast)
	}
	// .. climbs (the relative grammar's parent), and the climb is recorded.
	enterCommand(t, app, "cd ..")
	waitRows(t, app, b, 5)
	hist(rootSeat, docsSeat, extraSeat, rootSeat)
	at(3)
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	waitRows(t, app, b, 1)
	at(2)
	// A typed source address records the one place the command named.
	enterCommand(t, app, "cd second://docs")
	waitRows(t, app, b, 1)
	if b.sourceName() != "second" {
		t.Fatalf(":cd NAME://dir must seat that source: %q", b.sourceName())
	}
	hist(rootSeat, docsSeat, extraSeat, secondSeat)
	at(3)
	// Back across the sources re-seats the other source's place.
	app.handle(KeyEvent{Key: KeyLeft, Mod: ModAlt})
	waitRows(t, app, b, 1)
	if b.sourceName() != "lab" || b.prefix != "/extra" {
		t.Fatalf("Back must re-seat lab's /extra: %q %q", b.sourceName(), b.prefix)
	}
	at(2)
	// A source that left the workspace drops out of the history on refresh.
	if err := svc.RemoveSource("second"); err != nil {
		t.Fatal(err)
	}
	b.refreshSources()
	hist(rootSeat, docsSeat, extraSeat)
	at(2)
	// The walk drops a dead seat it meets and answers the end.
	b.hist = append(b.hist, histEntry{src: "ghost", prefix: "/"})
	b.histAt = 2
	app.handle(KeyEvent{Key: KeyRight, Mod: ModAlt})
	hist(rootSeat, docsSeat, extraSeat)
	at(2)
	if !strings.Contains(b.toast, "already at the latest location") {
		t.Fatalf("Forward onto a dead seat must drop it and say the end: %q", b.toast)
	}
	// The bound: the oldest location leaves first (a typed source address
	// names a place under the root, whatever the listing finds there).
	for i := range histMax + 5 {
		b.navigate(fmt.Sprintf("lab://p%d", i))
	}
	if len(b.hist) != histMax || b.histAt != histMax-1 {
		t.Fatalf("the history must hold %d locations with the cursor on the last: %d at %d", histMax, len(b.hist), b.histAt)
	}
	if !strings.HasSuffix(b.hist[0].prefix, "/p5") || !strings.HasSuffix(b.hist[1].prefix, "/p6") {
		t.Fatalf("the oldest locations must leave first: %+v …", b.hist[:2])
	}
	pumpEvents(t, app)
	// Clear All starts the history over: the fresh seat records itself.
	enterCommand(t, app, "clear")
	m := waitModal(t, app, "Clear All"+glyphEllipsis)
	if got := strings.Join(buttonLabels(m), ","); got != "Cancel,Clear" {
		t.Fatalf("Clear All's buttons = %q", got)
	}
	app.handle(KeyEvent{Key: KeyTab})
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 5)
	hist(rootSeat)
	at(0)
}

// TestMarkAllAndInvert pins the desktop's selection keys over the
// listing as it stands: Ctrl+A marks every row of the view and says
// the count, i flips every mark (an all-marked view comes back empty),
// an empty view has nothing to mark, the filter narrows the view the
// keys act on, and the marks survive the filter by key.
func TestMarkAllAndInvert(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	app.handle(KeyEvent{Key: KeyRune, Rune: 'a', Mod: ModCtrl})
	if len(b.grid.MarkedRows()) != 4 || !strings.Contains(b.toast, "marked 4 items") || !b.toastOk {
		t.Fatalf("Ctrl+A must mark every row: %d, toast %q", len(b.grid.MarkedRows()), b.toast)
	}
	app.handle(ev("i"))
	if len(b.grid.Marks) != 0 || !strings.Contains(b.toast, "no marks") {
		t.Fatalf("i over an all-marked view must empty it: %d marks, toast %q", len(b.grid.Marks), b.toast)
	}
	app.handle(KeyEvent{Key: KeyHome})
	app.handle(ev("Space")) // the widget's mark (the walk hands Space on)
	if marked := b.grid.MarkedRows(); len(marked) != 1 || marked[0] != 0 {
		t.Fatalf("Space must mark the selected row: %v", marked)
	}
	app.handle(ev("i"))
	if marked := b.grid.MarkedRows(); len(marked) != 3 || !strings.Contains(b.toast, "marked 3 items") {
		t.Fatalf("i must flip the one mark into the other three: %v, toast %q", marked, b.toast)
	}
	if lines := draw(t, app, b); FindText(lines, "marked 3 items") < 0 {
		t.Fatalf("the count must be on the frame:\n%s", strings.Join(lines, "\n"))
	}
	// Esc clears the marks (the ladder's last rung) — through the table.
	app.handle(KeyEvent{Key: KeyEsc})
	if len(b.grid.Marks) != 0 || b.lastAction != "escape" {
		t.Fatalf("Esc must clear the marks: %d", len(b.grid.Marks))
	}
	// An empty view has nothing to mark.
	b.setFilter("zzz")
	draw(t, app, b)
	app.handle(KeyEvent{Key: KeyRune, Rune: 'a', Mod: ModCtrl})
	if len(b.grid.Marks) != 0 || !strings.Contains(b.toast, "nothing to mark") || b.toastOk {
		t.Fatalf("Ctrl+A over an empty view must say so: %d marks, toast %q", len(b.grid.Marks), b.toast)
	}
	// The keys act on the view as filtered, and the marks survive the
	// filter widening by key (the rows it hid stay unmarked).
	b.setFilter(".txt")
	draw(t, app, b)
	n := len(b.grid.Rows)
	if n == 0 {
		t.Fatal("the fixture must have a .txt row")
	}
	app.handle(KeyEvent{Key: KeyRune, Rune: 'a', Mod: ModCtrl})
	if got := len(b.grid.MarkedRows()); got != n || !strings.Contains(b.toast, fmt.Sprintf("marked %d item", n)) {
		t.Fatalf("Ctrl+A must mark the filtered view's rows: %d of %d, toast %q", got, n, b.toast)
	}
	b.setFilter("")
	draw(t, app, b)
	if len(b.grid.Marks) != n {
		t.Fatalf("the marks must survive the filter by key: %d marks, want %d", len(b.grid.Marks), n)
	}
}

// TestBucketScopedSourceRootClimb pins the desktop's parentUp rule on a
// bucket-scoped source: its home is the bucket's contents, so the root
// answers "at the source root" under both climb keys and the seat
// stays; a prefix climbs to the root; an account-wide source still
// climbs from a bucket's root to the bucket list.
func TestBucketScopedSourceRootClimb(t *testing.T) {
	fake := apitest.NewFakeS3("bkt", "other")
	fake.Seed("bkt", "tui/a.txt", "a")
	fake.Seed("bkt", "readme.md", "m")
	url := fake.Serve(t) // the hermetic endpoint; an unserved fake has no URL and the source would dial the real cloud
	seed := func(svc *api.App) {
		s := apitest.S3Source("scoped", url)
		s.ID, s.Bucket = "scoped", "bkt"
		if err := svc.SaveSource(s); err != nil {
			t.Fatal(err)
		}
		wide := apitest.S3Source("wide", url)
		wide.ID = "wide"
		if err := svc.SaveSource(wide); err != nil {
			t.Fatal(err)
		}
	}
	app, b, _ := newTestBrowser(t, seed)
	waitRows(t, app, b, 2)
	if b.sourceName() != "scoped" || b.bucket != "bkt" || b.prefix != "" {
		t.Fatalf("the bucket-scoped source must seat its bucket's root: %q %q %q", b.sourceName(), b.bucket, b.prefix)
	}
	// Its root has nothing above it — under Backspace and under Alt+Up.
	for _, k := range []KeyEvent{{Key: KeyBackspace}, {Key: KeyUp, Mod: ModAlt}} {
		app.handle(k)
		pumpEvents(t, app)
		waitRows(t, app, b, 2)
		if b.bucket != "bkt" || b.prefix != "" || !strings.Contains(b.toast, "at the source root") || b.toastOk {
			t.Fatalf("a bucket-scoped root must refuse the climb (%v): bucket %q prefix %q toast %q", k, b.bucket, b.prefix, b.toast)
		}
		if b.lastAction != "parent" {
			t.Fatalf("the climb must come from the key map: %q", b.lastAction)
		}
	}
	walkTo(t, app, b, "tui")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 1)
	if b.prefix != "tui/" {
		t.Fatalf("the descent must seat prefix form: %q", b.prefix)
	}
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 2)
	if b.prefix != "" {
		t.Fatalf("Backspace under a prefix must climb to the bucket's root: %q", b.prefix)
	}
	// An account-wide source climbs from a bucket's root to the bucket list.
	b.dial(b.sourceIndex("wide"))
	waitRows(t, app, b, 2)
	walkTo(t, app, b, "bkt")
	app.handle(KeyEvent{Key: KeyEnter})
	waitRows(t, app, b, 2)
	if b.bucket != "bkt" || b.prefix != "" {
		t.Fatalf("the account-wide source must seat the bucket's root: %q %q", b.bucket, b.prefix)
	}
	app.handle(KeyEvent{Key: KeyBackspace})
	waitRows(t, app, b, 2)
	if b.bucket != "" {
		t.Fatalf("an account-wide source climbs to the bucket list: bucket %q", b.bucket)
	}
	if lines := draw(t, app, b); FindText(lines, "other") < 0 {
		t.Fatalf("the bucket list must be back:\n%s", strings.Join(lines, "\n"))
	}
}

// TestMenuAcceleratorsReadTheKeyMap pins the context menus against the
// table: every accelerator a menu shows is the key the dispatch answers
// for that line (the first alternative), so the menu, the sheet and the
// face cannot drift.
func TestMenuAcceleratorsReadTheKeyMap(t *testing.T) {
	app, b, _, _ := newLocalBrowser(t)
	waitRows(t, app, b, 4)
	app.handle(KeyEvent{Key: KeyHome})
	app.handle(ev("m"))
	if app.menu == nil {
		t.Fatal("m must open the context menu")
	}
	want := map[string]string{
		"Open": accelerator("open"), "Properties": accelerator("properties"), "Rename" + glyphEllipsis: accelerator("rename"),
		"Delete" + glyphEllipsis: accelerator("delete"), "Download" + glyphEllipsis: accelerator("download"), "Copy": accelerator("copy"),
		"Paste here": accelerator("paste"), "Upload" + glyphEllipsis: accelerator("upload"), "New folder" + glyphEllipsis: accelerator("new-folder"),
		"Refresh": accelerator("refresh"),
	}
	got := 0
	for _, it := range app.menu.Items {
		if it.Separator {
			continue
		}
		w, listed := want[it.Label]
		if !listed {
			if it.Accelerator != "" {
				t.Errorf("%s: an unlisted menu line carries accelerator %q", it.Label, it.Accelerator)
			}
			continue
		}
		got++
		if it.Accelerator != w {
			t.Errorf("%s: accelerator %q, the key map says %q", it.Label, it.Accelerator, w)
		}
	}
	if got != len(want) {
		t.Fatalf("the context menu's lines changed: %d of %d named", got, len(want))
	}
	app.CloseMenu()
	b.openSourceMenu(-1, -1)
	want = map[string]string{
		"Open root": accelerator("open"), "Refresh": accelerator("refresh"), "Reconnect": accelerator("source-reconnect"),
		"Test connection" + glyphEllipsis: accelerator("source-test"), "Edit source" + glyphEllipsis: accelerator("source-edit"),
		"Remove source" + glyphEllipsis: accelerator("source-remove"), "Add data source" + glyphEllipsis: accelerator("source-add"),
	}
	if app.menu == nil {
		t.Fatal("the source menu must open on the highlighted source")
	}
	got = 0
	for _, it := range app.menu.Items {
		if it.Separator {
			continue
		}
		w, listed := want[it.Label]
		if !listed {
			t.Errorf("the source menu's line %q is not in the pin", it.Label)
			continue
		}
		got++
		if it.Accelerator != w {
			t.Errorf("%s: accelerator %q, the key map says %q", it.Label, it.Accelerator, w)
		}
	}
	if got != len(want) {
		t.Fatalf("the source menu's lines changed: %d of %d named", got, len(want))
	}
	app.CloseMenu()
	b.xferOn = true
	b.xfer = []*xferRow{{ID: "j1", Label: glUp + " a.bin"}}
	b.xferSel = 0
	b.openPanelMenu(panelXfer, 2, 2)
	want = map[string]string{
		"Pause": accelerator("pause-resume"), "Cancel": accelerator("cancel-job"),
		"Retry failed": accelerator("retry"), "Clear finished": accelerator("clear-finished"),
	}
	if app.menu == nil {
		t.Fatal("the panel menu must open on the selected row")
	}
	for _, it := range app.menu.Items {
		if it.Separator {
			continue
		}
		w, listed := want[it.Label]
		if !listed {
			t.Errorf("the panel menu's line %q is not in the pin", it.Label)
			continue
		}
		if it.Accelerator != w {
			t.Errorf("%s: accelerator %q, the key map says %q", it.Label, it.Accelerator, w)
		}
	}
	app.CloseMenu()
	// The primary keys the menus show are the desktop's where the faces share them.
	for id, want := range map[string]string{"copy": "c", "paste": "v", "upload": "u", "download": "d", "refresh": "F5", "new-folder": "F7", "rename": "F2", "delete": "Del", "delete-permanent": "Shift+Del"} {
		if got := accelerator(id); got != want {
			t.Errorf("accelerator(%s) = %q, want %q", id, got, want)
		}
	}
}

// ── docs/tui.md's generated blocks ─────────────────────────────────────────

// mdKeys writes a Keys line for a Markdown table cell.
func mdKeys(keys string) string {
	var alts []string
	for _, a := range strings.Split(keys, " / ") {
		alts = append(alts, "`"+a+"`")
	}
	return strings.Join(alts, " / ")
}

// mdCell escapes a table cell.
func mdCell(s string) string { return strings.ReplaceAll(s, "|", "\\|") }

// keysText is a line's Keys cell as the docs print it: the key caps as
// written, a mouse line's words in English.
func keysText(bd *Binding) string {
	if bd.Owner == "mouse" {
		return i18n.English(bd.Keys)
	}
	return bd.Keys
}

// keymapDocs is docs/tui.md's key map block: the F1 sheet's Keys page as
// a table per section with the desktop key where the faces differ, and
// the divergence list.
func keymapDocs() string {
	var sb strings.Builder
	sb.WriteString("<!-- keymap:start -->\n")
	sb.WriteString("**The key map.** The `F1` sheet's *Keys* page is this table, and so is the\n" +
		"dispatch: every key the face answers is one line of `internal/tui/keymap.go`,\n" +
		"in the order the dispatcher walks it. `keymap_test.go` regenerates this\n" +
		"block (`S3B_UPDATE_KEYMAP_DOCS=1 go test ./internal/tui -run TestKeymapDocsBlock`)\n" +
		"and refuses a drift between the table and this page, so a key that works is\n" +
		"a line here and a line here is a key that works. The *Desktop* column names\n" +
		"the desktop face's key where the two faces answer different keys.\n")
	for _, sec := range sections() {
		fmt.Fprintf(&sb, "\n### %s\n\n| Keys | Does | Desktop |\n| --- | --- | --- |\n", sectionName(sec))
		for i := range keymap {
			bd := &keymap[i]
			if bd.Section != sec {
				continue
			}
			does := i18n.English(bd.Action)
			if bd.Note != "" {
				does += " — " + i18n.English(bd.Note)
			}
			desktop := ""
			if bd.diverges() {
				desktop = bd.Desktop
			}
			fmt.Fprintf(&sb, "| %s | %s | %s |\n", mdKeys(keysText(bd)), mdCell(does), mdCell(desktop))
		}
	}
	sb.WriteString("\n**Where the terminal answers a different key than the desktop** (the\n" +
		"lines above whose *Desktop* column is filled — every other key is the same on\n" +
		"both faces):\n\n")
	for i := range keymap {
		bd := &keymap[i]
		if bd.diverges() {
			fmt.Fprintf(&sb, "- %s — the desktop's `%s`", i18n.English(bd.Action), bd.Desktop)
			if bd.Note != "" {
				fmt.Fprintf(&sb, " (%s)", i18n.English(bd.Note))
			}
			sb.WriteString("\n")
		}
	}
	sb.WriteString("\nThe text-entry modes (the filter bar, the command bar) and a modal sit\n" +
		"before the table: a dialog's own keys are its fields' and buttons', and the\n" +
		"bars take every key to their input. The toolkit's floor answers `Ctrl+Z`\n" +
		"(suspend, unix) and routes `Ctrl+Q` through the exit guard; the focused\n" +
		"widget's own keys (the arrows, the page keys, `Enter`, `Space`) are handed\n" +
		"on by the dispatch.\n")
	sb.WriteString("<!-- keymap:end -->")
	return sb.String()
}

// commandsDocs is docs/tui.md's command bar block: the bar's grammar as
// one table in the sheet's order, a section row where the sheet has a
// heading.
func commandsDocs() string {
	var sb strings.Builder
	sb.WriteString("<!-- commands:start -->\n")
	sb.WriteString("**The command bar.** `:` opens it; the first word names the command, the rest\n" +
		"of the line is its argument (joined with one space — a path with spaces in it\n" +
		"is what you typed). The table is `internal/tui/commands.go` — the `F1` sheet's\n" +
		"*Commands* page renders it and the same test regenerates this block:\n\n" +
		"| Command | Does |\n| --- | --- |\n")
	for _, sec := range commandSections {
		fmt.Fprintf(&sb, "| **%s** | |\n", sectionName(sec))
		for i := range commands {
			c := &commands[i]
			if c.Section != sec {
				continue
			}
			line := "`:" + c.Name + "`"
			for _, al := range c.Aliases {
				line += " · `:" + al + "`"
			}
			what := i18n.English(c.What)
			if c.Args != "" {
				what += " — argument: `" + c.Args + "`"
			}
			fmt.Fprintf(&sb, "| %s | %s |\n", line, mdCell(what))
		}
	}
	sb.WriteString("\nAn unknown name is refused with the way out (`unknown command: … — try\n" +
		":help`). `:help` opens the sheet's *Commands* page; `F1` opens its *Keys* page.\n")
	sb.WriteString("<!-- commands:end -->")
	return sb.String()
}

// TestKeymapDocsBlock keeps docs/tui.md's key map and command table
// equal to the tables the face runs: the test regenerates both blocks
// when S3B_UPDATE_KEYMAP_DOCS=1 and refuses any drift otherwise.
func TestKeymapDocsBlock(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "tui.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "\r") {
		t.Fatal("docs/tui.md is an LF file")
	}
	doc := string(raw)
	update := os.Getenv("S3B_UPDATE_KEYMAP_DOCS") == "1"
	for _, blk := range []struct{ start, end, body string }{
		{"<!-- keymap:start -->", "<!-- keymap:end -->", keymapDocs()},
		{"<!-- commands:start -->", "<!-- commands:end -->", commandsDocs()},
	} {
		a := strings.Index(doc, blk.start)
		e := strings.Index(doc, blk.end)
		if a < 0 || e < a {
			t.Fatalf("docs/tui.md must carry %s … %s", blk.start, blk.end)
		}
		e += len(blk.end)
		if doc[a:e] == blk.body {
			continue
		}
		if !update {
			t.Errorf("docs/tui.md's %s block drifted from the tables — run S3B_UPDATE_KEYMAP_DOCS=1 go test ./internal/tui -run TestKeymapDocsBlock\n--- docs\n%s\n--- tables\n%s", blk.start, doc[a:e], blk.body)
			continue
		}
		doc = doc[:a] + blk.body + doc[e:]
	}
	if update {
		if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
