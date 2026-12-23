package gatestate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Rivil/dross/internal/pathfence"
)

// The locks behind .dross/local.toml's detached-run records.
//
// All are OS file locks on files under Dir, like the verify markers: the
// kernel drops one when its holder exits for any reason, so a killed process
// blocks nobody, and the files' bytes are never read. They live here rather
// than beside local.toml because Dir ignores itself, so they stay out of git in
// a repo whose .gitignore has no dross lines.

// localStoreLockFile is held for the length of one change to local.toml.
const localStoreLockFile = "local.lock"

// notifyLockFile is held for the length of sending a run's notifications. It is
// not localStoreLockFile because a send waits on the network, and nobody else's
// change to local.toml should wait with it.
const notifyLockFile = "notify.lock"

// DispatchDir holds, under Dir, one file per dispatch this machine is making
// right now, named by run id.
const DispatchDir = "dispatch"

// ErrBadRunID refuses a run id that cannot name a file in DispatchDir.
var ErrBadRunID = errors.New("run id cannot name a dispatch lock")

// WithLocalStore runs fn while this process holds the local store's lock,
// waiting for any other holder first. Everything fn's write depends on must be
// read inside fn: a value loaded before the call may already be out of date.
//
// fn must not call WithLocalStore. Two opens of one file are two holders even
// in one process, so the inner call would wait for the outer one for ever.
func WithLocalStore(root string, fn func() error) error {
	return withLock(root, localStoreLockFile, fn)
}

// WithNotify runs fn while this process holds the lock on sending notifications
// from this checkout, waiting for any other holder first.
//
// A sender holds it from before its claim until its send has ended. Whoever
// retires a run clears the run's record first and calls WithNotify second: when
// that returns, a send that was under way is over, and a sender that comes later
// finds no record to claim on. The other way round, a sender could claim between
// the two and still be sending after the retire has returned.
//
// fn may call WithLocalStore. It must not call WithNotify, and WithNotify must
// not be called inside WithLocalStore: either would wait for ever.
func WithNotify(root string, fn func() error) error {
	return withLock(root, notifyLockFile, fn)
}

// withLock runs fn while this process holds the exclusive lock on the named file
// under Dir.
func withLock(root, name string, fn func() error) error {
	if err := ensureDir(root); err != nil {
		return err
	}
	f, err := os.OpenFile(Path(root, name), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", rel(name), err)
	}
	// The close error is dropped on purpose: the descriptor is opened for the
	// lock alone and nothing is written through it, so a failed close loses no
	// data, and the lock goes with the descriptor either way.
	defer f.Close()
	if err := lockExclusive(f.Fd()); err != nil {
		return fmt.Errorf("lock %s: %w", rel(name), err)
	}
	return fn()
}

// HoldDispatch marks runID as being dispatched by this process until the
// returned release is called or the process dies, whichever comes first.
// Release is safe to call more than once.
//
// A dispatch spends minutes between creating the run's directories on the host
// and recording the run, and for that time the only trace of them here is a
// leftover. Take this lock before writing that leftover and release it after
// recording the run, and no sweep mistakes the live dispatch for an abandoned
// one.
//
// A run id names one dispatch, so a second hold of the same id is refused
// rather than shared. That is also what lets release delete the file: nobody
// else can be holding it. Only a killed dispatch leaves its file behind, and an
// unlocked file means nothing.
func HoldDispatch(root, runID string) (release func(), err error) {
	if err := pathfence.Segment("run id", runID); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadRunID, err)
	}
	// As for a verify marker: a NUL cannot name a file, and DispatchHolders
	// skips dotfiles.
	if runID != strings.TrimSpace(runID) || strings.ContainsRune(runID, 0) || strings.HasPrefix(runID, ".") {
		return nil, fmt.Errorf("%w: %q", ErrBadRunID, runID)
	}
	if err := ensureDir(root); err != nil {
		return nil, err
	}
	path := filepath.Join(root, filepath.FromSlash(Dir), DispatchDir, runID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create %s/%s: %w", Dir, DispatchDir, err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("run %s was already dispatched from this checkout", runID)
	}
	if err != nil {
		return nil, fmt.Errorf("open dispatch lock for %s: %w", runID, err)
	}
	drop := func() {
		// Closing drops the lock, and Windows deletes no open file, so the
		// close comes first. Neither error is worth reporting: the lock goes
		// with the process at the latest, and an unlocked file means nothing.
		_ = f.Close()
		_ = os.Remove(path)
	}
	if err := lockShared(f.Fd()); err != nil {
		drop()
		return nil, fmt.Errorf("lock dispatch of %s: %w", runID, err)
	}
	var done bool
	return func() {
		if done {
			return
		}
		done = true
		drop()
	}, nil
}

// DispatchHolders lists, sorted, every run id some live process is dispatching.
// A repo that never dispatched has none, and the call creates nothing.
//
// Call it inside WithLocalStore. A probe holds each file's lock exclusively for
// an instant, so two probes at once could each read the other as a dispatch;
// and only there does "not dispatching" fit together with the run records read
// beside it, since a dispatch records its run before it releases its lock.
func DispatchHolders(root string) ([]string, error) {
	dir := filepath.Join(root, filepath.FromSlash(Dir), DispatchDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s/%s: %w", Dir, DispatchDir, err)
	}
	var held []string
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(name, ".") {
			continue
		}
		busy, err := markerHeld(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("probe dispatch lock %s: %w", name, err)
		}
		if busy {
			held = append(held, name)
		}
	}
	sort.Strings(held)
	return held, nil
}
