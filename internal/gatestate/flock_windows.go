//go:build windows

package gatestate

import (
	"errors"

	"golang.org/x/sys/windows"
)

// lockRange is the byte range every marker lock covers: the whole file, as far
// as LockFileEx can name it.
const lockRange = ^uint32(0)

// lockShared takes a blocking shared lock on the open file fd. Windows
// releases a handle's locks when the handle closes, including when the
// process exits.
func lockShared(fd uintptr) error {
	var ol windows.Overlapped
	return windows.LockFileEx(windows.Handle(fd), 0, 0, lockRange, lockRange, &ol)
}

// lockExclusive takes a blocking exclusive lock on the open file fd, held
// until the handle closes.
func lockExclusive(fd uintptr) error {
	var ol windows.Overlapped
	return windows.LockFileEx(windows.Handle(fd), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, lockRange, lockRange, &ol)
}

// probeExclusive reports whether a shared holder exists, by trying a
// non-blocking exclusive lock and releasing it at once when it is granted.
func probeExclusive(fd uintptr) (bool, error) {
	h := windows.Handle(fd)
	var ol windows.Overlapped
	err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, lockRange, lockRange, &ol)
	switch {
	case err == nil:
		var un windows.Overlapped
		return false, windows.UnlockFileEx(h, 0, lockRange, lockRange, &un)
	case errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return true, nil
	default:
		return false, err
	}
}
