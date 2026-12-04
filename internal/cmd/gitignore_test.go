package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/memadvise"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/treefp"
)

// checkIgnored reports whether git considers path ignored in repoDir.
func checkIgnored(t *testing.T, repoDir, path string) bool {
	t.Helper()
	err := exec.Command("git", "-C", repoDir, "check-ignore", "-q", path).Run()
	return err == nil
}

// TestStateJSONNotTracked is the migration itself, asserted against this repo:
// once `git rm --cached` has run, no commit carries state.json, so no checkout
// can replace the live one. Re-adding it puts the incident back.
func TestStateJSONNotTracked(t *testing.T) {
	root := repoRootFromTest(t)
	out, err := exec.Command("git", "-C", root, "ls-files", drossStateIgnorePath).Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "" {
		t.Errorf("%s is still tracked (%q) — run `git rm --cached %s`",
			drossStateIgnorePath, got, drossStateIgnorePath)
	}
}

// TestRepoGitignoreCoversState: the working copy has to be ignored as well as
// untracked, or the next `git add .dross` puts it straight back.
func TestRepoGitignoreCoversState(t *testing.T) {
	root := repoRootFromTest(t)
	if !checkIgnored(t, root, drossStateIgnorePath) {
		t.Errorf("%s is not ignored in this repo's .gitignore", drossStateIgnorePath)
	}
	// Anchoring: with the pattern wrong (or absent), the live file shows up as
	// untracked noise in every `git status` from here on. A staged deletion is
	// fine — that is the untrack commit itself, mid-flight.
	out, err := exec.Command("git", "-C", root, "status", "--porcelain", "--", drossStateIgnorePath).Output()
	if err != nil {
		t.Fatalf("git status: %v", err)
	}
	if got := strings.TrimSpace(string(out)); strings.HasPrefix(got, "??") {
		t.Errorf("git status reports %s as untracked: %q — the ignore pattern is not anchored to the repo root",
			drossStateIgnorePath, got)
	}
}

// TestInitScaffoldsStateIgnore / TestOnboardScaffoldsStateIgnore: both scaffolds
// have to ship the ignore, or a fresh repo re-acquires the bug on its first ship.
func TestInitScaffoldsStateIgnore(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	if !checkIgnored(t, dir, drossStateIgnorePath) {
		t.Errorf("init did not scaffold the state.json ignore:\n%s", readIfExists(t, filepath.Join(dir, ".gitignore")))
	}
}

func TestOnboardScaffoldsStateIgnore(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	chdir(t, dir)
	if err := runCmd(t, Onboard()); err != nil {
		t.Fatalf("onboard: %v", err)
	}
	if !checkIgnored(t, dir, drossStateIgnorePath) {
		t.Errorf("onboard did not scaffold the state.json ignore:\n%s", readIfExists(t, filepath.Join(dir, ".gitignore")))
	}
}

// TestGitignoredStateSurvivesAdd is the property the ignore buys: the directory
// form every dross prompt uses stages the phase artefacts and skips the live
// state. An explicit path would hard-fail here, which is why none remain.
func TestGitignoredStateSurvivesAdd(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "auth", "spec.toml"), "id = \"auth\"\n")

	mustGit(t, dir, "add", ".dross")
	staged := mustGit(t, dir, "diff", "--cached", "--name-only")
	if strings.Contains(staged, drossStateIgnorePath) {
		t.Errorf("`git add .dross` staged the ignored state.json:\n%s", staged)
	}
	if !strings.Contains(staged, ".dross/phases/auth/spec.toml") {
		t.Errorf("`git add .dross` should still stage the phase artefacts:\n%s", staged)
	}
}

// TestEnsureDrossGitignoreIsIdempotent: init and onboard both call it, and a
// repo that runs onboard twice must not accumulate the block.
func TestEnsureDrossGitignoreIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")
	for i := 0; i < 3; i++ {
		if err := ensureDrossGitignore(dir); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	body := readIfExists(t, path)
	for _, e := range drossIgnoreEntries {
		if n := strings.Count(body, e.path+"\n"); n != 1 {
			t.Errorf("pattern %s appears %d times, want 1:\n%s", e.path, n, body)
		}
	}
}

// TestEnsureDrossGitignoreRespectsBroaderPattern: a repo that already ignores
// BOTH seeded paths some other way is left byte-for-byte alone. Appending anyway
// is harmless to git and noisy to the human reading the diff.
//
// Coverage is judged per path, not for the block as a whole — see
// TestIgnoresLocalTomlViaBroaderPattern for the partial case, where a pattern
// covering one path must not suppress the other.
func TestEnsureDrossGitignoreRespectsBroaderPattern(t *testing.T) {
	// Each also covers the mutation report dirs, the memory-advisor state dir
	// and the mutation-timing store, in a different shape: the parent dir with and without its trailing
	// slash, anchored, and the dirs named one by one.
	for _, existing := range []string{
		".dross/\nreports/\nStrykerOutput/\n",
		"# comment\n/.dross/state.json\n/.dross/local.toml\n/.dross/memory\n/.dross/mutation-timing.json\n/reports\n/StrykerOutput\n",
		"node_modules/\n.dross/state.json\n.dross/local.toml\n.dross/memory/\n.dross/mutation-timing.json\nreports/gremlins/\nreports/mutation/\nStrykerOutput/\n",
		".dross/*.json\n.dross/*.toml\n/.dross/memory/\n/reports/\n/StrykerOutput/\n",
	} {
		t.Run(strings.TrimSpace(strings.ReplaceAll(existing, "\n", " ")), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ".gitignore")
			if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := ensureDrossGitignore(dir); err != nil {
				t.Fatal(err)
			}
			if got := readIfExists(t, path); got != existing {
				t.Errorf("an already-covering .gitignore was rewritten:\nwant %q\ngot  %q", existing, got)
			}
		})
	}
}

// TestEnsureGitignoreCoversLocalToml is the c-7 seeding half: a repo with no
// .gitignore at all must end up ignoring the machine-local store as well as
// state.json, and a second call must change nothing.
//
// local.toml is where a host is added to the API allowlist. Tracking it would
// let a cloned repo authorize its own API host — the self-authorizing loop the
// derived allowlist exists to avoid — so the ignore line is not housekeeping,
// it is half the guarantee. (readAllowHosts is the other half, and the only one
// that helps a repo onboarded before this landed.)
func TestEnsureGitignoreCoversLocalToml(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")
	if err := ensureDrossGitignore(dir); err != nil {
		t.Fatal(err)
	}
	first := readIfExists(t, path)
	for _, want := range []string{drossStateIgnorePath, drossLocalIgnorePath} {
		if !strings.Contains(first, want+"\n") {
			t.Errorf("seeded .gitignore does not cover %s:\n%s", want, first)
		}
	}
	if err := ensureDrossGitignore(dir); err != nil {
		t.Fatal(err)
	}
	if second := readIfExists(t, path); second != first {
		t.Errorf("a second call rewrote the file:\nwant %q\ngot  %q", first, second)
	}
}

// TestEnsureGitignoreCoversMemoryState: the memory advisor's turn cache and
// snapshots are ignored both in a repo the seed prepares and in this repo's
// own .gitignore.
func TestEnsureGitignoreCoversMemoryState(t *testing.T) {
	found := false
	for _, e := range drossIgnoreEntries {
		found = found || e.path == drossMemoryIgnorePath
	}
	if !found {
		t.Fatalf("drossIgnoreEntries has no %s entry", drossMemoryIgnorePath)
	}
	paths := []string{memadvise.TurnCachePath, memadvise.SnapshotsDir + "/2026-10-30T00-00-00Z/MEMORY.md"}

	dir := t.TempDir()
	gitInit(t, dir, "")
	if err := ensureDrossGitignore(dir); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if !checkIgnored(t, dir, p) {
			t.Errorf("the seed does not ignore %s:\n%s", p, readIfExists(t, filepath.Join(dir, ".gitignore")))
		}
	}
	root := repoRootFromTest(t)
	for _, p := range paths {
		if !checkIgnored(t, root, p) {
			t.Errorf("this repo's .gitignore does not ignore %s", p)
		}
	}
}

// TestIgnoreEntriesMatchAdvisorPaths: the seeded entry is built from
// memadvise's own constants and covers each path the advisor writes, so a
// moved constant cannot leave its files outside the ignore.
func TestIgnoreEntriesMatchAdvisorPaths(t *testing.T) {
	if want := memadvise.StateDir + "/"; drossMemoryIgnorePath != want {
		t.Errorf("drossMemoryIgnorePath = %q, want %q", drossMemoryIgnorePath, want)
	}
	for _, p := range []string{memadvise.TurnCachePath, memadvise.SnapshotsDir + "/x/MEMORY.md"} {
		covered := false
		for _, e := range drossIgnoreEntries {
			covered = covered || ignoresPath(e.path, p)
		}
		if !covered {
			t.Errorf("no drossIgnoreEntries path covers the advisor path %s", p)
		}
	}
}

// TestIgnoresLocalTomlViaBroaderPattern is the partial-coverage case, and the
// reason coverage is judged per path. `.dross/*.toml` covers local.toml and says
// nothing about state.json; a block-level check would read that as "already
// handled" and leave state.json tracked.
func TestIgnoresLocalTomlViaBroaderPattern(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")
	const existing = ".dross/*.toml\n"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureDrossGitignore(dir); err != nil {
		t.Fatal(err)
	}
	body := readIfExists(t, path)
	if strings.Contains(body, drossLocalIgnorePath+"\n") {
		t.Errorf("local.toml was appended despite an existing covering pattern:\n%s", body)
	}
	if !strings.Contains(body, drossStateIgnorePath+"\n") {
		t.Errorf("state.json was suppressed by a pattern that does not cover it:\n%s", body)
	}
}

// TestEnsureDrossGitignoreAppendsToExisting: a pre-existing .gitignore keeps
// everything it had, and the block lands after it rather than overwriting.
func TestEnsureDrossGitignoreAppendsToExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gitignore")
	const existing = "node_modules/\ndist/\n"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureDrossGitignore(dir); err != nil {
		t.Fatal(err)
	}
	body := readIfExists(t, path)
	if !strings.HasPrefix(body, existing) {
		t.Errorf("existing entries were not preserved:\n%s", body)
	}
	if !strings.Contains(body, drossStateIgnorePath) {
		t.Errorf("the block was not appended:\n%s", body)
	}
	// A negation is a deliberate choice, and re-appending would silently undo it.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, ".gitignore"), []byte("!.dross/state.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureDrossGitignore(dir2); err != nil {
		t.Fatal(err)
	}
	if body := readIfExists(t, filepath.Join(dir2, ".gitignore")); !strings.Contains(body, drossStateIgnorePath+"\n") {
		t.Errorf("a negation must not read as coverage:\n%s", body)
	}
}

// TestEnsureDrossGitignoreSpacingOnBlankTail covers the append arm that fires
// only when an existing .gitignore is empty or already ends in a blank line —
// both ordinary shapes (a touched-but-unused file; an author's trailing blank).
// The append test above uses a file ending in a single newline, so it takes the
// other arm and leaves this one unexecuted.
func TestEnsureDrossGitignoreSpacingOnBlankTail(t *testing.T) {
	for _, tc := range []struct{ name, existing string }{
		{"empty file", ""},
		{"already ends in a blank line", "node_modules/\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ".gitignore")
			if err := os.WriteFile(path, []byte(tc.existing), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := ensureDrossGitignore(dir); err != nil {
				t.Fatal(err)
			}
			body := readIfExists(t, path)

			if !strings.HasPrefix(body, tc.existing) {
				t.Errorf("existing content was not preserved:\ngot %q", body)
			}
			if !strings.Contains(body, drossStateIgnorePath+"\n") {
				t.Errorf("the block was not appended:\n%s", body)
			}
			// The arm's whole job: the separating newline is already there, so
			// adding another would leave a run of three.
			if strings.Contains(body, "\n\n\n") {
				t.Errorf("a redundant blank line was added:\ngot %q", body)
			}
			if tc.existing == "" && strings.HasPrefix(body, "\n") {
				t.Errorf("an empty .gitignore must not gain a leading blank line:\ngot %q", body)
			}
		})
	}
}

// readIfExists returns a file's contents, or "" when it is absent.
func readIfExists(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// TestDocsDoNotClaimStateIsTracked (c-1): a doc that still says state.json is
// committed sends the reader looking for a file no commit has, and a prompt
// that does hard-fails the slash command it belongs to. Scanned rather than
// eyeballed so the claim cannot creep back in a later edit.
func TestDocsDoNotClaimStateIsTracked(t *testing.T) {
	root := repoRootFromTest(t)
	// Phrases that assert the file rides history. Matched case-insensitively on
	// lines that also mention state.json, so unrelated prose is untouched.
	claims := []string{
		"state.json is committed",
		"state.json is tracked",
		"state.json rides",
		"state.json does ride",
		"commits state.json",
	}
	for _, rel := range []string{
		"README.md",
		"docs/dross.1",
		"assets/prompts/init.md",
		"assets/prompts/pause.md",
		"internal/cmd/local.go",
		".gitignore",
	} {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		lower := strings.ToLower(string(b))
		for _, claim := range claims {
			if strings.Contains(lower, claim) {
				t.Errorf("%s still asserts %q — state.json is machine-local and gitignored", rel, claim)
			}
		}
	}
}

// TestDoctorFoundationalDocMatchesBehaviour (c-1/c-6): README's doctor row lists
// doctor's foundational files. It listed state.json, which t-9 removed from the
// set — a doc that contradicts the command it documents is worse than none.
func TestDoctorFoundationalDocMatchesBehaviour(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRootFromTest(t), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	var row string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "`dross doctor`") && strings.Contains(line, "foundational files") {
			row = line
		}
	}
	if row == "" {
		t.Fatal("README has no `dross doctor` row naming its foundational files")
	}
	head, _, _ := strings.Cut(row, "`[remote]`")
	if strings.Contains(head, "state.json`)") {
		t.Errorf("README lists state.json among doctor's foundational files:\n%s", row)
	}
	for _, want := range []string{"`project.toml`", "`rules.toml`"} {
		if !strings.Contains(head, want) {
			t.Errorf("README's foundational list should still name %s:\n%s", want, row)
		}
	}
}

// TestEnsureGitignoreCoversMutationReports: init ignores the report dirs the
// mutation tools write into the work tree, gremlins' and stryker's both.
func TestEnsureGitignoreCoversMutationReports(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	for _, report := range []string{"reports/gremlins/internal_cmd.json", "reports/mutation/mutation.json", "StrykerOutput/2026-10-05/reports/mutation-report.json"} {
		if !checkIgnored(t, dir, report) {
			t.Errorf("init did not ignore %s:\n%s", report, readIfExists(t, filepath.Join(dir, ".gitignore")))
		}
	}
}

// TestMutationReportIgnoreLeavesProjectReports: only the tool-owned dirs are
// seeded — a project's own file under reports/ is still seen by git.
func TestMutationReportIgnoreLeavesProjectReports(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	if checkIgnored(t, dir, "reports/q3.csv") {
		t.Errorf("the seeded ignore swallowed a project's own reports/ file:\n%s", readIfExists(t, filepath.Join(dir, ".gitignore")))
	}
}

// TestSeededReportsKeepTheVerdictFresh: once seeded, a verify run's own
// reports do not move the tree its verdict measured.
func TestSeededReportsKeepTheVerdictFresh(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	gitCommit(t, dir, "init")
	before, err := treefp.MeasuredTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "reports/gremlins/internal_cmd.json"), "{}\n")
	mustWrite(t, filepath.Join(dir, "reports/mutation/mutation.json"), "{}\n")
	after, err := treefp.MeasuredTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	if after.Tree != before.Tree {
		t.Error("a verify run's own mutation reports changed the measured tree")
	}
}

// TestTimingStoreIgnoredBySeed: a fresh repo seeded by ensureDrossGitignore
// ignores the mutation-timing store, and a second seed leaves .gitignore alone.
func TestTimingStoreIgnoredBySeed(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	if err := ensureDrossGitignore(dir); err != nil {
		t.Fatal(err)
	}
	if !checkIgnored(t, dir, mutationtiming.File) {
		t.Fatalf("the seed does not ignore %s:\n%s", mutationtiming.File, readIfExists(t, filepath.Join(dir, ".gitignore")))
	}
	before := readIfExists(t, filepath.Join(dir, ".gitignore"))
	if err := ensureDrossGitignore(dir); err != nil {
		t.Fatal(err)
	}
	if after := readIfExists(t, filepath.Join(dir, ".gitignore")); after != before {
		t.Errorf("second seed changed .gitignore:\n%s", after)
	}
}

// TestRepoGitignoreCoversTimingStore: this repo's own .gitignore covers the
// store, so dogfooding verify never dirties the tree.
func TestRepoGitignoreCoversTimingStore(t *testing.T) {
	if !checkIgnored(t, repoRootFromTest(t), mutationtiming.File) {
		t.Errorf("this repo's .gitignore does not ignore %s", mutationtiming.File)
	}
}

// TestTimingIgnoreEntryMatchesStoreFile: the seeded entry is the store's own
// constant, so renaming the store without the ignore fails here.
func TestTimingIgnoreEntryMatchesStoreFile(t *testing.T) {
	covered := false
	for _, e := range drossIgnoreEntries {
		covered = covered || (e.path == mutationtiming.File && ignoresPath(e.path, mutationtiming.File))
	}
	if !covered {
		t.Errorf("no drossIgnoreEntries entry is exactly mutationtiming.File (%s)", mutationtiming.File)
	}
}
