package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/assets"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// TestVerifyPromptOffloadGuidance pins verify.md §2's offload passage
// (subagent-offload-audit c-2/c-4): the criterion-mapping step must
// carry size-gated read-only offload guidance, and the passage must
// keep both halves of the contract — the size gate (offload_posture
// lock: conditional, never mandatory) and the agent-gate boundary
// (judgement/cross-check/verdict stay in the main loop; fan-out agents
// never fill in verify.toml).
func TestVerifyPromptOffloadGuidance(t *testing.T) {
	prompt := expandedPrompt(t, "verify.md")

	for _, phrase := range []string{
		// the guidance itself
		"Offload the reading when the surface is large",
		"read-only subagents",
		// the size gate — conditional, never mandatory (offload_posture)
		"For a small phase, stay inline",
		// the agent-gate boundary: authority never moves
		"never fill in verify.toml or decide the verdict",
		// the audit doc is the disposition's home
		"docs/subagent-offload-audit.md",
	} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("verify.md lost its offload guidance phrase %q", phrase)
		}
	}
}

// verifyPromptBody reads verify.md as the agent loads it, partials inlined.
func verifyPromptBody(t *testing.T) string {
	t.Helper()
	return expandedPrompt(t, "verify.md")
}

// mutationStatusListRE is verify.md's list of the values mutation_status takes.
var mutationStatusListRE = regexp.MustCompile("`\\[summary\\]\\.mutation_status` \\(`([^`]+)`")

// TestVerifyPromptNamesEveryMutationStatus is the ONLY gate keeping the prompt
// in step with the Go constants: mutation_status is absent from
// internal/configenum, so no enum-divergence check covers it. Adding a status
// to verify.go without teaching the prompt about it would leave /dross-verify
// applying the score thresholds to a value that has no score.
//
// It reads the list itself. A search of the whole prompt finds "failed" in the
// `mutation=failed` trigger whether or not the list has it.
func TestVerifyPromptNamesEveryMutationStatus(t *testing.T) {
	m := mutationStatusListRE.FindStringSubmatch(verifyPromptBody(t))
	if m == nil {
		t.Fatal("verify.md no longer lists mutation_status's values after `[summary].mutation_status`")
	}
	got := strings.Split(m[1], " | ")
	want := []string{
		verify.MutationMeasured,
		verify.MutationFailed,
		verify.MutationUnmeasurable,
		verify.MutationSkipped,
		verify.MutationOutOfScope,
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("verify.md lists mutation_status as %q, want %q", got, want)
	}
}

// verdictBranch returns verify.md's verdict rule opening with lead, up to the
// blank line that ends it.
func verdictBranch(t *testing.T, lead string) string {
	t.Helper()
	_, rest, ok := strings.Cut(verifyUpdateSection(t), "\n"+lead)
	if !ok {
		t.Fatalf("verify.md §3 has no verdict rule opening %q", lead)
	}
	branch, _, _ := strings.Cut(rest, "\n\n")
	return lead + branch
}

// TestVerifyPromptFailedRunIsNeverAPass (survivor-truth c-5/c-6): a leg that
// died left its files unmeasured, so neither full criterion coverage nor a
// clean leg beside it makes the run a pass. finalize refuses one; the prompt
// must not have the agent write it.
func TestVerifyPromptFailedRunIsNeverAPass(t *testing.T) {
	t.Run("failed is partial at best", func(t *testing.T) {
		branch := verdictBranch(t, "If `mutation_status` is `failed`")
		for _, want := range []string{"`partial` at best", "`fail` if any criterion is `uncovered`"} {
			if !strings.Contains(branch, want) {
				t.Errorf("the failed rule lost %q:\n%s", want, branch)
			}
		}
		if strings.Contains(branch, "`pass`") {
			t.Errorf("the failed rule offers a pass:\n%s", branch)
		}
	})
	t.Run("coverage alone does not judge a failed run", func(t *testing.T) {
		branch := verdictBranch(t, "If `mutation_status` is `unmeasurable`")
		if !strings.Contains(branch, "base verdict on criterion coverage alone") {
			t.Fatalf("this is not the coverage-only rule:\n%s", branch)
		}
		if strings.Contains(branch, verify.MutationFailed) {
			t.Errorf("the coverage-only rule covers a failed run:\n%s", branch)
		}
	})
	t.Run("a measured pass needs every leg to have finished", func(t *testing.T) {
		branch := verdictBranch(t, "If `mutation_status == \"measured\"`")
		_, pass, ok := strings.Cut(branch, "**`pass`**")
		if !ok {
			t.Fatalf("the measured rule has no pass bullet:\n%s", branch)
		}
		pass, _, _ = strings.Cut(pass, "\n")
		if !strings.Contains(pass, "no leg carries an `error`") {
			t.Errorf("the measured pass bullet allows a run with a failed leg:%s", pass)
		}
	})
	t.Run("the mutation-error partial says so", func(t *testing.T) {
		part := verifyPartial(t, "mutation-error")
		for _, want := range []string{"Neither run is ever a `pass`", "`dross verify finalize` refuses one"} {
			if !strings.Contains(part, want) {
				t.Errorf("_verify.mutation-error.md lost %q", want)
			}
		}
	})
}

// verifyPartial reads one of verify.md's partials as it is fetched.
func verifyPartial(t *testing.T, name string) string {
	t.Helper()
	b, err := assets.FS.ReadFile("prompts/_verify." + name + ".md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestVerifyPromptRescoresAfterADrain (survivor-truth c-11): an accept or a
// route changes no measurement, so picking it up must not cost another run. The
// base prompt says it as well, because an in-diff survivor is cleared from §3
// and never triggers the drain partial.
func TestVerifyPromptRescoresAfterADrain(t *testing.T) {
	const rescore = "dross verify rescore <phase>"
	drain := verifyPartial(t, "drain")
	if !strings.Contains(drain, "\n"+rescore+"\n") {
		t.Errorf("_verify.drain.md has no `%s` command line", rescore)
	}
	if strings.Contains(strings.ReplaceAll(drain, "dross verify rescore", ""), "dross verify") {
		t.Errorf("_verify.drain.md still sends a drained run back to `dross verify`:\n%s", drain)
	}
	if want := "After an accept or route, run `" + rescore + "`"; !strings.Contains(verifyUpdateSection(t), want) {
		t.Errorf("verify.md §3 lost %q", want)
	}
}

// TestVerifyPromptPutsOutOfScopeInTheNonThresholdBranch: out-of-scope carries a
// 0.00 score that means "nothing measured these changes", not "the tests are
// bad". Pasting it into the measured branch would fail every such phase on the
// < 0.60 cutoff — the same shape as the FeastAhead unmeasurable bug.
func TestVerifyPromptPutsOutOfScopeInTheNonThresholdBranch(t *testing.T) {
	prompt := verifyPromptBody(t)

	// Both boundaries are the START of their branch's line, so the measured
	// slice cannot accidentally swallow the head of the branch that follows.
	measured := strings.Index(prompt, "\nIf `mutation_status == \"measured\"`")
	nonThreshold := strings.Index(prompt, "\nIf `mutation_status` is `unmeasurable`")
	if measured < 0 || nonThreshold < 0 {
		t.Fatalf("verify.md's verdict branches moved: measured=%d nonThreshold=%d", measured, nonThreshold)
	}
	if nonThreshold < measured {
		t.Fatalf("expected the coverage-only branch to follow the measured one")
	}
	measuredBranch := prompt[measured:nonThreshold]
	if !strings.Contains(prompt[nonThreshold:], "base verdict on criterion coverage alone") {
		t.Error("the second branch no longer says it judges on criterion coverage alone")
	}
	if strings.Contains(measuredBranch, verify.MutationOutOfScope) {
		t.Errorf("out-of-scope appears in the threshold-applying branch:\n%s", measuredBranch)
	}

	// And it must appear in the branch that explicitly withholds the cutoffs.
	tail := prompt[nonThreshold:]
	if end := strings.Index(tail, "\n## "); end > 0 {
		tail = tail[:end]
	}
	if !strings.Contains(tail, verify.MutationOutOfScope) {
		t.Errorf("out-of-scope is not listed in the coverage-only branch:\n%s", tail)
	}
	if !strings.Contains(tail, "neither passes nor fails the phase") {
		t.Error("the coverage-only branch must say the mutation leg does not gate when nothing was measured")
	}
}

// TestVerifyPromptGatesOnUnclassifiedCount pins the verdict lever to the
// absolute count. The score was the lever until this phase; it cannot be, since
// a phase that adds a pile of killed mutants buries a live one and still clears
// any cutoff.
func TestVerifyPromptGatesOnUnclassifiedCount(t *testing.T) {
	prompt := verifyPromptBody(t)

	measured := strings.Index(prompt, "\nIf `mutation_status == \"measured\"`")
	nonThreshold := strings.Index(prompt, "\nIf `mutation_status` is `unmeasurable`")
	if measured < 0 || nonThreshold < 0 {
		t.Fatalf("verify.md's verdict branches moved: measured=%d nonThreshold=%d", measured, nonThreshold)
	}
	branch := prompt[measured:nonThreshold]

	failIdx := strings.Index(branch, "**`fail`**")
	if failIdx < 0 {
		t.Fatal("the measured branch has no fail bullet")
	}
	failBullet := branch[failIdx:]
	if end := strings.Index(failBullet, "\n"); end > 0 {
		failBullet = failBullet[:end]
	}
	if !strings.Contains(failBullet, "unclassified_in_scope") {
		t.Errorf("the measured branch's fail bullet does not name unclassified_in_scope:\n%s", failBullet)
	}
}

// TestVerifyPromptCarriesNoScoreCutoffs greps the WHOLE file. The 0.80/0.60
// cutoffs were coached in four places besides the verdict branches; leaving any
// of them turns the prompt into a contradiction, and an LLM reading a
// contradictory prompt picks whichever half it saw last.
func TestVerifyPromptCarriesNoScoreCutoffs(t *testing.T) {
	prompt := verifyPromptBody(t)
	for _, literal := range []string{"0.80", "0.60"} {
		if strings.Contains(prompt, literal) {
			t.Errorf("verify.md still coaches the %s score cutoff — the mutation leg gates on unclassified_in_scope now", literal)
		}
	}
}

// TestVerifyPromptThresholdSurvivesOnlyAsUserPreference: the word is allowed in
// exactly one place — the guidance about capturing a user's OWN stated
// preference as a project rule, which is not a verdict lever this prompt
// applies. Pinning the count at one means a reintroduced threshold anywhere
// else fails here rather than quietly becoming policy again.
func TestVerifyPromptThresholdSurvivesOnlyAsUserPreference(t *testing.T) {
	prompt := verifyPromptBody(t)
	if got := strings.Count(strings.ToLower(prompt), "threshold"); got != 1 {
		t.Fatalf("verify.md mentions \"threshold\" %d times, want exactly 1 (the user-preference rule guidance)", got)
	}
	for _, line := range strings.Split(prompt, "\n") {
		if !strings.Contains(strings.ToLower(line), "threshold") {
			continue
		}
		if !strings.Contains(line, "/dross-rule") {
			t.Errorf("the surviving \"threshold\" mention is not the rule-capture guidance:\n%s", line)
		}
	}
}

// TestVerifyPromptCrossCheckReadsInScopeOnly: the cross-check must be pointed
// at both survivor lists and told what to DO with the filtered ones. The old
// instruction was "do not re-list them" — correct when there was nowhere to put
// them, and wrong now that accept/route exist: the survivors get closed out in
// the same run rather than copied into findings or left for the next one.
func TestVerifyPromptCrossCheckReadsInScopeOnly(t *testing.T) {
	prompt := verifyPromptBody(t)
	for _, phrase := range []string{
		"languages[].mutation.surviving",
		"out_of_scope",
		"your job is to clear them, not to copy them",
	} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("verify.md cross-check missing %q", phrase)
		}
	}
}

// TestVerifyPromptWeightsSurvivorsByOrigin: both tags must be named and
// distinguished. A cross-check blind to the tag treats a survivor on a line
// the phase wrote the same as one it merely edited around.
func TestVerifyPromptWeightsSurvivorsByOrigin(t *testing.T) {
	prompt := verifyPromptBody(t)
	for _, phrase := range []string{
		"origin",
		mutation.OriginInHunk,
		mutation.OriginInherited,
	} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("verify.md never mentions %q — the cross-check cannot weight by origin", phrase)
		}
	}
}

// TestVerifyPromptReportBlockCarriesInScopeCount: §4's template is what the
// user actually reads. If it prints the score alone it contradicts
// printVerifySummary, which prints the sample size beside it — and the sample
// size is the locked substitute for a small-denominator threshold.
func TestVerifyPromptReportBlockCarriesInScopeCount(t *testing.T) {
	prompt := verifyPromptBody(t)
	if !strings.Contains(prompt, "in-scope mutants") {
		t.Error("verify.md §4 report block does not carry the in-scope mutant count")
	}
	if !strings.Contains(prompt, "mutants_in_scope") {
		t.Error("verify.md never tells the LLM to preserve mutants_in_scope in [summary]")
	}
}

// TestReadmeStatesScopingGuarantee: the README's `dross verify` row claimed the
// score covered everything the tools mutated. It has to say what is true now,
// or the docs describe the bug rather than the fix.
func TestReadmeStatesScopingGuarantee(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRootFromTest(t), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(b)

	row := ""
	for _, line := range strings.Split(readme, "\n") {
		if strings.Contains(line, "`dross verify <phase>`") {
			row = line
			break
		}
	}
	if row == "" {
		t.Fatal("README has no `dross verify <phase>` row")
	}
	for _, phrase := range []string{
		"only the phase's own changed files",
		"out_of_scope",
		verify.MutationOutOfScope,
	} {
		if !strings.Contains(row, phrase) {
			t.Errorf("README verify row missing %q:\n%s", phrase, row)
		}
	}
}

// TestVerifyPromptRetiresDeferralLanguage: the prompt used to park out-of-scope
// survivors for "the survivor-lifecycle phase to route". That phase has shipped
// the verbs, so a prompt still pointing at a future phase tells the model to
// wait for machinery that already exists.
func TestVerifyPromptRetiresDeferralLanguage(t *testing.T) {
	prompt := verifyPromptBody(t)
	for _, stale := range []string{
		"for the survivor-lifecycle phase to route",
		"Do not re-list the `out_of_scope` entries as findings.",
	} {
		if strings.Contains(prompt, stale) {
			t.Errorf("verify.md still carries the pre-lifecycle deferral text: %q", stale)
		}
	}
}

// TestVerifyPromptNamesTheDrainVerbs: the prompt has to name both escapes and
// all four states, or a model reading it cannot tell an unclassified survivor
// from an accepted one — and cannot drain either.
func TestVerifyPromptNamesTheDrainVerbs(t *testing.T) {
	prompt := verifyPromptBody(t)
	for _, want := range []string{
		"dross survivor accept",
		"dross survivor route",
		"--reason",
		"--target",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("verify.md must name %q", want)
		}
	}
	for _, state := range []string{
		verify.LifecycleInDiff,
		verify.LifecycleRouted,
		verify.LifecycleAccepted,
		verify.LifecycleUnclassified,
	} {
		if !strings.Contains(prompt, state) {
			t.Errorf("verify.md must name the %q lifecycle state", state)
		}
	}
}

// TestVerifyPromptRestatesTheDrainPolicy: the builtin rule states the policy
// globally; the prompt has to restate it at the point of use, where the model
// is actually deciding what to do with a survivor it just read.
func TestVerifyPromptRestatesTheDrainPolicy(t *testing.T) {
	prompt := verifyPromptBody(t)
	for _, want := range []string{
		"the backlog only ever shrinks",
		"drain it this run",
		"dross-survivor-drain",
	} {
		if !strings.Contains(strings.ToLower(prompt), strings.ToLower(want)) {
			t.Errorf("verify.md must restate the drain policy at the point of use, missing %q", want)
		}
	}
}

// TestReadmeDocumentsSurvivorCommands: the README's command table is the one
// place a reader learns the verbs exist. A shipped drain nobody can find is a
// backlog that keeps growing.
func TestReadmeDocumentsSurvivorCommands(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRootFromTest(t), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(b)

	// Matched on the row's prefix, not on the exact verb set: pinning the
	// literal list makes every new verb fail here for the wrong reason. The
	// verbs themselves are asserted below, so an added verb still has to be
	// documented — it just fails with a message that says which one is missing.
	row := ""
	for _, line := range strings.Split(readme, "\n") {
		if strings.Contains(line, "`dross survivor {") {
			row = line
			break
		}
	}
	if row == "" {
		t.Fatal("README has no `dross survivor {...}` command-table row")
	}
	for _, verb := range []string{"accept", "route", "list", "retire"} {
		if !strings.Contains(row, verb) {
			t.Errorf("README survivor row does not name the %q verb:\n%s", verb, row)
		}
	}
	for _, phrase := range []string{"survivors.toml", "reason", "--stale"} {
		if !strings.Contains(row, phrase) {
			t.Errorf("README survivor row missing %q:\n%s", phrase, row)
		}
	}
}

// TestReadmeVerifyRowDescribesLifecycle: the verify row described the
// pre-phase behaviour, where filtered survivors were reported only as a count.
// They now each carry a state, and an unclassified one is FLAGged for draining.
func TestReadmeVerifyRowDescribesLifecycle(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRootFromTest(t), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	row := ""
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "`dross verify <phase>`") {
			row = line
			break
		}
	}
	if row == "" {
		t.Fatal("README has no `dross verify <phase>` row")
	}
	if strings.Contains(row, "reported as one count") {
		t.Errorf("README verify row still describes the pre-lifecycle behaviour:\n%s", row)
	}
	for _, state := range []string{
		verify.LifecycleInDiff,
		verify.LifecycleRouted,
		verify.LifecycleAccepted,
		verify.LifecycleUnclassified,
	} {
		if !strings.Contains(row, state) {
			t.Errorf("README verify row must name the %q state:\n%s", state, row)
		}
	}
}

// TestVerifyPromptReadsRangeProvenance pins the provenance paragraph
// (mutation-range-provenance c-5): the agent judging a score must know the
// record says which lines were instrumented and where it fell back, and the
// command that reads it.
func TestVerifyPromptReadsRangeProvenance(t *testing.T) {
	prompt := expandedPrompt(t, "verify.md")
	for _, phrase := range []string{
		"`whole_file`",
		"`ranges`",
		"dross verify scope <phase>",
		"never called ranged",
	} {
		if !strings.Contains(prompt, phrase) {
			t.Errorf("verify.md lost its range-provenance phrase %q", phrase)
		}
	}
}

// TestVerifyPromptNoDoubleBookkeeping: `dross verify finalize` sets
// current_phase_status=verified and appends the verified history entry, so §5
// must not have the agent write either again by hand.
func TestVerifyPromptNoDoubleBookkeeping(t *testing.T) {
	wrap := sectionOf(verifyPromptBody(t), "## 5. Wrap", "## ")
	if !strings.Contains(wrap, "dross verify finalize <phase-id>") {
		t.Fatal("verify.md §5 lost `dross verify finalize`")
	}
	for _, gone := range []string{"dross state set current_phase_status verified", "dross state touch \"verified"} {
		if strings.Contains(wrap, gone) {
			t.Errorf("verify.md §5 still instructs %q, which finalize already does", gone)
		}
	}
}

// TestVerifyDetachedKeepsTheNoVerdictExits: the detached partial is where an
// agent learns that a run that did not report is not a red suite, so the
// expanded prompt must keep each of `verify results`' exit codes 10–14 with its
// meaning, and the sentence that says none of them is a verdict.
func TestVerifyDetachedKeepsTheNoVerdictExits(t *testing.T) {
	prompt := strings.Join(strings.Fields(expandedPrompt(t, "verify.md")), " ")
	for _, want := range []string{
		"**A non-finished result is not a verdict about the code.**",
		"`10` scheduled",
		"`11` running",
		"`12` the run produced nothing measurable",
		"`13` the host was unreachable",
		"`14` the run is gone",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("expanded verify.md lost the detached exit text %q", want)
		}
	}
	base, err := assets.FS.ReadFile("prompts/verify.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(base), "`14` the run is gone") {
		t.Error("the detached exits are back in base verify.md; they belong to the detached partial")
	}
}

// TestVerifyScopeTriggerIsTheDegradedLine: the scope partial is fetched on
// the line `dross verify` prints for a degraded scope, so the fetch prose must
// quote that line's literal prefix — and printScopeSummary must still print it.
func TestVerifyScopeTriggerIsTheDegradedLine(t *testing.T) {
	const literal = "scope degraded:"
	points, err := assets.FetchPoints(assets.FS, "verify.md")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := assets.FS.ReadFile("prompts/verify.md")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	found := false
	for _, p := range points {
		if p.Partial != "scope" || p.Refetch {
			continue
		}
		found = true
		if p.Key != "scope" || p.Value != "degraded" {
			t.Errorf("verify.md:%d fetches scope on %s=%s, want scope=degraded", p.Line, p.Key, p.Value)
		}
		if !strings.Contains(lines[p.Line-1], "`"+literal+"`") {
			t.Errorf("verify.md:%d does not name the literal `%s` line:\n%s", p.Line, literal, lines[p.Line-1])
		}
	}
	if !found {
		t.Fatal("verify.md has no When line fetching the scope partial")
	}
	tests, v := scopeSummaryFixture(1)
	tests.Scope.Degraded = []string{"internal/f00.go: ast-unavailable"}
	if out := captureStdout(t, func() { printScopeSummary(tests, v) }); !strings.Contains(out, "  "+literal+" ") {
		t.Errorf("printScopeSummary no longer prints %q for a degraded scope:\n%s", literal, out)
	}
}

// TestReadmeDocumentsVerifyScope: the README command table is the surface a
// reader scans first; a verb missing from it is a verb nobody runs.
func TestReadmeDocumentsVerifyScope(t *testing.T) {
	body := docsBody(t, "README.md")
	if !strings.Contains(body, "| `dross verify scope <phase>`") {
		t.Error("README.md has no row for `dross verify scope <phase>`")
	}
}

// TestDocsDescribeRescore (survivor-truth c-11): a reader choosing between a
// rescore and another run has to learn both that it is cheap and when it will
// not do.
func TestDocsDescribeRescore(t *testing.T) {
	row := readmeRow(t, "dross verify rescore <phase>")
	for _, want := range []string{"runs no mutation tool", "Refuses", "when code changed since the run"} {
		if !strings.Contains(row, want) {
			t.Errorf("README rescore row missing %q:\n%s", want, row)
		}
	}
	if !strings.Contains(docsBody(t, "docs", "dross.1"), "\n.B dross verify rescore ") {
		t.Error("docs/dross.1 has no `dross verify rescore` synopsis")
	}
}

// TestReadmeDescribesFailedRunsAndColumns (survivor-truth c-5/c-6): the verify
// rows name the failed status and what it means, and show a survivor the way
// the summary prints it.
func TestReadmeDescribesFailedRunsAndColumns(t *testing.T) {
	for cmd, wants := range map[string][]string{
		"dross verify <phase>":          {"`measured` / `failed` /", "it is never a pass", "`file:line:column`"},
		"dross verify finalize <phase>": {"Refuses `pass` while any mutation leg in the run failed"},
		"dross survivor drain":          {"`file:line:column`"},
	} {
		row := readmeRow(t, cmd)
		for _, want := range wants {
			if !strings.Contains(row, want) {
				t.Errorf("README `%s` row missing %q:\n%s", cmd, want, row)
			}
		}
	}
}

// TestVerifyShowsReviews (solo-task-review c-6): /dross-verify reads the
// reviewer's per-task record from changes.json and reports it — outcome,
// findings, resolutions — with failed tasks and their reasons.
func TestVerifyShowsReviews(t *testing.T) {
	prompt := verifyPromptBody(t)
	pre := prompt[strings.Index(prompt, "## 0. Pre-flight"):strings.Index(prompt, "## 1. ")]
	if !strings.Contains(pre, "Keep its `reviews` key for §4") {
		t.Error("verify.md §0 no longer reads changes.json's `reviews`")
	}
	if !strings.Contains(pre, "dross task show <id> <task-id>") {
		t.Error("verify.md §0 no longer collects failed tasks' reasons")
	}
	report := prompt[strings.Index(prompt, "## 4. Surface to user"):strings.Index(prompt, "## 5. Wrap")]
	for _, want := range []string{
		"Solo review:",
		"— fixed in the fix round",
		"— non-blocking, left",
		"— unresolved — task failed",
		"failed: t-5 — <reason from `dross task show`>",
		"Mark every unresolved finding and every failed task",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("verify.md §4 report lost %q", want)
		}
	}
}

// verifyFullRunProblems lists what §1 sec gets wrong about the full run verify
// needs. requireFullGreen refuses a vouching repo's HEAD tree with no full green,
// so a bare run has to come ahead of `dross verify`, over committed work: a run
// over uncommitted work records the work tree, and that is refused too. It is
// stated for a vouching repo only, because every other repo already paid for its
// full greens commit by commit.
func verifyFullRunProblems(sec string) []string {
	var out []string
	verify := strings.Index(sec, "dross verify <phase> [--full] [--skip-mutation]\n")
	if verify < 0 {
		out = append(out, "§1 lost `dross verify <phase>`")
	}
	runs := bareDrossTestRE.FindAllStringIndex(sec, -1)
	if len(runs) == 0 {
		out = append(out, "§1 has no fenced bare `dross test`")
	}
	for _, run := range runs {
		if run[0] > verify {
			out = append(out, "§1's bare `dross test` is not ahead of `dross verify <phase>`")
		}
		lead := fenceLead(sec, run[0])
		for _, cond := range []string{"There only", "with the work committed"} {
			if !strings.Contains(lead, cond) {
				out = append(out, "§1's bare run lost "+cond+": "+lead)
			}
		}
		for _, cond := range []string{"vouching lane", "`dross test lane list`"} {
			if !strings.Contains(lead, cond) {
				out = append(out, "§1's bare run is not conditional on "+cond+": "+lead)
			}
		}
	}
	return out
}

// TestVerifyPromptRunsFullSuiteFirst (c-6): verify would otherwise hit its own
// refusal in a vouching repo, and in any other repo the run is a cost with no
// gate behind it. Each mutation below is a §1 the check must refuse.
func TestVerifyPromptRunsFullSuiteFirst(t *testing.T) {
	sec := sectionOf(verifyPromptBody(t), "## 1. Mechanical pass", "## 2.")
	if sec == "" {
		t.Fatal("verify.md has no §1 section")
	}
	for _, p := range verifyFullRunProblems(sec) {
		t.Error(p)
	}
	run := bareDrossTestRE.FindStringIndex(sec)
	if run == nil {
		t.Fatal("§1 has no fenced bare `dross test` to mutate")
	}
	const fence = "```\ndross test\n```\n\n"
	lead := fenceLead(sec, run[0])
	for name, mutant := range map[string]string{
		"no bare run":              bareDrossTestRE.ReplaceAllString(sec, ""),
		"an unconditional run":     strings.Replace(sec, lead, "Run the whole suite first:", 1),
		"the run after verify":     strings.Replace(sec, fence, "", 1) + "\n" + fence,
		"no lane check":            strings.ReplaceAll(sec, "`dross test lane list`", "project.toml"),
		"a run over uncommitted":   strings.ReplaceAll(sec, "with the work committed", "as the tree stands"),
		"a scoped run in its seat": bareDrossTestRE.ReplaceAllString(sec, "dross test --files <paths>"),
	} {
		if mutant == sec {
			t.Fatalf("the %q mutation changed nothing", name)
		}
		if len(verifyFullRunProblems(mutant)) == 0 {
			t.Errorf("a §1 with %s passed the check", name)
		}
	}
}

// TestVerifyPromptKeepsTheMeasuredTree (c-1): /dross-verify hand-edits
// verify.toml, and an edit that drops the recorded tree turns ship's stale
// refusal into a freshness-unknown warning. §3 tells the agent to leave both
// fields exactly as written.
func TestVerifyPromptKeepsTheMeasuredTree(t *testing.T) {
	sec := verifyUpdateSection(t)
	for _, needle := range []string{"`[verify].measured_commit`", "`[verify].measured_tree`", "exactly as `dross verify` wrote them"} {
		if !strings.Contains(sec, needle) {
			t.Errorf("verify.md §3 must tell the agent to keep the measured tree — missing %q", needle)
		}
	}
}

// verifyUpdateSection returns verify.md's §3, the section where the agent
// hand-edits verify.toml, up to the next top-level heading.
func verifyUpdateSection(t *testing.T) string {
	t.Helper()
	body := verifyPromptBody(t)
	const heading = "## 3. Update `verify.toml`"
	at := strings.Index(body, heading)
	if at < 0 {
		t.Fatalf("verify.md has no %q section", heading)
	}
	sec := body[at+len(heading):]
	if next := strings.Index(sec, "\n## "); next >= 0 {
		sec = sec[:next]
	}
	return sec
}

// TestVerifyPromptKeepsSurvivorRecords (c-3): milestone close-out reads the
// `[[survivor]]` records `dross verify` writes, and /dross-verify hand-edits
// the same file. An agent that tidies them away hides undisposed survivors
// from close-out, so §3 tells it to leave them exactly as written.
func TestVerifyPromptKeepsSurvivorRecords(t *testing.T) {
	const line = "Leave every `[[survivor]]` record exactly as written"
	if !strings.Contains(verifyUpdateSection(t), line) {
		t.Errorf("verify.md §3 must tell the agent to leave the survivor records alone — missing %q", line)
	}
}

// TestVerifyPromptReadsPrintedETA (verify-eta c-7/c-8): `dross verify` now
// prints the leg's counts and ETA itself, so the prompt must send the agent to
// that block — the one --detach prints before dispatch, never a --skip-mutation
// run, which rewrites the verify artefacts — not have it estimate by hand from
// the mutant-site count, and
// the detached partial must teach the elapsed-vs-ETA reading of `dross verify
// status`, quoting the very fragments runningETALine prints.
func TestVerifyPromptReadsPrintedETA(t *testing.T) {
	points, err := assets.FetchPoints(assets.FS, "verify.md")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := assets.FS.ReadFile("prompts/verify.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "estimate it from the mutant-site count") {
		t.Error("verify.md still has the agent estimate the leg by hand; it reads the printed ETA now")
	}
	lines := strings.Split(string(raw), "\n")
	found := false
	for _, p := range points {
		if p.Partial != "detached" || p.Refetch {
			continue
		}
		found = true
		line := lines[p.Line-1]
		if !strings.Contains(line, "`dross verify <phase> --detach` prints its ETA block before it dispatches") {
			t.Errorf("verify.md:%d decides leg=detached without the ETA block `--detach` prints before dispatch:\n%s", p.Line, line)
		}
		if strings.Contains(line, "--skip-mutation") {
			t.Errorf("verify.md:%d sends the agent to --skip-mutation for an ETA:\n%s", p.Line, line)
		}
	}
	if !found {
		t.Fatal("verify.md has no When line fetching the detached partial")
	}

	// --skip-mutation runs the whole suite and rewrites tests.json and
	// verify.toml, so it is never an ETA source: across the expanded prompt,
	// the one line naming both is the warning against it.
	const never = "Never read an ETA off `--skip-mutation`: it runs the whole suite and rewrites `tests.json` and `verify.toml`"
	expanded, err := assets.Expand(assets.FS, "verify")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(expanded), never) {
		t.Errorf("verify.md does not warn against reading an ETA from --skip-mutation — missing %q", never)
	}
	for i, l := range strings.Split(string(expanded), "\n") {
		if strings.Contains(l, "--skip-mutation") && strings.Contains(l, "ETA") && !strings.HasPrefix(l, never) {
			t.Errorf("expanded verify.md line %d reads an ETA from --skip-mutation:\n%s", i+1, l)
		}
	}

	part, err := assets.FS.ReadFile("prompts/_verify.detached.md")
	if err != nil {
		t.Fatal(err)
	}
	detached := strings.Join(strings.Fields(string(part)), " ")
	for _, want := range []string{
		"**Judge a running run by `dross verify status`, not by the clock.**",
		"`elapsed <d> of ETA ~<x> (<basis>, stated at dispatch)`",
		"compare elapsed against the ETA stated at dispatch",
		"`past ETA` means the run is taking longer than its basis predicted, not that it failed",
		"`since dispatch` includes any lock wait and is never judged late",
	} {
		if !strings.Contains(detached, want) {
			t.Errorf("_verify.detached.md lost the elapsed-vs-ETA instruction %q", want)
		}
	}

	// The quoted fragments must be what status really prints.
	r := localstore.DetachedRun{ETAMinutes: 30, ETABasis: "basis", DispatchedAt: time.Unix(0, 0)}
	start := time.Unix(1_000_000, 0)
	for _, c := range []struct {
		st   remote.RunStatus
		want string
	}{
		{remote.RunStatus{Started: start, Now: start.Add(10 * time.Minute)}, " of ETA ~"},
		{remote.RunStatus{Started: start, Now: start.Add(10 * time.Minute)}, ", stated at dispatch)"},
		{remote.RunStatus{Started: start, Now: start.Add(60 * time.Minute)}, ", past ETA ~"},
		{remote.RunStatus{}, " since dispatch"},
	} {
		if got := runningETALine(r, c.st, start.Add(time.Hour)); !strings.Contains(got, c.want) {
			t.Errorf("runningETALine no longer prints %q, which _verify.detached.md quotes:\n%s", c.want, got)
		}
	}
}

// detachedPartial is the detached partial on one line, so that a phrase is found
// however the prose around it is wrapped.
func detachedPartial(t *testing.T) string {
	t.Helper()
	return strings.Join(strings.Fields(verifyPartial(t, "detached")), " ")
}

const (
	// quotedStaleHolder is how the docs show the name of a stale holder, which is
	// the same in every command's output.
	quotedStaleHolder = "an unrecorded process (stale record: <project>/<phase> run <id>, pid N is gone)"
	quotedUnconfirmed = "can't be confirmed"
)

// quoteFilled puts the values of quotedStatuses' runs in a quote's placeholders.
var quoteFilled = strings.NewReplacer(
	"<package>", "./internal/cmd", "<n>", "1",
	"<project>", "proj-b", "<phase>", "phase-x", "<id>", "r-other", "pid N", "pid 99",
)

// staleHolder is otherHolder after its process has gone.
func staleHolder() remote.Holder {
	h := otherHolder()
	h.Stale = true
	return h
}

// quotedStatus is one thing `verify status` prints, as the docs quote it.
type quotedStatus struct {
	name string
	// quote is what the docs have between backticks.
	quote string
	// lead is what status prints right ahead of it.
	lead string
	st   remote.RunStatus
}

func quotedStatuses() []quotedStatus {
	const state = "  state    "
	return []quotedStatus{
		{"process gone", "failed — process gone, and it recorded no exit code", state,
			remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessDead}},
		{"host rebooted", "failed — host rebooted since it started", state,
			remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessRebooted}},
		{"package failed", "failed — no report from <package> (exit <n>)", state,
			remote.RunStatus{DirExists: true, State: "finished", HasExit: true, HasPackages: true,
				Packages: []remote.PackageResult{{Code: 1, Name: "./internal/cmd"}}}},
		{"cut short", "failed — exited <n> before all its packages had run (<n> had)", state,
			remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 1, HasPackages: true,
				Packages: []remote.PackageResult{{Reported: true, Name: "./internal/cmd"}}}},
		{"unconfirmed", quotedUnconfirmed, state,
			remote.RunStatus{DirExists: true, State: "running"}},
		{"stale holder", "waiting on " + quotedStaleHolder, "  ",
			remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
				Lock: remote.LockStatus{Held: true, Holder: staleHolder()}}},
	}
}

// TestDocsQuoteWhatStatusPrints compares each quote with both sides. The partial
// is where an agent looks up what a status line means and the README row is where
// a person does, so a line reworded on one side only is one nobody can look up.
func TestDocsQuoteWhatStatusPrints(t *testing.T) {
	docs := map[string]string{
		"_verify.detached.md": detachedPartial(t),
		"README's status row": readmeRow(t, "dross verify status"),
	}
	for _, q := range quotedStatuses() {
		t.Run(q.name, func(t *testing.T) {
			for doc, body := range docs {
				if !strings.Contains(body, "`"+q.quote+"`") {
					t.Errorf("%s does not quote `%s`", doc, q.quote)
				}
			}
			statusFixture(t, time.Time{})
			stubStatus(t, q.st, nil)
			if out, want := statusOut(t), q.lead+quoteFilled.Replace(q.quote); !strings.Contains(out, want) {
				t.Errorf("status no longer prints %q, which the docs quote:\n%s", want, out)
			}
		})
	}
}

// TestVerifyDetachedExplainsRunsThatCameToNothing: each statement is one an agent
// acts on. Without those about the exit codes it reads 12 as a verdict on the code,
// or 13 as a host that is down. Without those about --detach it cancels first, or
// gives up, where dispatching again is all there is to do.
func TestVerifyDetachedExplainsRunsThatCameToNothing(t *testing.T) {
	partial := detachedPartial(t)
	for _, c := range []struct{ name, want string }{
		{"exit 12 includes a run whose process died", fmt.Sprintf("`%d` includes a run whose process died", exitResultsFailed)},
		{"exit 12 includes a failed package", "whose process died, one where a package failed before its report"},
		{"exit 12 includes a run cut short", "and one that was cut short before all its packages had run"},
		{"exit 13 includes a run that can't be confirmed", fmt.Sprintf("`%d` includes a run that can't be confirmed", exitResultsUnreachable)},
		{"--detach resumes a dead run", "`--detach` replaces a run that died or failed and resumes it"},
		{"--detach refuses over any other run", "`--detach` still refuses while the recorded run is scheduled, running, finished but not collected, unconfirmed, gone, or on a host that does not answer, unless dross has already seen the run dead or failed"},
		{"--detach waits for what a failed run left", "It also refuses while something a failed run started is still running on the host"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(partial, c.want) {
				t.Errorf("_verify.detached.md no longer says %q", c.want)
			}
		})
	}
}

// resumeQuote is one thing dross says about resuming a run, as the docs quote it.
type resumeQuote struct {
	// quote is what the docs have between backticks, and printed what fills it in.
	quote, printed string
	// readme is the start of the README row that quotes it too, "" for none.
	readme string
	// said is what each command that says it printed.
	said func(t *testing.T) []string
}

// resumeQuotes run the commands over partlyReused's five files, two of which the
// run was told to reuse.
func resumeQuotes() []resumeQuote {
	const status, detach = "dross verify status", "dross verify <phase> --detach"
	both := func(finished []string, lost bool) func(t *testing.T) []string {
		return func(t *testing.T) []string {
			l, run := partlyReused(t, "quoted")
			e := l.diedAfter(run.RunID, finished...)
			if lost {
				e.logErr = errUnreachable
			}
			onStatus, results := l.bothSay(e, exitResultsFailed, stateDead)
			return []string{onStatus, results}
		}
	}
	// over is one verify after a run that died, which finished a.go unless edit
	// changes that. The run's id is put as the docs have it.
	over := func(refused bool, edit func(*earlierRun), args ...string) func(t *testing.T) []string {
		return func(t *testing.T) []string {
			l, run := partlyReused(t, "quoted")
			e := l.diedAfter(run.RunID, "pkg/a.go")
			edit(e)
			out, err := l.over(e, args...)
			if (err != nil) != refused {
				t.Fatalf("verify %v: err = %v, want a refusal: %v\n%s", args, err, refused, out)
			}
			if err != nil {
				out = err.Error()
			}
			return []string{strings.ReplaceAll(out, run.RunID, "<id>")}
		}
	}
	asItIs := func(*earlierRun) {}
	noLog := func(e *earlierRun) { e.log = "\nrunlog=missing\n" }
	lostLog := func(e *earlierRun) { e.logErr = errUnreachable }
	return []resumeQuote{
		{"finished <n> of <m> in-scope files", "finished 3 of 5 in-scope files", status, both([]string{"pkg/a.go"}, false)},
		{"finished all <m> in-scope files", "finished all 5 in-scope files", status, both([]string{"pkg/a.go", "pkg/b.go", "pkg/c.go"}, false)},
		{"finished at least <n> of <m> in-scope files", "finished at least 2 of 5 in-scope files", status, both(nil, true)},
		{"all of them on record already", "all of them on record already", "", both(nil, false)},
		{"can't be resumed: <reason>", "can't be resumed: its log is missing from helicon", status, func(t *testing.T) []string {
			l := twoLegsRepo(t, "quoted", nil, "pkg/a.go")
			l.dispatched()
			onStatus, results := l.bothSay(&earlierRun{st: died(), log: "\nrunlog=missing\n"}, exitResultsFailed, stateDead)
			return []string{onStatus, results}
		}},
		{"resuming run <id> on <host>: reusing <n> file(s), measuring <m>",
			"resuming run <id> on helicon: reusing 3 file(s), measuring 2\n", detach, over(false, asItIs, "--detach")},
		{"not resuming run <id>: <reason>", "not resuming run <id>: ", detach, over(false, noLog, "--detach")},
		{"the results of run <id> could not be read", "the results of run <id> could not be read", "", over(true, lostLog, "--detach")},
		{"recorded the results of run <id> on <host>", "recorded the results of run <id> on helicon\n", "", over(false, asItIs)},
	}
}

// TestDocsQuoteWhatResumingPrints compares each quote with both sides, as
// TestDocsQuoteWhatStatusPrints does. An agent goes by these lines to tell a run
// worth resuming from one that is lost.
func TestDocsQuoteWhatResumingPrints(t *testing.T) {
	for _, q := range resumeQuotes() {
		t.Run(q.quote, func(t *testing.T) {
			docs := map[string]string{"_verify.detached.md": detachedPartial(t)}
			if q.readme != "" {
				docs["README's "+q.readme+" row"] = readmeRow(t, q.readme)
			}
			for doc, body := range docs {
				if !strings.Contains(body, "`"+q.quote+"`") {
					t.Errorf("%s does not quote `%s`", doc, q.quote)
				}
			}
			for _, out := range q.said(t) {
				if !strings.Contains(out, q.printed) {
					t.Errorf("dross no longer prints %q, which the docs quote:\n%s", q.printed, out)
				}
			}
		})
	}
}

// replacedWithoutResume is each place in body that says --detach replaces a run that
// died or failed, and not right after it that the run is resumed.
func replacedWithoutResume(body string) []string {
	const replaces = "`--detach` replaces a run that died or failed"
	var bad []string
	for _, after := range strings.Split(body, replaces)[1:] {
		sentence, _, _ := strings.Cut(after, ". ")
		if !strings.Contains(sentence, "resumes") {
			bad = append(bad, replaces+sentence)
		}
	}
	return bad
}

// TestDocsNeverSayARunIsOnlyReplaced: that was true before runs were resumed. An
// agent that reads it takes hours of finished work for lost.
func TestDocsNeverSayARunIsOnlyReplaced(t *testing.T) {
	const old = "`--detach` replaces a run that died or failed, and names the run it replaced. A resumes B"
	if len(replacedWithoutResume(old)) != 1 {
		t.Fatal("the old sentence passes the check")
	}
	for doc, body := range map[string]string{
		"_verify.detached.md": detachedPartial(t),
		"README.md":           readDoc(t, "README.md"),
		"ARCHITECTURE.md":     readDoc(t, "ARCHITECTURE.md"),
	} {
		for _, bad := range replacedWithoutResume(body) {
			t.Errorf("%s does not say that the run is resumed: %s", doc, bad)
		}
	}
}

// TestVerifyDetachedExplainsTheResume: without these an agent cancels a run it could
// have resumed, or takes a file that is measured again, or a result it did not
// expect, for a fault.
func TestVerifyDetachedExplainsTheResume(t *testing.T) {
	partial := detachedPartial(t)
	for _, c := range []struct{ name, want string }{
		{"no flag", "**A run that died or failed is resumed, with no flag.**"},
		{"attached too", "an attached `dross verify <phase>`, reuses the files it finished and measures the rest"},
		{"what finished means", "a result for every mutant in it, even if its package never completed"},
		{"a gremlins config", "With a gremlins config in the project, only the files of a package that ended with a report are"},
		{"the ETA", "its ETA is for the measured files only"},
		{"everything finished", "`--detach` dispatches nothing and writes the record from what the run measured"},
		{"the final moments", "A file with a result from the last two minutes before the run ended is"},
		{"changed files", "So is a file that a re-verify would measure for what changed since the dispatch"},
		{"the fallback", "it finished no file, its log is missing or unreadable, or an earlier dross dispatched it. `--full` reuses nothing either"},
		{"cancel", "**`--cancel` throws the finished files away.**"},
		{"cancel, for a host that does not answer", "`dross verify status --cancel <phase>` gives it up, and what it measured with it"},
		{"a newer result", "**A newer result beats a reused one at collect.**"},
		{"the exception to a collect that replaces", "The one exception is a file reused from a dead or failed run"},
		{"a newer result that can't be used", "the file counts as not measured until the next verify"},
		{"when a run is over", "**The run is over once a verify has recorded its results.**"},
		{"a lost connection refuses", "when the connection is lost while a dead run's results are read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(partial, c.want) {
				t.Errorf("_verify.detached.md no longer says %q", c.want)
			}
		})
	}
}

// TestLastTwoMinutesAreMeasuredAgain is the figure the docs give, on both sides of it.
func TestLastTwoMinutesAreMeasuredAgain(t *testing.T) {
	const quoted = "last two minutes"
	for doc, body := range map[string]string{
		"_verify.detached.md":   detachedPartial(t),
		"README's --detach row": readmeRow(t, "dross verify <phase> --detach"),
		"ARCHITECTURE.md":       sectionOf(readDoc(t, "ARCHITECTURE.md"), "### Resuming a detached run", "### "),
	} {
		if !strings.Contains(body, quoted) {
			t.Errorf("%s does not say %q", doc, quoted)
		}
	}
	l := twoLegsRepo(t, "lastminutes", nil, "pkg/a.go")
	_, run := l.dispatched()
	for before, finished := range map[int][]string{119: nil, 121: {"pkg/a.go"}} {
		g := &gremlinsLog{runID: run.RunID}
		g.start(1000, "./pkg")
		g.results(l.sitesOf("pkg/a.go"), "KILLED", "KILLED")
		g.beat(1010)
		g.beat(1010 + before)
		l.hostSays(framedLog(g.String()), nil)
		l.wantFinished(l.salvage(*run, died(), nil), finished...)
	}
}

// TestVerifyDetachedWatchesPastUnconfirmed: such a run may still be going, so it
// is not one of the states a watcher ends on.
func TestVerifyDetachedWatchesPastUnconfirmed(t *testing.T) {
	want := "exits once it is none of `scheduled`, `running` and `" + quotedUnconfirmed + "`"
	if !strings.Contains(detachedPartial(t), want) {
		t.Errorf("_verify.detached.md no longer says the watcher %s", want)
	}
}

// TestVerifyDetachedArmsAWatcher: a notification reaches the user and never the
// session, so the watcher is still what brings an agent back to the run.
func TestVerifyDetachedArmsAWatcher(t *testing.T) {
	partial := detachedPartial(t)
	for _, want := range []string{
		"**Arm a watcher in the same turn as the dispatch — never hand back \"collect it later\".**",
		"Start a background watcher",
		"polls `dross verify status` every ~2 minutes",
		"re-armed on each expiry until the run reaches a final state",
		"so arm the watcher whatever the dispatch says",
	} {
		if !strings.Contains(partial, want) {
			t.Errorf("_verify.detached.md no longer says %q", want)
		}
	}
}

// notificationQuote is one thing dross prints about notifications, as the detached
// partial quotes it.
type notificationQuote struct {
	// quote is what the partial has between backticks, and printed what fills it in.
	quote, printed string
	// said is what dross printed.
	said func(t *testing.T) string
}

func notificationQuotes() []notificationQuote {
	status := func(channel, checkError string, push remote.PushStatus, deliveries ...localstore.Delivery) func(t *testing.T) string {
		return func(t *testing.T) string {
			notifiedRun(t, []string{channel}, checkError, deliveries...)
			st, _ := finishedStatus()
			st.Push = push
			stubStatus(t, st, nil)
			return statusOut(t)
		}
	}
	const desktop, push = localstore.ChannelDesktop, localstore.ChannelPush
	return []notificationQuote{
		{"no notification will be sent", "no notification will be sent; turn one on with `dross notify set`",
			func(*testing.T) string { return (&dispatchNotices{}).line(false) }},
		{"a run that dies will not be reported", "push; a run that dies will not be reported",
			func(*testing.T) string {
				n := &dispatchNotices{cfg: notify.Config{Ntfy: notify.Ntfy{Server: defaultNtfyServer, Topic: "runs"}}}
				return n.line(false)
			}},
		{"push from <host> failed: <reason>", "  push from helicon failed: the server does not allow",
			status(push, "", remote.PushStatus{Claimed: true, Result: remote.PushFailedHTTP, Code: 403})},
		{"<channel> notification from this machine failed: <reason>", "  desktop notification from this machine failed: timed out\n",
			status(desktop, "", remote.PushStatus{}, failedDelivery(desktop, "timed out"))},
		{"sending was cut short, it may not have arrived", "  push from helicon: sending was cut short, it may not have arrived\n",
			status(push, "", remote.PushStatus{Claimed: true})},
		{"sending was cut short, it may not have arrived", "  desktop notification from this machine: sending was cut short, it may not have arrived\n",
			status(desktop, "", remote.PushStatus{}, claimedDelivery(desktop))},
		{"the watcher could not reach <host>: <reason>", "  the watcher could not reach helicon: no answer\n",
			status(desktop, "no answer", remote.PushStatus{})},
	}
}

// TestDetachedPartialQuotesWhatNotificationsPrint compares each quote with both
// sides, as TestDocsQuoteWhatStatusPrints does.
func TestDetachedPartialQuotesWhatNotificationsPrint(t *testing.T) {
	partial := detachedPartial(t)
	for _, q := range notificationQuotes() {
		t.Run(q.printed, func(t *testing.T) {
			if !strings.Contains(partial, "`"+q.quote+"`") {
				t.Errorf("_verify.detached.md does not quote `%s`", q.quote)
			}
			if out := q.said(t); !strings.Contains(out, q.printed) {
				t.Errorf("dross no longer prints %q, which the partial quotes:\n%s", q.printed, out)
			}
		})
	}
}

// TestVerifyDetachedExplainsNotifications: without these an agent takes a notice that
// a run finished for a pass, or dispatches a run again because its push failed.
func TestVerifyDetachedExplainsNotifications(t *testing.T) {
	partial := detachedPartial(t)
	collect, ok := strings.CutPrefix(notify.Run{Phase: "<phase>"}.Next(notify.Finished), "Next: ")
	if !ok {
		t.Fatal("a notification no longer ends with the command to run next")
	}
	for _, want := range []string{
		"A notification that says `finished` is not a verdict.",
		"the command it names is `" + collect + "`",
		"A notification that did not get through changes nothing about the run",
		"it is no reason to dispatch again",
	} {
		if !strings.Contains(partial, want) {
			t.Errorf("_verify.detached.md no longer says %q", want)
		}
	}
	if title := (notify.Run{Phase: "p", Host: "h"}).Title(notify.Finished); !strings.Contains(title, "finished") {
		t.Errorf("the title of a finished run is %q, and the partial says it reads `finished`", title)
	}
}

// TestReadmeStatesTheLimitsOfNotifications: each one is a notification somebody waits
// for in vain, or one they did not expect.
func TestReadmeStatesTheLimitsOfNotifications(t *testing.T) {
	section := strings.Join(strings.Fields(sectionOf(readDoc(t, "README.md"), "## Run notifications", "## ")), " ")
	for _, c := range []struct{ name, want string }{
		{"macOS only", "**Desktop is macOS only.**"},
		{"what delivered means", "Delivered means that macOS accepted the notification, so Focus or a muted app can still hide it"},
		{"a dead run", "**A dead run is reported once the laptop is back.**"},
		{"a retired run", "**A run retired while its host is unreachable may still push.**"},
		{"who can read a topic", "**Anyone who knows an `https://ntfy.sh` topic can read it.**"},
		{"notify off", "**`dross notify off` does not reach runs already dispatched.**"},
		{"finished is no pass", "**Finished** means that there are results to collect, never that the run passed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(section, c.want) {
				t.Errorf("README's Run notifications section does not say %q", c.want)
			}
		})
	}
}

var (
	// notifyForm is `dross notify` with the words, placeholders and flags after it.
	notifyForm = regexp.MustCompile(`dross notify((?: (?:--)?[a-z][a-z-]*| <[a-z]+>)*)`)
	// manItalic is a placeholder in the man page, and manMarkup what is left to drop.
	manItalic = regexp.MustCompile(`\\fI([a-z]+)\\fR`)
	manMarkup = regexp.MustCompile(`\\f[BR]|[\[\]]`)
)

// badNotifyForm says what of a form's arguments `dross notify` does not have, and is
// empty when it has them all.
func badNotifyForm(args []string) string {
	var words, flags []string
	for _, arg := range args {
		if name, ok := strings.CutPrefix(arg, "--"); ok {
			flags = append(flags, name)
		} else if !strings.HasPrefix(arg, "<") {
			words = append(words, arg)
		}
	}
	c, rest, err := Notify().Find(words)
	if err != nil {
		return err.Error()
	}
	for _, word := range rest {
		if !slices.Contains(c.ValidArgs, word) {
			return "no argument " + word
		}
	}
	for _, name := range flags {
		if c.Flags().Lookup(name) == nil {
			return "no flag --" + name
		}
	}
	return ""
}

// TestDocsNameOnlyRealNotifyForms goes below the top-level command, which is as far
// as TestReadmeAdvertisesOnlyRealCommands looks.
func TestDocsNameOnlyRealNotifyForms(t *testing.T) {
	for _, bad := range []string{"mute", "set phone", "off phone", "set push --token"} {
		if badNotifyForm(strings.Fields(bad)) == "" {
			t.Errorf("`dross notify %s` passes the check", bad)
		}
	}
	man := manMarkup.ReplaceAllString(manItalic.ReplaceAllString(readDoc(t, "docs", "dross.1"), "<$1>"), "")
	for doc, body := range map[string]string{
		"README.md":           readDoc(t, "README.md"),
		"ARCHITECTURE.md":     readDoc(t, "ARCHITECTURE.md"),
		"_verify.detached.md": verifyPartial(t, "detached"),
		"docs/dross.1":        man,
	} {
		forms := 0
		for _, m := range notifyForm.FindAllStringSubmatch(body, -1) {
			args := strings.Fields(m[1])
			if len(args) > 0 {
				forms++
			}
			if why := badNotifyForm(args); why != "" {
				t.Errorf("%s names `%s`: %s", doc, m[0], why)
			}
		}
		if forms == 0 {
			t.Errorf("%s names no `dross notify` command", doc)
		}
	}
}

// TestManPageListsNotify: every command a person can run has an entry of its own.
func TestManPageListsNotify(t *testing.T) {
	section := sectionOf(docsBody(t, "docs", "dross.1"), ".SS Settings and telemetry", ".SH ")
	for _, form := range []string{"set desktop", "set push", "show", "test", "off"} {
		if !strings.Contains(section, "\n.B dross notify "+form) {
			t.Errorf("docs/dross.1 has no entry for `dross notify %s`", form)
		}
	}
	for _, c := range Notify().Commands() {
		if !c.Hidden && !strings.Contains(section, "\n.B dross notify "+c.Name()) {
			t.Errorf("docs/dross.1 has no entry for `dross notify %s`", c.Name())
		}
	}
}

// TestVerifyPromptExplainsTheReVerify (reverify-changed-files c-3/c-4/c-9): a
// re-run carries results by default, and an agent not told so reads them as
// stale, or takes a carried survivor for one that was dealt with already. It
// reads the base prompt, because no partial is fetched for a plain re-verify.
func TestVerifyPromptExplainsTheReVerify(t *testing.T) {
	b, err := assets.FS.ReadFile("prompts/verify.md")
	if err != nil {
		t.Fatal(err)
	}
	run := sectionOf(string(b), "## 1. Mechanical pass", "## 2.")
	judge := sectionOf(string(b), "## 2. Criterion-to-test mapping", "## 3.")
	for _, c := range []struct{ name, section, want string }{
		{"the command takes --full", run, "\ndross verify <phase> [--full] [--skip-mutation]\n"},
		{"carrying is the default", run, "**A re-verify measures only what changed and carries the rest.**"},
		{"--full measures everything", run, "`--full` measures every file"},
		{"the counts cover carried files", run, "Score, counts and survivors cover both sets"},
		{"where the two sets are listed", run, "each `[[summary.leg]]` lists its `measured` and `carried` files"},
		{"what is done about a change nothing measured", run, "report them, and offer `--full`"},
		{"where neighbours' survivors are found", run, "only `dross survivor drain` finds them"},
		{"a carried survivor is not settled", judge, "A carried survivor still needs a disposition"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(c.section, c.want) {
				t.Errorf("verify.md no longer says %q in its section", c.want)
			}
		})
	}
}

// TestDocsQuoteTheCarryBlock compares the two lines a reader is told to look for
// with the ones a run prints.
func TestDocsQuoteTheCarryBlock(t *testing.T) {
	b, err := assets.FS.ReadFile("prompts/verify.md")
	if err != nil {
		t.Fatal(err)
	}
	run := &measureRun{plan: verify.CarryPlan{
		Legs: []verify.LegPlan{{
			Tool:    "gremlins",
			Measure: []verify.PlannedFile{{File: "a.go", Why: "it changed since it was measured"}},
			Carry:   []string{"b.go", "c.go"},
		}},
		NotRemeasured: []string{"docs/a.md"},
	}}
	printed := captureStdout(t, run.print)
	filled := strings.NewReplacer("N file(s)", "1 file(s)", "carrying M", "carrying 2")
	for _, quote := range []string{"re-measuring N file(s), carrying M", "changed, but not re-measured"} {
		for doc, body := range map[string]string{"verify.md": string(b), "README's verify row": readmeRow(t, "dross verify <phase>`")} {
			if !strings.Contains(body, "`"+quote+"`") {
				t.Errorf("%s does not quote `%s`", doc, quote)
			}
		}
		if want := filled.Replace(quote); !strings.Contains(printed, want) {
			t.Errorf("verify no longer prints %q, which the docs quote:\n%s", want, printed)
		}
	}
}

// TestVerifySkipKeepsTheMeasuredResults (c-9): the partial offers skipping as a
// way on from a failed leg. An agent told that it throws the other legs' results
// away steers the user off it for a cost it does not have.
func TestVerifySkipKeepsTheMeasuredResults(t *testing.T) {
	part := verifyPartial(t, "mutation-error")
	if strings.Contains(part, "discards") {
		t.Errorf("_verify.mutation-error.md still says that skipping discards results:\n%s", part)
	}
	for _, want := range []string{
		"under `last_measured` and the next `dross verify` still carries from them",
		"Never use it to turn a `failed` run into a `pass`",
	} {
		if !strings.Contains(part, want) {
			t.Errorf("_verify.mutation-error.md lost %q", want)
		}
	}
}

// TestVerifyDetachedExplainsTheFixedCarrySet: without the first statement an agent
// waits for the collect before it edits anything. Without the second it takes the
// refusal for a fault of the host, or passes over the file that caused it.
func TestVerifyDetachedExplainsTheFixedCarrySet(t *testing.T) {
	partial := detachedPartial(t)
	for _, c := range []struct{ name, want string }{
		{"an edit before the collect", "an edit before the collect changes nothing in the merge"},
		{"a changed non-Go file", "**A changed non-Go file is refused at dispatch.**"},
		{"what the refusal names", "refuses before it contacts a host, naming the file and its leg"},
		{"a file that can be carried", "A non-Go file that can be carried is no reason to refuse"},
		{"--full", "`--full` sends every in-scope file"},
		{"nothing to dispatch", "When every file can be carried it dispatches nothing and writes the record here"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(partial, c.want) {
				t.Errorf("_verify.detached.md no longer says %q", c.want)
			}
		})
	}
}

// TestReadmeDescribesTheReVerify: the rows are where a person finds out that a
// second verify is cheap, and how to ask for a whole one.
func TestReadmeDescribesTheReVerify(t *testing.T) {
	for cmd, wants := range map[string][]string{
		"dross verify <phase>`": {
			"`--full` measures every in-scope file",
			"**carries** the recorded result",
			"come from `dross survivor drain` alone",
			"sets `exclude-files` keeps whole-package runs",
			"tests.json's `last_measured`",
		},
		"dross verify <phase> --detach`": {
			"`--full` sends every in-scope file",
			"a changed file of another leg is refused by name",
		},
		"dross verify results <phase>`": {"changes nothing in the merge"},
	} {
		row := readmeRow(t, cmd)
		for _, want := range wants {
			if !strings.Contains(row, want) {
				t.Errorf("README `%s row missing %q:\n%s", cmd, want, row)
			}
		}
	}
}

// TestDocsOfferFull (reverify-changed-files c-4): a re-run carries results by
// default, so each place that lists verify's flags has to name the one that
// measures everything. The man page also says what happens without it.
func TestDocsOfferFull(t *testing.T) {
	man := docsBody(t, "docs", "dross.1")
	for _, c := range []struct {
		lead  string
		wants []string
	}{
		{"\n.B dross verify \\fIphase-id\\fR", []string{
			"A re-run measures only the files whose source, tests, dependency manifests or tool settings changed",
			"carries the recorded results of the rest",
			".B --full measures every in-scope file.",
		}},
		{"\n.B /dross-verify ", []string{
			"A re-run measures only what changed and carries the rest",
			".B --full measures every in-scope file.",
		}},
	} {
		name := strings.TrimSpace(c.lead)
		_, rest, ok := strings.Cut(man, c.lead)
		if !ok {
			t.Errorf("docs/dross.1 has no %q entry", name)
			continue
		}
		entry, _, _ := strings.Cut(rest, "\n.TP")
		synopsis, text, _ := strings.Cut(entry, "\n")
		if !strings.Contains(synopsis, "[\\fB--full\\fR]") {
			t.Errorf("docs/dross.1's %q synopsis does not list --full: %s", name, synopsis)
		}
		// Filled text: where a line breaks in the source means nothing.
		text = strings.Join(strings.Fields(text), " ")
		for _, want := range c.wants {
			if !strings.Contains(text, want) {
				t.Errorf("docs/dross.1's %q entry lost %q:\n%s", name, want, text)
			}
		}
	}

	b, err := assets.FS.ReadFile("commands/dross-verify.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "\nargument-hint: ")
	if !ok {
		t.Fatal("dross-verify.md has no argument-hint")
	}
	if hint, _, _ := strings.Cut(rest, "\n"); !strings.Contains(hint, "[--full]") {
		t.Errorf("dross-verify.md's argument hint does not list --full: %s", hint)
	}
}
