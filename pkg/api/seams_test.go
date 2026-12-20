package api

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// The terminal face's two seams into the service: the editor launcher
// (the face runs $EDITOR with the terminal handed over) and the public
// read of the exit ladder. Both must answer exactly what the desktop
// path answers for the same state — one service, two faces.

// launcherProbe records what the launcher was asked to open.
type launcherProbe struct {
	calls []string
	apps  []bool
	err   error
}

func (p *launcherProbe) launch(path string, chooseApp bool) error {
	p.calls = append(p.calls, path)
	p.apps = append(p.apps, chooseApp)
	return p.err
}

func TestEditorLauncherReceivesTheStagedFile(t *testing.T) {
	probe := &launcherProbe{}
	SetEditorLauncher(probe.launch)
	t.Cleanup(func() { SetEditorLauncher(nil) })
	a := newTestApp(t)
	a.Startup(context.Background())
	f := newFakeS3("docs")
	f.Seed("docs", "notes.md", "draft")
	if err := a.SaveSource(fakeS3Source("face", f.Serve(t))); err != nil {
		t.Fatal(err)
	}
	info, err := a.EditObject("docs", "notes.md", false)
	if err != nil {
		t.Fatalf("EditObject with a launcher: %v", err)
	}
	if len(probe.calls) != 1 || probe.calls[0] != info.Local || probe.apps[0] {
		t.Fatalf("launcher calls = %v apps = %v, want the staged path %q once with chooseApp=false", probe.calls, probe.apps, info.Local)
	}
	if data, err := os.ReadFile(info.Local); err != nil || string(data) != "draft" {
		t.Fatalf("the staged file must hold the pulled bytes before the launcher runs: %q %v", data, err)
	}

	// chooseApp rides through to the launcher unchanged — the face decides
	// what an application chooser means on its own surface.
	if _, err := a.EditObject("docs", "notes.md", true); err != nil {
		t.Fatalf("EditObject(chooseApp): %v", err)
	}
	if len(probe.apps) != 2 || !probe.apps[1] {
		t.Fatalf("second launch chooseApp = %v, want true", probe.apps)
	}
}

func TestEditorLauncherFailureIsTheCouldNotOpenError(t *testing.T) {
	probe := &launcherProbe{err: errors.New("$EDITOR exited 127: command not found")}
	SetEditorLauncher(probe.launch)
	t.Cleanup(func() { SetEditorLauncher(nil) })
	a := newTestApp(t)
	a.Startup(context.Background())
	f := newFakeS3("docs")
	f.Seed("docs", "notes.md", "x")
	if err := a.SaveSource(fakeS3Source("face", f.Serve(t))); err != nil {
		t.Fatal(err)
	}
	info, err := a.EditObject("docs", "notes.md", false)
	if err == nil || !strings.Contains(err.Error(), "could not open editor") || !strings.Contains(err.Error(), "exited 127") {
		t.Fatalf("launcher failure must surface as the could-not-open-editor error carrying the cause, got %v", err)
	}
	// The session survives the failed launch exactly as on the desktop:
	// it stays registered (a second Edit re-focuses it, never re-pulls),
	// and with no save seen yet it is not dirty work — the ladder is clean.
	files := a.EditingFiles()
	if len(files) != 1 || files[0].Key != "notes.md" || files[0].Local != info.Local {
		t.Fatalf("a failed launch must leave the session registered, files = %+v info.Local = %q", files, info.Local)
	}
	// ...and with no save seen yet it is not lost work: the ladder here
	// names only the unsaved session source, never an "edited file" leg.
	if reason := a.ExitBusyReason(); reason == "" || strings.Contains(reason, "edited file") {
		t.Fatalf("a staged-but-unsaved session must not ride the dirty-editor leg, reason = %q", reason)
	}
}

func TestEditorLauncherNilRestoresTheOSSeam(t *testing.T) {
	SetEditorLauncher(nil)
	if editorLauncher != nil {
		t.Fatal("SetEditorLauncher(nil) must restore the OS editor path")
	}
}

// The public read answers the ladder verbatim: the same string for the
// same state, and "" exactly when the internal ladder is clean.
func TestExitBusyReasonIsTheLadder(t *testing.T) {
	a := newTestApp(t)
	if got := a.ExitBusyReason(); got != "" || got != a.exitBusyReason() {
		t.Fatalf("clean app: public = %q", got)
	}
	h := a.tasks.add("purge", "purging s3://b (noncurrent versions)")
	if got, inner := a.ExitBusyReason(), a.exitBusyReason(); got == "" || got != inner {
		t.Fatalf("running task: public = %q inner = %q", got, inner)
	}
	h.finish(nil, false)
	if got := a.ExitBusyReason(); got != "" {
		t.Fatalf("after the task finished: public = %q, want empty", got)
	}
}
