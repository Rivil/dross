// This file is the EXTERNAL test package on purpose.
//
// Its stored-field assertion reflects over internal/changes, internal/verify,
// internal/phase and internal/project. Once those packages import pathfence —
// internal/verify and internal/phase both will — a `package pathfence` test
// importing them back is an import cycle and will not build. Go permits an
// EXTERNAL test package to import packages that import the package under test;
// an internal one does not. Written as `package pathfence` this compiles green
// today and breaks the moment a consumer is wired up, which is the worst
// possible discovery order.
package pathfence_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/pathfence"
	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/verify"
)

func TestRegistryIsWellFormed(t *testing.T) {
	for _, err := range pathfence.Validate(pathfence.Fields()) {
		t.Error(err)
	}
}

// TestValidateRejectsMalformedEntries feeds Validate synthetic bad entries.
// Without this, TestRegistryIsWellFormed would pass just as happily against a
// Validate that returned nil unconditionally.
func TestValidateRejectsMalformedEntries(t *testing.T) {
	ok := func() pathfence.Field {
		return pathfence.Field{
			Struct: "pkg.T", Field: "F", Tag: "files", Artifact: "a.json",
			NotConsumed: &pathfence.NotConsumedBy{Why: "because", Readers: []string{"somewhere"}},
		}
	}

	for _, tc := range []struct {
		name string
		in   []pathfence.Field
		want string
	}{
		{"no disposition", []pathfence.Field{func() pathfence.Field {
			f := ok()
			f.NotConsumed = nil
			return f
		}()}, "no disposition"},

		{"both dispositions", []pathfence.Field{func() pathfence.Field {
			f := ok()
			f.Consumed = &pathfence.ConsumedBy{Carrier: "x"}
			return f
		}()}, "both dispositions"},

		{"consumed without carrier", []pathfence.Field{func() pathfence.Field {
			f := ok()
			f.NotConsumed = nil
			f.Consumed = &pathfence.ConsumedBy{Carrier: "  "}
			return f
		}()}, "no Carrier"},

		{"not-consumed without why", []pathfence.Field{func() pathfence.Field {
			f := ok()
			f.NotConsumed.Why = ""
			return f
		}()}, "no Why"},

		{"not-consumed without readers", []pathfence.Field{func() pathfence.Field {
			f := ok()
			f.NotConsumed.Readers = nil
			return f
		}()}, "naming no reader"},

		{"empty artifact", []pathfence.Field{func() pathfence.Field {
			f := ok()
			f.Artifact = ""
			return f
		}()}, "empty Artifact"},

		{"duplicate", []pathfence.Field{ok(), ok()}, "declared twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := pathfence.Validate(tc.in)
			if len(errs) == 0 {
				t.Fatalf("Validate accepted a %s entry", tc.name)
			}
			var joined []string
			for _, e := range errs {
				joined = append(joined, e.Error())
			}
			if !strings.Contains(strings.Join(joined, "\n"), tc.want) {
				t.Errorf("want an error naming %q, got:\n%s", tc.want, strings.Join(joined, "\n"))
			}
		})
	}
}

// TestRegistryCoversEveryKnownFieldByName pins the set by NAME, so deleting a
// declaration to make a later guard pass fails here first.
func TestRegistryCoversEveryKnownFieldByName(t *testing.T) {
	want := []string{
		"changes.TaskRecord.Files",
		"changes.RedProof.Doc",
		"verify.Scope.Files",
		"phase.Task.Files",
		"phase.Spec.New",
		"project.Env.Files",
		"project.TestLane.Match",
		"project.Runtime.TestExempt",
		"project.Paths.Source",
		"project.Paths.Tests",
		"project.Paths.E2E",
		"project.Paths.Migrations",
		"project.Paths.Schemas",
		"project.Paths.I18n",
		"project.Paths.Public",
		// path-shaped by tag only — see below
		"verify.Scope.Source",
		"verify.LanguageRun.Files",
		"verify.CriterionResult.Tests",
		"verify.Provenance.Files",
		"verify.ProvenanceLeg.Files",
		// routed through Contain since the enumeration found it opened raw
		"survivor.Acceptance.File",
		// prose the fact check scans: each cited path is contained and stat'd
		"phase.Criterion.Text",
		"phase.Decision.Choice",
		"phase.Task.Description",
		"phase.Task.TestContract",
		// found once the enumeration stopped guessing by directory and tag word
		"localstore.DetachedRun.RunDir",
		"localstore.DetachedRun.Workdir",
		"localstore.DetachedRun.TreeDir",
		"localstore.RetainedRun.Workdir",
		"localstore.RetainedRun.RunDir",
		"localstore.HostLeftover.Workdir",
		"localstore.HostLeftover.RunDir",
		"localstore.HostLeftover.TreeDir",
		"localstore.Store.RemoteWorkdir",
		"localstore.Store.MutationRemoteWorkdir",
		"localstore.Store.RemoteScratchBase",
		"localstore.RemoteCandidate.Workdir",
		"project.Mutation.RemoteWorkdir",
		"project.MutationStryker.Workdir",
		"project.Repo.RootRunDir",
		"project.Repo.Workspaces",
		"project.Techdebt.Exclude",
		"cmd.previewReport.OutOfTree",
		"cmd.previewReport.Unmatched",
		"cmd.previewLaneReport.Dropped",
		"cmd.previewLaneReport.Selector",
		"cmd.statsSummary.Path",
		"changes.Landmark.Loc",
		"verify.SkippedFile.File",
		"verify.LegSummary.WholeFile",
		"verify.LegSummary.Ranges",
		"verify.LegSummary.Measured",
		"verify.LegSummary.Carried",
		"verify.Tests.NotRemeasured",
		"verify.OutOfScopeMutant.File",
		// what a detached run's dispatch record keeps for its collect
		"localstore.DetachedRun.Plan",
		"cmd.detachPlan.Files",
		"cmd.detachPlan.Gone",
		"cmd.detachPlan.Carry",
		"cmd.detachPlan.NotRemeasured",
		"cmd.detachPlan.Reused",
		"verify.SurvivorRecord.File",
		"findings.Record.File",
		"security.Finding.File",
		"quality.Finding.File",
		"gatestate.Scoped.Covered",
		"prtriage.Evidence.At",
		"ship.bbInline.Path",
		"ship.forgejoComment.Path",
		"ship.ghThreadRecord.Path",
		"ship.gitlabNoteAt.NewPath",
		"ship.gitlabNoteAt.OldPath",
		"codex.astGrepMatch.File",
		"mutation.astRequest.File",
		"mutation.gremlinsFile.Filename",
		"mutation.strykerNetRoot.ProjectRoot",
		"stack.Signals.Files",
		"stack.Signals.FilePatterns",
		"stack.PackageManager.Lockfile",
		// ids and tracker keys that become path segments under .dross/
		"board.TaskLink.Issue",
		"deferred.Entry.Source",
		"deferred.Entry.Target",
		"forge.gitlabIssueResponse.Labels",
		"forge.jiraCreated.Key",
		"forge.jiraIssue.Key",
		"forge.youtrackIssue.IDReadable",
		"milestone.Milestone.Phases",
		"phase.Deferred.ID",
		"phase.Deferred.Target",
		"phase.Task.ID",
		"reaplog.Card.DroppedLink",
		"reaplog.Card.Issue",
		"reaplog.Card.PriorLabels",
		"state.State.CurrentPhase",
		"phase.SpecPhase.Milestone",
		"state.State.CurrentMilestone",
	}

	have := map[string]bool{}
	for _, f := range pathfence.Fields() {
		have[f.Name()] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("registry is missing %s", w)
		}
	}
	if len(pathfence.Fields()) != len(want) {
		t.Errorf("registry has %d entries, the named set has %d — a new entry must be "+
			"added to this list so it is pinned by name, not merely counted",
			len(pathfence.Fields()), len(want))
	}
}

// TestMisleadingTagsAreDeclaredNotSpecialCased keeps the three by-tag-only
// fields out of t-9's walker as carve-outs. Declaring them puts the judgement
// somewhere a reader can audit.
func TestMisleadingTagsAreDeclaredNotSpecialCased(t *testing.T) {
	for _, name := range []string{
		"verify.Scope.Source",
		"verify.LanguageRun.Files",
		"verify.CriterionResult.Tests",
	} {
		f := find(t, name)
		if f.NotConsumed == nil {
			t.Errorf("%s must be declared not-consumed", name)
			continue
		}
		if len(f.NotConsumed.Why) < 40 {
			t.Errorf("%s: Why is too thin to justify a misleading tag: %q", name, f.NotConsumed.Why)
		}
	}
}

// TestTaskFilesIsAWriteTimeGateOnly pins the reasoning that makes
// phase.Task.Files not-consumed: ValidatePlan gates it on WRITE and opens
// nothing, so it says nothing about a reader.
func TestTaskFilesIsAWriteTimeGateOnly(t *testing.T) {
	f := find(t, "phase.Task.Files")
	if f.NotConsumed == nil {
		t.Fatal("phase.Task.Files must be not-consumed")
	}
	if !strings.Contains(f.NotConsumed.Why, "ValidatePlan") {
		t.Errorf("Why must name ValidatePlan as the write-time gate, got %q", f.NotConsumed.Why)
	}
	joined := strings.Join(f.NotConsumed.Readers, " ")
	for _, reader := range []string{"task.go", "issue_task.go", "internal/facts/facts.go"} {
		if !strings.Contains(joined, reader) {
			t.Errorf("Readers must name the print-only reader %s, got %v", reader, f.NotConsumed.Readers)
		}
	}
}

// TestSpecNewIsComparedNeverOpened pins phase.Spec.New's disposition: the fact
// check string-compares citations against it and the mark-new command appends
// to it, so both must be named as readers or the not-consumed claim stops
// describing what happens to the value.
func TestSpecNewIsComparedNeverOpened(t *testing.T) {
	f := find(t, "phase.Spec.New")
	if f.NotConsumed == nil {
		t.Fatal("phase.Spec.New must be not-consumed")
	}
	if f.Tag != "new" || f.Artifact != "spec.toml" {
		t.Errorf("phase.Spec.New: Tag %q Artifact %q, want new / spec.toml", f.Tag, f.Artifact)
	}
	joined := strings.Join(f.NotConsumed.Readers, " ")
	for _, reader := range []string{"internal/facts/facts.go", "internal/cmd/phase_mark_new.go"} {
		if !strings.Contains(joined, reader) {
			t.Errorf("Readers must name %s, got %v", reader, f.NotConsumed.Readers)
		}
	}
}

// TestExemptGlobsNameEveryReader: the human grant fingerprints the globs and
// two commands print them, so the not-consumed claim has to name those readers
// or it stops describing what happens to the value.
func TestExemptGlobsNameEveryReader(t *testing.T) {
	f := find(t, "project.Runtime.TestExempt")
	if f.NotConsumed == nil {
		t.Fatal("project.Runtime.TestExempt must be not-consumed")
	}
	joined := strings.Join(f.NotConsumed.Readers, " ")
	for _, reader := range []string{"internal/consent/exempt.go", "internal/cmd/trust.go", "internal/diag/trust.go"} {
		if !strings.Contains(joined, reader) {
			t.Errorf("Readers must name %s, got %v", reader, f.NotConsumed.Readers)
		}
	}
}

// TestScopedCoverNamesItsGateReader: commit-green admits a commit on these
// strings and the recorder counts them, so the not-consumed claim has to name
// each function that reads them.
func TestScopedCoverNamesItsGateReader(t *testing.T) {
	f := find(t, "gatestate.Scoped.Covered")
	if f.NotConsumed == nil {
		t.Fatal("gatestate.Scoped.Covered must be not-consumed")
	}
	joined := strings.Join(f.NotConsumed.Readers, " ")
	for _, reader := range []string{
		"internal/gatestate/store.go", "internal/gate/commit.go", "vouchedCover",
		"internal/cmd/test_scoped.go", "scopedRecorder.finish",
	} {
		if !strings.Contains(joined, reader) {
			t.Errorf("Readers must name %s, got %v", reader, f.NotConsumed.Readers)
		}
	}
}

// TestConsumedEntriesCarryACarrier asserts DECLARATION only. That the named
// carrier is really typed pathfence.Contained is a claim about internal/cmd
// symbols, asserted from a package cmd test — this package cannot import
// internal/cmd without a cycle, and the symbols are unexported there anyway.
func TestConsumedEntriesCarryACarrier(t *testing.T) {
	want := map[string]string{
		"changes.TaskRecord.Files":    "containScope",
		"verify.Scope.Files":          "containScope",
		"localstore.DetachedRun.Plan": "containScope",
		"cmd.detachPlan.Files":        "containScope",
		"cmd.detachPlan.Carry":        "containScope",
		"cmd.detachPlan.Reused":       "containScope",
		"changes.RedProof.Doc":        "redProofPin.Doc",
		"phase.Criterion.Text":        "facts.ContainCitation",
		"phase.Decision.Choice":       "facts.ContainCitation",
		"phase.Task.Description":      "facts.ContainCitation",
		"phase.Task.TestContract":     "facts.ContainCitation",
	}
	for name, carrier := range want {
		f := find(t, name)
		if f.Consumed == nil {
			t.Errorf("%s must be declared consumed", name)
			continue
		}
		if f.Consumed.Carrier != carrier {
			t.Errorf("%s: Carrier = %q, want %q", name, f.Consumed.Carrier, carrier)
		}
	}
}

// TestStoredFieldsStayStringTyped blocks the obvious wrong fix — typing a
// stored field as Contained — which would silently break changes.json
// round-tripping, since the unexported fields cannot marshal. It fails here
// rather than at a user's next verify.
//
// This is the assertion that forces the external test package: it imports the
// four schema packages, and two of them will import pathfence.
func TestStoredFieldsStayStringTyped(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  reflect.Type
		fld  string
	}{
		{"changes.TaskRecord.Files", reflect.TypeOf(changes.TaskRecord{}), "Files"},
		{"changes.RedProof.Doc", reflect.TypeOf(changes.RedProof{}), "Doc"},
		{"verify.Scope.Files", reflect.TypeOf(verify.Scope{}), "Files"},
		{"phase.Task.Files", reflect.TypeOf(phase.Task{}), "Files"},
		{"phase.Spec.New", reflect.TypeOf(phase.Spec{}), "New"},
		{"phase.Criterion.Text", reflect.TypeOf(phase.Criterion{}), "Text"},
		{"phase.Decision.Choice", reflect.TypeOf(phase.Decision{}), "Choice"},
		{"phase.Task.Description", reflect.TypeOf(phase.Task{}), "Description"},
		{"phase.Task.TestContract", reflect.TypeOf(phase.Task{}), "TestContract"},
		{"project.Env.Files", reflect.TypeOf(project.Env{}), "Files"},
		{"project.Paths.Source", reflect.TypeOf(project.Paths{}), "Source"},
		{"project.TestLane.Match", reflect.TypeOf(project.TestLane{}), "Match"},
		{"project.Runtime.TestExempt", reflect.TypeOf(project.Runtime{}), "TestExempt"},
	} {
		sf, ok := tc.typ.FieldByName(tc.fld)
		if !ok {
			t.Errorf("%s: no such field — the registry carries a stale declaration", tc.name)
			continue
		}
		switch sf.Type.Kind() {
		case reflect.String:
		case reflect.Slice:
			if sf.Type.Elem().Kind() != reflect.String {
				t.Errorf("%s: []%s, want []string", tc.name, sf.Type.Elem())
			}
		default:
			t.Errorf("%s: %s, want string or []string — a stored field typed Contained "+
				"cannot marshal and would break round-tripping silently", tc.name, sf.Type)
		}
	}
}

func find(t *testing.T, name string) pathfence.Field {
	t.Helper()
	for _, f := range pathfence.Fields() {
		if f.Name() == name {
			return f
		}
	}
	t.Fatalf("registry has no entry %s", name)
	return pathfence.Field{}
}
