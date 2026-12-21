package tui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
)

// The edit handoff. The desktop face opens the staged file with the OS
// editor; the terminal face hands the terminal over to $VISUAL, else
// $EDITOR, else vi — the one external program the face ever runs, and
// only on an explicit edit: the alternate screen and raw mode end, the
// key reader parks, the editor owns the terminal's own stdio, and the
// face re-enters when the editor exits. The service's watcher sees the
// save and pushes exactly as it does for the desktop (editor:saved /
// editor:push-failed arrive on the event bus).

// errChooseAppDesktopOnly answers the "Open with…" variant of Edit: an
// application chooser is a desktop gesture; the terminal face's editor
// is the one the environment names.
var errChooseAppDesktopOnly = faceRefusal("tui.edit.chooserDesktopOnly")

// launchEditor seats as api.SetEditorLauncher: the service calls it on a
// worker goroutine for every edit session (new or refocused), and the
// handoff runs the editor on the loop goroutine with the terminal
// yielded (App.Handoff).
func launchEditor(app *App, path string, chooseApp bool) error {
	if chooseApp {
		return errChooseAppDesktopOnly
	}
	return app.Handoff(func() error { return runEditor(path) })
}

// editorCommand resolves the editor: $VISUAL first (by convention the
// full-screen editor), then $EDITOR, then vi — the editor every unix is
// expected to carry. A value may carry arguments ("code --wait").
func editorCommand() (name string, args []string) {
	for _, v := range []string{os.Getenv("VISUAL"), os.Getenv("EDITOR")} {
		fields := strings.Fields(v)
		if len(fields) > 0 {
			return fields[0], fields[1:]
		}
	}
	return "vi", nil
}

// runEditor runs the editor with the terminal's own stdio and reports a
// missing editor or a failed exit honestly — the face never claims an
// edit happened when the editor did not run.
func runEditor(path string) error {
	name, args := editorCommand()
	exe, err := exec.LookPath(name)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.T("tui.edit.notFound", "name", name), err)
	}
	cmd := exec.Command(exe, append(args, path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
