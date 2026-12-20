package tui

import (
	"errors"
	"fmt"

	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// The legacy bridge. Until 0.4 the CLI owned profiles.json and seeded
// its sources at boot; the terminal face seats sources through the
// service's session registry (and, from A3 on, its own editor and
// profile file). The old store is read once at boot for the empty-rail
// hint and imported on demand with :import-legacy — never silently:
// the user sees what seats, and the session registry is honest that it
// lasts until the sources are saved to a profile file.

// errNoLegacy answers :import-legacy on a machine without a
// profiles.json or with an empty one.
var errNoLegacy = errors.New("no legacy sources found in profiles.json")

// legacySources reads the CLI-era store read-only (profile.Load honors
// S3B_CONFIG; a missing file is an empty store).
func legacySources() ([]profile.Source, error) {
	store, err := profile.Load()
	if err != nil {
		return nil, err
	}
	return store.SortedSources(), nil
}

// importLegacy seats every profiles.json source in the session
// registry. SaveSource keeps the store's secret law (a masked secret is
// inherited by name, so the keyring entry keeps serving it); the
// import is one verdict — a source that fails to save names itself.
func (b *Browser) importLegacy() {
	var n int
	b.app.Go(func() error {
		srcs, err := legacySources()
		if err != nil {
			return err
		}
		if len(srcs) == 0 {
			return errNoLegacy
		}
		for _, src := range srcs {
			if err := b.svc.SaveSource(src); err != nil {
				return fmt.Errorf("%s: %w", src.Name, err)
			}
		}
		n = len(srcs)
		return nil
	}, func(err error) {
		if errors.Is(err, errNoLegacy) {
			b.flash(string(glCross)+" "+errNoLegacy.Error(), false)
			return
		}
		if err != nil {
			b.fail(err)
			return
		}
		b.legacyN = 0
		b.refreshSources()
		if !b.dialed && len(b.sources) > 0 {
			b.dial(0)
		} else {
			b.reload()
		}
		b.flash(fmt.Sprintf("%s imported %d source(s) %s session only until saved to a profile file", string(glCheck), n, glDash), true)
	})
}
