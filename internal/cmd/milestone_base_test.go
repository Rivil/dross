package cmd

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/milestone"
)

// baseSetFixture is a repo with origin carrying main and milestone v1.2
// created (and so pushed), returning the dir and v1.2's toml path.
func baseSetFixture(t *testing.T) (dir, path string) {
	t.Helper()
	dir, _ = setupMilestoneRepo(t)
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")
	if err := runCmd(t, Milestone(), "create", "v1.2"); err != nil {
		t.Fatal(err)
	}
	return dir, milestone.FilePath(".dross", "v1.2")
}

// setBase runs `milestone set v1.2 milestone.base <value>` and reports whether
// the toml changed.
func setBase(t *testing.T, path, value string) (changed bool, err error) {
	t.Helper()
	before := mustRead(t, path)
	err = runCmd(t, Milestone(), "set", "v1.2", "milestone.base", value)
	return mustRead(t, path) != before, err
}

// stubGitRevParse puts a git first on PATH that exits code for rev-parse and
// runs the real git for everything else.
func stubGitRevParse(t *testing.T, code string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	stubGitOnPath(t, `for a in "$@"; do [ "$a" = rev-parse ] && exit `+code+`; done
exec '`+real+`' "$@"`)
}

// Every refused base leaves the toml byte-identical. The toml's version field
// is pointed elsewhere first, so the own-branch refusal can only come from the
// file's version: milestone/v1.2 exists on origin and would otherwise pass.
func TestMilestoneSetBaseRefusals(t *testing.T) {
	dir, path := baseSetFixture(t)
	if err := runCmd(t, Milestone(), "set", "v1.2", "milestone.version", "v9.9"); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "tag", "v1.0")
	sha := mustGit(t, dir, "rev-parse", "HEAD")

	for _, tc := range []struct {
		value, want string
	}{
		{"never-pushed", "no such branch"},
		{"milestone/v1.2", "own branch"},
		{"main~1", "unsafe git ref"},
		{"v1.0", "no such branch"},
		{sha, "no such branch"},
		{"", "unsafe git ref"},
		{"--output=x", "unsafe git ref"},
	} {
		before := mustRead(t, path)
		// After `--`, so cobra hands --output=x through as the value.
		err := runCmd(t, Milestone(), "set", "v1.2", "milestone.base", "--", tc.value)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("set base %q: err = %v; want one containing %q", tc.value, err, tc.want)
		}
		if mustRead(t, path) != before {
			t.Errorf("set base %q was refused but rewrote the toml", tc.value)
		}
	}

	// Unseparated, --output=x is a flag cobra refuses; nothing is written either way.
	if changed, err := setBase(t, path, "--output=x"); err == nil || changed {
		t.Errorf("set base --output=x: err = %v, changed = %v; want a refusal and no write", err, changed)
	}
}

// A branch origin carries is a base close-out can target, with no local copy.
func TestMilestoneSetBaseAcceptsOriginOnlyBranch(t *testing.T) {
	dir, path := baseSetFixture(t)
	mustGit(t, dir, "push", "-q", "origin", "main:refs/heads/remote-only")
	mustGit(t, dir, "fetch", "-q", "origin")
	if gitRefExists(dir, "refs/heads/remote-only") {
		t.Fatal("fixture: remote-only has a local branch")
	}

	if changed, err := setBase(t, path, "remote-only"); err != nil || !changed {
		t.Fatalf("set base remote-only: err = %v, changed = %v", err, changed)
	}
	if !strings.Contains(mustRead(t, path), `base = "remote-only"`) {
		t.Errorf("base not written:\n%s", mustRead(t, path))
	}
	if s := milestoneBaseState(dir, "main", "remote-only"); s != basePresent {
		t.Errorf("an accepted base classifies as %v right afterwards; want present", s)
	}
}

// With an origin, a local-only branch is one close-out would drop for main, so
// it is refused with the push that fixes it. With no origin it is the only
// kind of branch there is, and is accepted.
func TestMilestoneSetBaseLocalOnlyBranch(t *testing.T) {
	dir, path := baseSetFixture(t)
	mustGit(t, dir, "branch", "local-only")

	changed, err := setBase(t, path, "local-only")
	if err == nil || !strings.Contains(err.Error(), "git push") {
		t.Errorf("set base local-only with an origin: err = %v; want a refusal naming `git push`", err)
	}
	if changed {
		t.Error("the refused local-only base rewrote the toml")
	}

	mustGit(t, dir, "remote", "remove", "origin")
	if changed, err := setBase(t, path, "local-only"); err != nil || !changed {
		t.Fatalf("set base local-only with no origin: err = %v, changed = %v", err, changed)
	}
	if s := milestoneBaseState(dir, "main", "local-only"); s == baseGone {
		t.Error("an accepted base classifies as gone right afterwards")
	}
}

// origin/HEAD resolves in any clone, so `HEAD` and any other symbolic ref
// would pass the origin lookup; each is refused and the toml is untouched.
func TestMilestoneSetBaseRefusesHEAD(t *testing.T) {
	dir, path := baseSetFixture(t)
	mustGit(t, dir, "remote", "set-head", "origin", "main")
	mustGit(t, dir, "symbolic-ref", "refs/remotes/origin/alias", "refs/remotes/origin/main")
	mustGit(t, dir, "symbolic-ref", "refs/heads/local-alias", "refs/heads/main")
	if !gitRefExists(dir, "refs/remotes/origin/HEAD") {
		t.Fatal("fixture: origin/HEAD does not resolve")
	}

	for _, value := range []string{"HEAD", "alias", "local-alias"} {
		changed, err := setBase(t, path, value)
		if err == nil || !strings.Contains(err.Error(), "symbolic ref") {
			t.Errorf("set base %s: err = %v; want a refusal naming a symbolic ref", value, err)
		}
		if changed {
			t.Errorf("the refused base %s rewrote the toml", value)
		}
	}

	// A real branch beside the aliases is still a base.
	mustGit(t, dir, "push", "-q", "origin", "main:refs/heads/real")
	mustGit(t, dir, "fetch", "-q", "origin")
	if changed, err := setBase(t, path, "real"); err != nil || !changed {
		t.Errorf("set base real beside the aliases: err = %v, changed = %v", err, changed)
	}
}

// A base git could not check is not written: set says so instead.
func TestMilestoneSetBaseRefusesWhenGitCannotAnswer(t *testing.T) {
	for name, stub := range map[string]func(t *testing.T){
		"git fails outright":    func(t *testing.T) { stubGitOnPath(t, "exit 128") },
		"rev-parse exits oddly": func(t *testing.T) { stubGitRevParse(t, "3") },
	} {
		t.Run(name, func(t *testing.T) {
			_, path := baseSetFixture(t)
			stub(t)
			changed, err := setBase(t, path, "main")
			if err == nil || !strings.Contains(err.Error(), "could not check") {
				t.Errorf("err = %v; want a refusal saying it could not check", err)
			}
			if changed {
				t.Error("an unchecked base was written")
			}
		})
	}
}

// TestBaseRuleMatchesPRTarget: gone is exactly the rows where milestonePRBase
// falls back to main for a missing ref. A merged parent falls back to main too,
// but its ref is there, so it is not gone.
func TestBaseRuleMatchesPRTarget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		base       string
		merged     bool
		prepare    func(t *testing.T, dir string)
		wantTarget string
		wantState  baseState
	}{
		{name: "parent on origin", base: "milestone/v1.1", wantTarget: "milestone/v1.1", wantState: basePresent},
		{name: "deleted on origin", base: "milestone/v1.1", prepare: func(t *testing.T, dir string) {
			mustGit(t, dir, "push", "-q", "origin", "--delete", "milestone/v1.1")
			mustGit(t, dir, "fetch", "-q", "--prune", "origin")
		}, wantTarget: "main", wantState: baseGone},
		{name: "gone everywhere", base: "milestone/v1.1", prepare: func(t *testing.T, dir string) {
			mustGit(t, dir, "push", "-q", "origin", "--delete", "milestone/v1.1")
			mustGit(t, dir, "fetch", "-q", "--prune", "origin")
			mustGit(t, dir, "branch", "-D", "milestone/v1.1")
		}, wantTarget: "main", wantState: baseGone},
		{name: "none recorded", base: "", wantTarget: "main", wantState: basePresent},
		{name: "parent merged", base: "milestone/v1.1", merged: true, wantTarget: "main", wantState: basePresent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := stackedPRFixture(t, tc.base, tc.merged)
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			target, err := milestonePRBase(filepath.Join(dir, ".dross"), dir, "main", "v1.2", "milestone/v1.2")
			if err != nil {
				t.Fatal(err)
			}
			state := milestoneBaseState(dir, "main", tc.base)
			if target != tc.wantTarget || state != tc.wantState {
				t.Errorf("PR target %q, base state %v; want %q, %v", target, state, tc.wantTarget, tc.wantState)
			}
			missingRef := tc.base != "" && !gitRefExists(dir, "refs/remotes/origin/"+tc.base)
			if (state == baseGone) != (target == "main" && missingRef) {
				t.Errorf("gone = %v but the PR fell back to main for a missing ref = %v", state == baseGone, target == "main" && missingRef)
			}
		})
	}
}

// Without the evidence that makes a missing origin ref mean deleted, the base
// is unknown, never gone. The control row shows the fixture reads gone when
// every piece of evidence is there.
func TestMilestoneBaseStateUnknownNeverGone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, dir string)
		want    baseState
	}{
		{name: "control: tracked by origin and gone", want: baseGone},
		{name: "no origin", prepare: func(t *testing.T, dir string) {
			mustGit(t, dir, "remote", "remove", "origin")
		}, want: baseUnknown},
		{name: "no origin/main ref", prepare: func(t *testing.T, dir string) {
			mustGit(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
		}, want: baseUnknown},
		{name: "single-branch refspec", prepare: func(t *testing.T, dir string) {
			mustGit(t, dir, "config", "--replace-all", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
		}, want: baseUnknown},
		{name: "refspec maps elsewhere", prepare: func(t *testing.T, dir string) {
			mustGit(t, dir, "config", "--replace-all", "remote.origin.fetch", "+refs/heads/*:refs/remotes/mirror/*")
			mustGit(t, dir, "config", "--add", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
		}, want: baseUnknown},
		{name: "negative refspec excludes it", prepare: func(t *testing.T, dir string) {
			mustGit(t, dir, "config", "--add", "remote.origin.fetch", "^refs/heads/milestone/v1.1")
		}, want: baseUnknown},
		{name: "rev-parse exits 3", prepare: func(t *testing.T, dir string) {
			stubGitRevParse(t, "3")
		}, want: baseUnknown},
		{name: "rev-parse exits 128", prepare: func(t *testing.T, dir string) {
			stubGitRevParse(t, "128")
		}, want: baseUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := setupMilestoneRepo(t)
			mustGit(t, dir, "push", "-q", "-u", "origin", "main")
			mustGit(t, dir, "fetch", "-q", "origin")
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			if got := milestoneBaseState(dir, "main", "milestone/v1.1"); got != tc.want {
				t.Errorf("milestone/v1.1, which origin lacks: state %v; want %v", got, tc.want)
			}
		})
	}
}

// main and an unrecorded base are never a dead base, whatever the refs say.
func TestMilestoneBaseStateMainAndEmptyArePresent(t *testing.T) {
	dir := t.TempDir()
	for _, base := range []string{"", "main"} {
		if got := milestoneBaseState(dir, "main", base); got != basePresent {
			t.Errorf("base %q: state %v; want present", base, got)
		}
	}
}

// The scope prompt must not tell the agent that create is base's only writer
// now that `milestone set` re-points it.
func TestMilestonePromptNamesBaseSetter(t *testing.T) {
	doc := promptDocText(t, "milestone.md")
	for _, stale := range []string{"create is its only writer", "there is no milestone set base"} {
		if strings.Contains(doc, stale) {
			t.Errorf("assets/prompts/milestone.md still says %q", stale)
		}
	}
	if !strings.Contains(doc, "dross milestone set <version> milestone.base <branch>") {
		t.Error("assets/prompts/milestone.md does not name `dross milestone set <version> milestone.base <branch>`")
	}
}
