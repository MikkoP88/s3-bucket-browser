package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// ── the key map: one table for dispatch, the F1 sheet and the docs ─────────
//
// Every key the face answers is one Binding here, in the order the
// dispatcher walks them (first match wins: the order IS the grammar's
// precedence — the rail's own verbs before the face's, the transfers
// panel's retry before the listing's refresh). The F1 sheet renders the
// same table grouped by section, docs/tui.md carries the table a test
// regenerates and refuses to let drift, and the context menus read their
// accelerators off it. A key that is not in the table does nothing in the
// face, and a line in the help is a key that works — by construction
// (keymap_test.go walks every entry through the real dispatch chain).
//
// The desktop face's key for the same verb sits beside it (Desktop, ""
// when the keys are the same): the sheet shows the column where the two
// faces differ, and docs/tui.md's divergence list names every one.

// Binding is one line of the key map. Section, Action, Note and — on the
// mouse lines — Keys are translation KEYS (tui.section.*, tui.key.<ID>.*)
// rendered through action(), note(), keysLabel() and sectionName(); the
// key map's identity is the key, so a language switch re-renders the sheet
// and the docs generator reads the English text out of the same
// dictionary (keymap_test.go pins every key's shape and resolution).
type Binding struct {
	ID      string                        // the action's stable name (tests, the i18n keys, the menus' accelerator lookup)
	Section string                        // the sheet's group: a tui.section.* key; "" keeps the line off the sheet (a swallow the user never types for its own sake)
	Keys    string                        // the keys as drawn: alternatives separated by " / " ("F2", "c / Ctrl+C"); a mouse line names its tui.key.*.keys label
	Action  string                        // what the key does: the tui.key.<ID>.action key
	Desktop string                        // the desktop face's key for the verb when it differs; "" = the same keys
	Note    string                        // a law or a divergence worth its own line under the action: the tui.key.<ID>.note key, "" for none
	When    func(*Browser) bool           // the context the binding lives in; nil = every context (after the text-entry modes)
	Run     func(*Browser, KeyEvent) bool // the verb; its answer is the dispatch's (false hands the key on)
	// Owner names who runs the key when the walk does not: "widget" (the
	// focused table or panel claims it), "toolkit" (the App's own floor),
	// "mouse" (the mouse chain). Such a line has no Run and the walk skips
	// it; keymap_test.go pins the exact set.
	Owner string

	spec []keySpec // parseKeys(Keys), seated once in init
}

// action is the line's action in the seated language.
func (bd *Binding) action() string { return i18n.T(bd.Action) }

// note is the line's note in the seated language, "" when it has none.
func (bd *Binding) note() string {
	if bd.Note == "" {
		return ""
	}
	return i18n.T(bd.Note)
}

// keysLabel is the Keys cell as the sheet and the menus draw it: the
// key caps as written (universal), a mouse line's words translated.
func (bd *Binding) keysLabel() string {
	if bd.Owner == "mouse" {
		return i18n.T(bd.Keys)
	}
	return bd.Keys
}

// sectionName is a section key's name in the seated language.
func sectionName(key string) string { return i18n.T(key) }

// keymap is the face's grammar in dispatch order.
var keymap = []Binding{
	// ── every context ────────────────────────────────────────────────────
	{ID: "copy", Section: "tui.section.edit", Keys: "c / Ctrl+C", Action: "tui.key.copy.action",
		Desktop: "Ctrl+C", Note: "tui.key.copy.note"},
	{ID: "paste", Section: "tui.section.edit", Keys: "v / Ctrl+V", Action: "tui.key.paste.action",
		Desktop: "Ctrl+V"},
	{ID: "select-all", Section: "tui.section.select", Keys: "Ctrl+A", Action: "tui.key.select-all.action",
		Desktop: "Ctrl+A"},
	{ID: "invert", Section: "tui.section.select", Keys: "i", Action: "tui.key.invert.action",
		Desktop: "Ctrl+I", Note: "tui.key.invert.note"},
	{ID: "upload", Section: "tui.section.edit", Keys: "u / Ctrl+U", Action: "tui.key.upload.action",
		Desktop: "Ctrl+U"},
	{ID: "download", Section: "tui.section.edit", Keys: "d / Ctrl+D", Action: "tui.key.download.action",
		Desktop: "Ctrl+D"},
	{ID: "save-profile", Section: "tui.section.session", Keys: "Ctrl+S", Action: "tui.key.save-profile.action",
		Desktop: "Ctrl+S"},
	{ID: "log", Section: "tui.section.view", Keys: "Ctrl+L", Action: "tui.key.log.action",
		Desktop: "Ctrl+L", Note: "tui.key.log.note"},
	{ID: "back", Section: "tui.section.navigate", Keys: "Alt+Left", Action: "tui.key.back.action",
		Desktop: "Alt+Left"},
	{ID: "forward", Section: "tui.section.navigate", Keys: "Alt+Right", Action: "tui.key.forward.action",
		Desktop: "Alt+Right"},
	{ID: "parent", Section: "tui.section.navigate", Keys: "Backspace / Alt+Up", Action: "tui.key.parent.action",
		Note: "tui.key.parent.note"},
	{ID: "filter", Section: "tui.section.navigate", Keys: "/ / Ctrl+F", Action: "tui.key.filter.action",
		Desktop: "Ctrl+F"},
	{ID: "command-bar", Section: "tui.section.navigate", Keys: ":", Action: "tui.key.command-bar.action",
		Note: "tui.key.command-bar.note"},

	// ── the rail holds the keys ──────────────────────────────────────────
	{ID: "source-menu", Section: "tui.section.rail", Keys: "m / F10", Action: "tui.key.source-menu.action",
		When: railFocus},
	{ID: "source-remove", Section: "tui.section.rail", Keys: "Del", Action: "tui.key.source-remove.action",
		When: railFocus},
	{ID: "source-add", Section: "tui.section.rail", Keys: "a", Action: "tui.key.source-add.action",
		When: railHasRow},
	{ID: "source-edit", Section: "tui.section.rail", Keys: "e", Action: "tui.key.source-edit.action",
		When: railHasRow},
	{ID: "source-test", Section: "tui.section.rail", Keys: "t", Action: "tui.key.source-test.action",
		When: railHasRow},
	{ID: "source-new-bucket", Section: "tui.section.rail", Keys: "n", Action: "tui.key.source-new-bucket.action",
		When: railHasRow},
	{ID: "source-reconnect", Section: "tui.section.rail", Keys: "r", Action: "tui.key.source-reconnect.action",
		When: railHasRow},

	// ── a panel holds the keys: its verbs come before the face's grammar
	// (the transfers panel's r retries; the listing's r refreshes) ──────
	{ID: "retry", Section: "tui.section.panels", Keys: "r", Action: "tui.key.retry.action",
		When: xferFocus},
	{ID: "pause-resume", Section: "tui.section.panels", Keys: "p / Enter / Space", Action: "tui.key.pause-resume.action",
		When: xferFocus},
	{ID: "cancel-job", Section: "tui.section.panels", Keys: "x", Action: "tui.key.cancel-job.action",
		When: panelFocus},
	{ID: "clear-finished", Section: "tui.section.panels", Keys: "C / Del", Action: "tui.key.clear-finished.action",
		When: panelFocus},

	// ── the face's grammar ───────────────────────────────────────────────
	{ID: "focus", Section: "tui.section.navigate", Keys: "Tab / Shift+Tab", Action: "tui.key.focus.action"},
	{ID: "escape", Section: "tui.section.select", Keys: "Esc", Action: "tui.key.escape.action",
		Desktop: "Esc"},
	{ID: "help", Section: "tui.section.view", Keys: "F1", Action: "tui.key.help.action", Desktop: "F1"},
	{ID: "transfers", Section: "tui.section.view", Keys: "F3", Action: "tui.key.transfers.action"},
	{ID: "refresh", Section: "tui.section.view", Keys: "F5 / r", Action: "tui.key.refresh.action", Desktop: "F5"},
	{ID: "tasks", Section: "tui.section.view", Keys: "F6", Action: "tui.key.tasks.action"},
	{ID: "new-folder", Section: "tui.section.edit", Keys: "F7", Action: "tui.key.new-folder.action",
		Desktop: "Ctrl+Shift+N", Note: "tui.key.new-folder.note"},
	{ID: "properties", Section: "tui.section.view", Keys: "F8 / Alt+Enter", Action: "tui.key.properties.action",
		Desktop: "Alt+Enter", Note: "tui.key.properties.note"},
	{ID: "settings", Section: "tui.section.view", Keys: "F12", Action: "tui.key.settings.action"},
	{ID: "delete", Section: "tui.section.edit", Keys: "Del", Action: "tui.key.delete.action",
		Desktop: "Del", When: noPanel},
	{ID: "delete-permanent", Section: "tui.section.edit", Keys: "Shift+Del", Action: "tui.key.delete-permanent.action",
		Desktop: "Shift+Del", When: noPanel, Note: "tui.key.delete-permanent.note"},
	{ID: "rename", Section: "tui.section.edit", Keys: "F2", Action: "tui.key.rename.action", Desktop: "F2"},
	{ID: "menu", Section: "tui.section.view", Keys: "m / F10", Action: "tui.key.menu.action",
		Desktop: "Menu / Shift+F10"},
	{ID: "quit", Section: "tui.section.session", Keys: "q / Ctrl+Q", Action: "tui.key.quit.action",
		Note: "tui.key.quit.note"},

	// ── the focused widget's own keys (the walk hands these on) ─────────
	{ID: "move", Section: "tui.section.navigate", Keys: "Up / Down", Action: "tui.key.move.action", Owner: "widget"},
	{ID: "jump", Section: "tui.section.navigate", Keys: "PgUp / PgDn / Home / End", Action: "tui.key.jump.action", Owner: "widget"},
	{ID: "open", Section: "tui.section.navigate", Keys: "Enter", Action: "tui.key.open.action", Owner: "widget"},
	{ID: "mark", Section: "tui.section.select", Keys: "Space", Action: "tui.key.mark.action", Owner: "widget"},

	// ── the mouse ────────────────────────────────────────────────────────
	{ID: "mouse-open", Section: "tui.section.mouse", Keys: "tui.key.mouse-open.keys", Action: "tui.key.mouse-open.action", Owner: "mouse"},
	{ID: "mouse-mark", Section: "tui.section.mouse", Keys: "tui.key.mouse-mark.keys", Action: "tui.key.mouse-mark.action", Owner: "mouse"},
	{ID: "mouse-menu", Section: "tui.section.mouse", Keys: "tui.key.mouse-menu.keys", Action: "tui.key.mouse-menu.action", Owner: "mouse"},
	{ID: "mouse-wheel", Section: "tui.section.mouse", Keys: "tui.key.mouse-wheel.keys", Action: "tui.key.mouse-wheel.action", Owner: "mouse"},
	{ID: "mouse-sort", Section: "tui.section.mouse", Keys: "tui.key.mouse-sort.keys", Action: "tui.key.mouse-sort.action", Owner: "mouse",
		Note: "tui.key.mouse-sort.note"},

	// ── the toolkit's floor ──────────────────────────────────────────────
	{ID: "suspend", Section: "tui.section.session", Keys: "Ctrl+Z", Action: "tui.key.suspend.action", Owner: "toolkit"},
}

// The contexts a binding can live in. The text-entry modes (the filter
// bar, the command bar) sit before the whole walk and swallow every key
// to their input. A panel that a resize squeezed off the screen is not
// a focus: its keys fall back to the listing.

func railFocus(b *Browser) bool  { return b.pane && b.panel == panelNone }
func railHasRow(b *Browser) bool { return railFocus(b) && b.src.Sel >= 0 && b.src.Sel < len(b.sources) }
func noPanel(b *Browser) bool    { return b.panel == panelNone }
func panelFocus(b *Browser) bool { return b.panel != panelNone && b.panelVisible(b.panel) }
func xferFocus(b *Browser) bool  { return b.panel == panelXfer && b.panelVisible(panelXfer) }

// sectionOrder is the sheet's reading order (the dispatch order above is
// the grammar's, not the reader's); a section outside it reads last. The
// entries are tui.section.* keys.
var sectionOrder = []string{"tui.section.navigate", "tui.section.select", "tui.section.edit", "tui.section.view",
	"tui.section.rail", "tui.section.panels", "tui.section.mouse", "tui.section.session"}

// The verbs, wired to their lines once in init — the table above reads as
// data and each closure sits beside the function it calls. The rail's
// rows act on the HIGHLIGHTED source (b.src.Sel — the user walks the rail
// without dialing), never on the seated one.
func railVerb(fn func(*Browser, int)) func(*Browser, KeyEvent) bool {
	return func(b *Browser, _ KeyEvent) bool {
		fn(b, b.src.Sel)
		return true
	}
}

var runs = map[string]func(*Browser, KeyEvent) bool{
	"copy":         func(b *Browser, _ KeyEvent) bool { b.copyMarked(); return true },
	"paste":        func(b *Browser, _ KeyEvent) bool { b.pasteInto(); return true },
	"select-all":   func(b *Browser, _ KeyEvent) bool { b.markAll(); return true },
	"invert":       func(b *Browser, _ KeyEvent) bool { b.invertMarks(); return true },
	"upload":       func(b *Browser, _ KeyEvent) bool { b.promptUpload(); return true },
	"download":     func(b *Browser, _ KeyEvent) bool { b.promptDownload(); return true },
	"save-profile": func(b *Browser, _ KeyEvent) bool { b.saveProfile(); return true },
	"log":          func(b *Browser, _ KeyEvent) bool { b.logOn = !b.logOn; return true },
	"back":         func(b *Browser, _ KeyEvent) bool { b.goHist(-1); return true },
	"forward":      func(b *Browser, _ KeyEvent) bool { b.goHist(1); return true },
	"parent":       func(b *Browser, _ KeyEvent) bool { b.up(); return true },
	"filter":       func(b *Browser, _ KeyEvent) bool { b.openFilter(); return true },
	"command-bar":  func(b *Browser, _ KeyEvent) bool { b.openCommandBar(); return true },
	"source-menu":  func(b *Browser, _ KeyEvent) bool { b.openSourceMenu(-1, -1); return true },
	"source-remove": func(b *Browser, _ KeyEvent) bool {
		b.promptRemoveSource()
		return true
	},
	"source-add":       railVerb(func(b *Browser, _ int) { b.addSource() }),
	"source-edit":      railVerb(func(b *Browser, i int) { b.editSource(b.sources[i], true) }),
	"source-test":      railVerb(func(b *Browser, i int) { b.testSource(i) }),
	"source-reconnect": railVerb(func(b *Browser, i int) { b.reconnect(i) }),
	"source-new-bucket": railVerb(func(b *Browser, i int) {
		if b.sources[i].Type != profile.TypeS3 {
			b.flash(i18n.T("tui.src.newBucketNeedsS3"), false)
			return
		}
		b.promptNewBucket(b.sources[i].Name) // a bucket-scoped source: its connection gets the bucket
	}),
	"focus": func(b *Browser, k KeyEvent) bool {
		b.cycleFocus(k.Key == KeyBacktab)
		return true
	},
	"escape":           func(b *Browser, _ KeyEvent) bool { return b.escape() },
	"help":             func(b *Browser, _ KeyEvent) bool { b.showHelp(0); return true },
	"transfers":        func(b *Browser, _ KeyEvent) bool { b.toggleXfers(); return true },
	"refresh":          func(b *Browser, _ KeyEvent) bool { b.reload(); return true },
	"tasks":            func(b *Browser, _ KeyEvent) bool { b.toggleTasks(); return true },
	"new-folder":       func(b *Browser, _ KeyEvent) bool { b.promptMkdir(); return true },
	"properties":       func(b *Browser, _ KeyEvent) bool { b.showProperties(); return true },
	"settings":         func(b *Browser, _ KeyEvent) bool { b.promptSettings(); return true },
	"delete":           func(b *Browser, _ KeyEvent) bool { b.confirmDelete(""); return true },
	"delete-permanent": func(b *Browser, _ KeyEvent) bool { b.confirmDelete(delPermanent); return true },
	"clear-finished": func(b *Browser, _ KeyEvent) bool {
		b.panelClearFinished()
		return true
	},
	"retry":        func(b *Browser, _ KeyEvent) bool { b.xferRetry(); return true },
	"pause-resume": func(b *Browser, _ KeyEvent) bool { b.xferPauseResume(); return true },
	"cancel-job":   func(b *Browser, _ KeyEvent) bool { b.panelCancel(); return true },
	"rename":       func(b *Browser, _ KeyEvent) bool { b.promptRename(); return true },
	"menu":         func(b *Browser, _ KeyEvent) bool { b.openContextMenu(-1, -1); return true },
	"quit":         func(b *Browser, _ KeyEvent) bool { b.requestQuit(); return true },
}

func init() {
	for i := range keymap {
		keymap[i].spec = parseKeys(keymap[i].Keys)
		keymap[i].Run = runs[keymap[i].ID]
	}
}

// ── key specs ──────────────────────────────────────────────────────────────

// keySpec is one matchable key: the code (KeyRune for a character), the
// modifier set and the rune.
type keySpec struct {
	key  KeyCode
	mod  Mod
	rune rune
}

// parseKeys splits a Keys line into its alternatives.
func parseKeys(s string) []keySpec {
	var out []keySpec
	for _, alt := range strings.Split(s, " / ") {
		if sp, ok := parseKey(alt); ok {
			out = append(out, sp)
		}
	}
	return out
}

// parseKey reads one key name: modifiers separated from the key by "+"
// (Ctrl, Alt, Shift, Meta; "Shift+Tab" reads as Backtab — what the
// terminal sends); the key is one character or a name.
func parseKey(s string) (keySpec, bool) {
	var sp keySpec
	parts := strings.Split(s, "+")
	name := parts[len(parts)-1]
	if name == "" && len(parts) > 1 {
		// a literal "+" key written as "Ctrl++": the trailing empty part is the key
		name = "+"
		parts = parts[:len(parts)-1]
	}
	for _, m := range parts[:len(parts)-1] {
		switch strings.ToLower(m) {
		case "ctrl":
			sp.mod |= ModCtrl
		case "alt":
			sp.mod |= ModAlt
		case "shift":
			sp.mod |= ModShift
		case "meta":
			sp.mod |= ModMeta
		default:
			return sp, false
		}
	}
	if sp.mod&ModShift != 0 && name == "Tab" {
		return keySpec{key: KeyBacktab}, true // the wire's name for Shift+Tab
	}
	if name == "Space" {
		sp.key, sp.rune = KeyRune, ' ' // the bar's space arrives as the printable rune
		return sp, true
	}
	if r, size := utf8.DecodeRuneInString(name); size == len(name) && r != utf8.RuneError {
		sp.key, sp.rune = KeyRune, r
		if sp.mod&ModCtrl != 0 && r >= 'A' && r <= 'Z' {
			sp.rune = r + 32 // Ctrl+<letter> arrives as the lowercase letter
		}
		return sp, true
	}
	codes := map[string]KeyCode{
		"Enter": KeyEnter, "Tab": KeyTab, "Backtab": KeyBacktab, "Esc": KeyEsc,
		"Backspace": KeyBackspace, "Del": KeyDelete, "Insert": KeyInsert,
		"Up": KeyUp, "Down": KeyDown, "Left": KeyLeft, "Right": KeyRight,
		"Home": KeyHome, "End": KeyEnd, "PgUp": KeyPgUp, "PgDn": KeyPgDn,
		"F1": KeyF1, "F2": KeyF2, "F3": KeyF3, "F4": KeyF4, "F5": KeyF5, "F6": KeyF6,
		"F7": KeyF7, "F8": KeyF8, "F9": KeyF9, "F10": KeyF10, "F11": KeyF11, "F12": KeyF12,
	}
	code, ok := codes[name]
	if !ok {
		return sp, false
	}
	sp.key = code
	return sp, true
}

// matches reports whether the event is one of the line's keys.
func (bd *Binding) matches(k KeyEvent) bool {
	for _, sp := range bd.spec {
		if sp.key == k.Key && sp.mod == k.Mod && (sp.key != KeyRune || sp.rune == k.Rune) {
			return true
		}
	}
	return false
}

// event is the KeyEvent the terminal delivers for the spec.
func (sp keySpec) event() KeyEvent {
	if sp.key == KeyRune {
		return KeyEvent{Key: KeyRune, Rune: sp.rune, Mod: sp.mod}
	}
	return KeyEvent{Key: sp.key, Mod: sp.mod}
}

// alternatives lists the line's keys one by one (a mouse line's Keys is a
// label key, so it answers that one key — no mouse line diverges).
func (bd *Binding) alternatives() []string {
	return strings.Split(bd.Keys, " / ")
}

// diverges reports whether the desktop face uses a key the terminal face
// does not answer: the sheet shows the desktop key under the action and
// docs/tui.md's divergence list names it. A Desktop that is one of this
// line's own keys (the desktop's Ctrl+C beside the terminal's "c /
// Ctrl+C") is the same key and diverges nowhere.
func (bd *Binding) diverges() bool {
	if bd.Desktop == "" {
		return false
	}
	for _, alt := range bd.alternatives() {
		if alt == bd.Desktop {
			return false
		}
	}
	return true
}

// lookup is the walk: the first line whose context is on and whose keys
// include the event — the table's order is the grammar's precedence. The
// text-entry modes (the filter bar, the command bar) never reach it.
// keymap_test.go drives this function through every line and every
// context, so a key that shadows another is caught at the table, not in
// the face.
func (b *Browser) lookup(k KeyEvent) *Binding {
	for i := range keymap {
		bd := &keymap[i]
		if bd.Run == nil || (bd.When != nil && !bd.When(b)) || !bd.matches(k) {
			continue
		}
		return bd
	}
	return nil
}

// binding answers the line with the ID (nil when the name is unknown).
func binding(id string) *Binding {
	for i := range keymap {
		if keymap[i].ID == id {
			return &keymap[i]
		}
	}
	return nil
}

// accelerator answers the line's primary key for a menu's Accelerator
// cell (the first alternative; "" for a line without keys).
func accelerator(id string) string {
	bd := binding(id)
	if bd == nil || bd.Keys == "" {
		return ""
	}
	return strings.SplitN(bd.Keys, " / ", 2)[0]
}

// sections lists the sheet's groups in reading order (the tui.section.*
// keys; sectionName renders one).
func sections() []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range sectionOrder {
		for _, bd := range keymap {
			if bd.Section == s && !seen[s] {
				seen[s] = true
				out = append(out, s)
				break
			}
		}
	}
	for _, bd := range keymap { // a section outside the order reads last, in table order
		if bd.Section != "" && !seen[bd.Section] {
			seen[bd.Section] = true
			out = append(out, bd.Section)
		}
	}
	return out
}
