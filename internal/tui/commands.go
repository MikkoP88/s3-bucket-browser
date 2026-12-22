package tui

import (
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// ── the command bar ─────────────────────────────────────────────────────────
//
// ':' opens the command bar; every command the bar answers is one line
// of the table below. The help sheet's Commands page renders the table
// and keymap_test.go drives every name and alias through runCommand, so
// a command the bar answers is a line here and a line here is a command
// that works. A name the table does not know is refused aloud with the
// way out (:help). Arguments are the rest of the line, joined with one
// space — a path with spaces in it is what the user typed. The names are
// the user's grammar and stay as written; Section and What are
// translation keys rendered through what() and sectionName().

// command is one line of the bar's grammar.
type command struct {
	Name    string   // the primary name, as the sheet lists it
	Aliases []string // the other names the bar answers
	Args    string   // the argument grammar as the sheet draws it ("" when none)
	Section string   // the sheet's group: a tui.section.* key
	What    string   // what the command does: the tui.cmd.<name>.what key
	run     func(b *Browser, args []string)
}

// what is the command's description in the seated language.
func (c *command) what() string { return i18n.T(c.What) }

// commands is the bar's grammar in the sheet's reading order.
var commands = []command{
	{Name: "cd", Args: "s3://bucket/prefix | NAME://dir | sub/dir", Section: "tui.section.navigate",
		What: "tui.cmd.cd.what",
		run: func(b *Browser, args []string) {
			if len(args) < 1 {
				b.flash(i18n.T("tui.cmd.usage.cd"), false)
				return
			}
			b.navigate(strings.Join(args, " "))
		}},

	{Name: "mkdir", Args: "NAME", Section: "tui.section.edit", What: "tui.cmd.mkdir.what",
		run: func(b *Browser, args []string) {
			if len(args) < 1 {
				b.flash(i18n.T("tui.cmd.usage.mkdir"), false)
				return
			}
			b.mkdirAt(strings.Join(args, " "))
		}},
	{Name: "rm", Section: "tui.section.edit", What: "tui.cmd.rm.what", run: func(b *Browser, _ []string) {
		b.confirmDelete("")
	}},

	{Name: "xfers", Section: "tui.section.view", What: "tui.cmd.xfers.what", run: func(b *Browser, _ []string) { b.toggleXfers() }},
	{Name: "clear-xfers", Section: "tui.section.view", What: "tui.cmd.clear-xfers.what", run: func(b *Browser, _ []string) { b.clearXfers() }},
	{Name: "tasks", Section: "tui.section.view", What: "tui.cmd.tasks.what", run: func(b *Browser, _ []string) { b.toggleTasks() }},
	{Name: "clear-tasks", Section: "tui.section.view", What: "tui.cmd.clear-tasks.what", run: func(b *Browser, _ []string) { b.clearTasks() }},
	{Name: "log", Section: "tui.section.view", What: "tui.cmd.log.what", run: func(b *Browser, _ []string) { b.logOn = !b.logOn }},
	{Name: "clear-log", Section: "tui.section.view", What: "tui.cmd.clear-log.what", run: func(b *Browser, _ []string) {
		b.logs = nil
		b.flash(i18n.T("tui.cmd.logCleared"), true)
	}},
	{Name: "refresh", Aliases: []string{"r"}, Section: "tui.section.view", What: "tui.cmd.refresh.what",
		run: func(b *Browser, _ []string) { b.reload() }},
	{Name: "repaint", Section: "tui.section.view", What: "tui.cmd.repaint.what", run: func(b *Browser, _ []string) {
		b.app.Repaint()
	}},
	{Name: "mouse", Section: "tui.section.view", What: "tui.cmd.mouse.what", run: func(b *Browser, _ []string) {
		// S3B_TUI_MOUSE=0 is the boot-time switch; the runtime toggle is
		// the honest report until it lands.
		b.flash(i18n.T("tui.cmd.mouseBootTime"), false)
	}},

	{Name: "sources", Args: "[NAME]", Section: "tui.section.sources", What: "tui.cmd.sources.what",
		run: func(b *Browser, args []string) {
			b.pane, b.panel = true, panelNone
			if len(args) > 0 {
				name := strings.Join(args, " ")
				if i := b.sourceIndexFold(name); i >= 0 {
					b.dial(i)
					return
				}
				b.flash(i18n.T("tui.cmd.unknownSource", "name", name), false)
			}
		}},
	{Name: "source-new", Aliases: []string{"add-source"}, Section: "tui.section.sources", What: "tui.cmd.source-new.what",
		run: func(b *Browser, _ []string) { b.addSource() }},
	{Name: "source-edit", Section: "tui.section.sources", What: "tui.cmd.source-edit.what", run: func(b *Browser, _ []string) { b.editSeated() }},
	{Name: "source-remove", Section: "tui.section.sources", What: "tui.cmd.source-remove.what", run: func(b *Browser, _ []string) {
		b.promptRemoveSource()
	}},
	{Name: "source-test", Section: "tui.section.sources", What: "tui.cmd.source-test.what", run: func(b *Browser, _ []string) {
		if b.seated() {
			b.testSource(b.sel)
		}
	}},
	{Name: "source-reconnect", Section: "tui.section.sources", What: "tui.cmd.source-reconnect.what", run: func(b *Browser, _ []string) {
		if b.seated() {
			b.reconnect(b.sel)
		}
	}},
	{Name: "bucket-new", Section: "tui.section.sources", What: "tui.cmd.bucket-new.what", run: func(b *Browser, _ []string) {
		b.promptNewBucket(b.sourceName())
	}},
	{Name: "copy-url", Section: "tui.section.sources", What: "tui.cmd.copy-url.what", run: func(b *Browser, _ []string) {
		b.copyUrls()
	}},
	{Name: "import-legacy", Section: "tui.section.sources", What: "tui.cmd.import-legacy.what",
		run: func(b *Browser, _ []string) { b.importLegacy() }},

	{Name: "profile-new", Section: "tui.section.profile", What: "tui.cmd.profile-new.what", run: func(b *Browser, _ []string) { b.promptProfileNew() }},
	{Name: "profile-open", Section: "tui.section.profile", What: "tui.cmd.profile-open.what", run: func(b *Browser, _ []string) { b.promptProfileOpen() }},
	{Name: "profile-save", Aliases: []string{"save"}, Section: "tui.section.profile", What: "tui.cmd.profile-save.what",
		run: func(b *Browser, _ []string) { b.saveProfile() }},
	{Name: "profile-save-as", Aliases: []string{"save-as"}, Section: "tui.section.profile", What: "tui.cmd.profile-save-as.what",
		run: func(b *Browser, _ []string) { b.promptProfileSaveAs() }},
	{Name: "profile-close", Section: "tui.section.profile", What: "tui.cmd.profile-close.what", run: func(b *Browser, _ []string) { b.closeProfile() }},

	{Name: "settings", Section: "tui.section.session", What: "tui.cmd.settings.what", run: func(b *Browser, _ []string) { b.promptSettings() }},
	{Name: "about", Section: "tui.section.session", What: "tui.cmd.about.what", run: func(b *Browser, _ []string) { b.promptAbout(0) }},
	{Name: "license", Section: "tui.section.session", What: "tui.cmd.license.what", run: func(b *Browser, _ []string) { b.promptAbout(1) }},
	{Name: "clear", Aliases: []string{"clear-all"}, Section: "tui.section.session", What: "tui.cmd.clear.what",
		run: func(b *Browser, _ []string) { b.promptClearAll() }},
	{Name: "help", Section: "tui.section.session", What: "tui.cmd.help.what"},
	{Name: "q", Aliases: []string{"quit", "exit"}, Section: "tui.section.session", What: "tui.cmd.q.what",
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

// commandSections is the Commands page's reading order (tui.section.*
// keys).
var commandSections = []string{"tui.section.navigate", "tui.section.edit", "tui.section.view",
	"tui.section.sources", "tui.section.profile", "tui.section.session"}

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
	b.flash(i18n.T("tui.cmd.unknown", "name", fields[0]), false)
}
