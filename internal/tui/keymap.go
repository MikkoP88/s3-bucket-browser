package tui

import (
	"strings"
	"unicode/utf8"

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

// Binding is one line of the key map.
type Binding struct {
	ID      string                        // the action's stable name (tests, the i18n keys, the menus' accelerator lookup)
	Section string                        // the sheet's group; "" keeps the line off the sheet (a swallow the user never types for its own sake)
	Keys    string                        // the keys as drawn: alternatives separated by " / " ("F2", "c / Ctrl+C")
	Action  string                        // what the key does
	Desktop string                        // the desktop face's key for the verb when it differs; "" = the same keys
	Note    string                        // a law or a divergence worth its own line under the action
	When    func(*Browser) bool           // the context the binding lives in; nil = every context (after the text-entry modes)
	Run     func(*Browser, KeyEvent) bool // the verb; its answer is the dispatch's (false hands the key on)
	// Owner names who runs the key when the walk does not: "widget" (the
	// focused table or panel claims it), "toolkit" (the App's own floor),
	// "mouse" (the mouse chain). Such a line has no Run and the walk skips
	// it; keymap_test.go pins the exact set.
	Owner string

	spec []keySpec // parseKeys(Keys), seated once in init
}

// keymap is the face's grammar in dispatch order.
var keymap = []Binding{
	// ── every context ────────────────────────────────────────────────────
	{ID: "copy", Section: "Edit & transfer", Keys: "c / Ctrl+C", Action: "Copy the marked S3 objects",
		Desktop: "Ctrl+C", Note: "Ctrl+C never quits"},
	{ID: "paste", Section: "Edit & transfer", Keys: "v / Ctrl+V", Action: "Paste into the open S3 folder",
		Desktop: "Ctrl+V"},
	{ID: "select-all", Section: "Select", Keys: "Ctrl+A", Action: "Mark every row in the listing",
		Desktop: "Ctrl+A"},
	{ID: "invert", Section: "Select", Keys: "i", Action: "Invert the marks",
		Desktop: "Ctrl+I", Note: "a terminal delivers Ctrl+I as Tab"},
	{ID: "upload", Section: "Edit & transfer", Keys: "u / Ctrl+U", Action: "Upload files or a folder",
		Desktop: "Ctrl+U"},
	{ID: "download", Section: "Edit & transfer", Keys: "d / Ctrl+D", Action: "Download the marked rows (the selected one otherwise)",
		Desktop: "Ctrl+D"},
	{ID: "save-profile", Section: "Session", Keys: "Ctrl+S", Action: "Save the profile file (Save As when never saved)",
		Desktop: "Ctrl+S"},
	{ID: "log", Section: "View", Keys: "Ctrl+L", Action: "Toggle the event log drawer",
		Desktop: "Ctrl+L", Note: "a full repaint is :repaint"},
	{ID: "back", Section: "Navigate", Keys: "Alt+Left", Action: "Back in the history",
		Desktop: "Alt+Left"},
	{ID: "forward", Section: "Navigate", Keys: "Alt+Right", Action: "Forward in the history",
		Desktop: "Alt+Right"},
	{ID: "parent", Section: "Navigate", Keys: "Backspace / Alt+Up", Action: "Go to the parent folder",
		Note: "the desktop's climb keys, anywhere outside typing"},
	{ID: "filter", Section: "Navigate", Keys: "/ / Ctrl+F", Action: "Filter the listing (Enter applies, Esc cancels)",
		Desktop: "Ctrl+F"},
	{ID: "command-bar", Section: "Navigate", Keys: ":", Action: "Open the command bar",
		Note: ":help lists the commands"},

	// ── the rail holds the keys ──────────────────────────────────────────
	{ID: "source-menu", Section: "Sources (rail focused)", Keys: "m / F10", Action: "The selected source's menu",
		When: railFocus},
	{ID: "source-remove", Section: "Sources (rail focused)", Keys: "Del", Action: "Remove the selected source",
		When: railFocus},
	{ID: "source-add", Section: "Sources (rail focused)", Keys: "a", Action: "Add a data source",
		When: railHasRow},
	{ID: "source-edit", Section: "Sources (rail focused)", Keys: "e", Action: "Edit the selected source",
		When: railHasRow},
	{ID: "source-test", Section: "Sources (rail focused)", Keys: "t", Action: "Test the selected source",
		When: railHasRow},
	{ID: "source-new-bucket", Section: "Sources (rail focused)", Keys: "n", Action: "New bucket on the selected S3 connection",
		When: railHasRow},
	{ID: "source-reconnect", Section: "Sources (rail focused)", Keys: "r", Action: "Reconnect the selected source",
		When: railHasRow},

	// ── a panel holds the keys: its verbs come before the face's grammar
	// (the transfers panel's r retries; the listing's r refreshes) ──────
	{ID: "retry", Section: "Panels (focused)", Keys: "r", Action: "Retry the failed items of the selected job",
		When: xferFocus},
	{ID: "pause-resume", Section: "Panels (focused)", Keys: "p / Enter / Space", Action: "Pause or resume the selected job",
		When: xferFocus},
	{ID: "cancel-job", Section: "Panels (focused)", Keys: "x", Action: "Cancel the selected job or task",
		When: panelFocus},
	{ID: "clear-finished", Section: "Panels (focused)", Keys: "C / Del", Action: "Clear the finished rows",
		When: panelFocus},

	// ── the face's grammar ───────────────────────────────────────────────
	{ID: "focus", Section: "Navigate", Keys: "Tab / Shift+Tab", Action: "Move the keys: listing, sources, the open panels"},
	{ID: "escape", Section: "Select", Keys: "Esc", Action: "Cancel the listing in flight, close the log drawer or panel, clear the filter, unmark",
		Desktop: "Esc"},
	{ID: "help", Section: "View", Keys: "F1", Action: "This key map", Desktop: "F1"},
	{ID: "transfers", Section: "View", Keys: "F3", Action: "Toggle the transfers panel"},
	{ID: "refresh", Section: "View", Keys: "F5 / r", Action: "Refresh the listing", Desktop: "F5"},
	{ID: "tasks", Section: "View", Keys: "F6", Action: "Toggle the tasks panel"},
	{ID: "new-folder", Section: "Edit & transfer", Keys: "F7", Action: "New folder",
		Desktop: "Ctrl+Shift+N", Note: "a terminal cannot tell Ctrl+Shift+N from Ctrl+N"},
	{ID: "properties", Section: "View", Keys: "F8 / Alt+Enter", Action: "Properties of the selected row",
		Desktop: "Alt+Enter", Note: "the desktop's F8 toggles its inspector panel instead"},
	{ID: "settings", Section: "View", Keys: "F12", Action: "Settings"},
	{ID: "delete", Section: "Edit & transfer", Keys: "Del", Action: "Delete the marked rows (the Delete Window counts first)",
		Desktop: "Del", When: noPanel},
	{ID: "rename", Section: "Edit & transfer", Keys: "F2", Action: "Rename", Desktop: "F2"},
	{ID: "menu", Section: "View", Keys: "m / F10", Action: "The context menu of the selected row",
		Desktop: "Menu / Shift+F10"},
	{ID: "quit", Section: "Session", Keys: "q / Ctrl+Q", Action: "Quit",
		Note: "the exit guard asks first when work is in flight; :q is the same road"},

	// ── the focused widget's own keys (the walk hands these on) ─────────
	{ID: "move", Section: "Navigate", Keys: "Up / Down", Action: "Move the selection", Owner: "widget"},
	{ID: "jump", Section: "Navigate", Keys: "PgUp / PgDn / Home / End", Action: "Jump a page, to the first or the last row", Owner: "widget"},
	{ID: "open", Section: "Navigate", Keys: "Enter", Action: "Open the folder; a file shows its properties", Owner: "widget"},
	{ID: "mark", Section: "Select", Keys: "Space", Action: "Mark or unmark the selected row", Owner: "widget"},

	// ── the mouse ────────────────────────────────────────────────────────
	{ID: "mouse-open", Section: "Mouse", Keys: "Click / Double-click", Action: "Select a row / open it", Owner: "mouse"},
	{ID: "mouse-mark", Section: "Mouse", Keys: "Ctrl+Click", Action: "Mark a row", Owner: "mouse"},
	{ID: "mouse-menu", Section: "Mouse", Keys: "Right click", Action: "The context menu of the row", Owner: "mouse"},
	{ID: "mouse-wheel", Section: "Mouse", Keys: "Wheel", Action: "Scroll the fold", Owner: "mouse"},
	{ID: "mouse-sort", Section: "Mouse", Keys: "Header click", Action: "Sort by the column", Owner: "mouse",
		Note: "S3B_TUI_MOUSE=0 turns the mouse off at boot"},

	// ── the toolkit's floor ──────────────────────────────────────────────
	{ID: "suspend", Section: "Session", Keys: "Ctrl+Z", Action: "Suspend the face (unix; fg returns)", Owner: "toolkit"},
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
// the grammar's, not the reader's); a section outside it reads last.
var sectionOrder = []string{"Navigate", "Select", "Edit & transfer", "View", "Sources (rail focused)", "Panels (focused)", "Mouse", "Session"}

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
			b.flash("new bucket needs an S3 source", false)
			return
		}
		b.promptNewBucket(b.sources[i].Name) // a bucket-scoped source: its connection gets the bucket
	}),
	"focus": func(b *Browser, k KeyEvent) bool {
		b.cycleFocus(k.Key == KeyBacktab)
		return true
	},
	"escape":     func(b *Browser, _ KeyEvent) bool { return b.escape() },
	"help":       func(b *Browser, _ KeyEvent) bool { b.showHelp(0); return true },
	"transfers":  func(b *Browser, _ KeyEvent) bool { b.toggleXfers(); return true },
	"refresh":    func(b *Browser, _ KeyEvent) bool { b.reload(); return true },
	"tasks":      func(b *Browser, _ KeyEvent) bool { b.toggleTasks(); return true },
	"new-folder": func(b *Browser, _ KeyEvent) bool { b.promptMkdir(); return true },
	"properties": func(b *Browser, _ KeyEvent) bool { b.showProperties(); return true },
	"settings":   func(b *Browser, _ KeyEvent) bool { b.promptSettings(); return true },
	"delete":     func(b *Browser, _ KeyEvent) bool { b.confirmDelete(); return true },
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

// alternatives lists the line's keys one by one.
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

// sections lists the sheet's groups in reading order.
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
