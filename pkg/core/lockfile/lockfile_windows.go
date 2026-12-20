//go:build windows

package lockfile

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// TryLock takes the exclusive lock on name's lock file without waiting.
// The returned release drops the lock; it is safe to call once, and the
// kernel drops the lock by itself if the process dies first.
//
// Removing the lock file on release is best-effort and deliberately last:
// another waiter may re-lock the file between our CloseHandle and the
// remove, in which case the remove fails and one zero-byte file stays
// behind — inert, reused by the next TryLock.
func TryLock(name string) (release func(), err error) {
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, fmt.Errorf("lock path %s: %w", name, err)
	}
	h, err := openLockFile(path)
	if err != nil {
		// A sharing violation (another handle without share-delete is
		// open) or a locked range both mean "someone else holds it right
		// now"; LockFileEx below decides the honest verdict for the
		// normal path.
		return nil, fmt.Errorf("opening lock file %s: %w", name, err)
	}
	var ov windows.Overlapped
	err = windows.LockFileEx(
		h,
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1, 0, // one byte at offset 0 — the lock's size is nominal
		&ov,
	)
	if err != nil {
		windows.CloseHandle(h)
		if err == windows.ERROR_LOCK_VIOLATION {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("locking %s: %w", name, err)
	}
	return func() {
		var un windows.Overlapped
		_ = windows.UnlockFileEx(h, 0, 1, 0, &un)
		windows.CloseHandle(h)
		_ = os.Remove(name)
	}, nil
}

// releaseInFlight reports an open error that is contention, not a broken
// lock: a release closes its handle and then removes the lock file, and a
// taker opening in that instant meets either the remover's own handle (a
// sharing violation — a taker does not share delete) or a file already
// delete-pending (access denied until its last handle closes). Both clear
// within that release; the suite's own bounded-wait rig met both shapes.
func releaseInFlight(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// openInFlightBound is how long a taker rides out a release in flight
// before answering the open error honestly: the states clear within the
// release (microseconds), so a real permission problem — which outlives
// any bound — surfaces under its own name after a short wait.
const openInFlightBound = 100 * time.Millisecond

// openLockFile opens (or creates) the lock file, riding out a release in
// flight. "Without waiting" in TryLock's contract is about a HELD lock;
// an open refused because another holder's release is mid-flight is not
// a verdict about the lock at all, and failing it dropped log lines a
// sibling window meant to write.
func openLockFile(path *uint16) (windows.Handle, error) {
	deadline := time.Now().Add(openInFlightBound)
	for {
		h, err := windows.CreateFile(
			path,
			windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			nil,
			windows.OPEN_ALWAYS,
			windows.FILE_ATTRIBUTE_NORMAL,
			0,
		)
		if err == nil || !releaseInFlight(err) || !time.Now().Before(deadline) {
			return h, err
		}
		time.Sleep(time.Millisecond)
	}
}
