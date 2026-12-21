package tui

// ── Clear All ──────────────────────────────────────────────────────────────

// promptClearAll is the desktop's Clear All… (main.js
// clearAllSessionUi): a danger confirm — reset the workspace to a
// freshly opened state; running transfers keep running; saved settings
// and sources are kept — and on Clear the face returns to the state a
// fresh boot has: every modal, panel and drawer closes, the clipboard,
// the marks, the filter (all three seats) and the toast go, the sources
// are re-read and the first one is seated exactly as boot seats it.
// Nothing on disk changes; the transfers panel keeps its live rows (the
// work keeps running) and the event log keeps its ring (it is the
// record of what happened, not workspace state).
func (b *Browser) promptClearAll() {
	b.promptConfirm("Clear All",
		"Reset the workspace to a freshly opened state?\nRunning transfers keep running; saved settings and sources are kept.",
		true, "Clear", b.clearWorkspace)
}

// clearWorkspace is Clear All's verb.
func (b *Browser) clearWorkspace() {
	for b.app.TopModal() != nil {
		b.app.PopModal()
	}
	// An in-flight listing is retired like a fresh boot would never have
	// started it: silently (no "canceled" toast over the cleared state).
	b.cancelList()
	b.listSeq++
	b.pending, b.loading = nil, false
	b.pane, b.panel = false, panelNone
	b.xferOn, b.taskOn, b.logOn = false, false, false
	b.cmdOpen, b.filtering = false, false
	b.filterIn.SetValue("")
	b.setFilter("")
	b.grid.Marks = map[int]bool{}
	b.grid.Sel, b.grid.Off = -1, 0
	b.xferSel, b.taskSel, b.xferOff, b.taskOff = -1, -1, 0, 0
	b.clip, b.clipDir = nil, ""
	b.clipMu.Lock()
	b.clipText = ""
	b.clipMu.Unlock()
	b.toast, b.toastRaw = "", ""
	b.reloadWanted = false
	b.resetHist() // a freshly opened face has no places it came from
	b.refreshSources()
	if len(b.sources) > 0 {
		b.dial(0)
	} else {
		b.reHome()
	}
	b.flash("Workspace cleared", true)
}
