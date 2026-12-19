package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// orphanFixture is the case source-existence checking structurally cannot see:
// an acceptance whose source line is still there, whose survivor is gone.
func orphanFixture(t *testing.T) string {
	t.Helper()
	dir := lifecycleRepo(t, "orphan")
	// a.go's line 3 is still in the tree — the fixture never edits it — so the
	// two existing staleness reasons (file gone, text gone) both say "fine".
	if err := runCmd(t, Survivor(), "accept", "a.go:3", "--op", "CONDITIONALS_BOUNDARY",
		"--reason", "accepted so the orphan case has something to orphan"); err != nil {
		t.Fatalf("survivor accept: %v", err)
	}
	return dir
}

// TestStaleFindsAnOrphanedAcceptance is c-4.
//
// The acceptance's source line still exists, which is exactly why the file-gone
// and text-gone checks report nothing. Before this, such an entry could only be
// retired by hand-supplied key — the verb that exists to find stale entries
// could not find them.
func TestStaleFindsAnOrphanedAcceptance(t *testing.T) {
	dir := orphanFixture(t)

	// A run in which the accepted survivor does NOT appear.
	writeTestsWithSurvivors(t, dir, "01-orphan")

	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "list", "--stale"); err != nil {
		t.Fatalf("survivor list --stale: %v", err)
	}
	if strings.Contains(out, "(no stale acceptances)") {
		t.Fatalf("the orphaned acceptance was not detected — its source line still exists, which is the case source-existence checking cannot see:\n%s", out)
	}
	if !strings.Contains(out, "a.go") {
		t.Errorf("the stale list does not name the orphaned entry:\n%s", out)
	}
}

// TestLiveAcceptanceIsNotStale: reporting a still-needed acceptance would push
// a user to delete the reason and re-inherit the survivor it was silencing —
// the backlog re-flooding through the verb meant to drain it.
func TestLiveAcceptanceIsNotStale(t *testing.T) {
	dir := orphanFixture(t)

	// The same run, but the accepted survivor IS present in it.
	key := onlyAcceptedKey(t, dir)
	writeTestsWithSurvivors(t, dir, "01-orphan", key)

	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "list", "--stale"); err != nil {
		t.Fatalf("survivor list --stale: %v", err)
	}
	if !strings.Contains(out, "(no stale acceptances)") {
		t.Errorf("a live acceptance was reported stale — retiring it would re-inherit the survivor it silences:\n%s", out)
	}
}

// TestStaleWithoutASurvivorSetSaysSo: with no run on disk, an acceptance whose
// source is intact cannot be judged. Reporting a confident zero is the answer
// least distinguishable from having checked.
func TestStaleWithoutASurvivorSetSaysSo(t *testing.T) {
	orphanFixture(t) // no tests.json written

	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "list", "--stale"); err != nil {
		t.Fatalf("survivor list --stale: %v", err)
	}
	if !strings.Contains(out, "no tests.json") {
		t.Errorf("staleness did not say it had no run to compare against:\n%s", out)
	}
	if !strings.Contains(out, "cannot be seen without a run") {
		t.Errorf("the note does not say what it could not check:\n%s", out)
	}
}

// TestEmptyRunIsAnAnswerNotAnAbsence: a run that reported NO survivors is a
// real answer — every acceptance in the store is orphaned. Collapsing it with
// "no run at all" would either retire the store on a fresh clone or never
// retire anything.
func TestEmptyRunIsAnAnswerNotAnAbsence(t *testing.T) {
	dir := orphanFixture(t)
	writeTestsWithSurvivors(t, dir, "01-orphan") // a run, zero survivors

	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "list", "--stale"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "no tests.json") {
		t.Errorf("a real run with zero survivors was treated as no run at all:\n%s", out)
	}
	if strings.Contains(out, "(no stale acceptances)") {
		t.Errorf("a run reporting zero survivors left the acceptance un-orphaned:\n%s", out)
	}
}

// TestVerifyNeverBlocksARunScopedOrphan: an acceptance whose source text is
// intact but whose survivor the latest run did not report is RUN-SCOPED
// staleness. A later run can report that survivor again, so verify must neither
// block on it nor offer it for retirement — while `survivor list --stale`, which
// does read the run, still finds it. Blocking here would make every flaky or
// narrowed run a demand to delete live acceptances.
func TestVerifyNeverBlocksARunScopedOrphan(t *testing.T) {
	dir := orphanFixture(t)
	key := onlyAcceptedKey(t, dir)

	// A run in which a.go:3's survivor is absent — only b.go's survives.
	useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(
			map[string]mutation.FileStat{"a.go": {Killed: 1}, "b.go": {Survived: 1}},
			mutation.Mutant{File: "b.go", Line: 3, Op: "CONDITIONALS_NEGATION"},
		)})
	runVerifyCapturing(t, "01-orphan")

	v, err := verify.LoadVerify(filepath.Join(dir, ".dross/phases/01-orphan/verify.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range v.Findings {
		if strings.Contains(f.Text, key) && f.Severity == "BLOCKING" {
			t.Errorf("a run-scoped orphan (%s) blocked the verdict: %s", key, f.Text)
		}
		if strings.Contains(f.Text, "survivor retire "+key) {
			t.Errorf("a run-scoped orphan (%s) was offered for retirement: %s", key, f.Text)
		}
	}

	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "list", "--stale"); err != nil {
		t.Fatalf("survivor list --stale: %v", err)
	}
	if strings.Contains(out, "(no stale acceptances)") || !strings.Contains(out, key) {
		t.Errorf("the run-scoped orphan dropped out of `survivor list --stale`:\n%s", out)
	}
}

// --- helpers -------------------------------------------------------------

// writeTestsWithSurvivors writes a tests.json for phaseID whose survivor list
// holds exactly the given keys.
func writeTestsWithSurvivors(t *testing.T, dir, phaseID string, keys ...string) {
	t.Helper()
	var rows []string
	for _, k := range keys {
		rows = append(rows, `{"File":"a.go","Line":3,"Op":"CONDITIONALS_BOUNDARY","Key":"`+k+`","Lifecycle":"accepted"}`)
	}
	body := `{"phase":"` + phaseID + `","languages":[{"name":"go","tool":"gremlins","files":["a.go"],` +
		`"mutation":{"Tool":"gremlins","Killed":1,"Survived":` + strconv.Itoa(len(keys)) + `,"Surviving":[` + strings.Join(rows, ",") + `]}}]}`
	mustWrite(t, filepath.Join(dir, ".dross", "phases", phaseID, "tests.json"), body)
}

// onlyAcceptedKey returns the store's single acceptance key, failing loudly if
// the fixture ever grows a second — a test that silently picked one of two
// would assert about whichever it happened to get.
func onlyAcceptedKey(t *testing.T, dir string) string {
	t.Helper()
	store, err := survivor.Load(survivor.Path(filepath.Join(dir, ".dross")))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Accepted) != 1 {
		t.Fatalf("fixture holds %d acceptances, want exactly 1", len(store.Accepted))
	}
	return store.Accepted[0].Key
}

// TestOutOfScopeSurvivorsCountAsObserved is the case that matters most in a
// real repo and the one the in-scope-only fixtures above cannot reach.
//
// A phase's run reports its own files' survivors in `languages[].mutation`, and
// everything else — every survivor in a file that phase did not touch — in
// `out_of_scope`. This repo's accept store is almost entirely the second kind:
// dozens of attribution-ceiling acceptances that no single phase's in-scope list
// will ever contain. If the observed-key scan skipped that list, every one of
// them would be reported orphaned the moment anyone ran `survivor list --stale`,
// and retiring them would re-inherit the whole drained backlog.
func TestOutOfScopeSurvivorsCountAsObserved(t *testing.T) {
	dir := orphanFixture(t)
	key := onlyAcceptedKey(t, dir)

	// The survivor appears ONLY in out_of_scope — no in-scope rows at all.
	body := `{"phase":"01-orphan","languages":[{"name":"go","tool":"gremlins","files":["a.go"],` +
		`"mutation":{"Tool":"gremlins","Killed":1,"Survived":0,"Surviving":[]}}],` +
		`"out_of_scope":[{"File":"a.go","Line":3,"Op":"CONDITIONALS_BOUNDARY","Key":"` + key + `","Lifecycle":"accepted"}]}`
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "01-orphan", "tests.json"), body)

	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "list", "--stale"); err != nil {
		t.Fatalf("survivor list --stale: %v", err)
	}
	if !strings.Contains(out, "(no stale acceptances)") {
		t.Errorf("an acceptance whose survivor is in the out-of-scope list was reported orphaned — that is where nearly every acceptance in a real repo lives:\n%s", out)
	}
}

// staleList is what `survivor list --stale` prints.
func staleList(t *testing.T) string {
	t.Helper()
	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "list", "--stale"); err != nil {
		t.Fatalf("survivor list --stale: %v", err)
	}
	return out
}

// TestStaleNeedsARunThatMeasuredTheFile: an unreported survivor is gone only if
// a recorded run measured its file. Each run here says nothing about a.go, so
// its acceptance is not listed, and the output says it was not judged. Adding a
// second phase's run that did measure a.go is what lists it.
func TestStaleNeedsARunThatMeasuredTheFile(t *testing.T) {
	tests := func(phaseID, legs string) string {
		return `{"phase":"` + phaseID + `",` + legs + `}`
	}
	const measuredA = `{"name":"go","tool":"gremlins","files":["a.go"],"mutation":{"Tool":"gremlins","Killed":1},"file_results":{"a.go":{"killed":1}}}`

	for _, tc := range []struct {
		name string
		legs string // the only recorded run; empty runs verify --skip-mutation
	}{
		{name: "measured b.go only", legs: `"languages":[{"name":"go","tool":"gremlins","files":["b.go"],"mutation":{"Tool":"gremlins","Killed":1},"file_results":{"b.go":{"killed":1}}}]`},
		{name: "handed a.go and left it unmeasured", legs: `"languages":[{"name":"go","tool":"gremlins","files":["a.go","b.go"],"mutation":{"Tool":"gremlins","Killed":1},"file_results":{"b.go":{"killed":1}}}]`},
		{name: "the only leg failed", legs: `"languages":[{"name":"go","tool":"gremlins","files":["a.go"],"error":"gremlins exited 2"}]`},
		{name: "--skip-mutation alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := orphanFixture(t)
			key := onlyAcceptedKey(t, dir)
			if tc.legs == "" {
				skipResolve(t, nil) // the fixture's stub runs even when skipped
				if err := runCmd(t, Verify(), "01-orphan", "--skip-mutation"); err != nil {
					t.Fatalf("verify --skip-mutation: %v", err)
				}
			} else {
				mustWrite(t, filepath.Join(dir, ".dross", "phases", "01-orphan", "tests.json"), tests("01-orphan", tc.legs))
			}

			out := staleList(t)
			if strings.Contains(out, key) || !strings.Contains(out, "(no stale acceptances)") {
				t.Errorf("an acceptance in a file no run measured is listed as gone:\n%s", out)
			}
			if !strings.Contains(out, "1 acceptance(s) not judged") {
				t.Errorf("the output does not say the acceptance was not judged:\n%s", out)
			}

			// A later run that measured nothing must not hide it either, so the
			// measurement is tried as a leg and as a result left behind.
			for _, field := range []string{"languages", "last_measured"} {
				mustWrite(t, filepath.Join(dir, ".dross", "phases", "02-measures", "tests.json"),
					tests("02-measures", `"`+field+`":[`+measuredA+`]`))
				out = staleList(t)
				if !strings.Contains(out, key) {
					t.Errorf("a run measured a.go (in %s) and does not report the survivor, and it is not listed:\n%s", field, out)
				}
				if strings.Contains(out, "not judged") {
					t.Errorf("a judged acceptance is counted as not judged:\n%s", out)
				}
			}
		})
	}
}

// TestStaleCountsKeysOutsideTheLegs: a survivor the run reports only among its
// out-of-scope ones, or only in what an earlier run left behind, is still there.
// Another phase's run measured a.go without it, so nothing else keeps the
// acceptance off the list.
func TestStaleCountsKeysOutsideTheLegs(t *testing.T) {
	for _, tc := range []struct {
		name string
		body func(key string) string
	}{
		{"last_measured", func(key string) string {
			return `"last_measured":[{"name":"go","tool":"gremlins","files":["a.go"],"mutation":{"Tool":"gremlins","Survived":1,"Surviving":[{"File":"a.go","Line":3,"Op":"CONDITIONALS_BOUNDARY","Key":"` + key + `"}]},"file_results":{"a.go":{"survived":1}}}]`
		}},
		{"out_of_scope", func(key string) string {
			return `"out_of_scope":[{"file":"a.go","line":3,"op":"CONDITIONALS_BOUNDARY","key":"` + key + `"}]`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := orphanFixture(t)
			writeTestsWithSurvivors(t, dir, "02-measures")
			write := func(key string) {
				mustWrite(t, filepath.Join(dir, ".dross", "phases", "01-orphan", "tests.json"), `{"phase":"01-orphan",`+tc.body(key)+`}`)
			}

			write(onlyAcceptedKey(t, dir))
			if out := staleList(t); !strings.Contains(out, "(no stale acceptances)") {
				t.Errorf("a survivor reported in %s was called gone:\n%s", tc.name, out)
			}
			write("another-key")
			if out := staleList(t); strings.Contains(out, "(no stale acceptances)") {
				t.Errorf("the acceptance is not listed though no run reports its survivor:\n%s", out)
			}
		})
	}
}

// TestStaleReportsRunsItCannotRead: runs that cannot be read are an error, with
// --json too. Read as "no runs", they would pass for a check that was made; and
// with one run skipped, an acceptance only that run vouches for is called gone.
func TestStaleReportsRunsItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(t *testing.T, dir string)
		want  string
	}{
		{"the phases directory", func(t *testing.T, dir string) {
			phases := filepath.Join(dir, ".dross", "phases")
			if err := os.RemoveAll(phases); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, phases, "not a directory")
		}, "list the recorded runs"},
		{"one phase's run", func(t *testing.T, dir string) {
			writeTestsWithSurvivors(t, dir, "02-measures")
			mustWrite(t, filepath.Join(dir, ".dross", "phases", "01-orphan", "tests.json"), "{")
		}, "01-orphan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := orphanFixture(t)
			tc.spoil(t, dir)
			for _, args := range [][]string{{"list", "--stale"}, {"list", "--stale", "--json"}} {
				var out string
				err := runCmdCapturing(t, &out, Survivor(), args...)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%v: error = %v, want one naming %q; printed:\n%s", args, err, tc.want, out)
				}
			}
		})
	}
}
