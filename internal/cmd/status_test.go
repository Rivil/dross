package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/findings"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/state"
)

// status output evolves through phases of project lifecycle. Each test
// pins the next: suggestion logic at one stage so the heuristic in
// suggestNext doesn't drift silently.

// TestStatusSilentOnNonRoot (c-2) pins status as a hook target: in a directory
// that isn't a dross repo it exits 0 and prints nothing. Absent and incomplete
// are one signal, so both rows must behave identically — a fix that prints a
// header before bailing fails on the empty-stdout half.
func TestStatusSilentOnNonRoot(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"bare dir", func(*testing.T, string) {}},
		{"incomplete .dross", func(t *testing.T, dir string) { mkRoot(t, dir) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := realTempDir(t)
			tc.setup(t, dir)
			chdir(t, dir)

			var err error
			out := captureStdout(t, func() { err = runCmd(t, Status()) })
			if err != nil {
				t.Errorf("status should exit 0 outside a dross repo, got %v", err)
			}
			if out != "" {
				t.Errorf("status should print nothing outside a dross repo, got:\n%s", out)
			}
		})
	}
}

// TestStatusLoudOnCorruptState (locked completeness_check): a present but
// unparseable state.json is broken state, not an uninitialised repo — status
// must say so. A swallow-everything fix passes every row above and dies here.
func TestStatusLoudOnCorruptState(t *testing.T) {
	dir := realTempDir(t)
	root := mkRoot(t, dir, "project.toml")
	if err := os.WriteFile(filepath.Join(root, "state.json"), []byte("{{{"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, dir)

	err := runCmd(t, Status())
	if err == nil {
		t.Fatal("status should fail loudly on a corrupt state.json")
	}
	if !strings.Contains(err.Error(), "state.json") {
		t.Errorf("error should name state.json, got %v", err)
	}
}

func TestStatusAfterInitSuggestsCompleteProject(t *testing.T) {
	chdir(t, t.TempDir())
	if err := runCmd(t, Init()); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	// Fresh init: name and runtime are empty → next suggests init/onboard
	if !strings.Contains(out, "/dross-init") && !strings.Contains(out, "/dross-onboard") {
		t.Errorf("expected init/onboard suggestion when project incomplete:\n%s", out)
	}
	if !strings.Contains(out, "(unnamed)") {
		t.Errorf("expected (unnamed) for empty project name:\n%s", out)
	}
}

func TestStatusWithProjectAndNoMilestoneSuggestsMilestoneScope(t *testing.T) {
	chdir(t, t.TempDir())
	if err := runCmd(t, Init()); err != nil {
		t.Fatal(err)
	}
	mustRunSet(t, "project.name", "feast")
	mustRunSet(t, "runtime.mode", "docker")
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "/dross-milestone") {
		t.Errorf("expected /dross-milestone suggestion when project complete but no milestone:\n%s", out)
	}
	if !strings.Contains(out, "feast") {
		t.Errorf("project name should appear:\n%s", out)
	}
}

func TestStatusWithMilestoneAndNoPhaseSuggestsPhaseCreate(t *testing.T) {
	chdir(t, t.TempDir())
	if err := runCmd(t, Init()); err != nil {
		t.Fatal(err)
	}
	mustRunSet(t, "project.name", "feast")
	mustRunSet(t, "runtime.mode", "docker")
	if err := runCmd(t, State(), "set", "current_milestone", "v0.1"); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "/dross-spec --new") {
		t.Errorf("expected /dross-spec --new suggestion once milestone is scoped:\n%s", out)
	}
}

func TestStatusWithSpecOnlySuggestsPlan(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "01-auth")
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "/dross-plan") {
		t.Errorf("expected /dross-plan suggestion when spec exists but no plan:\n%s", out)
	}
}

func TestStatusWithRunnableTaskSuggestsExecute(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecAndPlan(t, "01-auth", `[phase]
id = "01-auth"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
`)
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "/dross-execute") {
		t.Errorf("expected /dross-execute when runnable task exists:\n%s", out)
	}
	if !strings.Contains(out, "next runnable: t-1") {
		t.Errorf("expected next runnable task surfaced:\n%s", out)
	}
}

func TestStatusSurfacesPendingVerdicts(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecAndPlan(t, "01-a", `[phase]
id = "01-a"
[[task]]
id = "t-1"
wave = 1
title = "x"
files = ["x.ts"]
covers = ["c-1"]
status = "done"
`)
	// Two phases with verify.toml: one pending, one filled in.
	mustWrite(t, ".dross/phases/01-a/verify.toml", `verdict = ""
`)
	// Create another phase dir with a finalized verdict — should NOT appear in pending list.
	mustWrite(t, ".dross/phases/02-b/spec.toml", `[phase]
id = "02-b"
title = "b"
[[criteria]]
id = "c-1"
text = "x"
`)
	mustWrite(t, ".dross/phases/02-b/verify.toml", `verdict = "pass"
`)
	// And one with explicit "pending" verdict.
	mustWrite(t, ".dross/phases/03-c/spec.toml", `[phase]
id = "03-c"
title = "c"
[[criteria]]
id = "c-1"
text = "x"
`)
	mustWrite(t, ".dross/phases/03-c/verify.toml", `verdict = "pending"
`)

	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "pending:") {
		t.Errorf("expected pending verdict section in status:\n%s", out)
	}
	if !strings.Contains(out, "01-a") {
		t.Errorf("expected 01-a (empty verdict) flagged as pending:\n%s", out)
	}
	if !strings.Contains(out, "03-c") {
		t.Errorf("expected 03-c (explicit pending) flagged:\n%s", out)
	}
	if strings.Contains(out, "02-b") {
		t.Errorf("02-b is pass and should NOT appear in pending list:\n%s", out)
	}
	if !strings.Contains(out, "dross verify finalize") {
		t.Errorf("expected the remediation command surfaced:\n%s", out)
	}
}

func TestStatusOmitsPendingSectionWhenNoVerifyFiles(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "01-clean")
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if strings.Contains(out, "pending:") {
		t.Errorf("no verify files = no pending section:\n%s", out)
	}
}

func TestStatusProgressBarReflectsDoneCount(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecAndPlan(t, "01-x", `[phase]
id = "01-x"
[[task]]
id = "t-1"
wave = 1
title = "first"
files = ["a.ts"]
covers = ["c-1"]
status = "done"
[[task]]
id = "t-2"
wave = 1
title = "second"
files = ["b.ts"]
covers = ["c-1"]
status = "done"
[[task]]
id = "t-3"
wave = 2
depends_on = ["t-1", "t-2"]
title = "third"
files = ["c.ts"]
covers = ["c-1"]
`)
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "2/3 done") {
		t.Errorf("expected '2/3 done' progress:\n%s", out)
	}
	if !strings.Contains(out, "1 pending") {
		t.Errorf("expected '1 pending':\n%s", out)
	}
}

func TestStatusSurfacesOpenHandoff(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "01-h")
	mustWrite(t, ".dross/handoff.md", `# Handoff — paused 2026-06-03 14:33
phase: 01-h · branch: phase/01-h · v0.1.0.0

## Next
- [ ] apply the guard in issue.go:142

## Open loops
- [ ] delete the dead retry loop
`)
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "handoff:") {
		t.Errorf("expected handoff nudge in status:\n%s", out)
	}
	if !strings.Contains(out, "2026-06-03 14:33") {
		t.Errorf("expected the header timestamp surfaced, not just mtime:\n%s", out)
	}
	if !strings.Contains(out, "2 item(s) left") {
		t.Errorf("expected the open-item count:\n%s", out)
	}
	if !strings.Contains(out, "/dross-resume") {
		t.Errorf("expected the resume command surfaced:\n%s", out)
	}
}

func TestStatusOmitsHandoffWhenAbsentOrEmpty(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "01-clean")
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if strings.Contains(out, "handoff:") {
		t.Errorf("no handoff file = no handoff nudge:\n%s", out)
	}
	// An empty file is treated as no handoff (resume deletes when cleared,
	// but guard against a 0-byte straggler too).
	mustWrite(t, ".dross/handoff.md", "")
	out = captureStdout(t, func() {
		runCmd(t, Status())
	})
	if strings.Contains(out, "handoff:") {
		t.Errorf("empty handoff file should not nudge:\n%s", out)
	}
}

// Milestone-level progress: status must surface how many of the milestone's
// phases are done (N/M phases), distinct from the current phase's task count.
// Pins the bug where only per-phase task progress (2/2) was shown and the
// milestone looked complete when phases remained.
//
// Doneness is the completion record, not the verify verdict — this fixture used
// to be built out of verify.toml verdicts, which is exactly the reading
// completion-record-truth removes.
func TestStatusShowsMilestonePhaseProgress(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "01-a")
	// A milestone toml listing five phases, two of which carry a completion
	// record — one complete, one shipped.
	mustWrite(t, ".dross/milestones/v0.1.toml", `phases = ["01-a", "02-b", "03-c", "04-d", "05-e"]

[milestone]
  version = "v0.1"
  title = "First release"
`)
	recordPhaseStatus(t, "01-a", changes.StatusComplete)
	recordPhaseStatus(t, "02-b", changes.StatusShipped)
	recordPhaseStatus(t, "03-c", "")
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "2/5 phases") {
		t.Errorf("expected milestone phase progress '2/5 phases' (only 01-a and 02-b carry a completion record):\n%s", out)
	}
	if !strings.Contains(out, "First release") {
		t.Errorf("expected milestone title surfaced:\n%s", out)
	}
}

// TestStatusMilestoneIgnoresVerifyVerdict is the c-2 case at the status
// surface: a phase can pass verification and never ship, so a verdict of "pass"
// over a record carrying no completion status is not doneness. The status bar
// counted exactly that until this phase, which is why it read 0/11 on v1.4
// while `dross milestone progress` read 11/11 over the same directories.
func TestStatusMilestoneIgnoresVerifyVerdict(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "verified-only")
	mustWrite(t, ".dross/milestones/v0.1.toml", `phases = ["verified-only"]

[milestone]
  version = "v0.1"
`)
	recordPhaseStatus(t, "verified-only", "")
	mustWrite(t, ".dross/phases/verified-only/verify.toml", "[summary]\n  verdict = \"pass\"\n")

	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "0/1 phases") {
		t.Errorf("a verify verdict is not a completion record — want '0/1 phases':\n%s", out)
	}
}

// TestStatusCountsShippedPhaseDone pins the other half of the same reader: the
// changes.json "shipped" arm counts at the status surface too, on a fixture
// carrying that record and nothing else.
func TestStatusCountsShippedPhaseDone(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "shipped-one")
	mustWrite(t, ".dross/milestones/v0.1.toml", `phases = ["shipped-one"]

[milestone]
  version = "v0.1"
`)
	recordPhaseStatus(t, "shipped-one", changes.StatusShipped)

	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "1/1 phases") {
		t.Errorf("a shipped record is doneness — want '1/1 phases':\n%s", out)
	}
}

// TestStatusMilestoneBreadcrumbDoesNotCount is the inverse of the test this
// replaced. The state.json `completed <slug>` fallback is gone (c-4): history is
// a capped 50-entry window, so a phase read done off a breadcrumb flips back to
// not-done the moment the breadcrumb ages out. A pre-field record is closed by
// `dross phase backfill` writing the durable marker, not by the reader guessing
// — and the status surface has to agree with the other two.
func TestStatusMilestoneBreadcrumbDoesNotCount(t *testing.T) {
	dir := t.TempDir()
	chdir(t, dir)
	scaffoldPhaseWithSpecOnly(t, "old-phase")
	mustWrite(t, ".dross/milestones/v0.1.toml", `phases = ["old-phase"]

[milestone]
  version = "v0.1"
`)
	recordPhaseStatus(t, "old-phase", "")
	touchHistory(t, dir, "completed old-phase")

	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "0/1 phases") {
		t.Errorf("a breadcrumb is not a record — want '0/1 phases':\n%s", out)
	}
}

// recordPhaseStatus scaffolds .dross/phases/<slug>/ and gives it a changes.json.
// An empty status writes the pre-field shape — a record with no status key at
// all, which reads as "unknown", never as done.
func recordPhaseStatus(t *testing.T, slug, status string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(".dross", "phases", slug), 0o755); err != nil {
		t.Fatal(err)
	}
	if status == "" {
		mustWrite(t, filepath.Join(".dross", "phases", slug, changes.File),
			`{"phase":"`+slug+`","tasks":{}}`+"\n")
		return
	}
	if err := changes.SetStatus(".dross", slug, status); err != nil {
		t.Fatal(err)
	}
}

// When the milestone toml is absent (current_milestone set but not scoped),
// status falls back to the bare name with no phase bar — no crash.
func TestStatusMilestoneFallsBackToBareNameWhenNoToml(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "01-a") // sets current_milestone=v0.1, no toml written
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "milestone: v0.1") {
		t.Errorf("expected bare milestone name fallback:\n%s", out)
	}
	if strings.Contains(out, "phases") {
		t.Errorf("no milestone toml = no phase progress bar:\n%s", out)
	}
}

// The actions block is shown only when the spine is idle. These three pin
// c-1 (shown between phases / when verified) and c-3 (suppressed mid-phase).

func TestStatusShowsActionsBetweenPhases(t *testing.T) {
	chdir(t, t.TempDir())
	if err := runCmd(t, Init()); err != nil {
		t.Fatal(err)
	}
	mustRunSet(t, "project.name", "feast")
	mustRunSet(t, "runtime.mode", "native")
	if err := runCmd(t, State(), "set", "current_milestone", "v0.1"); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if !strings.Contains(out, "actions:") {
		t.Errorf("expected actions block between phases:\n%s", out)
	}
	// Fresh repo: no area has run, so each shows "never run" — and now that the
	// commands ship, nothing is "(planned)".
	if !strings.Contains(out, "security") || !strings.Contains(out, "never run") {
		t.Errorf("expected non-spine areas with run-signal text:\n%s", out)
	}
	if strings.Contains(out, "(planned)") {
		t.Errorf("areas whose commands ship must not show (planned):\n%s", out)
	}
}

func TestStatusSuppressesActionsMidPhase(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecAndPlan(t, "01-auth", `[phase]
id = "01-auth"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
`)
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if strings.Contains(out, "actions:") {
		t.Errorf("active phase with a runnable task must not show the actions block:\n%s", out)
	}
}

func TestStatusShowsActionsWhenVerifiedPass(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecAndPlan(t, "01-done", `[phase]
id = "01-done"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
status = "done"
`)
	mustWrite(t, ".dross/phases/01-done/verify.toml", `verdict = "pass"
`)
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	// c-2: a pass is not a ship. Until the phase has shipped the spine still
	// has a step, so status says verified-and-unshipped and keeps the
	// non-spine areas out of the way.
	if !strings.Contains(out, "verified:  01-done passed verify and is not yet shipped") {
		t.Errorf("an unshipped pass must read verified and not yet shipped:\n%s", out)
	}
	if strings.Contains(out, "actions:") {
		t.Errorf("an unshipped pass must not show the actions block:\n%s", out)
	}
}

// TestStatusRecordPendingReadsNotShipped (c-2): a PR whose record push failed
// has not shipped — the pass still reads verified-and-unshipped, with no
// actions block.
func TestStatusRecordPendingReadsNotShipped(t *testing.T) {
	dir := shippedBranchFixture(t)
	clearShippedStatus(t, filepath.Join(dir, ".dross"))
	suggestableShippedFixture(t, dir)

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if !strings.Contains(out, "verified:  x passed verify and is not yet shipped") {
		t.Errorf("a record-pending pass must still read not shipped:\n%s", out)
	}
	if strings.Contains(out, "actions:") {
		t.Errorf("a record-pending pass must not show the actions block:\n%s", out)
	}
}

// TestStatusShippedMarkerRestoresActions (c-2): either shipped marker on its
// own — the tracked record on a fresh clone, or state.json on the machine that
// shipped — ends the verified-and-unshipped reading and brings the actions
// block back.
func TestStatusShippedMarkerRestoresActions(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"record only": func(t *testing.T, dir string) {
			clearShippedStatus(t, filepath.Join(dir, ".dross"))
			mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
				`{"phase":"x","pr":42,"base":"main","status":"shipped","tasks":{}}`)
		},
		"state only": func(t *testing.T, dir string) {},
	}
	for name, mark := range cases {
		t.Run(name, func(t *testing.T) {
			dir := shippedBranchFixture(t)
			mark(t, dir)
			suggestableShippedFixture(t, dir)

			out := captureStdout(t, func() { runCmd(t, Status()) })
			if strings.Contains(out, "verified:") {
				t.Errorf("a shipped phase must not read verified and unshipped:\n%s", out)
			}
			if !strings.Contains(out, "actions:") {
				t.Errorf("a shipped pass must show the actions block:\n%s", out)
			}
		})
	}
}

func TestStatusSuppressesActionsWhenVerifyPending(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecAndPlan(t, "01-pend", `[phase]
id = "01-pend"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
status = "done"
`)
	// Tasks done but no verify.toml yet → verify is a pending spine step, so the
	// non-spine surface must stay suppressed (c-3).
	out := captureStdout(t, func() {
		runCmd(t, Status())
	})
	if strings.Contains(out, "actions:") {
		t.Errorf("verify-pending phase (tasks done, no verify.toml) must suppress the actions block:\n%s", out)
	}
}

func TestStatusSuppressesActionsWhenVerifyNotPass(t *testing.T) {
	for _, verdict := range []string{"", "pending", "partial", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			chdir(t, t.TempDir())
			scaffoldPhaseWithSpecAndPlan(t, "01-v", `[phase]
id = "01-v"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
status = "done"
`)
			mustWrite(t, ".dross/phases/01-v/verify.toml", "verdict = \""+verdict+"\"\n")
			out := captureStdout(t, func() {
				runCmd(t, Status())
			})
			if strings.Contains(out, "actions:") {
				t.Errorf("verdict %q is not pass → actions block must be suppressed:\n%s", verdict, out)
			}
			if strings.Contains(out, "verified:") {
				t.Errorf("verdict %q is not pass → no verified line:\n%s", verdict, out)
			}
		})
	}
}

// renderActionAreas is the pure formatter for the non-spine `actions:` block.
// These two tests pin its contract: unavailable areas are never shown as
// runnable, available areas emit their command.

func TestRenderActionAreasUnavailableShowsPlannedNotRunnable(t *testing.T) {
	lines := renderActionAreas([]areaSignal{
		{area: actionArea{label: "future", command: "/dross-future", available: false}},
	}, time.Now())
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "(planned)") {
		t.Errorf("unavailable area must be marked (planned), not presented as runnable:\n%s", lines[0])
	}
}

func TestRenderActionAreasAvailableEmitsCommand(t *testing.T) {
	lines := renderActionAreas([]areaSignal{
		{area: actionArea{label: "security", command: "/dross-secure", available: true}},
	}, time.Now())
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "/dross-secure") {
		t.Errorf("available area must emit its command line:\n%s", lines[0])
	}
	if strings.Contains(lines[0], "(planned)") {
		t.Errorf("available area must NOT be marked planned:\n%s", lines[0])
	}
}

// TestFormatRunSignal pins c-2's rendering: never-run, a relative "<n>d ago" for
// a past run, and a clamp (no negative/absurd age) for a future timestamp.
func TestFormatRunSignal(t *testing.T) {
	now := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	if got := formatRunSignal(now, time.Time{}); got != "never run" {
		t.Errorf("zero time = %q, want \"never run\"", got)
	}
	if got := formatRunSignal(now, now.Add(-72*time.Hour)); !strings.Contains(got, "3d ago") {
		t.Errorf("3-days-ago = %q, want it to contain \"3d ago\"", got)
	}
	future := formatRunSignal(now, now.Add(48*time.Hour))
	if strings.Contains(future, "-") || strings.Contains(future, "ago") && strings.Contains(future, "-") {
		t.Errorf("future last_run rendered a negative age: %q", future)
	}
	if future != "last run just now" {
		t.Errorf("future last_run = %q, want the clamped \"last run just now\"", future)
	}
}

// TestRankAreas pins c-1's ordering: never-run first (stable catalog order),
// then ran areas oldest-last-run first, with ties keeping catalog order.
func TestRankAreas(t *testing.T) {
	now := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	in := []areaSignal{
		{area: actionArea{label: "security"}, lastRun: now.Add(-5 * 24 * time.Hour)},
		{area: actionArea{label: "quality"}}, // never run
		{area: actionArea{label: "tech-debt"}, lastRun: now.Add(-1 * 24 * time.Hour)},
	}
	got := rankAreas(in)
	order := []string{got[0].area.label, got[1].area.label, got[2].area.label}
	want := []string{"quality", "security", "tech-debt"} // never-run, then 5d, then 1d
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("rank order = %v, want %v", order, want)
		}
	}

	// Tie-break: two never-run areas keep catalog order; identical timestamps too.
	tie := []areaSignal{
		{area: actionArea{label: "a"}},
		{area: actionArea{label: "b"}},
	}
	if r := rankAreas(tie); r[0].area.label != "a" || r[1].area.label != "b" {
		t.Errorf("never-run tie did not preserve catalog order: %v", []string{r[0].area.label, r[1].area.label})
	}
}

// TestStatusActionsRankedAndSignalled pins c-1+c-2 end to end: with security=5d,
// quality=never, tech-debt=1d, the idle actions block lists quality, then
// security, then tech-debt, each line carrying its run-signal text.
func TestStatusActionsRankedAndSignalled(t *testing.T) {
	dir := t.TempDir()
	chdir(t, dir)
	scaffoldPhaseWithSpecAndPlan(t, "01-done", `[phase]
id = "01-done"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
status = "done"
`)
	mustWrite(t, ".dross/phases/01-done/verify.toml", "verdict = \"pass\"\n")
	markIdleShipped(t)

	root := filepath.Join(dir, ".dross")
	now := time.Now().UTC()
	stampArea(t, root, "security", now.Add(-5*24*time.Hour))
	stampArea(t, root, "techdebt", now.Add(-1*24*time.Hour))
	// quality: leave unstamped → never run.

	out := captureStdout(t, func() { runCmd(t, Status()) })

	qi, si, ti := strings.Index(out, "quality"), strings.Index(out, "security"), strings.Index(out, "tech-debt")
	if qi < 0 || si < 0 || ti < 0 {
		t.Fatalf("an area is missing from the actions block:\n%s", out)
	}
	if !(qi < si && si < ti) {
		t.Fatalf("ranking order wrong (want quality < security < tech-debt):\n%s", out)
	}
	if !strings.Contains(out, "never run") || !strings.Contains(out, "5d ago") || !strings.Contains(out, "1d ago") {
		t.Fatalf("actions block missing run-signal text:\n%s", out)
	}
}

// TestStatusSignalPruneProof pins the prune-proof contract: with no run dirs left
// but state.toml retaining last_run, the area still renders "last run …", never
// "never run".
func TestStatusSignalPruneProof(t *testing.T) {
	dir := t.TempDir()
	chdir(t, dir)
	scaffoldPhaseWithSpecAndPlan(t, "01-done", `[phase]
id = "01-done"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
status = "done"
`)
	mustWrite(t, ".dross/phases/01-done/verify.toml", "verdict = \"pass\"\n")
	markIdleShipped(t)

	root := filepath.Join(dir, ".dross")
	// Stamp tech-debt but create NO run dirs under .dross/techdebt — simulating
	// pruned run dirs with the durable state.toml still present.
	stampArea(t, root, "techdebt", time.Now().UTC().Add(-2*24*time.Hour))

	out := captureStdout(t, func() { runCmd(t, Status()) })
	line := actionLine(t, out, "tech-debt")
	if !strings.Contains(line, "last run") || strings.Contains(line, "never run") {
		t.Fatalf("pruned-run-dir tech-debt line should read 'last run', got %q", line)
	}
}

// TestTechdebtSkillPairPresent pins c-7's asset half directly: both the
// dross-techdebt command shim and its prompt body exist. The parity test alone
// would still pass if BOTH files were deleted — this pin fails then.
func TestTechdebtSkillPairPresent(t *testing.T) {
	root := repoRootFromTest(t)
	cmds := mdNamesIn(t, filepath.Join(root, "assets", "commands"), "dross-")
	prompts := mdNamesIn(t, filepath.Join(root, "assets", "prompts"), "")
	if !cmds["techdebt"] {
		t.Error("assets/commands/dross-techdebt.md is missing")
	}
	if !prompts["techdebt"] {
		t.Error("assets/prompts/techdebt.md is missing")
	}
}

// TestActionCatalogAllSlashCommands pins c-7's repoint: every actionCatalog
// command is a slash command — no bare CLI string remains in the actions line.
func TestActionCatalogAllSlashCommands(t *testing.T) {
	for _, a := range actionCatalog {
		if !strings.HasPrefix(a.command, "/") {
			t.Errorf("area %q command %q must start with '/'", a.label, a.command)
		}
	}
}

// TestStatusTechdebtActionRendersSlashCommand pins the rendered actions line for
// a stamped techdebt store: it must carry the runnable slash command plus its
// run signal.
func TestStatusTechdebtActionRendersSlashCommand(t *testing.T) {
	dir := t.TempDir()
	chdir(t, dir)
	scaffoldPhaseWithSpecAndPlan(t, "01-done", `[phase]
id = "01-done"
[[task]]
id = "t-1"
wave = 1
title = "schema"
files = ["x.ts"]
covers = ["c-1"]
status = "done"
`)
	mustWrite(t, ".dross/phases/01-done/verify.toml", "verdict = \"pass\"\n")
	markIdleShipped(t)

	root := filepath.Join(dir, ".dross")
	stampArea(t, root, "techdebt", time.Now().UTC().Add(-2*24*time.Hour))

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if !strings.Contains(out, "/dross-techdebt · last run") {
		t.Fatalf("stamped techdebt actions line must contain \"/dross-techdebt · last run\", got:\n%s", out)
	}
}

// TestActionAreaCommandsResolve pins c-3's no-dead-command guard: every available
// area's command resolves to a real surface — a slash command's assets file, or a
// CLI command registered on the root in main.go.
func TestActionAreaCommandsResolve(t *testing.T) {
	repo := repoRootFromTest(t)
	mainGo, err := os.ReadFile(filepath.Join(repo, "cmd", "dross", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range actionCatalog {
		if !a.available {
			continue
		}
		switch {
		case strings.HasPrefix(a.command, "/"):
			name := strings.TrimPrefix(a.command, "/")
			p := filepath.Join(repo, "assets", "commands", name+".md")
			if _, err := os.Stat(p); err != nil {
				t.Errorf("area %q points at %q but %s is missing", a.label, a.command, p)
			}
		case strings.HasPrefix(a.command, "dross "):
			sub := strings.TrimPrefix(a.command, "dross ")
			fn := "cmd." + strings.ToUpper(sub[:1]) + sub[1:] + "()"
			if !strings.Contains(string(mainGo), fn) {
				t.Errorf("area %q points at %q but %s is not registered in main.go", a.label, a.command, fn)
			}
		default:
			t.Errorf("area %q has unrecognized command form %q", a.label, a.command)
		}
	}
}

// stampArea writes a state.toml under .dross/<area>/ with the given last_run.
func stampArea(t *testing.T, root, area string, lr time.Time) {
	t.Helper()
	dir := filepath.Join(root, area)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := findings.SaveStore(filepath.Join(dir, "state.toml"), &findings.Store{LastRun: lr}); err != nil {
		t.Fatal(err)
	}
}

// actionLine returns the first output line containing label, failing if none.
func actionLine(t *testing.T, out, label string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, label) {
			return l
		}
	}
	t.Fatalf("no %q line in:\n%s", label, out)
	return ""
}

// ---- helpers ----

// markIdleShipped reads the current phase as shipped, so a passing phase with
// nothing runnable leaves the spine idle and the actions block shows (c-2: a
// pass alone still has the ship ahead of it).
func markIdleShipped(t *testing.T) {
	t.Helper()
	if err := runCmd(t, State(), "set", "current_phase_status", "shipped"); err != nil {
		t.Fatalf("set current_phase_status: %v", err)
	}
}

func scaffoldPhaseWithSpecOnly(t *testing.T, phaseID string) {
	t.Helper()
	if err := runCmd(t, Init()); err != nil {
		t.Fatal(err)
	}
	mustRunSet(t, "project.name", "x")
	mustRunSet(t, "runtime.mode", "native")
	if err := runCmd(t, State(), "set", "current_milestone", "v0.1"); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(t, State(), "set", "current_phase", phaseID); err != nil {
		t.Fatal(err)
	}
	dir := ".dross/phases/" + phaseID
	mustWrite(t, dir+"/spec.toml", `[phase]
id = "`+phaseID+`"
title = "x"
[[criteria]]
id = "c-1"
text = "x"
`)
}

func scaffoldPhaseWithSpecAndPlan(t *testing.T, phaseID, planTOML string) {
	t.Helper()
	scaffoldPhaseWithSpecOnly(t, phaseID)
	mustWrite(t, ".dross/phases/"+phaseID+"/plan.toml", planTOML)
}

// shippedBranchFixture builds the shipped-but-unmerged window: origin/main is a
// baseline, local HEAD sits on phase/x carrying real work plus the PR record
// `dross ship` writes, and machine-local state reads current_phase=x /
// current_phase_status=shipped — exactly what ship leaves behind now that it no
// longer claims completion. Leaves the working copy on phase/x.
func shippedBranchFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	remoteDir := t.TempDir()
	mustGit(t, remoteDir, "init", "-q", "--bare", "-b", "main")
	gitInit(t, dir, remoteDir)
	chdir(t, dir)

	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	if err := runCmd(t, Project(), "set", "repo.git_main_branch", "main"); err != nil {
		t.Fatal(err)
	}

	// Baseline on main, pushed to origin. The phase branch's work is the thing
	// that must be absent from origin/<base> — the check is a local ref
	// comparison, not a read of a state.json that no commit carries.
	mustWrite(t, filepath.Join(dir, "README.md"), "base\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "chore: baseline")
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")
	mustGit(t, dir, "fetch", "-q", "origin")

	mustGit(t, dir, "checkout", "-q", "-b", "phase/x")
	mustWrite(t, filepath.Join(dir, "src/x.ts"), "export const x = 1\n")
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","pr":42,"base":"main","tasks":{}}`)
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "feat(x): work + PR record")

	root := filepath.Join(dir, ".dross")
	st, _ := state.Load(filepath.Join(root, state.File))
	st.CurrentPhase = "x"
	st.CurrentPhaseStatus = "shipped"
	st.Touch("shipped x")
	if err := st.Save(filepath.Join(root, state.File)); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestStatusReportsShippedNotStale (c-6): a shipped-but-unmerged phase is a
// correct, deliberate state now — ship leaves current_phase set and only a
// confirmed merge clears it — so status names the open PR instead of warning
// that the state is stale. The `stale:` line's completed-breadcrumb trigger is
// unreachable once complete is the sole writer of that record; restoring it
// would fire the old warning here.
func TestStatusReportsShippedNotStale(t *testing.T) {
	shippedBranchFixture(t)

	out := captureStdout(t, func() { runCmd(t, Status()) })

	if !strings.Contains(out, "shipped:") {
		t.Errorf("expected a shipped: line on a shipped-but-unmerged phase branch:\n%s", out)
	}
	if !strings.Contains(out, "phase/x") {
		t.Errorf("the shipped line should name the branch:\n%s", out)
	}
	if !strings.Contains(out, "#42") {
		t.Errorf("the shipped line should name the open PR:\n%s", out)
	}
	if !strings.Contains(out, "origin/main") {
		t.Errorf("the shipped line should name the base it waits on:\n%s", out)
	}
	if strings.Contains(out, "stale:") {
		t.Errorf("a shipped phase is not stale:\n%s", out)
	}
	// The phase block itself reads shipped, not done.
	if !strings.Contains(out, "phase:     x (shipped)") {
		t.Errorf("the phase line should carry the shipped status:\n%s", out)
	}

	t.Run("merged on origin, complete not yet run", func(t *testing.T) {
		// The post-merge/pre-complete window this phase deliberately makes
		// reachable and long-lived. Dropping the merged-check would print a
		// shipped: line saying a PR that already landed is still waiting.
		dir := shippedBranchFixture(t)
		mustGit(t, dir, "checkout", "-q", "main")
		mustGit(t, dir, "merge", "-q", "--squash", "phase/x")
		mustGit(t, dir, "commit", "-q", "-m", "feat(squash): x")
		mustGit(t, dir, "push", "-q", "origin", "main")
		mustGit(t, dir, "fetch", "-q", "origin")
		mustGit(t, dir, "checkout", "-q", "phase/x")

		out := captureStdout(t, func() { runCmd(t, Status()) })
		if strings.Contains(out, "shipped:") {
			t.Errorf("a squash-merged PR has landed — status must not say it is still waiting:\n%s", out)
		}
	})

	t.Run("plainly merged onto origin", func(t *testing.T) {
		dir := shippedBranchFixture(t)
		mustGit(t, dir, "push", "-q", "origin", "phase/x:main")
		mustGit(t, dir, "fetch", "-q", "origin")
		out := captureStdout(t, func() { runCmd(t, Status()) })
		if strings.Contains(out, "shipped:") {
			t.Errorf("no waiting-on-merge line when origin/main carries the branch:\n%s", out)
		}
	})

	t.Run("on main", func(t *testing.T) {
		dir := shippedBranchFixture(t)
		mustGit(t, dir, "checkout", "-q", "main")
		out := captureStdout(t, func() { runCmd(t, Status()) })
		if strings.Contains(out, "shipped:") {
			t.Errorf("the line is scoped to a phase branch, not main:\n%s", out)
		}
	})
}

// clearShippedStatus drops the shipped status from machine-local state, leaving
// changes.json's PR number as the only signal. Asserts the removal took, so a
// fixture change can't quietly turn the test below back into the both-signals
// case it exists to escape.
func clearShippedStatus(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, state.File)
	st, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st.CurrentPhaseStatus = ""
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	if st.CurrentPhaseStatus == "shipped" {
		t.Fatal("precondition: the shipped status should be gone")
	}
}

// TestStatusShippedFromPRRecordAlone: changes.json is the TRACKED half of the
// signal — it rides on the phase branch, where the machine-local state.json
// cannot. Any machine that did not run the ship itself (a fresh clone, a
// second workstation) has exactly this shape: a record reading shipped and no
// state. Seeding both lets Go short-circuit the guard's first term and leave
// the record path unexecuted, so dropping the state half is what forces it to
// answer.
func TestStatusShippedFromPRRecordAlone(t *testing.T) {
	dir := shippedBranchFixture(t)
	clearShippedStatus(t, filepath.Join(dir, ".dross"))
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","pr":42,"base":"main","status":"shipped","tasks":{}}`)

	out := captureStdout(t, func() { runCmd(t, Status()) })

	if !strings.Contains(out, "shipped:") {
		t.Errorf("changes.json pr=42 alone must raise the line:\n%s", out)
	}
	if !strings.Contains(out, "#42") {
		t.Errorf("the shipped line should name the open PR:\n%s", out)
	}
}

// suggestableShippedFixture fills in what suggestNext walks before it reaches
// the merge consult — project name and runtime mode, a milestone, and a
// spec/plan/verify trio reading done+pass — so a shippedBranchFixture can be
// asked for its next step rather than for /dross-init or /dross-spec.
func suggestableShippedFixture(t *testing.T, dir string) {
	t.Helper()
	mustRunSet(t, "project.name", "test-app")
	mustRunSet(t, "runtime.mode", "native")
	if err := runCmd(t, State(), "set", "current_milestone", "v1.0"); err != nil {
		t.Fatal(err)
	}
	pdir := filepath.Join(dir, ".dross", "phases", "x")
	mustWrite(t, filepath.Join(pdir, "spec.toml"), "[phase]\n  id = \"x\"\n  title = \"x\"\n")
	mustWrite(t, filepath.Join(pdir, "plan.toml"), `[phase]
id = "x"
[[task]]
id = "t-1"
wave = 1
title = "work"
files = ["src/x.ts"]
covers = ["c-1"]
status = "done"
`)
	mustWrite(t, filepath.Join(pdir, "verify.toml"), "[verify]\nphase = \"x\"\nverdict = \"pass\"\n")
}

// TestStatusRecordPendingNamesRetry (c-2): a PR number with neither marker
// reading shipped is the shipped_timing window — the PR opened, the push
// carrying its record failed. Status must not call it shipped (that sends the
// user to merge a PR whose record never reached origin); it names the retry.
// Before this phase the line keyed on pr != 0 alone and printed shipped here.
func TestStatusRecordPendingNamesRetry(t *testing.T) {
	dir := shippedBranchFixture(t)
	clearShippedStatus(t, filepath.Join(dir, ".dross"))
	suggestableShippedFixture(t, dir)

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if strings.Contains(out, "shipped:") {
		t.Errorf("an unpushed record is not shipped:\n%s", out)
	}
	if !strings.Contains(out, "re-run `dross ship x`") {
		t.Errorf("status must name the retry:\n%s", out)
	}
	if !strings.Contains(out, "#42") {
		t.Errorf("the pending line should name the open PR:\n%s", out)
	}

	got := suggestFor(t, dir)
	if !strings.Contains(got, "dross ship x") {
		t.Errorf("next step must be the ship retry, got:\n%s", got)
	}
	if strings.Contains(got, "merge the open PR") {
		t.Errorf("a PR whose record is not on origin must not be advised to merge:\n%s", got)
	}
}

// TestStatusLegacyStateShippedOutranksMissingRecordStatus: a record written
// before Status existed carries a PR number and nothing else. On the machine
// that shipped it, state.json still reads shipped — and that outranks the
// missing record status, so the phase keeps reading shipped. A pending shape
// that ignores state fails here.
func TestStatusLegacyStateShippedOutranksMissingRecordStatus(t *testing.T) {
	dir := shippedBranchFixture(t)
	suggestableShippedFixture(t, dir)
	// Fixture precondition: pr 42, no status, state shipped.
	ch, err := changes.Load(changes.FilePath(filepath.Join(dir, ".dross"), "x"), "x")
	if err != nil || ch.PR != 42 || ch.Status != "" {
		t.Fatalf("fixture must carry pr 42 and no status, got %+v (%v)", ch, err)
	}

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if !strings.Contains(out, "shipped:") {
		t.Errorf("state shipped must outrank a missing record status:\n%s", out)
	}
	if strings.Contains(out, "re-run `dross ship x`") {
		t.Errorf("a legacy shipped phase must not be told to re-ship:\n%s", out)
	}
	if got := suggestFor(t, dir); strings.Contains(got, "dross ship x") {
		t.Errorf("next step must not be the ship retry on a legacy shipped phase:\n%s", got)
	}
}

// TestStatusCompleteRecordSuppressesBothLines (control): a complete record
// closes the question — neither the shipped line nor the retry fires.
func TestStatusCompleteRecordSuppressesBothLines(t *testing.T) {
	dir := shippedBranchFixture(t)
	clearShippedStatus(t, filepath.Join(dir, ".dross"))
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","pr":42,"base":"main","status":"complete","tasks":{}}`)

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if strings.Contains(out, "shipped:") || strings.Contains(out, "pending:") {
		t.Errorf("a complete record must suppress both lines:\n%s", out)
	}
}

// TestStatusNoShippedWithoutEitherSignal (false-positive control): with neither
// the shipped status nor a PR number the branch was never shipped — it is
// ordinary mid-phase work — so status must stay silent. Without this the test
// above would pass just as well for a fallback that returned true regardless of
// what changes.json holds.
func TestStatusNoShippedWithoutEitherSignal(t *testing.T) {
	dir := shippedBranchFixture(t)
	clearShippedStatus(t, filepath.Join(dir, ".dross"))
	// A changes.json with no PR number is the mid-work shape `dross execute`
	// writes; `dross ship` is what folds the number in.
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","base":"main","tasks":{}}`)

	out := captureStdout(t, func() { runCmd(t, Status()) })

	if strings.Contains(out, "shipped:") {
		t.Errorf("an unshipped phase branch must not raise the line:\n%s", out)
	}
}

// TestStatusSilentAfterCompletion (c-6): once complete has run — current_phase
// cleared, the phase's record marked complete — status says nothing about
// shipping or staleness. The old warning keyed on the same signal, so keeping
// it fires here on a phase that is finished.
func TestStatusSilentAfterCompletion(t *testing.T) {
	dir := shippedBranchFixture(t)
	path := filepath.Join(dir, ".dross", state.File)
	st, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st.CurrentPhase = ""
	st.CurrentPhaseStatus = ""
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","pr":42,"base":"main","status":"complete","tasks":{}}`)

	out := captureStdout(t, func() { runCmd(t, Status()) })

	if strings.Contains(out, "shipped:") {
		t.Errorf("a completed phase is not waiting on a merge:\n%s", out)
	}
	if strings.Contains(out, "stale:") {
		t.Errorf("a completed phase is not stale:\n%s", out)
	}
}

// TestStatusNextStepAfterShip (c-6): with current_phase left set after ship, the
// verdict-pass + recorded-changes branch of suggestNext advises `/dross-ship` on
// a phase whose PR is already open — printed directly under the shipped: line
// naming it. The shipped status has to route past that branch.
func TestStatusNextStepAfterShip(t *testing.T) {
	dir := shippedBranchFixture(t)
	mustRunSet(t, "project.name", "x")
	mustRunSet(t, "runtime.mode", "native")
	if err := runCmd(t, State(), "set", "current_milestone", "v0.1"); err != nil {
		t.Fatal(err)
	}
	// The exact shape suggestNext's verdict-pass branch reads: spec + plan with
	// nothing runnable, a pass verdict, and recorded changes.
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/spec.toml"), `[phase]
id = "x"
title = "x"
[[criteria]]
id = "c-1"
text = "x"
`)
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/plan.toml"), `[phase]
id = "x"
[[task]]
id = "t-1"
wave = 1
title = "done"
status = "done"
`)
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/verify.toml"), `[verify]
verdict = "pass"
`)
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","pr":42,"base":"main","tasks":{"t-1":{"files":["src/x.ts"]}}}`)

	out := captureStdout(t, func() { runCmd(t, Status()) })

	if strings.Contains(out, "/dross-ship") {
		t.Errorf("must not advise re-shipping a phase whose PR is already open:\n%s", out)
	}
	if !strings.Contains(out, "dross phase complete") {
		t.Errorf("the next step is the merge, then complete:\n%s", out)
	}
}

// TestStatusTopologyLineAlways (c-5): the branch line is a STANDING answer, not
// a completion-time message that scrolls away. The doubt it settles — is this
// milestone branch correct-by-design or stuck? — is felt at any point in a
// session, so the line is unconditional: mid-phase, between phases, and in a
// repo with no origin at all.
func TestStatusTopologyLineAlways(t *testing.T) {
	t.Run("on a phase branch mid-milestone", func(t *testing.T) {
		dir := shippedBranchFixture(t)
		if err := runCmd(t, State(), "set", "current_milestone", "v1.2"); err != nil {
			t.Fatal(err)
		}
		// A milestone branch two commits ahead of main.
		mustGit(t, dir, "branch", "milestone/v1.2", "main")
		mustGit(t, dir, "checkout", "-q", "milestone/v1.2")
		for _, n := range []string{"a", "b"} {
			mustWrite(t, filepath.Join(dir, "ms-"+n+".txt"), n+"\n")
			mustGit(t, dir, "add", ".")
			mustGit(t, dir, "commit", "-q", "-m", "feat: milestone work "+n)
		}
		mustGit(t, dir, "checkout", "-q", "phase/x")

		out := captureStdout(t, func() { runCmd(t, Status()) })
		if !strings.Contains(out, "branch:") {
			t.Fatalf("expected the standing branch line:\n%s", out)
		}
		if !strings.Contains(out, "milestone/v1.2") {
			t.Errorf("the branch line should name the work branch:\n%s", out)
		}
		if !strings.Contains(out, "2 commits on milestone/v1.2, not yet on main") {
			t.Errorf("the branch line should carry the commit count and the not-yet-on-main clause:\n%s", out)
		}
	})

	t.Run("between phases on the milestone branch", func(t *testing.T) {
		dir := shippedBranchFixture(t)
		if err := runCmd(t, State(), "set", "current_milestone", "v1.2"); err != nil {
			t.Fatal(err)
		}
		if err := runCmd(t, State(), "set", "current_phase", ""); err != nil {
			t.Fatal(err)
		}
		mustGit(t, dir, "branch", "milestone/v1.2", "main")
		mustGit(t, dir, "checkout", "-q", "milestone/v1.2")
		mustWrite(t, filepath.Join(dir, "ms.txt"), "x\n")
		mustGit(t, dir, "add", ".")
		mustGit(t, dir, "commit", "-q", "-m", "feat: milestone work")

		var err error
		out := captureStdout(t, func() { err = runCmd(t, Status()) })
		if err != nil {
			t.Fatalf("status between phases should succeed: %v", err)
		}
		// Gating the line behind "only when a phase is active" fails here.
		if !strings.Contains(out, "branch:") {
			t.Errorf("the branch line must print between phases too:\n%s", out)
		}
		if !strings.Contains(out, "milestone/v1.2") {
			t.Errorf("the branch line should name the milestone branch:\n%s", out)
		}
	})

	t.Run("no origin", func(t *testing.T) {
		dir := shippedBranchFixture(t)
		mustGit(t, dir, "remote", "remove", "origin")
		mustGit(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
		t.Setenv("GITHUB_TOKEN", "")

		var err error
		out := captureStdout(t, func() { err = runCmd(t, Status()) })
		if err != nil {
			t.Fatalf("status with no origin should still succeed: %v", err)
		}
		if !strings.Contains(out, "branch:") {
			t.Errorf("the branch line must degrade, not disappear, with no origin:\n%s", out)
		}
		// …and with no base to compare against, no merge claim is made.
		if strings.Contains(out, "shipped:") {
			t.Errorf("with no origin there is no base to compare against — stay silent:\n%s", out)
		}
	})
}

// TestStatusCover_HumanizeAgeBuckets pins humanizeAge across its three buckets
// and both threshold boundaries. Kills the CONDITIONALS_BOUNDARY /
// CONDITIONALS_NEGATION mutants on the `d < time.Hour` and `d < 24*time.Hour`
// switch guards, plus the ARITHMETIC_BASE on `24*time.Hour` (a mutated `24 /
// time.Hour` collapses to 0, so the hours bucket would fall through to days).
func TestStatusCover_HumanizeAgeBuckets(t *testing.T) {
	cases := []struct {
		name string
		d    time.Duration
		want string
	}{
		{"minutes", 30 * time.Minute, "30m ago"},
		// Exactly one hour: `<` (not `<=`) means this is NOT minutes; it is the
		// hours bucket -> "1h ago". A `<=` boundary mutant would render "60m ago".
		{"one-hour-boundary", time.Hour, "1h ago"},
		{"hours", 5 * time.Hour, "5h ago"},
		// Exactly 24h: `<` (not `<=`) means this is NOT hours; it is days ->
		// "1d ago". A `<=` boundary mutant would render "24h ago".
		{"one-day-boundary", 24 * time.Hour, "1d ago"},
		{"days", 72 * time.Hour, "3d ago"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := humanizeAge(tc.d); got != tc.want {
				t.Errorf("humanizeAge(%v) = %q, want %q", tc.d, got, tc.want)
			}
		})
	}
}

// TestStatusCover_RenderActionAreasPlannedBranch drives the two lower switch
// arms of renderActionAreas. An available area with a command renders
// "<cmd> · <signal>" (line 441); an unavailable area that still carries a
// command renders "<cmd> (planned)" (line 443) — distinct from the bare
// "(planned)" a command-less area gets. Kills the CONDITIONALS_NEGATION mutants
// on both `!= ""` guards.
func TestStatusCover_RenderActionAreasPlannedBranch(t *testing.T) {
	now := time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
	lines := renderActionAreas([]areaSignal{
		{area: actionArea{label: "sec", command: "/dross-secure", available: true}, lastRun: now.Add(-90 * time.Minute)},
		{area: actionArea{label: "planned-cmd", command: "dross future", available: false}},
		{area: actionArea{label: "bare", command: "", available: false}},
	}, now)
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d: %v", len(lines), lines)
	}
	// Line 441: available + command -> runnable command with a run signal, no "(planned)".
	if !strings.Contains(lines[0], "/dross-secure · last run") || strings.Contains(lines[0], "(planned)") {
		t.Errorf("available area must render command + signal, not planned:\n%s", lines[0])
	}
	// Line 443: unavailable but command != "" -> "<cmd> (planned)".
	if !strings.Contains(lines[1], "dross future (planned)") {
		t.Errorf("unavailable area with a command must render \"<cmd> (planned)\":\n%s", lines[1])
	}
	// default: no command -> bare "(planned)" with no command prefix.
	if !strings.Contains(lines[2], "(planned)") || strings.Contains(lines[2], "dross future") {
		t.Errorf("command-less area must render bare (planned):\n%s", lines[2])
	}
}

// TestStatusCover_ProgressBarEmptyTotal exercises the total==0 branch of
// progressBar (line 499), which returns an all-dots bar of the requested width.
func TestStatusCover_ProgressBarEmptyTotal(t *testing.T) {
	if got := progressBar(0, 0, 5); got != "[·····]" {
		t.Errorf("progressBar(0,0,5) = %q, want %q", got, "[·····]")
	}
	// A non-zero total must NOT take the empty-total branch — proves the guard
	// actually gates the all-dots return.
	if got := progressBar(2, 4, 4); got != "[██··]" {
		t.Errorf("progressBar(2,4,4) = %q, want %q", got, "[██··]")
	}
}

// --- status nag vs healed verifies (verify-auto-finalize c-4) ---

// TestStatusNagSkipsResolvedFinalizedVerify: a phase whose verify.toml
// verdict is resolved (and marker-finalized, as after a gate heal) must
// not appear in status' unfinalized-verdicts nag; a genuinely pending
// one must.
func TestStatusNagSkipsResolvedFinalizedVerify(t *testing.T) {
	chdir(t, t.TempDir())
	scaffoldPhaseWithSpecOnly(t, "01-x")
	mustWrite(t, ".dross/phases/01-x/verify.toml", `[verify]
phase = "01-x"
verdict = "pass"
finalized = true
`)
	out := captureStdout(t, func() {
		if err := runCmd(t, Status()); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	if strings.Contains(out, "unfinalized verdict") {
		t.Errorf("healed phase must not be nagged:\n%s", out)
	}

	// Flip to a genuinely pending verdict — the nag must appear.
	mustWrite(t, ".dross/phases/01-x/verify.toml", `[verify]
phase = "01-x"
verdict = "pending"
`)
	out = captureStdout(t, func() {
		if err := runCmd(t, Status()); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	if !strings.Contains(out, "unfinalized verdict") {
		t.Errorf("pending verdict should be nagged:\n%s", out)
	}
}

// TestStatusPromptDoesNotAttributeBacklogSolelyToSpec: the someday backlog is
// fed by `dross deferred add` and survivor routing too, so status.md's inbox
// nudge must stop naming /dross-spec as its only source.
func TestStatusPromptDoesNotAttributeBacklogSolelyToSpec(t *testing.T) {
	content := promptDocText(t, "status.md")
	if strings.Contains(content, "ideas punted in /dross-spec and never routed") {
		t.Error("status.md still attributes the someday backlog solely to /dross-spec")
	}
	if !strings.Contains(content, "dross deferred add") {
		t.Error("status.md does not name `dross deferred add` as a source of someday items")
	}
}

// --- phaseMergeState: the phase-id-keyed merge oracle (t-2) -----------------

// mergeOracleFixture builds a real repo with a pushed `main` on a bare origin
// and one `phase/<slug>` branch carrying a commit, then leaves HEAD on main —
// where the SessionStart hook actually runs. Returns the repo dir; the dross
// root is dir/.dross.
func mergeOracleFixture(t *testing.T, slug string) string {
	t.Helper()
	dir := t.TempDir()
	remote := t.TempDir()
	mustGit(t, remote, "init", "-q", "--bare", "-b", "main")
	gitInit(t, dir, remote)

	mustWrite(t, filepath.Join(dir, "README.md"), "base\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "chore: baseline")
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")

	mustGit(t, dir, "checkout", "-q", "-b", "phase/"+slug)
	mustWrite(t, filepath.Join(dir, slug+".txt"), "work\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "feat("+slug+"): work")
	mustGit(t, dir, "checkout", "-q", "main")
	return dir
}

// writeOracleChanges writes the phase's changes.json with a PR number, base
// and status. A shipped ship writes pr + status="shipped" together; pr with
// an empty status is the record-pending shape (or a legacy pre-status record).
func writeOracleChanges(t *testing.T, dir, slug string, pr int, base, status string) {
	t.Helper()
	body := fmt.Sprintf(`{"phase":%q,"pr":%d,"base":%q,"status":%q,"tasks":{}}`, slug, pr, base, status)
	mustWrite(t, filepath.Join(dir, ".dross", "phases", slug, "changes.json"), body)
}

func oracleState(t *testing.T, dir, slug string) string {
	t.Helper()
	return phaseMergeState(filepath.Join(dir, ".dross"), dir, slug, "main")
}

// TestPhaseMergeStateKeysOnThePhaseNotHEAD is the load-bearing case for the
// oracle's reason to exist. HEAD is main throughout — a fresh session's normal
// state — and the phase branch is not checked out. shippedUnmergedPhase reads
// HEAD first and answers ok=false here; the oracle must still see the merge.
func TestPhaseMergeStateKeysOnThePhaseNotHEAD(t *testing.T) {
	dir := mergeOracleFixture(t, "auth")
	writeOracleChanges(t, dir, "auth", 42, "main", "shipped")
	mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge auth", "phase/auth")
	mustGit(t, dir, "push", "-q", "origin", "main")

	if got := mustGit(t, dir, "symbolic-ref", "--short", "HEAD"); got != "main" {
		t.Fatalf("fixture must run from main, got %q", got)
	}
	if got := oracleState(t, dir, "auth"); got != mergeMerged {
		t.Errorf("phaseMergeState from main = %q, want %q", got, mergeMerged)
	}
}

// TestPhaseMergeStateNoPRIsItsOwnAnswer: a phase that never opened a PR has
// nothing to be merged or unmerged. Folding it into open would advise a merge
// that does not exist; folding it into merged would claim one that never
// happened. The fixture's branch is genuinely unmerged, so a no-PR case that
// leaked into the ancestry logic would come back `open`.
func TestPhaseMergeStateNoPRIsItsOwnAnswer(t *testing.T) {
	dir := mergeOracleFixture(t, "auth")
	writeOracleChanges(t, dir, "auth", 0, "main", "")
	if got := oracleState(t, dir, "auth"); got != mergeNoPR {
		t.Errorf("phaseMergeState with no recorded PR = %q, want %q", got, mergeNoPR)
	}
	// And a phase with no record at all is unknown, not no-PR: an unreadable
	// record is missing evidence, never a fact about the PR.
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "garbled", "changes.json"), "{not json")
	if got := oracleState(t, dir, "garbled"); got != mergeUnknown {
		t.Errorf("phaseMergeState over an unreadable record = %q, want %q", got, mergeUnknown)
	}
}

// TestPhaseMergeStateOpenNeedsAPositiveObservation pins the one arm that is a
// claim rather than a fallback: open is reported only when the branch is really
// not on origin/<base>.
func TestPhaseMergeStateOpenNeedsAPositiveObservation(t *testing.T) {
	dir := mergeOracleFixture(t, "auth")
	writeOracleChanges(t, dir, "auth", 42, "main", "shipped")
	if got := oracleState(t, dir, "auth"); got != mergeOpen {
		t.Errorf("phaseMergeState with an unmerged branch = %q, want %q", got, mergeOpen)
	}
}

// TestPhaseMergeStateUncertaintyIsAlwaysUnknown walks every path that is not a
// positive observation. Each of these collapsing into open would have the
// re-entry line advise a merge on a phase it knows nothing about; collapsing
// into merged would advise a completion for work that may never have landed.
func TestPhaseMergeStateUncertaintyIsAlwaysUnknown(t *testing.T) {
	t.Run("missing origin base ref", func(t *testing.T) {
		dir := mergeOracleFixture(t, "auth")
		// A base recorded as a milestone branch that was never pushed.
		writeOracleChanges(t, dir, "auth", 42, "milestone/v9", "shipped")
		if got := oracleState(t, dir, "auth"); got != mergeUnknown {
			t.Errorf("phaseMergeState with no origin/milestone/v9 = %q, want %q", got, mergeUnknown)
		}
	})

	t.Run("deleted phase branch", func(t *testing.T) {
		dir := mergeOracleFixture(t, "auth")
		writeOracleChanges(t, dir, "auth", 42, "main", "shipped")
		// `dross phase complete` deletes the branch on the way out; a fresh
		// clone never had it. Neither is evidence the PR is still open.
		mustGit(t, dir, "branch", "-D", "phase/auth")
		if got := oracleState(t, dir, "auth"); got != mergeUnknown {
			t.Errorf("phaseMergeState with no local phase branch = %q, want %q", got, mergeUnknown)
		}
	})

	t.Run("base past the squash scan limit", func(t *testing.T) {
		dir := mergeOracleFixture(t, "auth")
		writeOracleChanges(t, dir, "auth", 42, "main", "shipped")
		for i := 0; i <= staleSquashScanLimit; i++ {
			mustWrite(t, filepath.Join(dir, fmt.Sprintf("m%d.txt", i)), "x\n")
			mustGit(t, dir, "add", ".")
			mustGit(t, dir, "commit", "-q", "-m", fmt.Sprintf("chore: main %d", i))
		}
		mustGit(t, dir, "push", "-q", "origin", "main")
		if got := oracleState(t, dir, "auth"); got != mergeUnknown {
			t.Errorf("phaseMergeState with a base past the scan limit = %q, want %q", got, mergeUnknown)
		}
	})
}

// TestStatusShippedLineSilentOnACompleteRecordAfterTheBreadcrumbAges is c-3's
// load-bearing case. The repo is visited FROM the old phase branch — the PR
// record lives on that branch and outlives the completion, so the suppressor is
// the only thing standing between a finished phase and a waiting-on-merge line.
// state.json's history is a full 50-entry window that no longer names the
// phase, which is the ordinary shape a couple of phases later.
func TestStatusShippedLineSilentOnACompleteRecordAfterTheBreadcrumbAges(t *testing.T) {
	dir := shippedBranchFixture(t)
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","pr":42,"base":"main","status":"complete","tasks":{}}`)

	path := filepath.Join(dir, ".dross", state.File)
	st, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		st.Touch(fmt.Sprintf("touched something %d", i))
	}
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	for _, a := range st.History {
		if strings.Contains(a.Action, "completed x") {
			t.Fatal("fixture must have aged the breadcrumb out of history")
		}
	}
	if got := mustGit(t, dir, "symbolic-ref", "--short", "HEAD"); got != "phase/x" {
		t.Fatalf("fixture must be visited from the phase branch, got %q", got)
	}

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if strings.Contains(out, "shipped:") {
		t.Errorf("a complete record with an aged-out breadcrumb is not waiting on a merge:\n%s", out)
	}
}

// TestStatusShippedLineStillFiresOnAShippedRecord pins the narrowing. Between
// the push and the merge the record reads `shipped`, and announcing that PR is
// the entire job of this line. Widening the suppressor to phase.Done — which
// counts shipped as done — silences the merge gate itself.
func TestStatusShippedLineStillFiresOnAShippedRecord(t *testing.T) {
	dir := shippedBranchFixture(t)
	mustWrite(t, filepath.Join(dir, ".dross/phases/x/changes.json"),
		`{"phase":"x","pr":42,"base":"main","status":"shipped","tasks":{}}`)

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if !strings.Contains(out, "shipped:") {
		t.Errorf("a shipped-not-complete phase is waiting on a merge and must be announced:\n%s", out)
	}
}

// --- suggestNext's terminal region (t-4) ------------------------------------

// terminalPhaseFixture builds the one shape that reaches suggestNext's terminal
// region: a scaffolded phase with every task done, a finalized pass verdict, and
// a changes record carrying ZERO tasks and no completion status. The whole
// family varies only `pr` and what has been merged.
//
// The phase artefacts are written last and left untracked, so they survive the
// branch switches below and are present in the working tree from main — where
// the SessionStart hook actually runs.
func terminalPhaseFixture(t *testing.T, slug string, pr int) string {
	t.Helper()
	status := ""
	if pr > 0 {
		status = "shipped"
	}
	return terminalPhaseFixtureStatus(t, slug, pr, status)
}

// terminalPhaseFixtureStatus is terminalPhaseFixture with the record's status
// chosen by the caller — "" with a PR number is the legacy / record-pending
// shape.
func terminalPhaseFixtureStatus(t *testing.T, slug string, pr int, status string) string {
	t.Helper()
	dir := t.TempDir()
	remote := t.TempDir()
	mustGit(t, remote, "init", "-q", "--bare", "-b", "main")
	gitInit(t, dir, remote)
	chdir(t, dir)

	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	mustRunSet(t, "project.name", "test-app")
	mustRunSet(t, "runtime.mode", "native")
	mustRunSet(t, "repo.git_main_branch", "main")
	if err := runCmd(t, State(), "set", "current_milestone", "v1.0"); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(t, State(), "set", "current_phase", slug); err != nil {
		t.Fatal(err)
	}

	mustWrite(t, filepath.Join(dir, "README.md"), "base\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "chore: baseline")
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")

	mustGit(t, dir, "checkout", "-q", "-b", "phase/"+slug)
	mustWrite(t, filepath.Join(dir, slug+".txt"), "work\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "feat("+slug+"): work")
	mustGit(t, dir, "checkout", "-q", "main")

	pdir := filepath.Join(dir, ".dross", "phases", slug)
	mustWrite(t, filepath.Join(pdir, "spec.toml"), "[phase]\n  id = \""+slug+"\"\n  title = \""+slug+"\"\n")
	mustWrite(t, filepath.Join(pdir, "plan.toml"), `[phase]
id = "`+slug+`"
[[task]]
id = "t-1"
wave = 1
title = "work"
files = ["`+slug+`.txt"]
covers = ["c-1"]
status = "done"
`)
	mustWrite(t, filepath.Join(pdir, "verify.toml"), "[verify]\nphase = \""+slug+"\"\nverdict = \"pass\"\n")
	writeOracleChanges(t, dir, slug, pr, "main", status)
	return dir
}

func suggestFor(t *testing.T, dir string) string {
	t.Helper()
	root := filepath.Join(dir, ".dross")
	proj, err := project.Load(filepath.Join(root, project.File))
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Load(filepath.Join(root, state.File))
	if err != nil {
		t.Fatal(err)
	}
	return suggestNext(root, proj, st, judgeVerdict(root, proj, st))
}

// TestSuggestNextMergedPRAdvisesCompletion is c-4's load-bearing case. The PR
// has landed and no completion record was ever written — the exact state that
// used to print `phase looks complete — start a new phase or move on`, which
// asserted a doneness no record carried and named no verb to fix it.
//
// It also proves the consult happens BEFORE the verdict switch: with a pass
// verdict this phase would otherwise return /dross-ship first and never reach
// any later branch.
func TestSuggestNextMergedPRAdvisesCompletion(t *testing.T) {
	dir := terminalPhaseFixture(t, "auth", 42)
	mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge auth", "phase/auth")
	mustGit(t, dir, "push", "-q", "origin", "main")

	got := suggestFor(t, dir)
	if !strings.Contains(got, "dross phase complete auth") {
		t.Errorf("a merged PR with no completion record should name `dross phase complete auth`, got:\n%s", got)
	}
	if strings.Contains(got, "/dross-ship") {
		t.Errorf("a merged PR must not be advised to ship again:\n%s", got)
	}
}

// TestSuggestNextMergedLegacyRecordStillCompletes: a merged PR is done
// whatever its record says. A legacy record ({pr:42, no status}) on a phase
// whose branch is already in origin/main's ancestry must name the completion,
// not the ship retry — the retry arm sits AFTER the merged consult, and moving
// it ahead fails this.
func TestSuggestNextMergedLegacyRecordStillCompletes(t *testing.T) {
	dir := terminalPhaseFixtureStatus(t, "auth", 42, "")
	mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge auth", "phase/auth")
	mustGit(t, dir, "push", "-q", "origin", "main")

	got := suggestFor(t, dir)
	if !strings.Contains(got, "dross phase complete auth") {
		t.Errorf("a merged legacy record should name `dross phase complete auth`, got:\n%s", got)
	}
	if strings.Contains(got, "dross ship auth") {
		t.Errorf("a merged PR must not be advised to re-ship its record:\n%s", got)
	}
}

// TestSuggestNextOpenPRAdvisesTheMerge: an open PR is waiting on a merge, not
// on a completion and not on another ship. Folding it into the merged arm would
// advise writing a completion record for work that has not landed.
func TestSuggestNextOpenPRAdvisesTheMerge(t *testing.T) {
	dir := terminalPhaseFixture(t, "auth", 42)

	got := suggestFor(t, dir)
	if !strings.Contains(got, "merge the open PR") {
		t.Errorf("a recorded but unmerged PR should point at the merge, got:\n%s", got)
	}
}

// TestSuggestNextNoPRFallsThrough: the merged arm must fire on `merged` and
// nothing else. A phase that never opened a PR is not complete-able — the verb
// that would make its record exist is /dross-ship.
func TestSuggestNextNoPRFallsThrough(t *testing.T) {
	dir := terminalPhaseFixture(t, "auth", 0)

	got := suggestFor(t, dir)
	if strings.Contains(got, "dross phase complete") {
		t.Errorf("a phase with no recorded PR must not be advised to complete:\n%s", got)
	}
	if !strings.Contains(got, "/dross-ship") {
		t.Errorf("a pass verdict with no PR should point at /dross-ship, got:\n%s", got)
	}
}

// TestSuggestNextTerminalShapeShipsRatherThanDeclaringDoneness: the removed
// `phase looks complete` branch was reachable exactly here — a pass verdict on a
// changes record carrying zero tasks. Restoring it re-asserts a doneness the
// record does not carry.
func TestSuggestNextTerminalShapeShipsRatherThanDeclaringDoneness(t *testing.T) {
	dir := terminalPhaseFixture(t, "auth", 0)
	root := filepath.Join(dir, ".dross")
	ch, err := changes.Load(changes.FilePath(root, "auth"), "auth")
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Tasks) != 0 || ch.Status != "" {
		t.Fatalf("fixture must carry zero tasks and no status, got %d tasks status=%q", len(ch.Tasks), ch.Status)
	}

	got := suggestFor(t, dir)
	if strings.Contains(got, "looks complete") {
		t.Errorf("the terminal branch is back — it asserts a doneness no record carries:\n%s", got)
	}
	if !strings.Contains(got, "/dross-ship") {
		t.Errorf("want /dross-ship, got:\n%s", got)
	}
}

// TestSuggestNextUnfinalizedVerdictNamesFinalize: the arm sits OUTSIDE the
// `verdict != ""` guard the old code had, because an EMPTY verdict is the
// commonest shape of the forget-to-finalize hole — a guard drops it straight
// past. And it names `dross verify finalize`, not /dross-verify, which would
// re-run mutation over a verify.toml that is already written.
func TestSuggestNextUnfinalizedVerdictNamesFinalize(t *testing.T) {
	for _, verdict := range []string{"", "pending"} {
		dir := terminalPhaseFixture(t, "auth", 0)
		body := "[verify]\nphase = \"auth\"\n"
		if verdict != "" {
			body += "verdict = \"" + verdict + "\"\n"
		} else {
			body += "verdict = \"\"\n"
		}
		mustWrite(t, filepath.Join(dir, ".dross", "phases", "auth", "verify.toml"), body)

		got := suggestFor(t, dir)
		if !strings.Contains(got, "dross verify finalize auth") {
			t.Errorf("verdict %q should point at `dross verify finalize auth`, got:\n%s", verdict, got)
		}
		if strings.Contains(got, "/dross-verify") {
			t.Errorf("verdict %q named /dross-verify, which re-runs mutation over a written verify.toml:\n%s", verdict, got)
		}
	}
}

// TestStatusNamesOneVerbForAnUnfinalizedVerdict is the cross-surface contract:
// one `dross status` run must not name two different verbs for the same signal.
// The `pending:` line says `dross verify finalize`; the re-entry line four lines
// down has to agree.
func TestStatusNamesOneVerbForAnUnfinalizedVerdict(t *testing.T) {
	dir := terminalPhaseFixture(t, "auth", 0)
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "auth", "verify.toml"),
		"[verify]\nphase = \"auth\"\nverdict = \"\"\n")

	out := captureStdout(t, func() { runCmd(t, Status()) })
	if !strings.Contains(out, "unfinalized verdict(s): auth") {
		t.Fatalf("fixture must raise the pending line:\n%s", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "dross verify finalize auth") {
		t.Errorf("the re-entry line names a different verb than the pending: line:\n%s", out)
	}
}

// TestSuggestNextShippedWithoutAnObservablePRWaitsOnTheMerge covers the arm
// this phase left holding one case and nothing else.
//
// The phaseMergeState switch above it intercepts every shipped phase whose PR
// the oracle can observe, so the `CurrentPhaseStatus == "shipped"` return is
// now reached only on mergeNoPR/mergeUnknown — the "no local branch, no origin
// ref, a base run far past the fork" shape its comment names. Nothing in the
// suite reached that combination, which is why gremlins scored the line NOT
// COVERED and never ran its mutants.
//
// pr=0 is mergeNoPR, so the switch falls through by construction; the assert on
// the oracle pins that, because a fixture that stopped falling through would
// pass this test from the switch's own open arm and cover nothing.
func TestSuggestNextShippedWithoutAnObservablePRWaitsOnTheMerge(t *testing.T) {
	dir := terminalPhaseFixture(t, "auth", 0)
	if got := oracleState(t, dir, "auth"); got != mergeNoPR {
		t.Fatalf("fixture must fall through the merge switch to reach the shipped arm: oracle = %q, want %q", got, mergeNoPR)
	}
	if err := runCmd(t, State(), "set", "current_phase_status", "shipped"); err != nil {
		t.Fatalf("set current_phase_status: %v", err)
	}

	got := suggestFor(t, dir)
	if !strings.Contains(got, "merge the open PR") {
		t.Errorf("a shipped phase is waiting on a merge, not on another ship, got:\n%s", got)
	}
	if !strings.Contains(got, "dross phase complete auth") {
		t.Errorf("the merge is only half the step — the completion record is the other half, got:\n%s", got)
	}
	if strings.Contains(got, "/dross-ship") {
		t.Errorf("shipped work must not be advised to ship again:\n%s", got)
	}
}
