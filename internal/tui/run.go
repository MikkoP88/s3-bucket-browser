package tui

import (
	"context"
	"time"

	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/api"
)

// Run boots the terminal face end to end on the one service the desktop
// face binds (pkg/api): the toolkit, the service with its headless seams
// seated, the browser, and the teardown order — Startup before the first
// frame, Shutdown after the loop returns, whatever ended it (quit,
// signal, error). Every law the GUI gets from the service (conflict
// policy, delete ladders, read-only and versioning guards, the exit
// guard) is therefore the TUI's law too: one implementation, two faces.
// The entry points map a *SignalExit to the shell's 128+signo code
// (ExitCode).
func Run(version string) error {
	app, err := NewApp()
	if err != nil {
		return err
	}
	svc, b := Boot(app, version)
	runErr := app.Run()
	Teardown(svc, b)
	return runErr
}

// Boot seats the service behind an already-open app: the headless seams
// first (so no service method can reach a desktop shell that is not
// there), then Startup, then the browser bound to both. Tests drive the
// same wiring on a pipe-backed app through boot's seed hook.
func Boot(app *App, version string) (*api.App, *Browser) {
	return boot(app, version, nil)
}

// boot is Boot with a hook between Startup and the browser: the tests
// seat their sources there, on the production wiring.
func boot(app *App, version string, seed func(svc *api.App)) (*api.App, *Browser) {
	svc := api.New(version)
	installSeams(app)
	svc.Startup(context.Background())
	if seed != nil {
		seed(svc)
	}
	prefs := svc.GetTUISettings()
	// the stored language and glyph set are seated before the first
	// compose: the rail's rows and the titles bake their words in
	i18n.SetLang(i18n.Resolve(prefs.Lang))
	if ascii, forced := prefs.GlyphsMode(); forced {
		setGlyphSet(ascii) // a pinned glyph set outranks the locale's
	}
	b := NewBrowser(app, svc, version)
	b.prefs = prefs
	app.SetRoot(b)
	api.SetClipboardTextSink(b.clipboardText)
	if st := svc.GetLicenseState(); st.Required {
		b.pushLicenseGate(st) // a fresh install boots behind the desktop's gate
	}
	return svc, b
}

// Teardown is Run's exit order: the seams come down before anything else
// so no event, clipboard write or editor launch can reach a loop that is
// gone; the browser drops its listing; the service cancels its jobs,
// tasks, searches and streams, scrubs a pre-signed URL and closes the
// engines — bounded, never holding the terminal hostage.
func Teardown(svc *api.App, b *Browser) {
	api.SetEventSink(nil)
	api.SetClipboardTextSink(nil)
	api.SetEditorLauncher(nil)
	api.SetPickers(nil, nil)
	api.SetProfileDialogs(nil, nil)
	b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()
	svc.Shutdown(ctx)
}

// shutdownBudget bounds the service teardown at exit. Shutdown today
// only cancels and closes; the budget is the contract that it stays
// bounded if an engine's close ever learns to wait.
const shutdownBudget = 15 * time.Second

// errDesktopOnly answers the native file dialogs the service offers the
// desktop face: a terminal has no file chooser, the face prompts for a
// path instead — never a silent nil, never a shell that is not there.
var errDesktopOnly = faceRefusal("tui.err.desktopOnly")

// installSeams seats every desktop-shell road the service knows:
// the event bus (one mailbox, drained on the loop), the editor launcher
// (the terminal handoff), and honest refusals for the native pickers.
// Must run before Startup; the desktop app never sets them.
func installSeams(app *App) {
	api.SetEventSink(func(event string, data ...any) {
		app.PushEngine(EngineEvent{Name: event, Data: data})
	})
	api.SetEditorLauncher(func(path string, chooseApp bool) error {
		return launchEditor(app, path, chooseApp)
	})
	refuse := func() ([]string, error) { return nil, errDesktopOnly }
	api.SetPickers(refuse, func(string) (string, error) { return "", errDesktopOnly })
	api.SetProfileDialogs(
		func() (string, error) { return "", errDesktopOnly },
		func(string) (string, error) { return "", errDesktopOnly },
	)
}
