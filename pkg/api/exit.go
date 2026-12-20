package api

import (
	"fmt"
	"path"
	"time"
)

// EventExitConfirm asks the frontend to confirm an exit that would lose
// work (running transfers, running tasks, unsaved profile changes). Payload: {reason}.
const EventExitConfirm = "exit:confirm"

// exitBusyReason returns why the app should not exit right now, or "" for
// a clean exit: any running transfer job, any running registry task, an
// edited file whose changes were not uploaded yet, a dirty open profile
// file, unsaved session sources (the same states the profile bar
// badges), or any share whose pre-signed URL is still working.
func (a *App) exitBusyReason() string {
	running := 0
	var first JobInfo
	for _, j := range a.jobs.snapshot() {
		if j.Status == JobRunning {
			running++
			if running == 1 {
				first = j
			}
		}
	}
	if running > 0 {
		return fmt.Sprintf("%d transfer job(s) still running (e.g. %s: %d/%d file(s))",
			running, first.Op, first.DoneFiles, first.TotalFiles)
	}

	// Registry tasks are the everything-else work: deep searches, bulk
	// deletes, version purges, bucket emptying, class conversions, copies.
	// 'list' rows are transient navigation (dropped on finish) and block
	// nothing — quitting mid-listing loses no work.
	running = 0
	var firstTask TaskInfo
	for _, tk := range a.tasks.snapshot() {
		if tk.Kind == "list" || (tk.Status != TaskRunning && tk.Status != TaskQueued) {
			continue
		}
		running++
		if running == 1 {
			firstTask = tk
		}
	}
	if running > 0 {
		return fmt.Sprintf("%d task(s) still running (e.g. %s: %s)", running, firstTask.Kind, firstTask.Label)
	}

	// Dirty editor sessions: the watcher pushes a save only after it
	// stays stable for two polls (~2.4s) plus the upload itself, and the
	// launch-time workspace wipe discards whatever was never pushed —
	// quitting inside that window would silently lose the edit, so it
	// gets the same confirm every other unsaved change gets.
	dirty, firstKey := 0, ""
	for _, e := range a.EditingFiles() {
		if e.Dirty {
			dirty++
			if dirty == 1 {
				firstKey = e.Key
			}
		}
	}
	if dirty > 0 {
		return fmt.Sprintf("%d edited file(s) not yet uploaded (e.g. %s)",
			dirty, path.Base(firstKey))
	}

	st := a.GetProfileFileState()
	if st.Open && st.Dirty {
		return fmt.Sprintf("the profile file %q has unsaved changes", st.Name)
	}
	if !st.Open && st.SourceCount > 0 {
		return fmt.Sprintf("%d session source(s) are unsaved", st.SourceCount)
	}

	// Active pre-signed shares: not lost work, but outstanding exposure —
	// the URLs keep serving whoever holds them until they expire, and
	// closing the app closes the Shares window that tracks them, so the
	// exit names them the same way it names unsaved sources. Expired
	// shares are dead and never count.
	n, firstKey := 0, ""
	now := time.Now()
	a.shareMu.Lock()
	for _, e := range a.shares {
		if now.Before(e.expires) {
			n++
			if n == 1 {
				firstKey = e.info.Bucket + "/" + e.info.Key
			}
		}
	}
	a.shareMu.Unlock()
	if n > 0 {
		return fmt.Sprintf("%d active share(s) still working (e.g. %s)", n, firstKey)
	}
	return ""
}

// ExitBusyReason is the exit ladder's public read for faces that own
// their own quit (the terminal face): the reason an exit right now would
// lose work, or "" for a clean exit. ExitApp and ShouldClose ask the same
// question, so every face names the same reason for the same state.
func (a *App) ExitBusyReason() string { return a.exitBusyReason() }

// ExitApp quits the application (menu bar "Exit"). Guarded: while work is
// in progress the first call only asks — the exit:confirm event carries
// the reason and the frontend shows the confirmation dialog; ConfirmExit
// force-quits past it.
func (a *App) ExitApp() {
	if reason := a.exitBusyReason(); reason != "" && !a.exitOK.Load() {
		a.emit(EventExitConfirm, map[string]string{"reason": reason})
		return
	}
	a.exitOK.Store(true)
	if a.ctx != nil && shell != nil {
		shell.Quit()
	}
}

// ConfirmExit quits despite the busy reason — the confirmation dialog's
// "Exit anyway".
func (a *App) ConfirmExit() {
	a.exitOK.Store(true)
	if a.ctx != nil && shell != nil {
		shell.Quit()
	}
}

// ShouldClose gates the main window's close (the X button): a busy app
// vetoes the close and asks through the frontend instead (exit:confirm);
// a confirmed or clean close proceeds. Returns true = prevent the close.
func (a *App) ShouldClose() bool {
	if a.exitOK.Load() {
		return false // confirmed exit in flight — let the window close
	}
	reason := a.exitBusyReason()
	if reason == "" {
		return false
	}
	a.emit(EventExitConfirm, map[string]string{"reason": reason})
	return true // prevent: ask first
}
