package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// The standing regression for this phase's whole reason to exist.
//
// Before diff scoping, `dross verify` handed gremlins a package and took the
// package's answer. A survivor in a file the phase never opened was reported
// as the phase's survivor, failed its verdict, and dragged its score down;
// a neighbour's kills lifted the same score back up. These tests drive the
// real CLI over a real git repo and assert on the artefacts, not on printed
// text, so a regression cannot hide behind a reworded summary line.

// TestScopingAttributionHoldsEndToEnd: two survivors in one package, one in
// the file the phase edited and one in its untouched sibling. Exactly one of
// them is this phase's.
func TestScopingAttributionHoldsEndToEnd(t *testing.T) {
	dir := scopedVerifyRepo(t, "attrib")
	phaseSpec(t, "01-attrib")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go only")
	mustSetBase(t, "01-attrib", "base")

	useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(
			map[string]mutation.FileStat{
				"a.go": {Killed: 1, Survived: 1},
				"b.go": {Killed: 9, Survived: 1},
			},
			mutation.Mutant{File: "a.go", Line: 3, Op: "CONDITIONALS_BOUNDARY"},
			mutation.Mutant{File: "b.go", Line: 3, Op: "CONDITIONALS_NEGATION"},
		)})

	if err := runCmd(t, Verify(), "01-attrib"); err != nil {
		t.Fatalf("verify: %v", err)
	}

	tests, err := verify.LoadTests(filepath.Join(dir, ".dross/phases/01-attrib/tests.json"))
	if err != nil {
		t.Fatal(err)
	}
	if tests == nil {
		t.Fatal("tests.json was not written")
	}

	// The sibling's survivor is recorded, in full, and only there.
	if len(tests.OutOfScope) != 1 {
		t.Fatalf("expected exactly one filtered survivor, got %+v", tests.OutOfScope)
	}
	if got := tests.OutOfScope[0]; got.File != "b.go" || got.Line != 3 || got.Op != "CONDITIONALS_NEGATION" {
		t.Errorf("filtered survivor lost detail: %+v", got)
	}
	for _, lr := range tests.Languages {
		if lr.Mutation == nil {
			continue
		}
		for _, m := range lr.Mutation.Surviving {
			if m.File == "b.go" {
				t.Errorf("the sibling's survivor is still a phase survivor: %+v", m)
			}
		}
		// b.go's nine kills must not have lifted the score either. Pruning
		// the survivor list alone would leave 10/11 = 0.91 here.
		if lr.Mutation.Killed != 1 {
			t.Errorf("out-of-scope kills entered the numerator: killed=%d want 1", lr.Mutation.Killed)
		}
	}

	v, err := verify.LoadVerify(filepath.Join(dir, ".dross/phases/01-attrib/verify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if v.Summary.MutationScore != 0.5 {
		t.Errorf("score = %v want 0.50 (1 killed / 2 in scope), not 0.91", v.Summary.MutationScore)
	}
	if v.Summary.MutantsInScope != 2 {
		t.Errorf("mutants_in_scope = %d want 2", v.Summary.MutantsInScope)
	}

	// Attribution is the claim under test: exactly one survivor is reported as
	// THIS PHASE's ("gremlins mutant survived"). The sibling still appears, as
	// unclassified out-of-scope debt with the verbs that clear it — visible, but
	// never attributed to this phase and never in its score.
	// The phase's own survivor is BLOCKING — an unclassified survivor inside
	// the diff is the mutation leg's fail lever. The sibling's stays a FLAG:
	// visible for draining, never able to fail a phase that did not create it.
	var phaseBlocking, siblingFlags []verify.Finding
	for _, f := range v.Findings {
		switch {
		case strings.Contains(f.Text, "mutant survived: b.go"):
			t.Errorf("the untouched sibling was attributed to this phase: %+v", f)
		case f.Severity == "FLAG" && strings.Contains(f.Text, "unclassified out-of-scope survivor: b.go"):
			siblingFlags = append(siblingFlags, f)
		case f.Severity == "BLOCKING":
			phaseBlocking = append(phaseBlocking, f)
		}
	}
	if len(phaseBlocking) != 1 || !strings.Contains(phaseBlocking[0].Text, "a.go") {
		t.Errorf("expected exactly one phase BLOCKING finding, for a.go's survivor: %+v", phaseBlocking)
	}
	if len(siblingFlags) != 1 {
		t.Errorf("the sibling's survivor must be surfaced once as unclassified: %+v", siblingFlags)
	}
}

// TestScopingVacuousPassIsNotReachable is the failure mode that makes this
// phase load-bearing rather than cosmetic.
//
// If every mutant filters out — a mis-scoped run, a tool whose paths don't
// match, an adapter pointed at the wrong tree — the naive result is 0 killed,
// 0 survived, score 0.00, no findings. That is byte-for-byte what a phase with
// perfect tests and nothing left to kill looks like. The run must be
// distinguishable from a clean one by its status and by a NOTE that says how
// much was dropped.
func TestScopingVacuousPassIsNotReachable(t *testing.T) {
	dir := scopedVerifyRepo(t, "vacuous")
	phaseSpec(t, "01-vacuous")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go")
	mustSetBase(t, "01-vacuous", "base")

	// Paths that match nothing in scope — the shape an unprefixed gremlins
	// report or a mis-rooted stryker report actually has.
	useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(
			map[string]mutation.FileStat{"/elsewhere/a.go": {Survived: 3}},
			mutation.Mutant{File: "/elsewhere/a.go", Line: 1, Op: "X"},
			mutation.Mutant{File: "/elsewhere/a.go", Line: 2, Op: "Y"},
			mutation.Mutant{File: "/elsewhere/a.go", Line: 3, Op: "Z"},
		)})

	if err := runCmd(t, Verify(), "01-vacuous"); err != nil {
		t.Fatalf("verify: %v", err)
	}

	v, err := verify.LoadVerify(filepath.Join(dir, ".dross/phases/01-vacuous/verify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if v.Summary.MutationStatus != verify.MutationOutOfScope {
		t.Errorf("status = %q want %q — a run that measured nothing must say so",
			v.Summary.MutationStatus, verify.MutationOutOfScope)
	}
	if v.Summary.MutantsInScope != 0 {
		t.Errorf("mutants_in_scope = %d want 0", v.Summary.MutantsInScope)
	}

	var note string
	for _, f := range v.Findings {
		if f.Severity == "NOTE" && strings.Contains(f.Text, "out-of-scope survivor") {
			note = f.Text
		}
		// Nothing in scope survived, so nothing may be attributed to this
		// phase. The filtered mutants are still FLAGged as unclassified
		// out-of-scope debt — that is triage, not this phase's verdict, and
		// it is what keeps a mis-scoped run from reading as a clean one.
		if f.Severity == "FLAG" && !strings.Contains(f.Text, "unclassified out-of-scope survivor") {
			t.Errorf("nothing in scope survived; there is nothing to FLAG as this phase's: %+v", f)
		}
	}
	if note == "" {
		t.Fatalf("no NOTE recorded the filtered set: %+v", v.Findings)
	}
	if !strings.Contains(note, "3") {
		t.Errorf("the NOTE must name how many were filtered: %q", note)
	}

	// The distinguishing test: a genuinely clean run over the same phase must
	// NOT produce this status. If both look the same, the signal is worthless.
	dir2 := scopedVerifyRepo(t, "clean")
	phaseSpec(t, "01-clean")
	writeScopeFile(t, dir2, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir2, "commit", "-qam", "phase edits a.go")
	mustSetBase(t, "01-clean", "base")
	useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 3}})})

	if err := runCmd(t, Verify(), "01-clean"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	clean, err := verify.LoadVerify(filepath.Join(dir2, ".dross/phases/01-clean/verify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if clean.Summary.MutationStatus != verify.MutationMeasured {
		t.Errorf("a real 3/3 run must read as measured, got %q", clean.Summary.MutationStatus)
	}
	if clean.Summary.MutationScore != 1.0 || clean.Summary.MutantsInScope != 3 {
		t.Errorf("clean run: score=%v in_scope=%d want 1.00 over 3",
			clean.Summary.MutationScore, clean.Summary.MutantsInScope)
	}
}

// TestScopingHasNoOptOut pins the scoping_always_on lock by enumerating the
// command's entire flag set against an allowlist, rather than guessing at the
// names an opt-out might take. Adding any flag to `dross verify` fails this
// until it is listed here — which is the point: a new flag is exactly where an
// opt-out would arrive, and it should take a deliberate edit to add one.
func TestScopingHasNoOptOut(t *testing.T) {
	allowed := map[string]bool{
		// Skips mutation ENTIRELY (status becomes "skipped"); it does not run
		// the adapters with attribution turned off, which is what an opt-out
		// would mean.
		"skip-mutation": true,
		// Moves WHERE the run happens, not what it scopes to. The detached
		// dispatch derives its packages from the same scoped file set the
		// attached path does (DetachSteps takes `files`, which is already the
		// scoped union), and the collected report goes through the same
		// filtering — so a detached run cannot be a wider run.
		"detach": true,
		// Moves WHEN the detached run starts. Touches neither the file set nor
		// the attribution; a scheduled run scopes exactly as the immediate one
		// it would otherwise have been.
		"at": true,
		// Moves where the stryker REPORT comes from — the file already on
		// disk instead of a fresh launch — not what it scopes to. The reuse
		// arm computes the same requested/narrowed set from the same scoped
		// file list, and the parsed report goes through the same post-Report
		// filter, so a reused report cannot be a wider run either. What it
		// CAN be is stale, which is why it prints the report's mtime.
		"reuse-report": true,
		// Moves where the diff STARTS, not whether one is taken. It exists
		// for the post-merge case, where merge-base(base, HEAD) is HEAD and
		// the git side would otherwise contribute nothing at all. It is not
		// free of narrowing: a base LATER than the true fork yields fewer
		// hunks, and on a ranged stryker leg fewer hunks is fewer instrumented
		// lines (the recorded files themselves never leave scope — the union
		// with changes.json holds). That is accepted because the value is an
		// explicit, user-typed commit, resolved or refused (never degraded),
		// and named on Scope.Degraded so the run prints the substitution —
		// the same trust changes.json's own base_commit already carries.
		"base": true,
		// Moves what happens when the granted host is HELD — refuse with
		// exit 15 instead of waiting — not what the run scopes to. A run
		// that refused measured nothing; one that waited scopes exactly as
		// the immediate one it would otherwise have been.
		"no-wait": true,
		// Moves which in-scope files are measured again, not which files are in
		// scope. Without it an unchanged file keeps its recorded result, and the
		// score covers both kinds; with it every in-scope file is measured, and
		// no file outside the scope comes in.
		"full": true,
	}

	var got []string
	Verify().Flags().VisitAll(func(f *pflag.Flag) { got = append(got, f.Name) })
	sort.Strings(got)

	for _, name := range got {
		if !allowed[name] {
			t.Errorf("unexpected flag --%s on `dross verify`: diff scoping is unconditional, "+
				"so any new flag needs a deliberate look before it is allowlisted here", name)
		}
	}
}

// --- survivor lifecycle wiring (t-8) ---

// lifecycleRepo builds the standard two-file scoped repo: a.go is the phase's
// own file, b.go its untouched sibling, each with one survivor. Returns the
// repo dir; the phase id is "01-<slug>".
func lifecycleRepo(t *testing.T, slug string) string {
	t.Helper()
	dir := scopedVerifyRepo(t, slug)
	phaseSpec(t, "01-"+slug)
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go")
	if err := runCmd(t, Changes(), "record", "01-"+slug, "t-1", "--files", "a.go"); err != nil {
		t.Fatal(err)
	}
	mustSetBase(t, "01-"+slug, "base")
	useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(
			map[string]mutation.FileStat{"a.go": {Survived: 1}, "b.go": {Survived: 1}},
			mutation.Mutant{File: "a.go", Line: 3, Op: "CONDITIONALS_BOUNDARY"},
			mutation.Mutant{File: "b.go", Line: 3, Op: "CONDITIONALS_NEGATION"},
		)})
	return dir
}

func runVerifyCapturing(t *testing.T, phaseID string) string {
	t.Helper()
	return captureStdout(t, func() {
		if err := runCmd(t, Verify(), phaseID); err != nil {
			t.Fatalf("verify %s: %v", phaseID, err)
		}
	})
}

// TestVerifyReadsStoreAcrossPhases is c-3 through the CLI: an acceptance
// recorded while one phase was current still suppresses in a LATER phase's
// verify run. A phase-local read would resurrect the whole drained backlog the
// moment the phase changed — the failure that killed the board mapping.
func TestVerifyReadsStoreAcrossPhases(t *testing.T) {
	dir := lifecycleRepo(t, "crossphase")

	// Accept b.go's survivor while phase 01-crossphase is current.
	if err := runCmd(t, Survivor(), "accept", "b.go:3",
		"--op", "CONDITIONALS_NEGATION", "--reason", "unreachable by design"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	// Now a DIFFERENT phase becomes current and runs verify.
	if err := runCmd(t, State(), "set", "current_phase", "later"); err != nil {
		t.Fatal(err)
	}

	out := runVerifyCapturing(t, "01-crossphase")
	if !strings.Contains(out, "1 accepted") {
		t.Errorf("acceptance from an earlier phase stopped applying:\n%s", out)
	}
	vbody := mustRead(t, filepath.Join(dir, ".dross/phases/01-crossphase/verify.toml"))
	if strings.Contains(vbody, "b.go") {
		t.Errorf("accepted survivor still reported in a later phase's run:\n%s", vbody)
	}
}

// TestVerifyPrintsLifecycleCounts pins the summary line that makes the drain
// measurable, and that the four counts sum to the run's survivor total.
func TestVerifyPrintsLifecycleCounts(t *testing.T) {
	lifecycleRepo(t, "counts")

	out := runVerifyCapturing(t, "01-counts")
	if !strings.Contains(out, "survivors: 1 in-diff, 0 routed, 0 accepted, 1 out-of-diff unclassified") {
		t.Errorf("lifecycle summary line missing or wrong:\n%s", out)
	}
	// The unrouted, unaccepted out-of-scope survivor must NOT read as zero
	// unclassified — that is the state the whole phase exists to surface.
	if strings.Contains(out, "0 out-of-diff unclassified") {
		t.Errorf("an unrouted out_of_scope survivor read as zero unclassified:\n%s", out)
	}
	// mutation-score-truth: the in-diff survivor is undispositioned, so the
	// gate line must say the gate is OPEN. Before, this run printed
	// "0 unclassified" while verify.toml recorded unclassified_in_scope = 1.
	if !strings.Contains(out, "VERDICT GATE IS OPEN") {
		t.Errorf("an undispositioned in-diff survivor did not open the gate on stdout:\n%s", out)
	}
}

// TestVerifyWithoutStoreIsUnchangedForInScopeSurvivors: with no survivors.toml,
// the phase's own findings must be exactly what they were before this phase
// landed. The lifecycle machinery is additive; it must not rewrite the verdict
// surface of a repo that never accepted anything.
func TestVerifyWithoutStoreIsUnchangedForInScopeSurvivors(t *testing.T) {
	dir := lifecycleRepo(t, "nostore")

	runVerifyCapturing(t, "01-nostore")
	if _, err := os.Stat(filepath.Join(dir, ".dross", survivor.StoreFile)); !os.IsNotExist(err) {
		t.Fatalf("verify created a store it should not have (stat err = %v)", err)
	}
	vbody := mustRead(t, filepath.Join(dir, ".dross/phases/01-nostore/verify.toml"))
	if !strings.Contains(vbody, "gremlins mutant survived: a.go:3 (CONDITIONALS_BOUNDARY)") {
		t.Errorf("in-scope FLAG text drifted from pre-phase behaviour:\n%s", vbody)
	}
	if strings.Contains(vbody, "a.go:3 (CONDITIONALS_BOUNDARY) —") {
		t.Errorf("an in-diff survivor gained an explanatory suffix it should not have:\n%s", vbody)
	}
}

// TestVerifyCorruptStoreFailsLoud: a malformed store must stop the run, not
// proceed with zero acceptances. Failing open would silently re-emit the entire
// drained backlog and, on the next accept, rewrite the file without the entries
// it could not read.
func TestVerifyCorruptStoreFailsLoud(t *testing.T) {
	dir := lifecycleRepo(t, "corrupt")
	mustWrite(t, filepath.Join(dir, ".dross", survivor.StoreFile), "[[accepted\nkey = = broken\n")

	err := runCmd(t, Verify(), "01-corrupt")
	if err == nil {
		t.Fatal("verify proceeded past a corrupt survivors.toml, want an error")
	}
	if !strings.Contains(err.Error(), "survivors") {
		t.Errorf("error should name the survivors store, got %v", err)
	}
}

// TestVerifyReportsStaleAcceptance is c-5 through the CLI, as
// survivor-store-stale-remeasure c-7 re-decided it: an acceptance whose text is
// gone surfaces as exactly one BLOCKING finding naming the file, the key, the
// structural reason and the one command that clears it — and moves nothing
// else: not the score, not the scope summary.
//
// It used to assert the opposite severity. A structural orphan suppresses
// nothing and no run can revive it (the key hashes the whole line text), so a
// NOTE was the one severity nobody had to act on — and 216 of them sat in a real
// store, re-listed by every verify, for weeks.
func TestVerifyReportsStaleAcceptance(t *testing.T) {
	dir := lifecycleRepo(t, "stale")

	if err := runCmd(t, Survivor(), "accept", "b.go:3",
		"--op", "CONDITIONALS_NEGATION", "--reason", "unreachable by design"); err != nil {
		t.Fatal(err)
	}
	key := onlyAcceptedKey(t, dir)
	before := runVerifyCapturing(t, "01-stale")
	beforeToml := mustRead(t, filepath.Join(dir, ".dross/phases/01-stale/verify.toml"))
	if got := staleFindings(t, dir, "01-stale"); len(got) != 0 {
		t.Fatalf("a live acceptance produced stale findings: %+v", got)
	}

	// Rewrite b.go so the accepted text no longer occurs anywhere in it.
	writeScopeFile(t, dir, "b.go", "package x\n\nfunc B() string { return \"gone\" }\n")

	out := runVerifyCapturing(t, "01-stale")
	if n := strings.Count(out, "1 accepted"); n != 0 {
		t.Errorf("a stale acceptance still counted as suppressing: %s", out)
	}
	vbody := mustRead(t, filepath.Join(dir, ".dross/phases/01-stale/verify.toml"))
	got := staleFindings(t, dir, "01-stale")
	if len(got) != 1 {
		t.Fatalf("want exactly 1 stale-acceptance finding, got %d:\n%s", len(got), vbody)
	}
	f := got[0]
	if f.Severity != "BLOCKING" {
		t.Errorf("a text-gone acceptance must be BLOCKING, got %q: %s", f.Severity, f.Text)
	}
	wantPrefix := "stale acceptance: b.go (" + key + ") — " + survivor.ReasonTextGone
	if !strings.HasPrefix(f.Text, wantPrefix) {
		t.Errorf("finding lost the prefix callers grep for:\n got %q\nwant prefix %q", f.Text, wantPrefix)
	}
	if !strings.Contains(f.Text, "dross survivor retire "+key) {
		t.Errorf("finding does not name the command that clears it: %q", f.Text)
	}
	if strings.Contains(f.Text, "--stale") {
		t.Errorf("finding suggests a --stale sweep, which also retires run-scoped entries: %q", f.Text)
	}
	// The score is untouched by staleness in either direction.
	if scoreLine(t, beforeToml) != scoreLine(t, vbody) {
		t.Errorf("staleness changed the mutation score: %q vs %q", scoreLine(t, beforeToml), scoreLine(t, vbody))
	}
	if !strings.Contains(before, "in-scope mutants") || !strings.Contains(out, "in-scope mutants") {
		t.Errorf("scope summary missing from one of the runs")
	}
}

// TestVerifyBlocksFileGoneAcceptance is the other structural arm: the file the
// acceptance names is gone from the tree. Same severity, same command, the
// file-gone reason.
func TestVerifyBlocksFileGoneAcceptance(t *testing.T) {
	dir := lifecycleRepo(t, "filegone")

	if err := runCmd(t, Survivor(), "accept", "b.go:3",
		"--op", "CONDITIONALS_NEGATION", "--reason", "unreachable by design"); err != nil {
		t.Fatal(err)
	}
	key := onlyAcceptedKey(t, dir)
	if err := os.Remove(filepath.Join(dir, "b.go")); err != nil {
		t.Fatal(err)
	}

	runVerifyCapturing(t, "01-filegone")
	got := staleFindings(t, dir, "01-filegone")
	if len(got) != 1 {
		t.Fatalf("want exactly 1 stale-acceptance finding, got %d: %+v", len(got), got)
	}
	f := got[0]
	if f.Severity != "BLOCKING" {
		t.Errorf("a file-gone acceptance must be BLOCKING, got %q: %s", f.Severity, f.Text)
	}
	if !strings.HasPrefix(f.Text, "stale acceptance: b.go ("+key+") — "+survivor.ReasonFileGone) {
		t.Errorf("finding does not carry the file-gone reason: %q", f.Text)
	}
	if !strings.Contains(f.Text, "dross survivor retire "+key) {
		t.Errorf("finding does not name the command that clears it: %q", f.Text)
	}
}

// TestVerifyKeepsUncheckableAcceptanceANote: an entry that could not be
// CHECKED is not an entry that is gone. A textless acceptance and one whose
// file cannot be read stay NOTEs with no retire suggestion — blocking on a
// permissions blip would push a user to retire a live acceptance.
func TestVerifyKeepsUncheckableAcceptanceANote(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file; the unreadable arm cannot be staged")
	}
	dir := lifecycleRepo(t, "uncheckable")

	// c.go is gitignored, so nothing but the staleness pass ever reads it.
	// Untracked is not enough: verify fingerprints the tree it measures by
	// staging the work tree into a scratch index, which cannot read a
	// mode-000 file and refuses the run before the staleness pass is reached.
	// Appended, not written: init's .gitignore already carries dross's own
	// machine-local entries, and dropping them would change the fingerprint.
	ignore, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ignore.WriteString("\nc.go\n"); err != nil {
		t.Fatal(err)
	}
	if err := ignore.Close(); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "c.go")
	mustWrite(t, locked, "package x\n\nfunc C() bool { return true }\n")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o644) })

	const textless, unreadable = "00000000000000aa", "00000000000000bb"
	mustWrite(t, filepath.Join(dir, ".dross", survivor.StoreFile),
		"[[accepted]]\n  key = \""+textless+"\"\n  file = \"a.go\"\n  op = \"CONDITIONALS_BOUNDARY\"\n"+
			"  reason = \"planted: an entry that records no text\"\n\n"+
			"[[accepted]]\n  key = \""+unreadable+"\"\n  file = \"c.go\"\n  op = \"CONDITIONALS_BOUNDARY\"\n"+
			"  text = \"func C() bool { return true }\"\n  reason = \"planted: an entry whose file cannot be read\"\n")

	runVerifyCapturing(t, "01-uncheckable")
	v, err := verify.LoadVerify(filepath.Join(dir, ".dross/phases/01-uncheckable/verify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{textless, unreadable} {
		var named []verify.Finding
		for _, f := range v.Findings {
			if strings.Contains(f.Text, key) {
				named = append(named, f)
			}
		}
		if len(named) != 1 {
			t.Fatalf("want exactly 1 finding naming %s, got %d: %+v", key, len(named), named)
		}
		f := named[0]
		if f.Severity != "NOTE" {
			t.Errorf("an uncheckable acceptance (%s) must stay a NOTE, got %q: %s", key, f.Severity, f.Text)
		}
		if !strings.HasPrefix(f.Text, "acceptance could not be checked:") {
			t.Errorf("an uncheckable acceptance (%s) was reported as something else: %q", key, f.Text)
		}
		if strings.Contains(f.Text, "survivor retire") {
			t.Errorf("an uncheckable acceptance (%s) was offered for retirement: %q", key, f.Text)
		}
	}
}

// staleFindings returns the phase's findings that carry the staleness prefix,
// with their severities — counting substrings of the TOML body cannot tell
// which severity belongs to which finding.
func staleFindings(t *testing.T, dir, phaseID string) []verify.Finding {
	t.Helper()
	v, err := verify.LoadVerify(filepath.Join(dir, ".dross/phases", phaseID, "verify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var out []verify.Finding
	for _, f := range v.Findings {
		if strings.HasPrefix(f.Text, "stale acceptance: ") {
			out = append(out, f)
		}
	}
	return out
}

// scoreLine extracts the mutation_score line from a verify.toml body.
func scoreLine(t *testing.T, body string) string {
	t.Helper()
	for _, l := range strings.Split(body, "\n") {
		if strings.Contains(l, "mutation_score") {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// TestVerifyPersistsKeyAndStateIntoTestsJSON: the classification has to reach
// the persisted record, on both in-scope and out-of-scope survivors. A state
// that lives only in the printed summary is invisible to the next run.
func TestVerifyPersistsKeyAndStateIntoTestsJSON(t *testing.T) {
	dir := lifecycleRepo(t, "persist")

	// Route the sibling's survivor so a non-trivial state is persisted too.
	// The deferred entry lands in the CURRENT phase's spec, so point state at
	// the phase whose spec this fixture actually wrote.
	if err := runCmd(t, State(), "set", "current_phase", "01-persist"); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(t, Survivor(), "route", "b.go:3",
		"--op", "CONDITIONALS_NEGATION", "--target", "01-persist"); err != nil {
		t.Fatalf("route: %v", err)
	}
	runVerifyCapturing(t, "01-persist")

	body := mustRead(t, filepath.Join(dir, ".dross/phases/01-persist/tests.json"))
	var tests verify.Tests
	if err := json.Unmarshal([]byte(body), &tests); err != nil {
		t.Fatalf("tests.json is not parseable: %v\n%s", err, body)
	}

	var inScope []mutation.Mutant
	for _, lr := range tests.Languages {
		if lr.Mutation != nil {
			inScope = append(inScope, lr.Mutation.Surviving...)
		}
	}
	if len(inScope) != 1 {
		t.Fatalf("want 1 in-scope survivor in tests.json, got %d", len(inScope))
	}
	if inScope[0].Key == "" || inScope[0].Lifecycle != verify.LifecycleInDiff {
		t.Errorf("in-scope survivor persisted without key/state: %+v", inScope[0])
	}
	if len(tests.OutOfScope) != 1 {
		t.Fatalf("want 1 out_of_scope entry, got %d", len(tests.OutOfScope))
	}
	o := tests.OutOfScope[0]
	if o.Key == "" || o.Lifecycle != verify.LifecycleRouted {
		t.Errorf("out_of_scope entry persisted without key/state: %+v", o)
	}
	if !strings.Contains(o.Note, "01-persist") {
		t.Errorf("routed entry lost its destination: %+v", o)
	}
}

// --- t-5: an escaping changes.json path aborts the run ----------------------

// seedEscapingChanges hand-edits a phase's changes.json to record one in-repo
// file and one path escaping the repo, and seeds a REAL file at that path
// outside the tree.
//
// The real file is the point. Without it the run would be stopped by the `gone`
// lane — the path does not exist — and the test would pass whether or not the
// gate exists. With it, a run that reached os.Stat would have found the file
// and dispatched it to a mutation adapter, so only the gate can refuse it.
// It returns the absolute path of the seeded file.
func seedEscapingChanges(t *testing.T, dir, phaseID string) string {
	t.Helper()
	outside := filepath.Join(filepath.Dir(dir), "x.go")
	if err := os.WriteFile(outside, []byte("package outside\n\nfunc X() bool { return true }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(outside) })

	root := filepath.Join(dir, ".dross")
	path := changes.FilePath(root, phaseID)
	ch, err := changes.Load(path, phaseID)
	if err != nil {
		t.Fatal(err)
	}
	ch.Record("t-1", []string{"a.go", "../x.go"}, "abc1234", "", nil)
	if err := ch.Save(path); err != nil {
		t.Fatal(err)
	}
	return outside
}

// assertEscapeRefusal checks the refusal is diagnosable (c-5) and is the HARD
// lane, not the soft one.
func assertEscapeRefusal(t *testing.T, dir string, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("verify accepted a changes.json recording a path outside the repo")
	}
	for _, want := range []string{"../x.go", "changes.json", dir} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q:\n%s", want, err.Error())
		}
	}
	// The escape must not have been softened into a degraded note or a skip.
	for _, forbidden := range []string{"ignored out-of-repo path", "gone", "skipped"} {
		if strings.Contains(err.Error(), forbidden) {
			t.Errorf("the escape was downgraded (%q) rather than refused:\n%s", forbidden, err.Error())
		}
	}
}

// TestVerifyRefusesEscapingRecordedPathEndToEnd drives the real CLI. A stub
// adapter is installed deliberately: without the gate this run SUCCEEDS and
// writes both artefacts, so the assertions below are a must-trip rather than a
// tautology.
func TestVerifyRefusesEscapingRecordedPathEndToEnd(t *testing.T) {
	dir := scopedVerifyRepo(t, "escape")
	phaseSpec(t, "01-escape")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go")
	mustSetBase(t, "01-escape", "base")
	seedEscapingChanges(t, dir, "01-escape")

	stub := &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})}
	useStubAdapter(t, stub)

	err := runCmd(t, Verify(), "01-escape")
	// c-2's "not dispatched to a mutation adapter", asserted rather than
	// inferred from the missing artefacts: a run that dispatched and THEN
	// refused would write nothing either. Checked before the refusal itself so
	// an ungated run reports this too, not only the missing error.
	if len(stub.got) != 0 {
		t.Errorf("the mutation adapter was handed %v for a refused scope", stub.got)
	}
	assertEscapeRefusal(t, dir, err)

	// Nothing was written: the refusal lands before RunScoped, so neither
	// artefact exists to be mistaken for a verdict.
	root := filepath.Join(dir, ".dross")
	testsPath, verifyPath := verify.FilePaths(root, "01-escape")
	for _, p := range []string{testsPath, verifyPath} {
		if _, statErr := os.Stat(p); statErr == nil {
			t.Errorf("%s was written for a refused run", filepath.Base(p))
		}
	}
}

// TestVerifyResultsRefusesEscapingRecordedPath covers the detached
// finish/collect path, which rebuilds the same scope from the same inputs.
// Guarding only the attached call site leaves this red.
func TestVerifyResultsRefusesEscapingRecordedPath(t *testing.T) {
	dir := scopedVerifyRepo(t, "escape-detached")
	phaseSpec(t, "01-escape-detached")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go")
	mustSetBase(t, "01-escape-detached", "base")
	seedEscapingChanges(t, dir, "01-escape-detached")

	root := filepath.Join(dir, ".dross")
	if err := recordDetachedRun(root, dir, detachedRun{
		Phase: "01-escape-detached", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 0}, nil)

	assertEscapeRefusal(t, dir, collectDetached("01-escape-detached"))

	testsPath, verifyPath := verify.FilePaths(root, "01-escape-detached")
	for _, p := range []string{testsPath, verifyPath} {
		if _, statErr := os.Stat(p); statErr == nil {
			t.Errorf("%s was written for a refused collect", filepath.Base(p))
		}
	}
}

// stubRangeAdapter is stubMutationAdapter with the optional RangeRunner half:
// it records the range map RunScoped handed it, so a test can see whether the
// real scope pipeline narrowed anything.
type stubRangeAdapter struct {
	stubMutationAdapter
	ranges map[string][]mutation.Range
	// constructs is the canned resolver answer for every file; asked records
	// which files were resolved, in order.
	constructs []mutation.Construct
	asked      []string
}

func (s *stubRangeAdapter) RunRanges(files []string, ranges map[string][]mutation.Range) (*mutation.Report, error) {
	s.ranges = ranges
	return s.stubMutationAdapter.Run(files)
}

func (s *stubRangeAdapter) Constructs(file string) ([]mutation.Construct, error) {
	s.asked = append(s.asked, file)
	if s.constructs == nil {
		return []mutation.Construct{{Start: 30, End: 50, Kind: "FunctionDeclaration", Name: "edited"}}, nil
	}
	return s.constructs, nil
}

// TestVerifyOutputNamesWholeFileLegs: a leg that measured whole files must
// say so and never read as ranged; a leg that ranged must say that and never
// call its ranged file whole-file. Same fixture as
// TestScopingAttributionHoldsEndToEnd, read through stdout this once because
// the printed line IS the claim under test.
func TestVerifyOutputNamesWholeFileLegs(t *testing.T) {
	dir := scopedVerifyRepo(t, "wording")
	phaseSpec(t, "01-wording")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go only")
	mustSetBase(t, "01-wording", "base")

	// Gremlins' shape: Adapter, not RangeRunner.
	useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})})
	out := runVerifyCapturing(t, "01-wording")

	var sawWholeFile bool
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "whole-file") && strings.Contains(line, verify.WholeFileNoRangeRunner) {
			sawWholeFile = true
		}
	}
	if !sawWholeFile {
		t.Errorf("no line names the gremlins leg whole-file with its reason:\n%s", out)
	}
	if strings.Contains(out, "ranged") {
		t.Errorf("a whole-file run printed as ranged:\n%s", out)
	}

	// The other side: a RangeRunner over the same repo is told a.go's padded
	// range and prints as ranged, never whole-file for that file.
	ranger := &stubRangeAdapter{stubMutationAdapter: stubMutationAdapter{name: "stryker", exts: []string{".go"},
		report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})}}
	useStubAdapter(t, ranger)
	out = captureStdout(t, func() {
		if err := runCmd(t, Verify(), "01-wording", "--full"); err != nil {
			t.Fatalf("verify --full: %v", err)
		}
	})

	if !strings.Contains(out, "ranged stryker 1 file(s)") {
		t.Errorf("a ranged leg did not print as ranged:\n%s", out)
	}
	if strings.Contains(out, "pad") {
		t.Errorf("a ranged leg still speaks of a pad:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "whole-file") && strings.Contains(line, "a.go") {
			t.Errorf("the ranged file printed as whole-file: %s", line)
		}
	}
	if len(ranger.ranges["a.go"]) == 0 {
		t.Errorf("the stub was never handed a.go's range: %v", ranger.ranges)
	}
}

// TestVerifyOutputNamesTheConstructPerRange: a ranged leg prints one line per
// range naming what it was widened to — the construct the planner resolved,
// never a placeholder for a fresh run and never a pad.
func TestVerifyOutputNamesTheConstructPerRange(t *testing.T) {
	dir := scopedVerifyRepo(t, "perrange")
	phaseSpec(t, "01-perrange")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go only")
	mustSetBase(t, "01-perrange", "base")

	// The edit is on line 3; the canned construct encloses it.
	ranger := &stubRangeAdapter{stubMutationAdapter: stubMutationAdapter{name: "stryker", exts: []string{".go"},
		report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})},
		constructs: []mutation.Construct{{Start: 1, End: 3, Kind: "FunctionDeclaration", Name: "edited"}}}
	useStubAdapter(t, ranger)
	out := runVerifyCapturing(t, "01-perrange")

	if !strings.Contains(out, "ranged stryker 1 file(s)") {
		t.Errorf("no ranged count line:\n%s", out)
	}
	var perRange string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "a.go:") {
			perRange = line
		}
	}
	if perRange == "" {
		t.Fatalf("no per-range line for a.go:\n%s", out)
	}
	if !strings.HasSuffix(strings.TrimSpace(perRange), "(FunctionDeclaration edited)") {
		t.Errorf("per-range line = %q, want the resolved construct label", perRange)
	}
	if strings.Contains(out, "construct unrecorded") {
		t.Errorf("a fresh run printed the pre-construct placeholder:\n%s", out)
	}
	if strings.Contains(out, "pad") {
		t.Errorf("verify output still speaks of a pad:\n%s", out)
	}
}

// stubRangeNoResolver is a RangeRunner that is NOT a ConstructResolver — a
// range-capable tool with no way to say what encloses a line.
type stubRangeNoResolver struct {
	stubMutationAdapter
	ranged bool
}

func (s *stubRangeNoResolver) RunRanges(files []string, _ map[string][]mutation.Range) (*mutation.Report, error) {
	s.ranged = true
	return s.stubMutationAdapter.Run(files)
}

// TestVerifyOutputWarnsWhenTheASTIsUnavailable: c-4 through the command. A
// hunked file whose constructs cannot be resolved is mutated whole under
// ast-unavailable, the scope's degraded warning names the file and the
// cause, and the run never reads as ranged.
func TestVerifyOutputWarnsWhenTheASTIsUnavailable(t *testing.T) {
	dir := scopedVerifyRepo(t, "noast")
	phaseSpec(t, "01-noast")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go only")
	mustSetBase(t, "01-noast", "base")

	stub := &stubRangeNoResolver{stubMutationAdapter: stubMutationAdapter{name: "stryker", exts: []string{".go"},
		report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})}}
	useStubAdapter(t, stub)
	out := runVerifyCapturing(t, "01-noast")

	var sawWarning, sawWholeFile bool
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "scope degraded") && strings.Contains(line, "AST unavailable for a.go") {
			sawWarning = true
		}
		if strings.Contains(line, "whole-file stryker") && strings.Contains(line, verify.WholeFileASTUnavailable) {
			sawWholeFile = true
		}
	}
	if !sawWarning {
		t.Errorf("no degraded warning names the unresolved file:\n%s", out)
	}
	if !sawWholeFile {
		t.Errorf("no whole-file line carries %s:\n%s", verify.WholeFileASTUnavailable, out)
	}
	if strings.Contains(out, "ranged") {
		t.Errorf("a run that lost its precision printed as ranged:\n%s", out)
	}
	if stub.ranged {
		t.Error("RunRanges was called with nothing resolved; the whole-file arm must run")
	}
}
