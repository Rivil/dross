package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/milestone"
)

// Fixtures for complete's roadmap reconcile (c-12). Each builds a milestone
// v0.9 whose toml lists some phases, forks phase/auth off its base with
// `dross phase create` (which registers auth in the toml and records the fork
// point), then lets the test move either side before simulating the landing.

const rmVersion = "v0.9"

var rmToml = ".dross/milestones/" + rmVersion + ".toml"

type rmFixture struct {
	t    *testing.T
	dir  string
	base string // the branch phase/auth forked off: milestone/v0.9 or main
}

// newRoadmapFixture builds the repo with the base cut and phase/auth forked
// off it, its PR record committed; HEAD is left on phase/auth. onMilestone
// false forks off main instead, with the milestone toml on main.
func newRoadmapFixture(t *testing.T, onMilestone bool, initial ...string) *rmFixture {
	t.Helper()
	dir := t.TempDir()
	remoteDir := t.TempDir()
	mustGit(t, remoteDir, "init", "-q", "--bare", "-b", "main")
	gitInit(t, dir, remoteDir)
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	mustWrite(t, filepath.Join(dir, "README.md"), "base\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "chore: baseline")

	if err := runCmd(t, State(), "set", "current_milestone", rmVersion); err != nil {
		t.Fatalf("state set: %v", err)
	}
	m := &milestone.Milestone{Milestone: milestone.Meta{Version: rmVersion, Title: "first title", Status: "active"}, Phases: initial}
	if err := m.Save(filepath.Join(dir, rmToml)); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "chore: scope "+rmVersion)
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")
	f := &rmFixture{t: t, dir: dir, base: "main"}
	if onMilestone {
		f.base = "milestone/" + rmVersion
		mustGit(t, dir, "branch", f.base)
		mustGit(t, dir, "push", "-q", "-u", "origin", f.base)
	}

	if err := runCmd(t, Phase(), "create", "auth"); err != nil {
		t.Fatalf("phase create: %v", err)
	}
	mustWrite(t, filepath.Join(dir, "src/auth.ts"), "x\n")
	path := changes.FilePath(filepath.Join(dir, ".dross"), "auth")
	ch, err := changes.Load(path, "auth")
	if err != nil {
		t.Fatal(err)
	}
	if ch.Base != f.base || ch.BaseCommit == "" {
		t.Fatalf("precondition: phase create should record base %s and its fork point, got %+v", f.base, ch)
	}
	ch.PR = 42
	if err := ch.Save(path); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "feat(auth): scaffold")
	if got := f.roadmapAt("HEAD"); !slices.Equal(got, append(slices.Clone(initial), "auth")) {
		t.Fatalf("precondition: phase create should register auth at the tail, got %v", got)
	}
	return f
}

// setRoadmap rewrites the work tree's toml with phases, every other field kept.
func (f *rmFixture) setRoadmap(phases ...string) {
	f.t.Helper()
	f.editToml(func(m *milestone.Milestone) { m.Phases = phases })
}

func (f *rmFixture) editToml(edit func(*milestone.Milestone)) {
	f.t.Helper()
	path := filepath.Join(f.dir, rmToml)
	m, err := milestone.Load(path)
	if err != nil {
		f.t.Fatal(err)
	}
	edit(m)
	if err := m.Save(path); err != nil {
		f.t.Fatal(err)
	}
}

// onBase commits edit on the local base branch and pushes it — milestone work
// made after the fork, before the phase lands. HEAD returns to phase/auth.
func (f *rmFixture) onBase(edit func()) {
	f.t.Helper()
	mustGit(f.t, f.dir, "checkout", "-q", f.base)
	edit()
	mustGit(f.t, f.dir, "add", "-A", ".dross")
	mustGit(f.t, f.dir, "commit", "-q", "-m", "chore(dross): milestone edit")
	mustGit(f.t, f.dir, "push", "-q", "origin", f.base)
	mustGit(f.t, f.dir, "checkout", "-q", "phase/auth")
}

// onPhase commits edit on phase/auth.
func (f *rmFixture) onPhase(edit func()) {
	f.t.Helper()
	edit()
	mustGit(f.t, f.dir, "add", "-A", ".dross")
	mustGit(f.t, f.dir, "commit", "-q", "-m", "chore(dross): phase edit")
}

// syncPhase merges the base into phase/auth, resolving the toml to resolved
// (nil keeps the phase's own copy, as `-s ours` resolves every conflict).
func (f *rmFixture) syncPhase(resolved ...string) {
	f.t.Helper()
	mustGit(f.t, f.dir, "merge", "-q", "-s", "ours", "--no-commit", f.base)
	if resolved != nil {
		f.setRoadmap(resolved...)
		mustGit(f.t, f.dir, "add", rmToml)
	}
	mustGit(f.t, f.dir, "commit", "-q", "-m", "merge "+f.base+" into phase/auth")
}

// rmLanding says how the simulated squash resolved the toml conflict.
type rmLanding struct {
	toml     string // "phase": the phase tip's copy; "base": the base's own; "markers": a half-resolved conflict
	noRecord bool   // the squash leaves the phase's .dross/phases/auth/ behind
}

// land pushes a squash of phase/auth onto origin's base and returns it. The
// local base is left behind origin, as a real merge on the forge leaves it.
func (f *rmFixture) land(how rmLanding) string {
	f.t.Helper()
	t, dir := f.t, f.dir
	restoreState := snapshotLiveState(t, dir)
	mustGit(t, dir, "checkout", "-q", "-b", "squash-sim", "origin/"+f.base)
	mustGit(t, dir, "checkout", "phase/auth", "--", "src/")
	if !how.noRecord {
		mustGit(t, dir, "checkout", "phase/auth", "--", ".dross/phases/auth/")
	}
	switch how.toml {
	case "phase":
		mustGit(t, dir, "checkout", "phase/auth", "--", rmToml)
	case "markers":
		body := mustRead(t, filepath.Join(dir, rmToml))
		mustWrite(t, filepath.Join(dir, rmToml), "<<<<<<< HEAD\n"+body+"=======\n"+body+">>>>>>> phase/auth\n")
	}
	mustGit(t, dir, "add", "-A", ".")
	markShipped(t, dir, "auth")
	mustGit(t, dir, "commit", "-q", "-m", "feat(squash): auth")
	sha := mustGit(t, dir, "rev-parse", "HEAD")
	mustGit(t, dir, "push", "-q", "origin", "squash-sim:"+f.base)
	mustGit(t, dir, "checkout", "-q", "phase/auth")
	restoreState()
	mustGit(t, dir, "branch", "-D", "squash-sim")
	mustGit(t, dir, "fetch", "-q", "origin")
	return sha
}

// afterLanding commits edit on origin's base on top of the landing, without
// moving the local base.
func (f *rmFixture) afterLanding(edit func()) {
	f.t.Helper()
	t, dir := f.t, f.dir
	mustGit(t, dir, "checkout", "-q", "-b", "post-land", "origin/"+f.base)
	edit()
	mustGit(t, dir, "add", "-A", ".dross")
	mustGit(t, dir, "commit", "-q", "-m", "chore(dross): milestone edit after the landing")
	mustGit(t, dir, "push", "-q", "origin", "post-land:"+f.base)
	mustGit(t, dir, "checkout", "-q", "phase/auth")
	mustGit(t, dir, "branch", "-D", "post-land")
	mustGit(t, dir, "fetch", "-q", "origin")
}

func (f *rmFixture) complete(args ...string) string {
	f.t.Helper()
	var out string
	if err := runCmdCapturing(f.t, &out, Phase(), append([]string{"complete"}, args...)...); err != nil {
		f.t.Fatalf("complete %v: %v\n%s", args, err, out)
	}
	return out
}

func (f *rmFixture) roadmapAt(ref string) []string {
	f.t.Helper()
	m := f.milestoneAt(ref)
	return m.Phases
}

func (f *rmFixture) milestoneAt(ref string) *milestone.Milestone {
	f.t.Helper()
	m, err := milestone.Decode([]byte(mustGit(f.t, f.dir, "show", ref+":"+rmToml)))
	if err != nil {
		f.t.Fatalf("decode %s's toml: %v", ref, err)
	}
	return m
}

// assertLanded checks HEAD and origin's base both list want, in order, and
// the tree is clean — the reconcile rode a commit that reached origin.
func (f *rmFixture) assertLanded(want ...string) {
	f.t.Helper()
	for _, ref := range []string{"HEAD", "origin/" + f.base} {
		if got := f.roadmapAt(ref); !slices.Equal(got, want) {
			f.t.Errorf("%s lists %v, want %v", ref, got, want)
		}
	}
	if st := mustGit(f.t, f.dir, "status", "--porcelain"); st != "" {
		f.t.Errorf("tree should be clean after complete, got:\n%s", st)
	}
	if cur := mustGit(f.t, f.dir, "symbolic-ref", "--short", "HEAD"); cur != f.base {
		f.t.Errorf("HEAD on %q, want %s", cur, f.base)
	}
	if b := mustGit(f.t, f.dir, "branch", "--list", "phase/auth"); b != "" {
		f.t.Errorf("complete should still tear phase/auth down, got %q", b)
	}
}

// The e884881 shape: the milestone adds m after the fork and the squash lands
// the phase's copy, which never saw m.
func TestCompleteRestoresEntryTheLandingLost(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	stubPRMerged(t, true)
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.land(rmLanding{toml: "phase"})
	if got := f.roadmapAt("origin/" + f.base); slices.Contains(got, "m") {
		t.Fatalf("precondition: the landing should have lost m, got %v", got)
	}

	out := f.complete()
	f.assertLanded("a", "m", "auth")
	if !strings.Contains(out, "roadmap: reconciled milestone/v0.9") || !strings.Contains(out, "added m") {
		t.Errorf("complete should say it put m back; got:\n%s", out)
	}
}

// The same conflict resolved the other way: the squash kept the milestone's
// copy and lost the phase's own entry.
func TestCompleteRestoresPhaseTheLandingLost(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	stubPRMerged(t, true)
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.land(rmLanding{toml: "base"})

	f.complete()
	f.assertLanded("a", "m", "auth")
}

// The milestone was merged into phase/auth first and the sync dropped m. A
// merge judging the phase side against the merge-base (the synced milestone)
// reads that as the phase removing m; against the recorded fork point it is
// an entry the phase never had.
func TestCompleteKeepsPhaseDroppedInUpdateMerge(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	stubPRMerged(t, true)
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.syncPhase() // the phase keeps its own [a auth]: m lost in the sync
	f.land(rmLanding{toml: "phase"})

	f.complete()
	f.assertLanded("a", "m", "auth")
}

// m reached phase/auth through a sync, then the milestone removed or renamed
// it. Judging the milestone side against the fork point would revive it.
func TestCompleteDoesNotReviveSyncedThenRemoved(t *testing.T) {
	for name, tc := range map[string]struct {
		after []string
		want  []string
	}{
		"removed": {after: []string{"a"}, want: []string{"a", "auth"}},
		"renamed": {after: []string{"a", "m2"}, want: []string{"a", "m2", "auth"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoadmapFixture(t, true, "a")
			stubPRMerged(t, true)
			f.onBase(func() { f.setRoadmap("a", "m") })
			f.syncPhase("a", "m", "auth")
			f.onBase(func() { f.setRoadmap(tc.after...) })
			f.land(rmLanding{toml: "phase"})

			f.complete()
			f.assertLanded(tc.want...)
		})
	}
}

// b came out on one side after the fork; the other side's stale copy must not
// bring it back.
func TestCompleteKeepsOneSidedRemovalOut(t *testing.T) {
	t.Run("removed on the milestone", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a", "b")
		stubPRMerged(t, true)
		f.onBase(func() { f.setRoadmap("a") })
		f.land(rmLanding{toml: "phase"})
		f.complete()
		f.assertLanded("a", "auth")
	})
	t.Run("renamed to b2 on the milestone", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a", "b")
		stubPRMerged(t, true)
		f.onBase(func() { f.setRoadmap("a", "b2") })
		f.land(rmLanding{toml: "phase"})
		f.complete()
		f.assertLanded("a", "b2", "auth")
	})
	t.Run("removed on phase/auth only", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a", "b")
		stubPRMerged(t, true)
		f.onPhase(func() { f.setRoadmap("a", "auth") })
		f.land(rmLanding{toml: "base"}) // lands [a b]: b revived, auth lost
		f.complete()
		f.assertLanded("a", "auth")
	})
}

// A phase taken off the milestone after auth landed, before complete ran.
func TestCompleteKeepsRemovalAfterLanding(t *testing.T) {
	f := newRoadmapFixture(t, true, "a", "b")
	stubPRMerged(t, true)
	f.onBase(func() { f.setRoadmap("a", "b", "m") })
	f.land(rmLanding{toml: "phase"}) // [a b auth]: m lost
	f.afterLanding(func() { f.setRoadmap("a", "auth") })

	f.complete()
	f.assertLanded("a", "m", "auth")
}

// --recover restores .dross/ from the phase tip, whose toml predates the
// milestone's own edits. The base's copy must come back with its title, base,
// scope and acks, plus every phase either side added — the diverged local
// base's own addition included.
func TestCompleteRecoverKeepsMilestoneRoadmap(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	stubPRMerged(t, true)
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.land(rmLanding{toml: "phase"})
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	f.afterLanding(func() {
		f.editToml(func(m *milestone.Milestone) {
			m.Milestone.Title = "renamed on the milestone"
			m.Milestone.Base = "main"
			m.Scope.SuccessCriteria = []string{"ship it"}
			m.Closeout = append(m.Closeout, milestone.CloseoutAck{Item: "c-1", Reason: "measured elsewhere", At: at})
		})
	})
	// Diverge the local base: one local-only commit adding l, never pushed.
	mustGit(t, f.dir, "checkout", "-q", f.base)
	f.setRoadmap("a", "m", "l")
	mustGit(t, f.dir, "add", rmToml)
	mustGit(t, f.dir, "commit", "-q", "-m", "chore(dross): local-only roadmap edit")
	mustGit(t, f.dir, "checkout", "-q", "phase/auth")

	f.complete("--recover")
	f.assertLanded("a", "m", "auth", "l")
	for _, ref := range []string{"HEAD", "origin/" + f.base} {
		m := f.milestoneAt(ref)
		if m.Milestone.Title != "renamed on the milestone" || m.Milestone.Base != "main" {
			t.Errorf("%s lost the milestone's title or base: %+v", ref, m.Milestone)
		}
		if !slices.Equal(m.Scope.SuccessCriteria, []string{"ship it"}) {
			t.Errorf("%s lost the milestone's scope: %+v", ref, m.Scope)
		}
		if len(m.Closeout) != 1 || m.Closeout[0].Item != "c-1" || !m.Closeout[0].At.Equal(at) {
			t.Errorf("%s lost the milestone's close-out ack: %+v", ref, m.Closeout)
		}
	}
}

// recoverDivergedBase gives the milestone its own fields on origin after the
// landing and diverges the local base by one unpushed commit, the shape
// --recover heals. HEAD is left on phase/auth.
func (f *rmFixture) recoverDivergedBase() {
	f.t.Helper()
	f.afterLanding(func() {
		f.editToml(func(m *milestone.Milestone) {
			m.Milestone.Title = "renamed on the milestone"
			m.Milestone.Base = "main"
			m.Scope.SuccessCriteria = []string{"ship it"}
		})
	})
	mustGit(f.t, f.dir, "checkout", "-q", f.base)
	f.setRoadmap("a", "m", "l")
	mustGit(f.t, f.dir, "add", rmToml)
	mustGit(f.t, f.dir, "commit", "-q", "-m", "chore(dross): local-only roadmap edit")
	mustGit(f.t, f.dir, "checkout", "-q", "phase/auth")
}

// assertMilestoneFieldsKept checks the work tree's toml carries the fields
// origin's base gave it, not the phase tip's.
func (f *rmFixture) assertMilestoneFieldsKept() {
	f.t.Helper()
	m, err := milestone.Load(filepath.Join(f.dir, rmToml))
	if err != nil {
		f.t.Fatal(err)
	}
	if m.Milestone.Title != "renamed on the milestone" || m.Milestone.Base != "main" {
		f.t.Errorf("the work tree kept the phase tip's title or base: %+v", m.Milestone)
	}
	if !slices.Equal(m.Scope.SuccessCriteria, []string{"ship it"}) {
		f.t.Errorf("the work tree lost the milestone's scope: %+v", m.Scope)
	}
}

// TestRecoverUnreadableInputsRestoresMilestoneToml: a --recover whose
// reconcile can't read its inputs still puts origin's milestone toml back.
// The recorded fork point names no commit, so readLandingRoadmaps can't read
// the roadmap there and the roadmap is not checked — and "left as they
// landed" must then be true of the whole file, not the phase tip's copy
// recovery restored over it.
func TestRecoverUnreadableInputsRestoresMilestoneToml(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	stubPRMerged(t, true)
	f.onPhase(func() {
		path := changes.FilePath(filepath.Join(f.dir, ".dross"), "auth")
		ch, err := changes.Load(path, "auth")
		if err != nil {
			t.Fatal(err)
		}
		ch.BaseCommit = strings.Repeat("0", 40)
		if err := ch.Save(path); err != nil {
			t.Fatal(err)
		}
	})
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.land(rmLanding{toml: "phase"})
	f.recoverDivergedBase()

	out := f.complete("--recover")
	if !strings.Contains(out, "roadmap: not checked") {
		t.Errorf("complete should say the roadmap was not checked; got:\n%s", out)
	}
	f.assertMilestoneFieldsKept()
	for _, ref := range []string{"HEAD", "origin/" + f.base} {
		if m := f.milestoneAt(ref); m.Milestone.Title != "renamed on the milestone" {
			t.Errorf("%s carries the phase tip's title %q", ref, m.Milestone.Title)
		}
	}
}

// recoveredTree puts the work tree where recovery leaves it — the base reset
// to origin, the milestone toml from the phase tip — and returns a capture of
// that landing with every input set; callers knock one out.
func (f *rmFixture) recoveredTree() landingCapture {
	f.t.Helper()
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.land(rmLanding{toml: "phase"})
	f.recoverDivergedBase()
	c := landingCapture{
		branch: f.base, version: rmVersion,
		fork:      mustGit(f.t, f.dir, "merge-base", "phase/auth", "origin/"+f.base),
		phaseTip:  mustGit(f.t, f.dir, "rev-parse", "phase/auth"),
		originTip: mustGit(f.t, f.dir, "rev-parse", "origin/"+f.base),
	}
	mustGit(f.t, f.dir, "checkout", "-q", f.base)
	mustGit(f.t, f.dir, "reset", "-q", "--hard", "origin/"+f.base)
	mustGit(f.t, f.dir, "checkout", "phase/auth", "--", rmToml)
	return c
}

// TestRecoverEarlyExitsRestoreMilestoneToml: each reason the reconcile stops
// before reading the landing — a capture that came up empty, or phase/auth's
// tip gone — still leaves a recovered tree with origin's toml, not the phase
// copy recovery restored over it.
func TestRecoverEarlyExitsRestoreMilestoneToml(t *testing.T) {
	for name, tc := range map[string]struct {
		knock func(*landingCapture)
		want  string
	}{
		"capture reason": {
			knock: func(c *landingCapture) { c.reason = "the phase's fork point can't be resolved" },
			want:  "the phase's fork point can't be resolved",
		},
		"phase tip gone": {
			knock: func(c *landingCapture) { c.phaseTip = "" },
			want:  "phase/auth is gone, so what it added can't be read",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoadmapFixture(t, true, "a")
			c := f.recoveredTree()
			tc.knock(&c)
			o := reconcileLandedRoadmap(f.dir, filepath.Join(f.dir, ".dross"), "auth", c, true)
			if o.notChecked != tc.want {
				t.Errorf("notChecked = %q, want %q", o.notChecked, tc.want)
			}
			f.assertMilestoneFieldsKept()
		})
	}
}

// TestRecoverRestoreFailureSaysPhaseCopyKept: when origin's copy can't be
// checked out (git's index is locked), the not-checked line says the work
// tree still holds the phase branch's copy rather than claiming it was left
// as it landed.
func TestRecoverRestoreFailureSaysPhaseCopyKept(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	c := f.recoveredTree()
	mustWrite(t, filepath.Join(f.dir, ".git", "index.lock"), "")

	o := reconcileLandedRoadmap(f.dir, filepath.Join(f.dir, ".dross"), "auth", c, true)
	want := "origin's copy of the roadmap can't be restored, so the work tree keeps phase/auth's copy of the milestone"
	if o.notChecked != want {
		t.Errorf("notChecked = %q, want %q", o.notChecked, want)
	}
	if o.changed {
		t.Error("a reconcile that could not restore origin's copy rewrote the roadmap")
	}
}

// An insert keeps its slot rather than landing at the tail.
func TestCompleteKeepsInsertSlot(t *testing.T) {
	t.Run("inserted before b on the milestone", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a", "b")
		stubPRMerged(t, true)
		f.onBase(func() { f.setRoadmap("a", "m", "b") })
		f.land(rmLanding{toml: "phase"})
		f.complete()
		f.assertLanded("a", "m", "b", "auth")
	})
	t.Run("inserted before b on phase/auth", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a", "b")
		stubPRMerged(t, true)
		f.onPhase(func() { f.setRoadmap("a", "auth", "b") })
		f.onBase(func() { f.setRoadmap("a", "b", "m") })
		f.land(rmLanding{toml: "base"})
		f.complete()
		f.assertLanded("a", "auth", "b", "m")
	})
}

// Nothing diverged: the toml is not rewritten, so its blob is the squash's.
func TestCompleteLeavesUndivergedRoadmapBlob(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	stubPRMerged(t, true)
	squash := f.land(rmLanding{toml: "phase"})

	out := f.complete()
	if got, want := mustGit(t, f.dir, "rev-parse", "HEAD:"+rmToml), mustGit(t, f.dir, "rev-parse", squash+":"+rmToml); got != want {
		t.Errorf("toml blob %s, want the squash's %s", got, want)
	}
	if strings.Contains(out, "roadmap:") {
		t.Errorf("an undiverged roadmap needs no line; got:\n%s", out)
	}
	f.assertLanded("a", "auth")
}

// A second complete over an already-reconciled base, with the phase branch
// back so the reconcile really runs again, finds nothing to do.
func TestCompleteRoadmapReconcileIsIdempotent(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	stubPRMerged(t, true)
	tip := mustGit(t, f.dir, "rev-parse", "refs/heads/phase/auth")
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.land(rmLanding{toml: "phase"})
	f.complete()
	head := mustGit(t, f.dir, "rev-parse", "HEAD")

	mustGit(t, f.dir, "branch", "phase/auth", tip)
	out := f.complete("auth")
	if again := mustGit(t, f.dir, "rev-parse", "HEAD"); again != head {
		t.Errorf("the re-run added a commit: %s -> %s\n%s", head, again, mustGit(t, f.dir, "log", "--oneline", "-3"))
	}
	if strings.Contains(out, "roadmap:") {
		t.Errorf("the re-run should find the roadmap already reconciled; got:\n%s", out)
	}
	f.assertLanded("a", "m", "auth")
}

// A phase forked off main never has a milestone toml written for it, even
// when a toml on main lost its entry.
func TestCompleteOnMainWritesNoMilestoneToml(t *testing.T) {
	f := newRoadmapFixture(t, false, "a")
	stubPRMerged(t, true)
	f.onBase(func() { f.setRoadmap("a", "m") })
	squash := f.land(rmLanding{toml: "base"}) // [a m]: auth lost

	out := f.complete()
	if got, want := mustGit(t, f.dir, "rev-parse", "HEAD:"+rmToml), mustGit(t, f.dir, "rev-parse", squash+":"+rmToml); got != want {
		t.Errorf("complete rewrote main's milestone toml: blob %s, want the squash's %s", got, want)
	}
	if strings.Contains(out, "roadmap:") {
		t.Errorf("a main-based phase has no roadmap to reconcile; got:\n%s", out)
	}
}

// When the fork point, the landing commit or a roadmap can't be read,
// complete still finishes, leaves the toml as it landed, and says so.
func TestCompleteRoadmapUnreadableNotChecked(t *testing.T) {
	for name, tc := range map[string]struct {
		setup   func(f *rmFixture)
		landing rmLanding
	}{
		"fork point": {
			setup: func(f *rmFixture) {
				f.onPhase(func() {
					path := changes.FilePath(filepath.Join(f.dir, ".dross"), "auth")
					ch, err := changes.Load(path, "auth")
					if err != nil {
						f.t.Fatal(err)
					}
					ch.BaseCommit = strings.Repeat("0", 40)
					if err := ch.Save(path); err != nil {
						f.t.Fatal(err)
					}
				})
			},
			landing: rmLanding{toml: "phase"},
		},
		"landing commit": {landing: rmLanding{toml: "phase", noRecord: true}},
		"roadmap":        {landing: rmLanding{toml: "markers"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoadmapFixture(t, true, "a")
			stubPRMerged(t, true)
			if tc.setup != nil {
				tc.setup(f)
			}
			f.onBase(func() { f.setRoadmap("a", "m") })
			squash := f.land(tc.landing)

			out := f.complete()
			if !strings.Contains(out, "roadmap: not checked") {
				t.Errorf("complete should say the roadmap was not checked; got:\n%s", out)
			}
			if got, want := mustGit(t, f.dir, "rev-parse", "HEAD:"+rmToml), mustGit(t, f.dir, "rev-parse", squash+":"+rmToml); got != want {
				t.Errorf("an unchecked roadmap must be left as it landed: blob %s, want %s", got, want)
			}
			if b := mustGit(t, f.dir, "branch", "--list", "phase/auth"); b != "" {
				t.Errorf("complete should still finish, got phase/auth %q", b)
			}
			if st := mustGit(t, f.dir, "status", "--porcelain"); st != "" {
				t.Errorf("tree should be clean, got:\n%s", st)
			}
		})
	}
}

// Direct tests of the reconcile's not-checked branches. Each builds the
// e884881 shape (the milestone adds m, the squash lands the phase's copy that
// never saw m), captures the landing as complete does, fast-forwards the base
// to origin, then knocks out one input and checks the exact reason and that
// the work tree's toml is untouched.

const rmEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// lostEntryLanding builds the shape and returns the capture complete took
// on phase/auth, with HEAD left on the fast-forwarded base.
func (f *rmFixture) lostEntryLanding() landingCapture {
	f.t.Helper()
	f.onBase(func() { f.setRoadmap("a", "m") })
	f.land(rmLanding{toml: "phase"})
	c := captureLanding(f.dir, f.root(), "auth", f.base, mustGit(f.t, f.dir, "rev-parse", "phase/auth"))
	if c.reason != "" || c.fork == "" || c.originTip == "" {
		f.t.Fatalf("precondition: a full capture, got %+v", c)
	}
	mustGit(f.t, f.dir, "checkout", "-q", f.base)
	mustGit(f.t, f.dir, "merge", "-q", "--ff-only", "origin/"+f.base)
	return c
}

func (f *rmFixture) root() string { return filepath.Join(f.dir, ".dross") }

// detachedCommit commits edit on a detached HEAD at from and returns its sha,
// leaving HEAD and the live state where they were.
func (f *rmFixture) detachedCommit(from string, edit func()) string {
	f.t.Helper()
	restore := snapshotLiveState(f.t, f.dir)
	back := mustGit(f.t, f.dir, "symbolic-ref", "--short", "HEAD")
	mustGit(f.t, f.dir, "checkout", "-q", "--detach", from)
	edit()
	mustGit(f.t, f.dir, "add", "-A", ".dross")
	mustGit(f.t, f.dir, "commit", "-q", "-m", "detached edit")
	sha := mustGit(f.t, f.dir, "rev-parse", "HEAD")
	mustGit(f.t, f.dir, "checkout", "-q", back)
	restore()
	return sha
}

// garbleToml writes a milestone toml no decoder reads.
func (f *rmFixture) garbleToml() {
	f.t.Helper()
	mustWrite(f.t, filepath.Join(f.dir, rmToml), "phases = [unterminated\n")
}

// TestCaptureLandingFallsBackToOriginPhaseTip: with no local phase tip the
// capture reads origin's copy of phase/auth, and with none there either it
// stays empty for the reconcile to report.
func TestCaptureLandingFallsBackToOriginPhaseTip(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	if c := captureLanding(f.dir, f.root(), "auth", f.base, ""); c.phaseTip != "" {
		t.Errorf("phase/auth never pushed: phaseTip = %q, want empty", c.phaseTip)
	}
	mustGit(t, f.dir, "push", "-q", "origin", "phase/auth")
	mustGit(t, f.dir, "fetch", "-q", "origin")
	want := mustGit(t, f.dir, "rev-parse", "origin/phase/auth")
	if c := captureLanding(f.dir, f.root(), "auth", f.base, ""); c.phaseTip != want {
		t.Errorf("phaseTip = %q, want origin's phase/auth %s", c.phaseTip, want)
	}
}

// TestReadLandingRoadmapsNotChecked drives each reachable reason
// readLandingRoadmaps gives for not reading the landing.
func TestReadLandingRoadmapsNotChecked(t *testing.T) {
	for name, tc := range map[string]struct {
		knock func(f *rmFixture, c *landingCapture)
		want  string
	}{
		"no shared merge-base": {
			knock: func(f *rmFixture, c *landingCapture) {
				c.phaseTip = mustGit(f.t, f.dir, "commit-tree", rmEmptyTree, "-m", "orphan")
			},
			want: "the phase and milestone/v0.9 share no merge-base",
		},
		"landing not found": {
			// Nothing between the fork and the tip touches the phase's
			// record when the fork is the tip itself.
			knock: func(f *rmFixture, c *landingCapture) { c.fork = c.originTip },
			want:  "no commit on milestone/v0.9 since the fork carries the phase's record, so its landing can't be found",
		},
		"phase tip roadmap unreadable": {
			knock: func(f *rmFixture, c *landingCapture) {
				c.phaseTip = f.detachedCommit("phase/auth", f.garbleToml)
			},
			want: "phase/auth's roadmap can't be read",
		},
		"local base shares no merge-base": {
			knock: func(f *rmFixture, c *landingCapture) {
				c.localTip = mustGit(f.t, f.dir, "commit-tree", rmEmptyTree, "-m", "orphan")
			},
			want: "local milestone/v0.9 and origin's share no merge-base",
		},
		"local base can't be compared": {
			knock: func(f *rmFixture, c *landingCapture) { c.localTip = strings.Repeat("0", 40) },
			want:  "local milestone/v0.9 can't be compared with origin's",
		},
		"local base roadmap unreadable": {
			knock: func(f *rmFixture, c *landingCapture) {
				c.localTip = f.detachedCommit("origin/"+f.base+"~1", f.garbleToml)
			},
			want: "local milestone/v0.9's roadmap can't be read",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoadmapFixture(t, true, "a")
			c := f.lostEntryLanding()
			tc.knock(f, &c)
			_, why := readLandingRoadmaps(f.dir, f.root(), "auth", c, c.originTip)
			if why != tc.want {
				t.Errorf("why = %q, want %q", why, tc.want)
			}
		})
	}
}

// TestReadLandingRoadmapsSideUnreadable: a side's roadmap that doesn't parse
// at the commit before the landing, or in the landing itself, is a reason too.
func TestReadLandingRoadmapsSideUnreadable(t *testing.T) {
	t.Run("before the landing", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a")
		f.onBase(f.garbleToml)
		f.land(rmLanding{toml: "phase"})
		c := captureLanding(f.dir, f.root(), "auth", f.base, mustGit(t, f.dir, "rev-parse", "phase/auth"))
		_, why := readLandingRoadmaps(f.dir, f.root(), "auth", c, c.originTip)
		if want := "milestone/v0.9's roadmap before the landing can't be read"; why != want {
			t.Errorf("why = %q, want %q", why, want)
		}
	})
	t.Run("in the landing", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a")
		f.land(rmLanding{toml: "markers"})
		f.afterLanding(func() {
			mustWrite(t, filepath.Join(f.dir, rmToml), mustGit(t, f.dir, "show", "HEAD~1:"+rmToml)+"\n")
		})
		c := captureLanding(f.dir, f.root(), "auth", f.base, mustGit(t, f.dir, "rev-parse", "phase/auth"))
		_, why := readLandingRoadmaps(f.dir, f.root(), "auth", c, c.originTip)
		if want := "the roadmap the landing carried can't be read"; why != want {
			t.Errorf("why = %q, want %q", why, want)
		}
	})
}

// TestReadLandingRoadmapsSharedBaseUnreadable: the two merge-bases the
// reconcile judges a side against — the phase's with the base, and a diverged
// local base's with origin's — are reasons too when the roadmap at exactly
// that commit does not parse, even with every side's own roadmap readable.
func TestReadLandingRoadmapsSharedBaseUnreadable(t *testing.T) {
	// restoreToml rewrites the toml as HEAD~1 held it, undoing a garble.
	restoreToml := func(f *rmFixture) func() {
		return func() {
			mustWrite(f.t, filepath.Join(f.dir, rmToml), mustGit(f.t, f.dir, "show", "HEAD~1:"+rmToml)+"\n")
		}
	}

	t.Run("phase and base merge-base", func(t *testing.T) {
		// The base garbles its toml, the phase syncs that commit in, then the
		// base repairs it: the fork, the commit before the landing and the
		// phase tip all read, and only the merge-base the phase last shared
		// with the base is the garbled commit.
		f := newRoadmapFixture(t, true, "a")
		f.onBase(f.garbleToml)
		garbled := mustGit(t, f.dir, "rev-parse", f.base)
		f.syncPhase()
		f.onBase(restoreToml(f))
		f.land(rmLanding{toml: "phase"})
		c := captureLanding(f.dir, f.root(), "auth", f.base, mustGit(t, f.dir, "rev-parse", "phase/auth"))
		if c.reason != "" || c.fork == "" || c.originTip == "" {
			t.Fatalf("precondition: a full capture, got %+v", c)
		}
		if mb := mustGit(t, f.dir, "merge-base", c.originTip+"~1", c.phaseTip); mb != garbled {
			t.Fatalf("precondition: the merge-base should be the garbled commit %s, got %s", garbled, mb)
		}
		_, why := readLandingRoadmaps(f.dir, f.root(), "auth", c, c.originTip)
		if want := "the roadmap the phase and milestone/v0.9 last shared can't be read"; why != want {
			t.Errorf("why = %q, want %q", why, want)
		}
	})

	t.Run("local and origin merge-base", func(t *testing.T) {
		// After the landing origin garbles its toml and then repairs it; a
		// local tip forked off the garbled commit diverges from origin there.
		f := newRoadmapFixture(t, true, "a")
		f.land(rmLanding{toml: "phase"})
		f.afterLanding(f.garbleToml)
		garbled := mustGit(t, f.dir, "rev-parse", "origin/"+f.base)
		f.afterLanding(restoreToml(f))
		c := captureLanding(f.dir, f.root(), "auth", f.base, mustGit(t, f.dir, "rev-parse", "phase/auth"))
		if c.reason != "" || c.fork == "" || c.originTip == "" {
			t.Fatalf("precondition: a full capture, got %+v", c)
		}
		c.localTip = f.detachedCommit(garbled, func() {
			mustWrite(t, filepath.Join(f.dir, rmToml), "phases = [\"a\", \"auth\", \"l\"]\n")
		})
		if mb := mustGit(t, f.dir, "merge-base", c.localTip, c.originTip); mb != garbled {
			t.Fatalf("precondition: the merge-base should be the garbled commit %s, got %s", garbled, mb)
		}
		_, why := readLandingRoadmaps(f.dir, f.root(), "auth", c, c.originTip)
		if want := "the roadmap local and origin milestone/v0.9 last shared can't be read"; why != want {
			t.Errorf("why = %q, want %q", why, want)
		}
	})
}

// TestReadLandingRoadmapsLocalBase: a local tip origin already contains is no
// divergence; one that diverged is folded in as HasLocal.
func TestReadLandingRoadmapsLocalBase(t *testing.T) {
	f := newRoadmapFixture(t, true, "a")
	c := f.lostEntryLanding()
	c.localTip = mustGit(t, f.dir, "rev-parse", "origin/"+f.base+"~1")
	if in, why := readLandingRoadmaps(f.dir, f.root(), "auth", c, c.originTip); why != "" || in.HasLocal {
		t.Errorf("contained local tip: why = %q, HasLocal = %v; want neither", why, in.HasLocal)
	}
	c.localTip = f.detachedCommit("origin/"+f.base+"~1", func() { f.setRoadmap("a", "m", "l") })
	in, why := readLandingRoadmaps(f.dir, f.root(), "auth", c, c.originTip)
	if why != "" || !in.HasLocal || !slices.Equal(in.Local, []string{"a", "m", "l"}) {
		t.Errorf("diverged local tip: why = %q, HasLocal = %v, Local = %v", why, in.HasLocal, in.Local)
	}
}

// TestReconcileLandedRoadmapNotChecked: the reconcile's own reasons, each
// leaving the work tree's toml exactly as it was.
func TestReconcileLandedRoadmapNotChecked(t *testing.T) {
	t.Run("recovered with no origin tip", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a")
		c := f.lostEntryLanding()
		c.originTip = ""
		before := mustRead(t, filepath.Join(f.dir, rmToml))
		o := reconcileLandedRoadmap(f.dir, f.root(), "auth", c, true)
		if want := "milestone/v0.9's tip can't be read, so the work tree keeps phase/auth's copy of the milestone"; o.notChecked != want {
			t.Errorf("notChecked = %q, want %q", o.notChecked, want)
		}
		if mustRead(t, filepath.Join(f.dir, rmToml)) != before {
			t.Error("an unchecked roadmap was rewritten")
		}
	})
	t.Run("phase tip gone", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a")
		c := f.lostEntryLanding()
		c.phaseTip = ""
		before := mustRead(t, filepath.Join(f.dir, rmToml))
		o := reconcileLandedRoadmap(f.dir, f.root(), "auth", c, false)
		if want := "phase/auth is gone, so what it added can't be read"; o.notChecked != want {
			t.Errorf("notChecked = %q, want %q", o.notChecked, want)
		}
		if mustRead(t, filepath.Join(f.dir, rmToml)) != before {
			t.Error("an unchecked roadmap was rewritten")
		}
	})
	t.Run("not in the work tree", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a")
		c := f.lostEntryLanding()
		if err := os.Remove(filepath.Join(f.dir, rmToml)); err != nil {
			t.Fatal(err)
		}
		o := reconcileLandedRoadmap(f.dir, f.root(), "auth", c, false)
		if want := "milestone/v0.9's roadmap is not in the work tree"; o.notChecked != want {
			t.Errorf("notChecked = %q, want %q", o.notChecked, want)
		}
		if _, err := os.Stat(filepath.Join(f.dir, rmToml)); !os.IsNotExist(err) {
			t.Errorf("the missing toml was written back: %v", err)
		}
	})
	t.Run("work tree copy unreadable", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a")
		c := f.lostEntryLanding()
		f.garbleToml()
		before := mustRead(t, filepath.Join(f.dir, rmToml))
		o := reconcileLandedRoadmap(f.dir, f.root(), "auth", c, false)
		if want := "milestone/v0.9's roadmap can't be read"; o.notChecked != want {
			t.Errorf("notChecked = %q, want %q", o.notChecked, want)
		}
		if mustRead(t, filepath.Join(f.dir, rmToml)) != before {
			t.Error("an unreadable toml was rewritten")
		}
	})
	t.Run("control: the same landing reconciles", func(t *testing.T) {
		f := newRoadmapFixture(t, true, "a")
		c := f.lostEntryLanding()
		o := reconcileLandedRoadmap(f.dir, f.root(), "auth", c, false)
		if o.notChecked != "" || !o.changed || !slices.Equal(o.added, []string{"m"}) {
			t.Errorf("outcome = %+v; want m put back", o)
		}
	})
}
