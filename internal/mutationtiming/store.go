package mutationtiming

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/gitrun"
)

// File is where per-host throughput lives, relative to the project root.
// Machine-local like state.json: never committed, never squashed forward, and
// kept out of the tamper-guarded local.toml because every verify writes it.
const File = ".dross/mutation-timing.json"

// Version is the store schema this dross writes. A file with a higher version
// was written by a newer dross: it is not read and never overwritten.
const Version = 1

// maxSamples is how many samples a key keeps. The rate reads only the newest
// five; the rest are history for a package that changes shape.
const maxSamples = 20

// Condition is what Load found. Every condition but Absent and OK carries a
// one-line note; none of them is an error, because a timing problem must never
// change what verify does or how it exits.
type Condition string

const (
	Absent     Condition = "absent"
	OK         Condition = "ok"
	Corrupt    Condition = "corrupt"
	Newer      Condition = "newer"
	Tracked    Condition = "tracked"
	Unreadable Condition = "unreadable"
)

// Note is the one line to print for c, or "" when there is nothing to say.
func (c Condition) Note() string {
	switch c {
	case Corrupt:
		return File + " is not valid timing history; estimating without it (the next recorded run resets it)"
	case Newer:
		return File + " was written by a newer dross; estimating without it and recording nothing"
	case Tracked:
		return File + " is tracked by git; its history is read, but nothing is recorded until it is untracked (git rm --cached " + File + ")"
	case Unreadable:
		return "cannot read " + File + "; estimating without it"
	}
	return ""
}

// The on-disk shape. The in-memory types in estimate.go carry no tags; these
// are the only place the schema is spelled.
type storeDoc struct {
	Version int                `json:"version"`
	Hosts   map[string]hostDoc `json:"hosts"`
}

type hostDoc struct {
	Packages map[string][]sampleDoc `json:"packages,omitempty"`
	Legs     map[string][]legDoc    `json:"legs,omitempty"`
}

type sampleDoc struct {
	Run        string    `json:"run"`
	At         time.Time `json:"at"`
	ElapsedSec float64   `json:"elapsed_sec"`
	Mutants    int       `json:"mutants"`
	Workers    int       `json:"workers,omitempty"`
}

type legDoc struct {
	Run     string    `json:"run"`
	At      time.Time `json:"at"`
	WallSec float64   `json:"wall_sec"`
}

func storePath(root string) string { return filepath.Join(root, filepath.FromSlash(File)) }

// inGit reports whether root sits in a git checkout: a .git entry (a
// directory, or a linked worktree's file) at root or above. It is how a git
// failure inside a repo is told apart from there being no repo at all — the
// first must refuse, the second has nothing to prove.
func inGit(root string) bool {
	dir, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// tracked reports whether git tracks the store. Outside a checkout nothing is
// tracked; inside one, only `ls-files --error-unmatch` exiting 1 means "not
// tracked" — any other failure is an error, never a quiet no.
func tracked(root string) (bool, error) {
	err := gitrun.Quiet(root, "ls-files", "--error-unmatch", "--", File)
	switch code := gitrun.ExitCode(err); {
	case code == 0:
		return true, nil
	case code == 1 || !inGit(root):
		return false, nil
	default:
		return false, fmt.Errorf("git ls-files exited %d", code)
	}
}

// Load returns the history recorded under root and what it found. It never
// fails: an absent file is empty history, and a corrupt, newer or unreadable
// one is empty history plus the condition that says so. A tracked file is
// still read — only recording is refused.
func Load(root string) (History, Condition) {
	h, c := read(root)
	if c != OK {
		return h, c
	}
	// Reading a store git could not vouch for is harmless; only recording
	// needs the answer, and record refuses on the error.
	if t, _ := tracked(root); t {
		return h, Tracked
	}
	return h, c
}

// read decodes the store without the tracked check.
func read(root string) (History, Condition) {
	b, err := os.ReadFile(storePath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return History{}, Absent
	}
	if err != nil {
		return History{}, Unreadable
	}
	var doc storeDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return History{}, Corrupt
	}
	switch {
	case doc.Version > Version:
		return History{}, Newer
	case doc.Version < 1:
		return History{}, Corrupt
	}
	return fromDoc(doc), OK
}

func fromDoc(doc storeDoc) History {
	h := History{}
	for host, hd := range doc.Hosts {
		out := HostHistory{Packages: map[string][]Sample{}, Legs: map[string][]LegSample{}}
		for pkg, ss := range hd.Packages {
			for _, s := range ss {
				out.Packages[pkg] = append(out.Packages[pkg], Sample{Run: s.Run, At: s.At, ElapsedSec: s.ElapsedSec, Mutants: s.Mutants, Workers: s.Workers})
			}
		}
		for key, ls := range hd.Legs {
			for _, l := range ls {
				out.Legs[key] = append(out.Legs[key], LegSample{Run: l.Run, At: l.At, WallSec: l.WallSec})
			}
		}
		h[host] = out
	}
	return h
}

func toDoc(h History) storeDoc {
	doc := storeDoc{Version: Version, Hosts: map[string]hostDoc{}}
	for host, hh := range h {
		hd := hostDoc{}
		for pkg, ss := range hh.Packages {
			if hd.Packages == nil {
				hd.Packages = map[string][]sampleDoc{}
			}
			for _, s := range ss {
				hd.Packages[pkg] = append(hd.Packages[pkg], sampleDoc{Run: s.Run, At: s.At, ElapsedSec: s.ElapsedSec, Mutants: s.Mutants, Workers: s.Workers})
			}
		}
		for key, ls := range hh.Legs {
			if hd.Legs == nil {
				hd.Legs = map[string][]legDoc{}
			}
			for _, l := range ls {
				hd.Legs[key] = append(hd.Legs[key], legDoc{Run: l.Run, At: l.At, WallSec: l.WallSec})
			}
		}
		doc.Hosts[host] = hd
	}
	return doc
}

// RecordPackages adds one gremlins run's per-package samples (keyed by
// package) under host. A run already recorded for a package is not recorded
// again, so collecting the same run twice leaves one sample.
//
// It returns "" on success, or the one line saying why nothing was written.
// There is deliberately no error: a caller cannot turn a timing problem into
// verify's exit code.
func RecordPackages(root, host string, samples map[string]Sample) string {
	return record(root, func(h History) {
		hh := hostOf(h, host)
		for pkg, s := range samples {
			if hasRun(hh.Packages[pkg], s.Run) {
				continue
			}
			hh.Packages[pkg] = capNewest(append(hh.Packages[pkg], s))
		}
		h[host] = hh
	})
}

// RecordLeg adds one Stryker leg's wall time under host and key
// ("<tool>:<dir>"), once per run. Returns as RecordPackages does.
func RecordLeg(root, host, key string, s LegSample) string {
	return record(root, func(h History) {
		hh := hostOf(h, host)
		for _, l := range hh.Legs[key] {
			if l.Run == s.Run {
				return
			}
		}
		ls := append(hh.Legs[key], s)
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].At.Before(ls[j].At) })
		if len(ls) > maxSamples {
			ls = ls[len(ls)-maxSamples:]
		}
		hh.Legs[key] = ls
		h[host] = hh
	})
}

func hostOf(h History, host string) HostHistory {
	hh := h[host]
	if hh.Packages == nil {
		hh.Packages = map[string][]Sample{}
	}
	if hh.Legs == nil {
		hh.Legs = map[string][]LegSample{}
	}
	return hh
}

func hasRun(ss []Sample, run string) bool {
	for _, s := range ss {
		if s.Run == run {
			return true
		}
	}
	return false
}

// capNewest keeps the maxSamples newest samples by At, oldest first.
func capNewest(ss []Sample) []Sample {
	sort.SliceStable(ss, func(i, j int) bool { return ss[i].At.Before(ss[j].At) })
	if len(ss) > maxSamples {
		ss = ss[len(ss)-maxSamples:]
	}
	return ss
}

// record loads, refuses, proves the ignore, applies change and writes — in
// that order, so a refused store is never touched and the ignore is never
// written for a store that will not be.
func record(root string, change func(History)) string {
	switch t, err := tracked(root); {
	case err != nil:
		return "timings not recorded: cannot tell whether git tracks " + File + " (" + err.Error() + ")"
	case t:
		return Tracked.Note()
	}
	h, c := read(root)
	switch c {
	case Newer, Unreadable:
		return c.Note()
	case Corrupt:
		h = History{} // reset: the history was unusable anyway
	}
	if note := ensureIgnored(root); note != "" {
		return note
	}
	change(h)
	b, err := json.MarshalIndent(toDoc(h), "", "  ")
	if err != nil {
		return "timings not recorded: " + err.Error()
	}
	if err := writeAtomic(storePath(root), append(b, '\n')); err != nil {
		// A failed cleanup is joined on; keep the note one line.
		return "timings not recorded: cannot write " + File + ": " + strings.ReplaceAll(unwrapPath(err).Error(), "\n", "; ")
	}
	return ""
}

// checkIgnore is `git check-ignore -q` on rel's exit status; a seam so a test
// can stand in git's error exit.
var checkIgnore = func(root, rel string) int {
	return gitrun.ExitCode(gitrun.Quiet(root, "check-ignore", "-q", "--", rel))
}

// ensureIgnored makes git ignore the store before it is first written. A repo
// whose own ignores do not cover it gets the line in its info/exclude — the
// path `git rev-parse --git-path info/exclude` names, so a linked worktree
// writes where git reads — which is machine-local and touches no tracked
// file. Outside a git work tree there is nothing to prove. It returns "" when
// the store is ignored, or the note saying why nothing will be written: the
// store is never written un-ignored.
func ensureIgnored(root string) string {
	if !inGit(root) {
		return ""
	}
	if out, err := gitrun.Trim(root, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true" {
		return "timings not recorded: git cannot read the checkout here, so " + File + " cannot be proved ignored"
	}
	switch code := checkIgnore(root, File); code {
	case 0:
		return ""
	case 1:
	default:
		return fmt.Sprintf("timings not recorded: git check-ignore exited %d, so %s cannot be proved ignored", code, File)
	}
	exclude, err := excludePath(root)
	if err != nil {
		return "timings not recorded: " + err.Error()
	}
	if err := appendLine(exclude, File); err != nil {
		return "timings not recorded: cannot add " + File + " to git's info/exclude: " + unwrapPath(err).Error()
	}
	if checkIgnore(root, File) != 0 {
		return "timings not recorded: " + File + " is still not ignored after adding it to info/exclude (a .gitignore rule re-includes it)"
	}
	return ""
}

// excludePath is the info/exclude file git reads for the work tree at root; a
// seam so a test can fail the lookup or point the append at an unwritable path.
var excludePath = func(root string) (string, error) {
	out, err := gitrun.Read(root, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return "", fmt.Errorf("cannot locate git's info/exclude: %w", err)
	}
	//dross:taint-cleared git rev-parse --git-path info/exclude prints the one path of the exclude file; it is only appended to, never shown
	p := strings.TrimSpace(out)
	if p == "" {
		return "", errors.New("cannot locate git's info/exclude: git printed no path")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return filepath.Clean(p), nil
}

// appendLine appends line to the file at p unless a line already equals it,
// creating the file and its directory when absent.
func appendLine(p, line string) error {
	cur, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, l := range strings.Split(string(cur), "\n") {
		if strings.TrimSpace(l) == line {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	add := line + "\n"
	if len(cur) > 0 && !bytes.HasSuffix(cur, []byte("\n")) {
		add = "\n" + add
	}
	if _, err := f.WriteString(add); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}

// writeTemp writes b to the temp file; a seam so a test can fail the write.
var writeTemp = func(f *os.File, b []byte) error {
	_, err := f.Write(b)
	return err
}

// writeAtomic writes b beside p and renames it into place: a failed write
// leaves p's old bytes and no temp file behind. Each failure path closes and
// removes the temp file; a cleanup that fails too is joined onto the error, so
// a leftover *.tmp is never silent.
func writeAtomic(p string, b []byte) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".mutation-timing-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := writeTemp(f, b); err != nil {
		return errors.Join(err, f.Close(), os.Remove(tmp))
	}
	if err := f.Close(); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	if err := os.Rename(tmp, p); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}

// unwrapPath drops a PathError's absolute path, keeping only what went wrong.
func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
