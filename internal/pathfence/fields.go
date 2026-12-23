package pathfence

import (
	"fmt"
	"strings"
)

// The path-shaped field registry.
//
// artifact_scope (locked) puts EVERY path-shaped field in the .dross schemas in
// scope, not merely the ones something opens today: scoping to today's consumers
// would leave the same bug one field over the moment a consumer is added. So
// each field is either routed through the shared check, or carries an explicit
// declaration that nothing opens it — a declaration a test can falsify, rather
// than a guarantee nobody can check.
//
// DISPOSITION CLASSIFIES READERS. A field is NotConsumed when nothing OPENS it,
// even if a validator gates it at write time: a validator constructs no
// Contained, so it proves nothing about what happens on the read path.
//
// THE STORED FIELDS STAY string / []string. They are serialized to changes.json,
// plan.toml and tests.json, and a Contained's unexported fields cannot marshal.
// The type therefore lives on the DERIVED value — hence Carrier, which names the
// Go type+field or function that HOLDS the checked value rather than naming the
// stored field. Carrier is deliberately not "the routing function's signature":
// internal/cmd imports this package, so a test here cannot import internal/cmd
// back to inspect it, and the relevant symbols are unexported there anyway. This
// package asserts a Carrier is DECLARED and well-formed; that the carrier is
// really typed Contained is asserted from a package cmd test, where the symbols
// are visible.

// Disposition halves. Exactly one is non-nil on a well-formed entry; both nil
// or both set is a malformed declaration, which Validate reports.
type (
	// ConsumedBy marks a field routed through the shared check.
	ConsumedBy struct {
		// Carrier names what holds the checked value — a function whose
		// return is Contained-typed, or a Type.Field that is.
		Carrier string
	}

	// NotConsumedBy marks a field nothing opens.
	NotConsumedBy struct {
		// Why records what the field IS, so the declaration can be judged
		// rather than trusted.
		Why string
		// Readers names every site allowed to touch it. A reader that opens
		// the value makes this declaration false.
		Readers []string
	}
)

// Field is one declared path-shaped schema field.
type Field struct {
	Struct   string // "changes.TaskRecord"
	Field    string // "Files"
	Tag      string // the toml/json key, lowercased, options stripped
	Artifact string // the file it is serialized into

	Consumed    *ConsumedBy
	NotConsumed *NotConsumedBy
}

// Name is the "Struct.Field" key used for dedupe and reporting.
func (f Field) Name() string { return f.Struct + "." + f.Field }

// Fields returns the registry. t-9's walker judges it in both directions: a
// path-shaped field with no entry fails, and an entry naming a field that no
// longer exists fails as a stale declaration.
func Fields() []Field {
	out := append([]Field(nil), fields...)
	out = append(out, unguessedFields...)
	return append(out, idSegmentFields...)
}

// Validate reports every way in which a registry is malformed.
//
// It takes the slice rather than reading the package var so a test can feed it
// synthetic bad entries. Asserting only that the REAL registry is clean would
// pass just as well against a Validate that checked nothing.
func Validate(in []Field) []error {
	var errs []error
	seen := map[string]bool{}

	for _, f := range in {
		name := f.Name()
		if f.Struct == "" {
			errs = append(errs, fmt.Errorf("entry %q: empty Struct", name))
		}
		if f.Field == "" {
			errs = append(errs, fmt.Errorf("entry %q: empty Field", name))
		}
		if f.Artifact == "" {
			errs = append(errs, fmt.Errorf("entry %q: empty Artifact — an entry must say which file it is serialized into", name))
		}
		if f.Tag == "" {
			errs = append(errs, fmt.Errorf("entry %q: empty Tag", name))
		}

		switch {
		case f.Consumed == nil && f.NotConsumed == nil:
			errs = append(errs, fmt.Errorf("entry %q: no disposition — every field is either consumed through the check or explicitly declared unopened", name))
		case f.Consumed != nil && f.NotConsumed != nil:
			errs = append(errs, fmt.Errorf("entry %q: both dispositions set", name))
		case f.Consumed != nil:
			if strings.TrimSpace(f.Consumed.Carrier) == "" {
				errs = append(errs, fmt.Errorf("entry %q: consumed with no Carrier — it must name what holds the checked value", name))
			}
		case f.NotConsumed != nil:
			if strings.TrimSpace(f.NotConsumed.Why) == "" {
				errs = append(errs, fmt.Errorf("entry %q: not-consumed with no Why — an unfalsifiable claim", name))
			}
			if len(f.NotConsumed.Readers) == 0 {
				errs = append(errs, fmt.Errorf("entry %q: not-consumed naming no reader — then nothing pins the claim when a reader is added", name))
			}
		}

		if seen[name] {
			errs = append(errs, fmt.Errorf("entry %q: declared twice", name))
		}
		seen[name] = true
	}
	return errs
}

var fields = []Field{
	// ---- Consumed: routed through Contain -------------------------------
	{
		Struct: "changes.TaskRecord", Field: "Files", Tag: "files", Artifact: "changes.json",
		Consumed: &ConsumedBy{Carrier: "containScope"},
	},
	{
		Struct: "verify.Scope", Field: "Files", Tag: "files", Artifact: "tests.json",
		Consumed: &ConsumedBy{Carrier: "containScope"},
	},
	{
		Struct: "changes.RedProof", Field: "Doc", Tag: "doc", Artifact: "changes.json",
		Consumed: &ConsumedBy{Carrier: "redProofPin.Doc"},
	},
	{
		Struct: "survivor.Acceptance", Field: "File", Tag: "file", Artifact: "survivors.toml",
		Consumed: &ConsumedBy{Carrier: "survivor.AcceptanceFile"},
	},

	// Spec and plan PROSE the fact check scans (the locked scanned_fields
	// decision). The value is text, not a path, but the file paths cited in it
	// are stat'd to prove they exist, so each cited path goes through Contain
	// inside facts.ContainCitation before anything touches the filesystem.
	citedProse("phase.Criterion", "Text", "text", "spec.toml"),
	citedProse("phase.Decision", "Choice", "choice", "spec.toml"),
	citedProse("phase.Task", "Description", "description", "plan.toml"),
	citedProse("phase.Task", "TestContract", "test_contract", "plan.toml"),

	// ---- NotConsumed: nothing opens these -------------------------------
	{
		Struct: "phase.Task", Field: "Files", Tag: "files", Artifact: "plan.toml",
		NotConsumed: &NotConsumedBy{
			Why: "ValidatePlan gates these at WRITE time and opens nothing; a validator " +
				"constructs no Contained, so it proves nothing about a reader. Every " +
				"reader prints the list or string-compares it.",
			Readers: []string{
				"internal/cmd/task.go (prints the file list)",
				"internal/cmd/issue_task.go (renders the board checklist)",
				"internal/facts/facts.go (string-compares the planned set: a cited path a task plans is not missing)",
			},
		},
	},
	{
		Struct: "phase.Spec", Field: "New", Tag: "new", Artifact: "spec.toml",
		NotConsumed: &NotConsumedBy{
			Why: "citations (paths or symbols) a phase introduces, so the fact check does " +
				"not report them missing. Compared against a citation, or appended when one " +
				"is confirmed new — never opened.",
			Readers: []string{
				"internal/facts/facts.go (string-compares each citation against the list)",
				"internal/cmd/phase_mark_new.go (appends a confirmed citation)",
			},
		},
	},
	{
		Struct: "project.Env", Field: "Files", Tag: "files", Artifact: "project.toml",
		NotConsumed: &NotConsumedBy{
			Why: "an env-file load order dross records but never opens itself; the shell " +
				"sources these, dross only displays and edits the list.",
			Readers: []string{
				"internal/cmd/project.go (get/set of the csv value)",
			},
		},
	},
	{
		Struct: "project.TestLane", Field: "Match", Tag: "match", Artifact: "project.toml",
		NotConsumed: &NotConsumedBy{
			Why: "glob PATTERNS matched against candidate paths, not paths themselves. " +
				"They are arguments to filepath.Match, never to an open.",
			Readers: []string{
				"internal/cmd/lane_plan.go (builds the glob set)",
				"internal/cmd/validate.go (compiles each pattern)",
			},
		},
	},

	{
		Struct: "project.Runtime", Field: "TestExempt", Tag: "test_exempt", Artifact: "project.toml",
		NotConsumed: &NotConsumedBy{
			Why: "glob PATTERNS naming paths that need no tests, matched against a commit's " +
				"changed paths and never opened.",
			Readers: []string{
				"internal/cmd/validate.go (compiles each glob, refuses a catch-all)",
				"internal/consent/exempt.go (fingerprints the sorted globs for the human grant)",
				"internal/cmd/trust.go (prints each glob before granting)",
				"internal/diag/trust.go (prints each glob on a stale or ungranted row)",
			},
		},
	},

	// project.Paths.*: the repo layout, displayed and edited, never opened by
	// dross itself. Declared one per field rather than as a group so t-9's
	// two-way check has a name to match against.
	pathsField("Source", "source"),
	pathsField("Tests", "tests"),
	pathsField("E2E", "e2e"),
	pathsField("Migrations", "migrations"),
	pathsField("Schemas", "schemas"),
	pathsField("I18n", "i18n"),
	pathsField("Public", "public"),

	// ---- NotConsumed: path-shaped BY TAG ONLY ---------------------------
	// These three are what t-9's walker reaches by tag and would otherwise
	// report as undeclared. Declaring them here — rather than special-casing
	// them inside the walker — keeps the walker's rule simple and puts the
	// judgement where a reader can audit it.
	{
		Struct: "verify.Scope", Field: "Source", Tag: "source", Artifact: "tests.json",
		NotConsumed: &NotConsumedBy{
			Why: "an ENUM LABEL (git-only / changes-only / union / none) recording which " +
				"inputs contributed to the scope. The `source` tag is path-shaped; the " +
				"value never is.",
			Readers: []string{"internal/verify/scope.go (set by NewScope, rendered in reports)"},
		},
	},
	{
		Struct: "verify.LanguageRun", Field: "Files", Tag: "files", Artifact: "tests.json",
		NotConsumed: &NotConsumedBy{
			Why: "paths a mutation TOOL reported in its own output, recorded verbatim for " +
				"the report. dross does not open them — it already has the tool's verdict.",
			Readers: []string{"internal/verify (report rendering)"},
		},
	},
	{
		Struct: "verify.Provenance", Field: "Files", Tag: "files", Artifact: "tests.json",
		NotConsumed: &NotConsumedBy{
			Why: "a READOUT of verify.Scope.Files — the projection `dross verify scope` " +
				"prints and emits as --json. Copied field-for-field from a loaded " +
				"tests.json, whose Files were already contained on the way in; nothing " +
				"opens these paths, they are printed.",
			Readers: []string{"internal/cmd/verifyscope.go (verify scope: print / --json)"},
		},
	},
	{
		Struct: "verify.ProvenanceLeg", Field: "Files", Tag: "files", Artifact: "tests.json",
		NotConsumed: &NotConsumedBy{
			Why: "a READOUT of verify.LanguageRun.Files — the paths the leg was " +
				"dispatched, copied verbatim into the `dross verify scope` projection. " +
				"Printed beside the leg's ranges and whole-file reasons, never opened.",
			Readers: []string{"internal/cmd/verifyscope.go (verify scope: print / --json)"},
		},
	},
	{
		Struct: "verify.CriterionResult", Field: "Tests", Tag: "tests", Artifact: "tests.json",
		NotConsumed: &NotConsumedBy{
			Why: "TEST NAMES (e.g. TestContainRefusesEscape), not paths. The `tests` tag " +
				"collides with project.Paths.Tests, which is a directory; this is not.",
			Readers: []string{"internal/verify (criterion-to-test mapping in the report)"},
		},
	},
}

// The fields below were outside the old walker's four schema directories and
// eleven tag words, and were found when the enumeration stopped guessing. None
// of them is opened by this process: each is a location on ANOTHER machine, a
// path printed or emitted for a reader, a pattern, or a path a tool reported
// about its own work. The path-field taint scan (pathtaint_audit_test.go) holds
// every one of these claims to the code.

// remotePath declares a location on the granted remote host. It is an operand
// in the ssh/rsync argv internal/remote builds — checked there against the host
// allowlist — and never a path on this machine's filesystem.
func remotePath(strct, field, tag, artifact string, readers ...string) Field {
	return Field{
		Struct: strct, Field: field, Tag: tag, Artifact: artifact,
		NotConsumed: &NotConsumedBy{
			Why: "a directory on the REMOTE host, carried into ssh/rsync argv by internal/remote; " +
				"this process never opens it.",
			Readers: readers,
		},
	}
}

// reportPath declares a path a command prints or emits for a reader.
func reportPath(strct, field, tag, artifact, why string, readers ...string) Field {
	return Field{
		Struct: strct, Field: field, Tag: tag, Artifact: artifact,
		NotConsumed: &NotConsumedBy{Why: why, Readers: readers},
	}
}

var unguessedFields = []Field{
	// ---- opened, and routed through Contain -----------------------------
	{
		Struct: "project.MutationStryker", Field: "Workdir", Tag: "workdir", Artifact: "project.toml",
		Consumed: &ConsumedBy{Carrier: "mutation.ContainStrykerWorkdir"},
	},
	{
		Struct: "verify.OutOfScopeMutant", Field: "File", Tag: "file", Artifact: "tests.json",
		Consumed: &ConsumedBy{Carrier: "survivor.ContainReported"},
	},
	{
		Struct: "mutation.gremlinsFile", Field: "Filename", Tag: "file_name", Artifact: "the gremlins JSON report",
		Consumed: &ConsumedBy{Carrier: "survivor.ContainReported"},
	},
	{
		Struct: "mutation.strykerNetRoot", Field: "ProjectRoot", Tag: "projectroot", Artifact: "the Stryker.NET JSON report",
		Consumed: &ConsumedBy{Carrier: "survivor.ContainReported"},
	},
	// A detached run's plan: JSON in the dispatch record, decoded into
	// cmd.detachPlan at collect. The files that were dispatched name the reports
	// that are read, the carried ones stand beside them in the rebuilt run, and the
	// ones reused from a dead run are read back to identify their survivors, so all
	// of them go through containScope first.
	{
		Struct: "localstore.DetachedRun", Field: "Plan", Tag: "plan", Artifact: "local.toml",
		Consumed: &ConsumedBy{Carrier: "containScope"},
	},
	{
		Struct: "cmd.detachPlan", Field: "Files", Tag: "files", Artifact: "local.toml (a detached run's plan)",
		Consumed: &ConsumedBy{Carrier: "containScope"},
	},
	{
		Struct: "cmd.detachPlan", Field: "Carry", Tag: "carry", Artifact: "local.toml (a detached run's plan)",
		Consumed: &ConsumedBy{Carrier: "containScope"},
	},
	{
		Struct: "cmd.detachPlan", Field: "Reused", Tag: "reused", Artifact: "local.toml (a detached run's plan)",
		Consumed: &ConsumedBy{Carrier: "containScope"},
	},

	// ---- remote-host locations ------------------------------------------
	remotePath("localstore.DetachedRun", "RunDir", "run_dir", "local.toml", "internal/cmd/verify.go (detached status/collect)"),
	remotePath("localstore.DetachedRun", "Workdir", "workdir", "local.toml", "internal/cmd/test.go", "internal/cmd/verify.go"),
	remotePath("localstore.DetachedRun", "TreeDir", "tree_dir", "local.toml", "internal/cmd/verify.go (detached dispatch/collect)"),
	remotePath("localstore.RetainedRun", "Workdir", "workdir", "local.toml", "internal/cmd/verify.go (detached replace/cleanup)"),
	remotePath("localstore.RetainedRun", "RunDir", "run_dir", "local.toml", "internal/cmd/verify.go (detached replace/cleanup)"),
	remotePath("localstore.HostLeftover", "Workdir", "workdir", "local.toml", "internal/localstore/store.go", "internal/cmd/verify.go (detached cleanup)"),
	remotePath("localstore.HostLeftover", "RunDir", "run_dir", "local.toml", "internal/localstore/store.go", "internal/cmd/verify.go (detached cleanup)"),
	remotePath("localstore.HostLeftover", "TreeDir", "tree_dir", "local.toml", "internal/localstore/store.go", "internal/cmd/verify.go (detached cleanup)"),
	remotePath("localstore.Store", "RemoteWorkdir", "remote_workdir", "local.toml", "internal/localstore/store.go", "internal/cmd/remote_grant.go"),
	remotePath("localstore.Store", "MutationRemoteWorkdir", "mutation_remote_workdir", "local.toml", "internal/localstore/store.go", "internal/cmd/remote_grant.go"),
	remotePath("localstore.Store", "RemoteScratchBase", "remote_scratch_base", "local.toml", "internal/localstore/store.go"),
	remotePath("localstore.RemoteCandidate", "Workdir", "workdir", "local.toml", "internal/localstore/store.go", "internal/cmd/remote_grant.go"),
	remotePath("project.Mutation", "RemoteWorkdir", "remote_workdir", "project.toml", "internal/project/project.go"),

	// ---- repo-layout settings recorded, not opened -----------------------
	reportPath("project.Repo", "RootRunDir", "root_run_dir", "project.toml",
		"a repo-layout setting dross records and edits; nothing in this process opens it.",
		"internal/cmd/project.go (get/set)"),
	reportPath("project.Repo", "Workspaces", "workspaces", "project.toml",
		"workspace directories of a multi-package repo, recorded and edited; never opened.",
		"internal/cmd/project.go (get/set)"),
	reportPath("project.Techdebt", "Exclude", "exclude", "project.toml",
		"path PREFIXES a techdebt scan skips — matched against candidate paths, never opened.",
		"internal/cmd/techdebt.go (builds the exclusion set)"),

	// ---- printed or emitted for a reader ---------------------------------
	reportPath("cmd.previewReport", "OutOfTree", "out_of_tree", "`dross test --preview --json` output",
		"paths a lane preview could not place in the tree, printed and emitted — never opened.",
		"internal/cmd/lane_preview.go", "internal/cmd/lane_preview_json.go"),
	reportPath("cmd.previewReport", "Unmatched", "unmatched", "`dross test --preview --json` output",
		"paths no declared lane matched, printed and emitted — never opened.",
		"internal/cmd/lane_preview.go", "internal/cmd/lane_preview_json.go"),
	reportPath("cmd.previewLaneReport", "Dropped", "dropped", "`dross test --preview --json` output",
		"paths a lane's selector dropped, printed and emitted — never opened.",
		"internal/cmd/lane_preview.go"),
	reportPath("cmd.previewLaneReport", "Selector", "selector", "`dross test --preview --json` output",
		"the selector arguments a lane would append to its command, printed — never opened.",
		"internal/cmd/lane_preview.go"),
	reportPath("cmd.statsSummary", "Path", "path", "`dross stats --json` output",
		"where the telemetry log lives, printed for the reader — the log itself is opened elsewhere, "+
			"from its own resolved location.",
		"internal/cmd/stats.go"),
	reportPath("changes.Landmark", "Loc", "loc", "changes.json",
		"a file:line pointer recorded for ARCHITECTURE.md, copied into the doc as text.",
		"internal/changes/changes.go"),
	reportPath("verify.SkippedFile", "File", "file", "tests.json",
		"a file the mutation pass skipped, with why — rendered in the report.",
		"internal/cmd/verify.go", "internal/verify/verify.go"),
	reportPath("verify.LegSummary", "WholeFile", "whole_file", "tests.json",
		"files a leg measured whole rather than by range, summarised for the report.",
		"internal/verify/verify.go"),
	reportPath("verify.LegSummary", "Ranges", "ranges", "tests.json",
		"file:range labels a leg measured, summarised for the report.",
		"internal/verify/verify.go"),
	reportPath("verify.LegSummary", "Measured", "measured", "verify.toml",
		"file and tree labels for what a partial re-verify measured, summarised for the report.",
		"internal/verify/verify.go"),
	reportPath("verify.LegSummary", "Carried", "carried", "verify.toml",
		"file and tree labels for what a partial re-verify carried, summarised for the report.",
		"internal/verify/verify.go"),
	reportPath("verify.Tests", "NotRemeasured", "not_remeasured", "tests.json",
		"changed files a partial re-verify measured nothing for, named in one NOTE of verify.toml.",
		"internal/verify/verify.go"),
	reportPath("cmd.detachPlan", "Gone", "gone", "local.toml (a detached run's plan)",
		"files the phase had deleted before a detached run was dispatched, recorded as skips at collect — never opened.",
		"internal/cmd/verify_carry.go", "internal/cmd/verify.go"),
	reportPath("cmd.detachPlan", "NotRemeasured", "not_remeasured", "local.toml (a detached run's plan)",
		"changed files a detached run measures nothing for, copied into tests.json at collect — never opened.",
		"internal/cmd/verify_carry.go"),
	reportPath("verify.SurvivorRecord", "File", "file", "verify.toml",
		"where an undisposed out-of-scope survivor sits, recorded for milestone close-out to name as file:line — never opened.",
		"internal/verify/verify.go"),

	// ---- scan findings: where a finding points ---------------------------
	reportPath("findings.Record", "File", "file", "findings.toml",
		"the file a recorded finding points at — compared and printed, never opened.",
		"internal/cmd/findings.go", "internal/findings/reconcile.go"),
	reportPath("security.Finding", "File", "file", "security run findings.toml",
		"the file a security finding points at — compared across runs and printed.",
		"internal/security/lifecycle.go"),
	reportPath("quality.Finding", "File", "file", "quality run findings.toml",
		"the file a quality finding points at — compared across runs and printed.",
		"internal/quality/lifecycle.go"),

	// ---- gate records: the paths a scoped green vouches for ----------------
	reportPath("gatestate.Scoped", "Covered", "covered", ".dross/gate/scoped.json",
		"repo paths that reached a collected test in a scoped run, held as strings to compare "+
			"against a commit's changed paths — never opened.",
		"internal/gatestate/store.go (Scoped.check refuses a blank entry)",
		"internal/gate/commit.go (vouchedCover keeps the paths a lane still matches; commit-green compares them with the commit's)",
		"internal/cmd/test_scoped.go (scopedRecorder.finish prints how many a recorded run covered)"),

	// ---- PR triage: the locator a resolution cites ------------------------
	reportPath("prtriage.Evidence", "At", "at", "phases/<id>/pr-triage.toml",
		"a file:line locator a triage resolution cites. ParseAt contains and line-checks the "+
			"value it is given before it is recorded; from the record it is only split and checked "+
			"lexically, never opened.",
		"internal/prtriage/evidence.go (SplitAt)"),

	// ---- forge review comments: where an inline comment is anchored --------
	reportPath("ship.ghThreadRecord", "Path", "path", "the GitHub pull-request review-comments API response",
		"the repo file a reviewer anchored an inline comment to, decoded into PRComment.Path and "+
			"printed beside the comment — never opened.",
		"internal/ship/prcomments.go (decoded)"),
	reportPath("ship.forgejoComment", "Path", "path", "the Forgejo/Gitea pull-review comments API response",
		"the repo file a reviewer anchored an inline comment to, decoded into PRComment.Path and "+
			"printed beside the comment — never opened.",
		"internal/ship/prcomments_forgejo.go (decoded)"),
	reportPath("ship.bbInline", "Path", "path", "the Bitbucket Cloud pull-request comments API response",
		"the repo file a reviewer anchored an inline comment to, decoded into PRComment.Path and "+
			"printed beside the comment — never opened.",
		"internal/ship/prcomments_bitbucket.go (decoded)"),
	reportPath("ship.gitlabNoteAt", "NewPath", "new_path", "the GitLab merge-request notes API response",
		"the repo file (new side) a reviewer anchored a diff note to, decoded into PRComment.Path and "+
			"printed beside the comment — never opened.",
		"internal/ship/prcomments_gitlab.go (decoded)"),
	reportPath("ship.gitlabNoteAt", "OldPath", "old_path", "the GitLab merge-request notes API response",
		"the repo file (old side) a diff note on a removed line is anchored to, decoded into "+
			"PRComment.Path and printed beside the comment — never opened.",
		"internal/ship/prcomments_gitlab.go (decoded)"),

	// ---- paths a tool reported about its own work --------------------------
	reportPath("codex.astGrepMatch", "File", "file", "ast-grep --json output",
		"decoded from ast-grep's own report; dross does not open it.",
		"internal/codex/ast_grep.go (decoded)"),
	reportPath("mutation.astRequest", "File", "file", "the Stryker AST helper's stdin request",
		"a path handed to the node AST helper, which opens it itself; dross does not.",
		"internal/mutation/construct.go"),

	// ---- stack profiles: names matched against a listing -------------------
	reportPath("stack.Signals", "Files", "files", "stack profile TOML",
		"marker FILE NAMES looked up in the set of files the detector listed; never opened.",
		"internal/stack/detect.go"),
	reportPath("stack.Signals", "FilePatterns", "file_patterns", "stack profile TOML",
		"glob PATTERNS matched against listed file names with filepath.Match.",
		"internal/stack/profile.go"),
	reportPath("stack.PackageManager", "Lockfile", "lockfile", "stack profile TOML",
		"a lockfile NAME describing the package manager; matched, never opened.",
		"internal/stack (profile data)"),
}

// idSegment declares an id or tracker key that becomes a PATH SEGMENT: a phase
// id joined under .dross/phases/, a milestone version under milestones/. These
// are read back from hand-editable files and from the issue tracker — a label
// like dross/phase:../../x is a remote-controlled path segment — so each goes
// through a Contain-typed carrier (phase.ContainID, milestone.ContainVersion)
// inside the id-to-path helpers before anything is opened.
func idSegment(strct, field, tag, artifact, carrier string) Field {
	return Field{
		Struct: strct, Field: field, Tag: tag, Artifact: artifact,
		Consumed: &ConsumedBy{Carrier: carrier},
	}
}

var idSegmentFields = []Field{
	idSegment("board.TaskLink", "Issue", "issue", "board.json", "phase.ContainID"),
	idSegment("deferred.Entry", "Source", "source", "deferred stores (spec.toml / deferred.toml)", "phase.ContainID"),
	idSegment("deferred.Entry", "Target", "target", "deferred stores (spec.toml / deferred.toml)", "phase.ContainID"),
	idSegment("forge.gitlabIssueResponse", "Labels", "labels", "the GitLab issues API response", "phase.ContainID"),
	idSegment("forge.jiraCreated", "Key", "key", "the Jira create-issue API response", "phase.ContainID"),
	idSegment("forge.jiraIssue", "Key", "key", "the Jira search API response", "phase.ContainID"),
	idSegment("forge.youtrackIssue", "IDReadable", "idreadable", "the YouTrack issues API response", "phase.ContainID"),
	idSegment("milestone.Milestone", "Phases", "phases", "milestones/<version>.toml", "phase.ContainID"),
	idSegment("phase.Deferred", "ID", "id", "spec.toml", "phase.ContainID"),
	idSegment("phase.Deferred", "Target", "target", "spec.toml", "phase.ContainID"),
	idSegment("phase.Task", "ID", "id", "plan.toml", "phase.ContainID"),
	idSegment("reaplog.Card", "DroppedLink", "dropped_link", "reap-log.json", "phase.ContainID"),
	idSegment("reaplog.Card", "Issue", "issue", "reap-log.json", "phase.ContainID"),
	idSegment("reaplog.Card", "PriorLabels", "prior_labels", "reap-log.json", "phase.ContainID"),
	idSegment("state.State", "CurrentPhase", "current_phase", "state.json", "phase.ContainID"),
	idSegment("phase.SpecPhase", "Milestone", "milestone", "spec.toml", "milestone.ContainVersion"),
	idSegment("state.State", "CurrentMilestone", "current_milestone", "state.json", "milestone.ContainVersion"),
}

// citedProse declares a prose field whose cited file paths the fact check
// contains and stats. They differ only in struct, name, tag and artifact.
func citedProse(strct, field, tag, artifact string) Field {
	return Field{
		Struct: strct, Field: field, Tag: tag, Artifact: artifact,
		Consumed: &ConsumedBy{Carrier: "facts.ContainCitation"},
	}
}

// pathsField builds one project.Paths entry. They differ only in name and tag.
func pathsField(field, tag string) Field {
	return Field{
		Struct: "project.Paths", Field: field, Tag: tag, Artifact: "project.toml",
		NotConsumed: &NotConsumedBy{
			Why: "a repo-layout directory dross records so commands can SUGGEST where " +
				"things live. dross displays and edits it; it never opens the path.",
			Readers: []string{"internal/cmd/project.go (get/set of the value)"},
		},
	}
}
