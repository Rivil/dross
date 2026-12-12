package gatestate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/pathfence"
)

// VerifyDir holds the foreground-verify markers, under Dir: one file per phase
// a `dross verify` in this repo is running for right now.
//
// Liveness is an OS file lock, never the file's existence or a recorded pid. A
// running verify holds a shared lock on its phase's file; the kernel drops it
// when the process exits for any reason — a clean return, a panic, SIGKILL, a
// closed terminal — so a dead run can never leave a marker that still reads
// as running. The file itself stays behind and is reused by the next run: its
// bytes are never read, so an empty or garbled one means nothing.
//
// The lock is shared so two runs for one phase can both hold it, and releasing
// one leaves the other still reported. VerifyHolders probes each file with a
// non-blocking exclusive lock: it fails exactly while some holder remains.
const VerifyDir = "verify"

// ErrBadVerifyPhase refuses a phase id that would name a path outside
// VerifyDir — a separator, a dot segment, a NUL, or nothing at all.
var ErrBadVerifyPhase = errors.New("phase id cannot name a verify marker")

// verifyMarker returns the marker path for phase, refusing an id that is not a
// single plain path segment.
func verifyMarker(root, phase string) (string, error) {
	if err := pathfence.Segment("phase id", phase); err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadVerifyPhase, err)
	}
	// A NUL cannot name a file, and a leading dot would hide the marker among
	// the directory's own dotfiles, which VerifyHolders skips.
	if phase != strings.TrimSpace(phase) || strings.ContainsRune(phase, 0) || strings.HasPrefix(phase, ".") {
		return "", fmt.Errorf("%w: %q", ErrBadVerifyPhase, phase)
	}
	return filepath.Join(root, filepath.FromSlash(Dir), VerifyDir, phase), nil
}

// HoldVerify marks a verify for phase as running in this process until the
// returned release is called or the process dies, whichever comes first.
// Release is safe to call more than once.
func HoldVerify(root, phase string) (release func(), err error) {
	path, err := verifyMarker(root, phase)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(root); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create %s/%s: %w", Dir, VerifyDir, err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open verify marker for %s: %w", phase, err)
	}
	if err := lockShared(f.Fd()); err != nil {
		_ = f.Close() // the lock failed; the close's own error adds nothing to report
		return nil, fmt.Errorf("lock verify marker for %s: %w", phase, err)
	}
	var done bool
	return func() {
		if done {
			return
		}
		done = true
		// Closing the descriptor drops the lock; the file stays for the next run.
		_ = f.Close() // nothing to recover: a failed close still releases the lock with the process
	}, nil
}

// VerifyHolders lists, sorted, every phase whose verify marker some live
// process still holds. A repo with no marker directory has no holders, and the
// call creates nothing.
func VerifyHolders(root string) ([]string, error) {
	dir := filepath.Join(root, filepath.FromSlash(Dir), VerifyDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s/%s: %w", Dir, VerifyDir, err)
	}
	var held []string
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(name, ".") {
			continue
		}
		busy, err := markerHeld(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("probe verify marker %s: %w", name, err)
		}
		if busy {
			held = append(held, name)
		}
	}
	sort.Strings(held)
	return held, nil
}

// probeAttempts and probeRetry bound markerHeld's retries. Another probe holds
// its exclusive lock for microseconds, so a conflict that outlasts every retry
// is a real holder: a running verify keeps its lock for the whole run.
const (
	probeAttempts = 5
	probeRetry    = 2 * time.Millisecond
)

// markerHeld reports whether some process holds path's shared lock. A marker
// removed between the listing and the probe is not held.
//
// A refused probe is retried: two VerifyHolders calls running at once each
// take the brief exclusive lock, and either would otherwise read the other's
// probe as a running verify.
func markerHeld(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The close error is dropped on purpose: the descriptor is read-only and
	// opened for the lock alone, so a failed close loses no data, and the
	// probe's lock goes with the descriptor either way.
	defer f.Close()
	for attempt := 1; ; attempt++ {
		busy, err := probeExclusive(f.Fd())
		if err != nil || !busy || attempt == probeAttempts {
			return busy, err
		}
		time.Sleep(probeRetry)
	}
}
