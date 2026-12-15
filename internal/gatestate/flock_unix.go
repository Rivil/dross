//go:build unix

package gatestate

import (
	"errors"

	"golang.org/x/sys/unix"
)

// lockShared takes a blocking shared flock on the open file fd. flock locks
// belong to the open file description, so two opens in one process are two
// holders, and the kernel drops the lock when the last descriptor closes —
// including at exit.
func lockShared(fd uintptr) error {
	for {
		err := unix.Flock(int(fd), unix.LOCK_SH)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// lockExclusive takes a blocking exclusive flock on the open file fd, held
// until the descriptor closes.
func lockExclusive(fd uintptr) error {
	for {
		err := unix.Flock(int(fd), unix.LOCK_EX)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// probeExclusive reports whether a shared holder exists, by trying a
// non-blocking exclusive flock and releasing it at once when it is granted.
func probeExclusive(fd uintptr) (bool, error) {
	for {
		err := unix.Flock(int(fd), unix.LOCK_EX|unix.LOCK_NB)
		switch {
		case err == nil:
			return false, unix.Flock(int(fd), unix.LOCK_UN)
		case errors.Is(err, unix.EWOULDBLOCK):
			return true, nil
		case errors.Is(err, unix.EINTR):
			continue
		default:
			return false, err
		}
	}
}
