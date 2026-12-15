package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/milestone"
)

// warnRoadmapPath is the v1.2 roadmap, relative to the repo.
const warnRoadmapPath = ".dross/milestones/v1.2.toml"

// warnRoadmapBody is a v1.2 milestone toml listing phases, recording base when
// it is not "", with extra appended inside [milestone].
func warnRoadmapBody(base, extra string, phases ...string) string {
	quoted := make([]string, len(phases))
	for i, p := range phases {
		quoted[i] = fmt.Sprintf("%q", p)
	}
	body := "phases = [" + strings.Join(quoted, ", ") + "]\n\n[milestone]\n  version = \"v1.2\"\n"
	if base != "" {
		body += "  base = \"" + base + "\"\n"
	}
	return body + extra
}

// warnRepo is waitingRepo re-pointed at milestone v1.2, whose roadmap — base
// and phases as given — is committed on main and pushed. HEAD is main.
func warnRepo(t *testing.T, base string, phases ...string) string {
	t.Helper()
	return warnRepoBody(t, warnRoadmapBody(base, "", phases...))
}

// warnRepoBody is warnRepo over a whole roadmap body.
func warnRepoBody(t *testing.T, body string) string {
	t.Helper()
	dir := waitingRepo(t)
	if err := runCmd(t, State(), "set", "current_milestone", "v1.2"); err != nil {
		t.Fatalf("state set current_milestone: %v", err)
	}
	mustWrite(t, filepath.Join(dir, warnRoadmapPath), body)
	mustGit(t, dir, "add", "-A")
	mustGit(t, dir, "commit", "-q", "-m", "roadmap v1.2")
	mustGit(t, dir, "push", "-q", "origin", "main")
	return dir
}

// goneBase records milestone/v1.1 on origin and then deletes it there, the
// way a merged and pruned parent milestone leaves it.
func goneBase(t *testing.T, dir string) {
	t.Helper()
	mustGit(t, dir, "push", "-q", "origin", "main:milestone/v1.1")
	mustGit(t, dir, "push", "-q", "origin", "--delete", "milestone/v1.1")
}

// commitOnBranch forks branch off from, commits files (repo-relative path to
// body) there, and returns HEAD to the branch it was on.
func commitOnBranch(t *testing.T, dir, branch, from string, files map[string]string) {
	t.Helper()
	back := mustGit(t, dir, "symbolic-ref", "--short", "HEAD")
	mustGit(t, dir, "checkout", "-q", "-b", branch, from)
	for path, body := range files {
		mustWrite(t, filepath.Join(dir, path), body)
	}
	mustGit(t, dir, "add", "-A")
	mustGit(t, dir, "commit", "-q", "-m", "work on "+branch)
	mustGit(t, dir, "checkout", "-q", back)
}

// roadmapOnBranch forks branch off from with its own copy of the roadmap.
func roadmapOnBranch(t *testing.T, dir, branch, from string, phases ...string) {
	t.Helper()
	commitOnBranch(t, dir, branch, from, map[string]string{
		warnRoadmapPath:                      warnRoadmapBody("", "", phases...),
		strings.ReplaceAll(branch, "/", "-"): "work\n",
	})
}

// recordJSON is a phase's changes.json carrying pr, base and status.
func recordJSON(id string, pr int, status string) string {
	return fmt.Sprintf(`{"phase":%q,"pr":%d,"base":"main","status":%q,"tasks":{}}`, id, pr, status)
}

// warnStatus runs status, which must exit 0, and returns its output.
func warnStatus(t *testing.T) string {
	t.Helper()
	var out string
	if err := runCmdCapturing(t, &out, Status()); err != nil {
		t.Fatalf("status must exit 0: %v\n%s", err, out)
	}
	return out
}

// warnShow runs `milestone show` with args, which must exit 0, and returns
// its stdout.
func warnShow(t *testing.T, args ...string) string {
	t.Helper()
	var out string
	if err := runCmdCapturing(t, &out, Milestone(), append([]string{"show"}, args...)...); err != nil {
		t.Fatalf("milestone show must exit 0: %v\n%s", err, out)
	}
	return out
}

// prefixedLines returns the lines of out that start with prefix, prefix cut.
func prefixedLines(out, prefix string) []string {
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if w, ok := strings.CutPrefix(l, prefix); ok {
			got = append(got, w)
		}
	}
	return got
}

// bothWarnings runs status and show and returns each one's warning lines.
func bothWarnings(t *testing.T) (status, show []string) {
	t.Helper()
	return prefixedLines(warnStatus(t), "warning:   "), prefixedLines(warnShow(t), "# warning: ")
}

// wantWarnings checks status and show print exactly want, in order.
func wantWarnings(t *testing.T, want ...string) {
	t.Helper()
	status, show := bothWarnings(t)
	for name, got := range map[string][]string{"status": status, "show": show} {
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s warnings:\n  got  %q\n  want %q", name, got, want)
		}
	}
}

const goneBaseLine = "base milestone/v1.1 no longer exists on origin — re-point it with `dross milestone set v1.2 milestone.base main`"

// TestMilestoneWarningsNameGoneBase (c-4): a base deleted on origin is named
// by status and show with the command that fixes it, and running that exact
// command clears both.
func TestMilestoneWarningsNameGoneBase(t *testing.T) {
	dir := warnRepo(t, "milestone/v1.1", "a")
	goneBase(t, dir)
	wantWarnings(t, goneBaseLine)

	if err := runCmd(t, Milestone(), "set", "v1.2", "milestone.base", "main"); err != nil {
		t.Fatalf("the named fix must run: %v", err)
	}
	wantWarnings(t)
}

// TestMilestoneWarningsQuietOnLiveBase (c-4): a base still on origin, main,
// or none recorded warns of nothing; a closed milestone over a gone base
// still warns.
func TestMilestoneWarningsQuietOnLiveBase(t *testing.T) {
	for _, tc := range []struct {
		name, base, extra string
		gone              bool
		want              []string
	}{
		{name: "still on origin", base: "milestone/v1.1"},
		{name: "base is main", base: "main"},
		{name: "none recorded"},
		{name: "closed milestone, gone base", base: "milestone/v1.1", extra: "  status = \"complete\"\n", gone: true, want: []string{goneBaseLine}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := warnRepoBody(t, warnRoadmapBody(tc.base, tc.extra, "a"))
			if tc.base == "milestone/v1.1" {
				mustGit(t, dir, "push", "-q", "origin", "main:milestone/v1.1")
			}
			if tc.gone {
				mustGit(t, dir, "push", "-q", "origin", "--delete", "milestone/v1.1")
			}
			wantWarnings(t, tc.want...)
		})
	}
}

// TestMilestoneWarningsNameDivergedPhaseBranch (c-5): a phase branch listing
// a phase this branch lacks is named with the phase, and the reverse is
// worded as the branch lacking it.
func TestMilestoneWarningsNameDivergedPhaseBranch(t *testing.T) {
	t.Run("the branch lists more", func(t *testing.T) {
		dir := warnRepo(t, "", "a")
		roadmapOnBranch(t, dir, "phase/b", "main", "a", "b")
		wantWarnings(t, "roadmap diverged — phase/b lists b, which this branch's copy lacks")
	})
	t.Run("the branch lacks one", func(t *testing.T) {
		dir := warnRepo(t, "", "a", "b")
		roadmapOnBranch(t, dir, "phase/c", "main", "a")
		wantWarnings(t, "roadmap diverged — phase/c lacks b, which this branch's copy lists")
	})
	t.Run("both ways at once", func(t *testing.T) {
		dir := warnRepo(t, "", "a", "b")
		roadmapOnBranch(t, dir, "phase/c", "main", "a", "c")
		wantWarnings(t, "roadmap diverged — phase/c lists c, which this branch's copy lacks, and lacks b, which this branch's copy lists")
	})
}

// TestMilestoneWarningsOwnPhaseNotReported (locked roadmap_divergence_scope):
// on phase/x, x missing from milestone/v1.2 and its origin copy is silent;
// from milestone/v1.2 the same repo reports it; and a different phase missing
// there is still reported from phase/x. No other phase branch is in the repo,
// so the milestone branch's exemption is the only thing under test.
func TestMilestoneWarningsOwnPhaseNotReported(t *testing.T) {
	dir := warnRepo(t, "", "a")
	mustGit(t, dir, "branch", "milestone/v1.2", "main")
	mustGit(t, dir, "push", "-q", "-u", "origin", "milestone/v1.2")
	roadmapOnBranch(t, dir, "phase/x", "milestone/v1.2", "a", "x")

	mustGit(t, dir, "checkout", "-q", "phase/x")
	wantWarnings(t)

	mustGit(t, dir, "checkout", "-q", "milestone/v1.2")
	wantWarnings(t, "roadmap diverged — phase/x lists x, which this branch's copy lacks")

	mustGit(t, dir, "checkout", "-q", "phase/x")
	mustWrite(t, filepath.Join(dir, warnRoadmapPath), warnRoadmapBody("", "", "a", "x", "z"))
	wantWarnings(t, "roadmap diverged — milestone/v1.2 lacks z, which this branch's copy lists")
}

// TestMilestoneWarningsOtherPhaseLacksOwnPhase: the own-phase exemption is the
// milestone branch's alone (locked roadmap_divergence_scope). On phase/x, an
// unfinished phase/y whose roadmap lacks x is reported, while milestone/v1.2
// lacking x stays silent; from phase/y, phase/x listing x is reported too.
func TestMilestoneWarningsOtherPhaseLacksOwnPhase(t *testing.T) {
	dir := warnRepo(t, "", "a")
	mustGit(t, dir, "branch", "milestone/v1.2", "main")
	mustGit(t, dir, "push", "-q", "-u", "origin", "milestone/v1.2")
	roadmapOnBranch(t, dir, "phase/x", "milestone/v1.2", "a", "x")
	roadmapOnBranch(t, dir, "phase/y", "milestone/v1.2", "a")

	mustGit(t, dir, "checkout", "-q", "phase/x")
	wantWarnings(t, "roadmap diverged — phase/y lacks x, which this branch's copy lists")

	mustGit(t, dir, "checkout", "-q", "phase/y")
	wantWarnings(t, "roadmap diverged — phase/x lists x, which this branch's copy lacks")

	mustGit(t, dir, "checkout", "-q", "phase/x")
	mustWrite(t, filepath.Join(dir, warnRoadmapPath), warnRoadmapBody("", "", "a", "x", "z"))
	wantWarnings(t,
		"roadmap diverged — milestone/v1.2 lacks z, which this branch's copy lists",
		"roadmap diverged — phase/y lacks x, z, which this branch's copy lists")
}

// TestMilestoneWarningsSkipHeadsOwnBranch: on milestone/v1.2, its committed
// copy differs from the work tree only by an edit not yet committed, so it is
// not compared; origin's copy still is.
func TestMilestoneWarningsSkipHeadsOwnBranch(t *testing.T) {
	dir := warnRepo(t, "", "a")
	mustGit(t, dir, "branch", "milestone/v1.2", "main")
	mustGit(t, dir, "push", "-q", "-u", "origin", "milestone/v1.2")
	mustGit(t, dir, "checkout", "-q", "milestone/v1.2")
	mustWrite(t, filepath.Join(dir, warnRoadmapPath), warnRoadmapBody("", "", "a", "z"))
	wantWarnings(t, "roadmap diverged — origin/milestone/v1.2 lacks z, which this branch's copy lists")
}

// TestDeadBaseWarningSkipsUnsafeNames: a recorded base or main branch dross
// would not hand to git is never reported gone, even where the probe would
// otherwise read the missing ref as gone.
func TestDeadBaseWarningSkipsUnsafeNames(t *testing.T) {
	dir := warnRepo(t, "", "a")
	if got := deadBaseWarning(dir, "main", "v1.2", "milestone/v1.1"); got == "" {
		t.Fatal("control: a base never on origin should read gone in this fixture")
	}
	for _, tc := range []struct{ main, base string }{
		{"main", ""},
		{"main", "main"},
		{"main", "--output=x"},
		{"main", "has space"},
		{"-main", "milestone/v1.1"},
	} {
		if got := deadBaseWarning(dir, tc.main, "v1.2", tc.base); got != "" {
			t.Errorf("deadBaseWarning(main %q, base %q) = %q, want none", tc.main, tc.base, got)
		}
	}
}

// TestQuoteName: a plain slug or branch prints as is; anything else, the empty
// name included, prints Go-quoted.
func TestQuoteName(t *testing.T) {
	for in, want := range map[string]string{
		"status-truth":   "status-truth",
		"milestone/v1.2": "milestone/v1.2",
		"a_b.C9":         "a_b.C9",
		"":               `""`,
		"a b":            `"a b"`,
		"a,b":            `"a,b"`,
		"évolution":      `"évolution"`,
		"tab\there":      `"tab\there"`,
	} {
		if got := quoteName(in); got != want {
			t.Errorf("quoteName(%q) = %s, want %s", in, got, want)
		}
	}
}

// TestMilestoneWarningsSkipFinishedPhaseBranches (c-5): a leftover phase
// branch that is complete or merged keeps an old roadmap and is not compared.
// The control drops both the completion and the merge, which makes the same
// branch report — and that row is also a shipped phase whose PR is still
// open, which is compared.
func TestMilestoneWarningsSkipFinishedPhaseBranches(t *testing.T) {
	report := "roadmap diverged — phase/old lacks b, which this branch's copy lists"
	for _, tc := range []struct {
		name   string
		status string
		merged bool
		want   []string
	}{
		{name: "complete and merged", status: "complete", merged: true},
		{name: "complete, not merged", status: "complete"},
		{name: "merged, not complete", status: "shipped", merged: true},
		{name: "neither: shipped with its PR open", status: "shipped", want: []string{report}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := warnRepo(t, "", "a")
			commitOnBranch(t, dir, "phase/old", "main", map[string]string{
				".dross/phases/old/changes.json": recordJSON("old", 5, tc.status),
			})
			mustWrite(t, filepath.Join(dir, warnRoadmapPath), warnRoadmapBody("", "", "a", "b"))
			mustGit(t, dir, "commit", "-q", "-am", "add b")
			if tc.merged {
				// Merged in history, the roadmap left as main has it.
				mustGit(t, dir, "merge", "-q", "-s", "ours", "-m", "merge old", "phase/old")
			}
			mustGit(t, dir, "push", "-q", "origin", "main")
			wantWarnings(t, tc.want...)
		})
	}
}

// TestMilestoneWarningsOriginMilestoneCopy (c-5): origin's copy is named when
// the local branch is level and origin differs; when both differ the same way
// there is one line, naming the local branch.
func TestMilestoneWarningsOriginMilestoneCopy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		advanceLocal bool
		want         string
	}{
		{name: "local level, origin behind", advanceLocal: true, want: "roadmap diverged — origin/milestone/v1.2 lacks b, which this branch's copy lists"},
		{name: "both behind alike", want: "roadmap diverged — milestone/v1.2 lacks b, which this branch's copy lists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := warnRepo(t, "", "a")
			mustGit(t, dir, "branch", "milestone/v1.2", "main")
			mustGit(t, dir, "push", "-q", "-u", "origin", "milestone/v1.2")
			mustWrite(t, filepath.Join(dir, warnRoadmapPath), warnRoadmapBody("", "", "a", "b"))
			mustGit(t, dir, "commit", "-q", "-am", "add b")
			if tc.advanceLocal {
				mustGit(t, dir, "branch", "-f", "milestone/v1.2", "main")
			}
			wantWarnings(t, tc.want)
		})
	}
}

// TestMilestoneWarningsIgnoreOrder (c-5): the same phases in another order are
// not a divergence.
func TestMilestoneWarningsIgnoreOrder(t *testing.T) {
	dir := warnRepo(t, "", "a", "b")
	roadmapOnBranch(t, dir, "milestone/v1.2", "main", "b", "a")
	roadmapOnBranch(t, dir, "phase/r", "main", "b", "a")
	wantWarnings(t)
}

// TestMilestoneShowWarningsKeepOutputParseable (locked
// milestone_show_warnings): --json stdout is one JSON document with the
// warning on stderr, and plain stdout still decodes as the milestone toml.
func TestMilestoneShowWarningsKeepOutputParseable(t *testing.T) {
	dir := warnRepo(t, "milestone/v1.1", "a")
	goneBase(t, dir)

	var stdout string
	stderr := captureStderr(t, func() {
		if err := runCmdCapturing(t, &stdout, Milestone(), "show", "--json"); err != nil {
			t.Errorf("show --json: %v", err)
		}
	})
	dec := json.NewDecoder(strings.NewReader(stdout))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("show --json stdout is not JSON: %v\n%s", err, stdout)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Errorf("show --json stdout holds more than one document (%v):\n%s", err, stdout)
	}
	if strings.Contains(stdout, "warning") {
		t.Errorf("the warning leaked into --json stdout:\n%s", stdout)
	}
	if !strings.Contains(stderr, "warning: "+goneBaseLine) {
		t.Errorf("show --json stderr lacks the warning:\n%s", stderr)
	}

	plain := warnShow(t)
	if !strings.Contains(plain, "# warning: "+goneBaseLine) {
		t.Errorf("plain show lacks the # warning: line:\n%s", plain)
	}
	m, err := milestone.Decode([]byte(plain))
	if err != nil {
		t.Fatalf("plain show stdout no longer parses as toml: %v\n%s", err, plain)
	}
	if m.Milestone.Version != "v1.2" || m.Milestone.Base != "milestone/v1.1" || !reflect.DeepEqual(m.Phases, []string{"a"}) {
		t.Errorf("plain show decoded to %+v, want v1.2 based on milestone/v1.1 listing [a]", m)
	}
}

// TestMilestoneWarningsQuoteHostileSlugs: a slug carrying a newline or a
// terminal escape on another branch prints Go-quoted, on the warning's one
// line, never raw.
func TestMilestoneWarningsQuoteHostileSlugs(t *testing.T) {
	dir := warnRepo(t, "", "a")
	commitOnBranch(t, dir, "phase/q", "main", map[string]string{
		warnRoadmapPath: "phases = [\"a\", \"evil\\nslug\", \"esc\\u001b[31m\"]\n\n[milestone]\n  version = \"v1.2\"\n",
		"q.txt":         "work\n",
	})
	want := `roadmap diverged — phase/q lists "evil\nslug", "esc\x1b[31m", which this branch's copy lacks`
	wantWarnings(t, want)
	for name, out := range map[string]string{"status": warnStatus(t), "show": warnShow(t)} {
		if strings.Contains(out, "\x1b") {
			t.Errorf("%s printed a raw escape:\n%q", name, out)
		}
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "slug") {
				t.Errorf("%s broke the warning across lines:\n%s", name, out)
			}
		}
	}
}

// gitVerbOf is the subcommand of a git argv, past any global options.
func gitVerbOf(argv []string) string {
	for i := 0; i < len(argv); i++ {
		switch a := argv[i]; {
		case a == "-c" || a == "-C":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a
		}
	}
	return ""
}

// TestMilestoneWarningsRunNoNetworkGit (c-4, c-5): status and show answer
// from local refs alone — no fetch, ls-remote or push reaches git, seen
// through gitrun's argv tap while both warnings print.
func TestMilestoneWarningsRunNoNetworkGit(t *testing.T) {
	dir := warnRepo(t, "milestone/v1.1", "a")
	goneBase(t, dir)
	roadmapOnBranch(t, dir, "phase/b", "main", "a", "b")

	seen := recordGitArgv(t)
	status, show := bothWarnings(t)
	if len(status) != 2 || len(show) != 2 {
		t.Fatalf("fixture: want both warnings on both surfaces, got %q and %q", status, show)
	}
	argvs := seen()
	if len(argvs) == 0 {
		t.Fatal("the argv tap recorded nothing")
	}
	for _, argv := range argvs {
		switch gitVerbOf(argv) {
		case "fetch", "ls-remote", "push", "pull", "remote":
			t.Errorf("status or show ran network git: %q", argv)
		}
	}
}

// outageRepo is one repo where all three claims print: phase w waiting on a
// completion (its PR merged onto origin/main), base milestone/v1.1 gone from
// origin, and phase/b's roadmap listing b, which main's lacks.
func outageRepo(t *testing.T) string {
	t.Helper()
	dir := warnRepo(t, "milestone/v1.1", "a")
	goneBase(t, dir)
	phaseBranchWithRecord(t, dir, "w", 7, "main", "shipped")
	mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge w", "phase/w")
	mustGit(t, dir, "push", "-q", "origin", "main")
	roadmapOnBranch(t, dir, "phase/b", "main", "a", "b")
	return dir
}

// outageClaims are the three claims outageRepo makes, by what gives each away.
var outageClaims = map[string]string{
	"waiting":    "`dross phase complete w`",
	"dead base":  "milestone/v1.1 no longer exists",
	"divergence": "phase/b lists b",
}

// outageSurfaces runs status, reentry and show, each of which must exit 0,
// and checks the lines that never depend on git still print.
func outageSurfaces(t *testing.T) map[string]string {
	t.Helper()
	status := warnStatus(t)
	if !strings.Contains(status, "] 0/1 phases") {
		t.Errorf("status lost the milestone bar:\n%s", status)
	}
	if len(prefixedLines(status, "phase:     ")) != 1 {
		t.Errorf("status lost its phase: line:\n%s", status)
	}
	if !strings.Contains(nextFooter(status), " — next: ") {
		t.Errorf("status lost its next: footer:\n%s", status)
	}
	reentry := reentryOut(t)
	if !strings.Contains(reentry, " — next: ") {
		t.Errorf("reentry lost its next: step: %q", reentry)
	}
	show := warnShow(t)
	if !strings.Contains(show, `version = "v1.2"`) {
		t.Errorf("show lost the milestone toml:\n%s", show)
	}
	return map[string]string{"status": status, "reentry": reentry, "show": show}
}

// TestMilestoneWarningsSurviveGitOutage (c-10): the control prints all three
// claims; each outage then leaves out exactly the claims that need the answer
// git could not give, while every surface exits 0 and keeps its milestone
// bar, phase line and next: step. With only origin's refs gone, the local
// phase-branch divergence still prints.
func TestMilestoneWarningsSurviveGitOutage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outage  func(t *testing.T, dir string)
		absent  []string
		present []string
	}{
		{name: "control", outage: func(*testing.T, string) {}, present: []string{"waiting", "dead base", "divergence"}},
		{name: "git off PATH", outage: func(t *testing.T, _ string) {
			t.Setenv("PATH", t.TempDir())
		}, absent: []string{"waiting", "dead base", "divergence"}},
		{name: ".git removed", outage: func(t *testing.T, dir string) {
			t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
			if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
				t.Fatal(err)
			}
		}, absent: []string{"waiting", "dead base", "divergence"}},
		{name: "origin refs gone", outage: func(t *testing.T, dir string) {
			for _, ref := range strings.Fields(mustGit(t, dir, "for-each-ref", "--format=%(refname)", "refs/remotes/origin/")) {
				mustGit(t, dir, "update-ref", "-d", ref)
			}
		}, absent: []string{"waiting", "dead base"}, present: []string{"divergence"}},
		{name: "base and branch objects unreadable", outage: func(t *testing.T, dir string) {
			for _, ref := range []string{"refs/remotes/origin/main", "refs/heads/phase/b"} {
				sha := mustGit(t, dir, "rev-parse", ref)
				if err := os.Remove(filepath.Join(dir, ".git", "objects", sha[:2], sha[2:])); err != nil {
					t.Fatalf("remove %s's object: %v", ref, err)
				}
			}
		}, absent: []string{"waiting", "divergence"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := outageRepo(t)
			tc.outage(t, dir)
			outs := outageSurfaces(t)
			for _, claim := range tc.absent {
				for name, out := range outs {
					if strings.Contains(out, outageClaims[claim]) {
						t.Errorf("%s made the %s claim git could not confirm:\n%s", name, claim, out)
					}
				}
			}
			for _, claim := range tc.present {
				surfaces := []string{"status", "show"}
				if claim == "waiting" {
					surfaces = []string{"status", "reentry"}
				}
				for _, name := range surfaces {
					if !strings.Contains(outs[name], outageClaims[claim]) {
						t.Errorf("%s lost the %s claim:\n%s", name, claim, outs[name])
					}
				}
			}
		})
	}
}
