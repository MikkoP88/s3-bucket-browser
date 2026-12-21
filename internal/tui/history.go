package tui

import (
	"github.com/MikkoP88/s3-bucket-browser/internal/tui/i18n"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// ── the navigation history ─────────────────────────────────────────────────
//
// The desktop face's Alt+Left / Alt+Right (nav.back / nav.forwardGo) in
// the terminal's grammar: every location the user lands on is recorded —
// source NAME, bucket and prefix — and Back / Forward walk the recorded
// seats (the Explorer law: a new location after going back truncates the
// forward stack; a refresh and a re-dial of the same location record
// nothing). The ends answer aloud (a dead key is not this face's law);
// a source that left the workspace, or no longer offers the recorded
// location, drops out of the walk instead of seating a wrong view.
// Recorded on the loop goroutine only.

// histMax bounds the history: the oldest location leaves first.
const histMax = 200

// seat answers the current location as a history entry.
func (b *Browser) seat() histEntry {
	name := ""
	if b.sel >= 0 && b.sel < len(b.sources) {
		name = b.sources[b.sel].Name
	}
	return histEntry{src: name, bucket: b.bucket, prefix: b.prefix}
}

// pushHist records the location after a navigation (navReload). The same
// location again is a no-op that keeps the forward stack (a refresh, a
// re-dial of the seated row's root); a new location truncates the forward
// stack and the bound drops the oldest.
func (b *Browser) pushHist() {
	e := b.seat()
	if e.src == "" {
		return // no location to record (an empty rail)
	}
	if b.histAt >= 0 && b.hist[b.histAt] == e {
		return
	}
	b.hist = append(b.hist[:b.histAt+1], e)
	b.histAt++
	if len(b.hist) > histMax {
		b.hist = b.hist[1:]
		b.histAt--
	}
}

// sourceIndex answers the rail row of the source with the name, -1 when
// the workspace no longer has it.
func (b *Browser) sourceIndex(name string) int {
	for i := range b.sources {
		if b.sources[i].Name == name {
			return i
		}
	}
	return -1
}

// entryStale reports whether the source no longer offers the recorded
// location: a source edited from account-wide to bucket-scoped, or from
// S3 to another engine, leaves its old seats pointing at a view the
// source cannot list.
func entryStale(src profile.Source, e histEntry) bool {
	if src.Type == profile.TypeS3 {
		return src.Bucket != "" && e.bucket != src.Bucket
	}
	return e.bucket != ""
}

// pruneHist drops every seat whose source left the workspace (the
// sources refresh calls it; the walk drops what it meets too).
func (b *Browser) pruneHist() {
	kept := make([]histEntry, 0, len(b.hist))
	for _, e := range b.hist {
		if b.sourceIndex(e.src) >= 0 {
			kept = append(kept, e)
		}
	}
	dropped := 0
	for i := range b.hist {
		if i <= b.histAt && b.sourceIndex(b.hist[i].src) < 0 {
			dropped++
		}
	}
	b.hist = kept
	b.histAt -= dropped
	if len(b.hist) == 0 {
		b.histAt = -1
	} else {
		b.histAt = min(max(b.histAt, 0), len(b.hist)-1)
	}
}

// goHist walks the history (d = -1 back, +1 forward): the recorded
// location is re-seated through the same road a dial takes and listed
// from its top, without recording.
func (b *Browser) goHist(d int) {
	for {
		at := b.histAt + d
		if at < 0 {
			b.flash(i18n.T("tui.hist.first"), false)
			return
		}
		if at >= len(b.hist) {
			b.flash(i18n.T("tui.hist.last"), false)
			return
		}
		e := b.hist[at]
		si := b.sourceIndex(e.src)
		if si < 0 || entryStale(b.sources[si], e) {
			// The source left the workspace or no longer offers the
			// location: the seat goes, and the walk goes on.
			b.hist = append(b.hist[:at], b.hist[at+1:]...)
			if at <= b.histAt {
				b.histAt--
			}
			continue
		}
		if si != b.sel || !b.dialed {
			if !b.seatSource(si) {
				return // the service refused the view source: the failure is on the frame
			}
		}
		b.histAt = at
		b.bucket, b.prefix = e.bucket, e.prefix
		b.viewReload()
		return
	}
}

// resetHist empties the history (Clear All: the fresh seat records itself).
func (b *Browser) resetHist() {
	b.hist, b.histAt = nil, -1
}
