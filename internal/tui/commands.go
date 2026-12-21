package tui

import "strings"

// ── the command bar ─────────────────────────────────────────────────────────
//
// ':' opens the command bar; every command the bar answers is one line
// of the table below. The help sheet's Commands page renders the table
// and keymap_test.go drives every name and alias through runCommand, so
// a command the bar answers is a line here and a line here is a command
// that works. A name the table does not know is refused aloud with the
// way out (:help). Arguments are the rest of the line, joined with one
// space — a path with spaces in it is what the user typed.

// command is one line of the bar's grammar.
type command struct {
	Name    string   // the primary name, as the sheet lists it
	Aliases []string // the other names the bar answers
	Args    string   // the argument grammar as the sheet draws it ("" when none)
	Section string   // the sheet's group
	What    string   // what the command does
	run     func(b *Browser, args []string)
}

// commands is the bar's grammar in the sheet's reading order.
var commands = []command{
	{Name: "cd", Args: "s3://bucket/prefix | NAME://dir | sub/dir", Section: "Navigate",
		What: "Go to a location: a URI, or a path under the current one",
		run: func(b *Browser, args []string) {
			if len(args) < 1 {
				b.flash("usage: cd s3://bucket/prefix | NAME://dir | sub/dir", false)
				return
			}
			b.navigate(strings.Join(args, " "))
		}},

	{Name: "mkdir", Args: "NAME", Section: "Edit & transfer", What: "New folder under the current one",
		run: func(b *Browser, args []string) {
			if len(args) < 1 {
				b.flash("usage: mkdir NAME", false)
				return
			}
			b.mkdirAt(strings.Join(args, " "))
		}},
	{Name: "rm", Section: "Edit & transfer", What: "Delete the marked rows (the Delete Window counts first)", run: func(b *Browser, _ []string) {
		b.confirmDelete()
	}},

	{Name: "xfers", Section: "View", What: "Toggle the transfers panel", run: func(b *Browser, _ []string) { b.toggleXfers() }},
	{Name: "clear-xfers", Section: "View", What: "Drop the finished transfers", run: func(b *Browser, _ []string) { b.clearXfers() }},
	{Name: "tasks", Section: "View", What: "Toggle the tasks panel", run: func(b *Browser, _ []string) { b.toggleTasks() }},
	{Name: "clear-tasks", Section: "View", What: "Drop the finished tasks", run: func(b *Browser, _ []string) { b.clearTasks() }},
	{Name: "log", Section: "View", What: "Toggle the event log drawer", run: func(b *Browser, _ []string) { b.logOn = !b.logOn }},
	{Name: "clear-log", Section: "View", What: "Empty the event log ring", run: func(b *Browser, _ []string) {
		b.logs = nil
		b.flash("event log cleared", true)
	}},
	{Name: "refresh", Aliases: []string{"r"}, Section: "View", What: "Re-list the seat (the fold and the selection stay)",
		run: func(b *Browser, _ []string) { b.reload() }},
	{Name: "repaint", Section: "View", What: "Repaint the whole frame (a torn or stale screen)", run: func(b *Browser, _ []string) {
		b.app.Repaint()
	}},
	{Name: "mouse", Section: "View", What: "How the mouse switch is set", run: func(b *Browser, _ []string) {
		// S3B_TUI_MOUSE=0 is the boot-time switch; the runtime toggle is
		// the honest report until it lands.
		b.flash("mouse tracking is a boot-time setting (S3B_TUI_MOUSE=0)", false)
	}},

	{Name: "sources", Args: "[NAME]", Section: "Sources", What: "Focus the source rail; with a name, seat that source",
		run: func(b *Browser, args []string) {
			b.pane, b.panel = true, panelNone
			if len(args) > 0 {
				name := strings.Join(args, " ")
				if i := b.sourceIndexFold(name); i >= 0 {
					b.dial(i)
					return
				}
				b.flash("unknown source: "+name, false)
			}
		}},
	{Name: "source-new", Aliases: []string{"add-source"}, Section: "Sources", What: "Add a data source (the source editor)",
		run: func(b *Browser, _ []string) { b.addSource() }},
	{Name: "source-edit", Section: "Sources", What: "Edit the seated source", run: func(b *Browser, _ []string) { b.editSeated() }},
	{Name: "source-remove", Section: "Sources", What: "Remove the highlighted or seated source", run: func(b *Browser, _ []string) {
		b.promptRemoveSource()
	}},
	{Name: "source-test", Section: "Sources", What: "Test the seated source's connection", run: func(b *Browser, _ []string) {
		if b.seated() {
			b.testSource(b.sel)
		}
	}},
	{Name: "source-reconnect", Section: "Sources", What: "Reconnect the seated source", run: func(b *Browser, _ []string) {
		if b.seated() {
			b.reconnect(b.sel)
		}
	}},
	{Name: "bucket-new", Section: "Sources", What: "New bucket on the seated S3 connection", run: func(b *Browser, _ []string) {
		b.promptNewBucket(b.sourceName())
	}},
	{Name: "copy-url", Section: "Sources", What: "Copy the marked rows' addresses (the clipboard seam)", run: func(b *Browser, _ []string) {
		b.copyUrls()
	}},
	{Name: "import-legacy", Section: "Sources", What: "Seat the CLI-era profiles.json sources (session-only)",
		run: func(b *Browser, _ []string) { b.importLegacy() }},

	{Name: "profile-new", Section: "Profile file", What: "New profile file", run: func(b *Browser, _ []string) { b.promptProfileNew() }},
	{Name: "profile-open", Section: "Profile file", What: "Open a profile file", run: func(b *Browser, _ []string) { b.promptProfileOpen() }},
	{Name: "profile-save", Aliases: []string{"save"}, Section: "Profile file", What: "Save the profile file (Save As when never saved)",
		run: func(b *Browser, _ []string) { b.saveProfile() }},
	{Name: "profile-save-as", Aliases: []string{"save-as"}, Section: "Profile file", What: "Save the profile file under a new name and password",
		run: func(b *Browser, _ []string) { b.promptProfileSaveAs() }},
	{Name: "profile-close", Section: "Profile file", What: "Close the profile file", run: func(b *Browser, _ []string) { b.closeProfile() }},

	{Name: "settings", Section: "Session", What: "Settings", run: func(b *Browser, _ []string) { b.promptSettings() }},
	{Name: "about", Section: "Session", What: "About s3b (the About / License window)", run: func(b *Browser, _ []string) { b.promptAbout(0) }},
	{Name: "license", Section: "Session", What: "The license page", run: func(b *Browser, _ []string) { b.promptAbout(1) }},
	{Name: "clear", Aliases: []string{"clear-all"}, Section: "Session", What: "Clear All: reset the workspace (asks first)",
		run: func(b *Browser, _ []string) { b.promptClearAll() }},
	{Name: "help", Section: "Session", What: "The help sheet (this page's sibling lists every key)"},
	{Name: "q", Aliases: []string{"quit", "exit"}, Section: "Session", What: "Quit (the exit guard asks first when work is in flight)",
		run: func(b *Browser, _ []string) { b.requestQuit() }},
}

func init() {
	// The help command opens the sheet that renders this table: its verb
	// is seated here so the table's initializer never depends on the
	// sheet that reads it (Go refuses the initialization cycle).
	for i := range commands {
		if commands[i].Name == "help" {
			commands[i].run = func(b *Browser, _ []string) { b.showHelp(1) }
		}
	}
}

// commandSections is the Commands page's reading order.
var commandSections = []string{"Navigate", "Edit & transfer", "View", "Sources", "Profile file", "Session"}

// lookupCommand answers the line the bar answers under the name (nil
// when the name is unknown).
func lookupCommand(name string) *command {
	for i := range commands {
		if commands[i].Name == name {
			return &commands[i]
		}
		for _, a := range commands[i].Aliases {
			if a == name {
				return &commands[i]
			}
		}
	}
	return nil
}

// sourceIndexFold answers the rail row of the source whose name matches
// without regard to case, -1 when the workspace has no such source.
func (b *Browser) sourceIndexFold(name string) int {
	for i := range b.sources {
		if strings.EqualFold(b.sources[i].Name, name) {
			return i
		}
	}
	return -1
}

// runCommand is the command bar's Enter: the first word names the line,
// the rest is its argument.
func (b *Browser) runCommand(line string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return
	}
	if c := lookupCommand(fields[0]); c != nil {
		c.run(b, fields[1:])
		return
	}
	b.flash("unknown command: "+fields[0]+" "+glDash+" try :help", false)
}
