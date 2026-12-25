package secretscan

import (
	"fmt"
	"strings"
)

// The writer registry: every non-test file under internal/ that reaches a
// file-write primitive (os.WriteFile, os.Create, os.CreateTemp, os.OpenFile
// with a write flag, pathfence.WriteFile), and where what it writes stands
// with respect to the .dross secret scan (criterion c-4 of secret-detection).
//
// Three dispositions, one per entry:
//
//   - UnderDross: the artifact lands under .dross/ and is therefore covered by
//     scanDrossArtifacts' location-based scope — tracked files plus stageable
//     untracked ones. No writer has to call the scanner; the walk reaches the
//     file by where it lives, and the enum test proves each artifact name is
//     reached in both walker modes.
//   - MachineLocal: the artifact lands under .dross/ but a seeded .gitignore
//     line keeps it out of every commit, so it can never ride `git add .dross`
//     into history. IgnoreSeed names the seed; the enum test proves the claim
//     with `git check-ignore` in a repo that seed prepared. ONLY the
//     paths ensureDrossGitignore seeds qualify: handoff.md, reap-log.json and
//     the security/quality/techdebt run dirs are ignored by this repo's own
//     hand-edited .gitignore, not by anything dross scaffolds, so in a fresh
//     repo they are stageable and the scanner reaches them — they are
//     UnderDross, and their entries say so.
//   - OutsideDross: the write does not land under .dross/ at all — the repo
//     root, ~/.claude, a temp dir, the binary — so it is not a .dross
//     artifact. Why says what it is; Paths lets the enum test check none of
//     them resolves under .dross/.
//
// Artifacts written by an agent rather than by Go code (panel notes, REVIEW.md,
// pr-body.md, the criterion notes in verify.toml, kill-switch.toml) are declared under the
// AgentAuthored sentinel: they are in the scanner's reach like any other
// UnderDross artifact, and the stale-declaration arm skips resolving them to a
// Go file.
//
// Artifact paths are .dross-relative slash paths. <id>, <v>, <run> and <name>
// are placeholders the enum test fills with a plausible value.

// AgentAuthored is the File of the entry that declares artifacts no Go writer
// produces.
const AgentAuthored = "agent"

// Dispositions. Exactly one is non-nil on a well-formed entry.
type (
	// UnderDross marks a writer whose artifacts land under .dross/ and are
	// reached by the scanner's location-based walk.
	UnderDross struct {
		Artifacts []string
	}

	// MachineLocal marks a writer whose artifact lands under .dross/ but is
	// kept out of git by a seeded ignore line.
	MachineLocal struct {
		Path string
		// Also are further paths the same writer keeps beside Path, kept out
		// of git by the same seed — one store, several records.
		Also       []string
		IgnoreSeed string
		Why        string
	}

	// OutsideDross marks a writer whose output is not a .dross artifact.
	OutsideDross struct {
		Paths []string
		Why   string
	}
)

// Writer is one declared writer file.
type Writer struct {
	File string // repo-relative Go file, or AgentAuthored

	UnderDross   *UnderDross
	MachineLocal *MachineLocal
	OutsideDross *OutsideDross
}

// Writers returns the registry. The walker judges it in both directions.
func Writers() []Writer { return append([]Writer(nil), writers...) }

// ArtifactNames returns every artifact path the registry declares, across all
// three dispositions, so a test can match persisted-file constants against it.
func ArtifactNames(in []Writer) []string {
	var out []string
	for _, w := range in {
		switch {
		case w.UnderDross != nil:
			out = append(out, w.UnderDross.Artifacts...)
		case w.MachineLocal != nil:
			out = append(out, w.MachineLocal.Path)
			out = append(out, w.MachineLocal.Also...)
		case w.OutsideDross != nil:
			out = append(out, w.OutsideDross.Paths...)
		}
	}
	return out
}

// ValidateWriters reports every way in which a registry is malformed. It takes
// the slice so a test can feed it synthetic bad entries.
func ValidateWriters(in []Writer) []error {
	var errs []error
	seen := map[string]bool{}
	for _, w := range in {
		name := w.File
		if strings.TrimSpace(name) == "" {
			errs = append(errs, fmt.Errorf("entry with empty File"))
		}
		set := 0
		for _, on := range []bool{w.UnderDross != nil, w.MachineLocal != nil, w.OutsideDross != nil} {
			if on {
				set++
			}
		}
		switch {
		case set == 0:
			errs = append(errs, fmt.Errorf("entry %q: no disposition — every writer lands under .dross, is machine-local under .dross, or is outside .dross", name))
		case set > 1:
			errs = append(errs, fmt.Errorf("entry %q: %d dispositions set, want exactly one", name, set))
		case w.UnderDross != nil:
			if len(w.UnderDross.Artifacts) == 0 {
				errs = append(errs, fmt.Errorf("entry %q: under-dross with no Artifacts — then nothing proves the scanner reaches what it writes", name))
			}
			for _, a := range w.UnderDross.Artifacts {
				if strings.HasPrefix(a, ".dross/") || strings.HasPrefix(a, "/") {
					errs = append(errs, fmt.Errorf("entry %q: artifact %q must be .dross-relative", name, a))
				}
			}
		case w.MachineLocal != nil:
			if strings.TrimSpace(w.MachineLocal.Path) == "" {
				errs = append(errs, fmt.Errorf("entry %q: machine-local with no Path", name))
			}
			for _, a := range w.MachineLocal.Also {
				if strings.TrimSpace(a) == "" {
					errs = append(errs, fmt.Errorf("entry %q: machine-local with a blank Also path", name))
				}
			}
			if strings.TrimSpace(w.MachineLocal.IgnoreSeed) == "" {
				errs = append(errs, fmt.Errorf("entry %q: machine-local with no IgnoreSeed — the claim is only as good as the seed that keeps it out of git", name))
			}
			if strings.TrimSpace(w.MachineLocal.Why) == "" {
				errs = append(errs, fmt.Errorf("entry %q: machine-local with no Why", name))
			}
		case w.OutsideDross != nil:
			if strings.TrimSpace(w.OutsideDross.Why) == "" {
				errs = append(errs, fmt.Errorf("entry %q: outside-dross with no Why — an unfalsifiable claim", name))
			}
		}
		if name == AgentAuthored && w.UnderDross == nil {
			errs = append(errs, fmt.Errorf("entry %q: agent-authored artifacts are under .dross by definition", name))
		}
		if seen[name] {
			errs = append(errs, fmt.Errorf("entry %q: declared twice", name))
		}
		seen[name] = true
	}
	return errs
}

// ignoreSeed is the seed dross scaffolds at init and onboard:
// drossIgnoreEntries, written by ensureDrossGitignore.
const ignoreSeed = "cmd.ensureDrossGitignore (drossIgnoreEntries)"

// GateIgnoreSeed is the self-ignoring .dross/gate/.gitignore the gate record
// store writes beside its first record, so the directory needs no root line.
const GateIgnoreSeed = "gatestate.ensureDir (.dross/gate/.gitignore)"

// DebugIgnoreSeed is the self-ignoring .dross/debug/.gitignore that
// debugsession.Create writes — and proves with git check-ignore — before the
// first session.
const DebugIgnoreSeed = "debugsession.Create (.dross/debug/.gitignore)"

// RunlogIgnoreSeed is the self-ignoring .dross/logs/.gitignore that a run log
// writes before its own file on the first Write.
const RunlogIgnoreSeed = "runlog.Log.Write (.dross/logs/.gitignore)"

// TimingIgnoreSeed is the info/exclude line the mutation-timing store adds —
// and proves with git check-ignore — before its first write, when the repo's
// own ignores do not already cover it.
const TimingIgnoreSeed = "mutationtiming.ensureIgnored (info/exclude)"

// userSettings is the Claude user-level settings file several writers merge
// into.
const userSettings = "~/.claude/settings.json"

var writers = []Writer{
	// ---- UnderDross: reached by the location-based scan ------------------
	{File: "internal/board/board.go", UnderDross: &UnderDross{Artifacts: []string{"board.json"}}},
	{File: "internal/changes/changes.go", UnderDross: &UnderDross{Artifacts: []string{"phases/<id>/changes.json"}}},
	{File: "internal/milestone/milestone.go", UnderDross: &UnderDross{Artifacts: []string{"milestones/<v>.toml"}}},
	// deferred.toml is Spec-shaped and saved through Spec.Save.
	{File: "internal/phase/phase.go", UnderDross: &UnderDross{Artifacts: []string{"phases/<id>/spec.toml", "deferred.toml"}}},
	// project.go holds the lossless TOML door's one write verb (writeAtomic),
	// so every store saved through project.SaveTOML is written from here.
	{File: "internal/project/project.go", UnderDross: &UnderDross{Artifacts: []string{"project.toml", "survivors.toml", "phases/<id>/plan.toml", "phases/<id>/pr-triage.toml"}}},
	{File: "internal/profile/profile.go", UnderDross: &UnderDross{Artifacts: []string{"profile.toml"}}},
	{File: "internal/rules/rules.go", UnderDross: &UnderDross{Artifacts: []string{"rules.toml"}}},
	{File: "internal/verify/verify.go", UnderDross: &UnderDross{Artifacts: []string{"phases/<id>/tests.json", "phases/<id>/verify.toml"}}},
	{File: "internal/watch/watch.go", UnderDross: &UnderDross{Artifacts: []string{"watch.state.json"}}},
	// pr resolve puts plan.toml or spec.toml back byte for byte when the
	// triage record save after its task or deferred write fails.
	{File: "internal/cmd/pr_resolve.go", UnderDross: &UnderDross{Artifacts: []string{"phases/<id>/plan.toml", "phases/<id>/spec.toml"}}},
	// The red-proof repoint rewrites the doc changes.json pins, which is any
	// repo-contained path; its plausible home is the phase dir.
	{File: "internal/cmd/redproof_repoint.go", UnderDross: &UnderDross{Artifacts: []string{"phases/<id>/proof.md"}}},
	// Ignored by this repo's own .gitignore, NOT by a dross seed: stageable in
	// any other repo, so in scope.
	{File: "internal/cmd/pause.go", UnderDross: &UnderDross{Artifacts: []string{"handoff.md"}}},
	{File: "internal/reaplog/reaplog.go", UnderDross: &UnderDross{Artifacts: []string{"reap-log.json"}}},
	{File: "internal/cmd/security.go", UnderDross: &UnderDross{Artifacts: []string{"security/<run>/report.md"}}},
	{File: "internal/security/findings.go", UnderDross: &UnderDross{Artifacts: []string{"security/<run>/findings.toml"}}},
	{File: "internal/security/gitleaks.go", UnderDross: &UnderDross{Artifacts: []string{"security/<run>/gitleaks.toml"}}},
	{File: "internal/cmd/quality.go", UnderDross: &UnderDross{Artifacts: []string{"quality/<run>/report.md"}}},
	{File: "internal/quality/findings.go", UnderDross: &UnderDross{Artifacts: []string{"quality/<run>/findings.toml"}}},
	{File: "internal/techdebt/run.go", UnderDross: &UnderDross{Artifacts: []string{"techdebt/<run>/report.md"}}},
	{File: "internal/findings/state.go", UnderDross: &UnderDross{Artifacts: []string{"security/state.toml", "quality/state.toml", "techdebt/state.toml"}}},
	{File: AgentAuthored, UnderDross: &UnderDross{Artifacts: []string{
		"phases/<id>/panel/<name>.md", "phases/<id>/REVIEW.md", "phases/<id>/pr-body.md", "phases/<id>/notes.md",
		// The writer trial's record: mined and written by the agent,
		// only read by dross (internal/killswitch).
		"phases/<id>/kill-switch.toml",
	}}},

	// ---- MachineLocal: under .dross, kept out of git by the dross seed -----
	{File: "internal/state/state.go", MachineLocal: &MachineLocal{
		Path: "state.json", IgnoreSeed: ignoreSeed,
		Why: "machine-local position and history; tracking it let a checkout replay a stale copy (locked state_tracking)",
	}},
	{File: "internal/localstore/store.go", MachineLocal: &MachineLocal{
		Path: "local.toml", IgnoreSeed: ignoreSeed,
		Why: "host allowlist additions, quick_base, and the detached runs and leftover host directories of this machine; a committed copy would let a repo authorize its own API host",
	}},
	{File: "internal/gatestate/store.go", MachineLocal: &MachineLocal{
		Path: "gate/green.json", Also: []string{"gate/scoped.json", "gate/execute.json", "gate/approval.json", "gate/review.json", "gate/quick.json", "gate/review-context.md", "gate/reply.json", "gate/writer.json", "gate/show/<name>"}, IgnoreSeed: GateIgnoreSeed,
		Why: "tool-gate records (green tree, scoped green, execute mode, task approval, solo review ledger, quick mode, reply approval, solo writer record, the show-once records of rule/interaction show) and the review context the reviewer reads; a committed copy would let a clone arrive pre-approved or pre-reviewed",
	}},
	{File: "internal/gatestate/verifymark.go", MachineLocal: &MachineLocal{
		Path: "gate/verify/<id>", Also: []string{"gate/verify/.probe"}, IgnoreSeed: GateIgnoreSeed,
		Why: "the foreground-verify marker a running `dross verify` holds a lock on, and the empty lock file that makes marker probes take turns; liveness is the lock, so a committed copy would mean nothing on a clone and only clutter history",
	}},
	// The temp file is internal/localstore's: a new local.toml is written here
	// and renamed into place, so one killed half-way is ignored with the rest.
	{File: "internal/gatestate/storelock.go", MachineLocal: &MachineLocal{
		Path: "gate/local.lock", Also: []string{"gate/notify.lock", "gate/dispatch/<id>", "gate/.local.toml.<name>.tmp"}, IgnoreSeed: GateIgnoreSeed,
		Why: "the empty files a writer of local.toml, a sender of notifications and a running detached dispatch hold locks on, and local.toml's temp file; the locks mean nothing on a clone, and the temp file holds what local.toml does",
	}},
	{File: "internal/mutationtiming/store.go", MachineLocal: &MachineLocal{
		Path: "mutation-timing.json", IgnoreSeed: TimingIgnoreSeed,
		Why: "per-host mutation throughput samples (run ids, timings, counts); machine-local because a rate measured on one host is wrong for every other (locked throughput_store)",
	}},
	{File: "internal/debugsession/store.go", MachineLocal: &MachineLocal{
		Path: "debug/<name>.md", Also: []string{"debug/.gitignore"}, IgnoreSeed: DebugIgnoreSeed,
		Why: "/dross-debug sessions quote captured output, which must never reach a published artifact (locked session_tracking)",
	}},
	// The dir also writes its own `*` .gitignore, for repos onboarded before
	// the dross seed covered it; the claim here rests on the seed alone.
	{File: "internal/memadvise/turncache.go", MachineLocal: &MachineLocal{
		Path: "memory/turns.json", Also: []string{"memory/.gitignore"}, IgnoreSeed: ignoreSeed,
		Why: "the memory advisor's turn cache: per-transcript sizes and day counts read from this machine's ~/.claude (locked turn_counts)",
	}},
	{File: "internal/memadvise/snapshot.go", MachineLocal: &MachineLocal{
		Path: "memory/snapshots/<name>/<name>", IgnoreSeed: ignoreSeed,
		Why: "the copy of this machine's Claude memory dir `dross memory apply` takes before it changes anything; personal memories must never reach a commit (c-9)",
	}},
	{File: "internal/runlog/runlog.go", MachineLocal: &MachineLocal{
		Path: "logs/<name>.log", Also: []string{"logs/.gitignore"}, IgnoreSeed: RunlogIgnoreSeed,
		Why: "full output of `dross test` runs and mutation legs; an unignored log would count as a tree change and stale verify and the green record (locked log_location)",
	}},

	// ---- OutsideDross: not a .dross artifact ------------------------------
	{File: "internal/cmd/architecture.go", OutsideDross: &OutsideDross{Paths: []string{"ARCHITECTURE.md"}, Why: "repo-root doc ship merges landmarks into"}},
	{File: "internal/cmd/init.go", OutsideDross: &OutsideDross{Paths: []string{"ARCHITECTURE.md"}, Why: "seeds the repo-root ARCHITECTURE.md skeleton"}},
	{File: "internal/cmd/gitattributes.go", OutsideDross: &OutsideDross{Paths: []string{".gitattributes"}, Why: "repo-root git config line"}},
	{File: "internal/cmd/gitignore.go", OutsideDross: &OutsideDross{Paths: []string{".gitignore"}, Why: "repo-root ignore seed"}},
	{File: "internal/pkgjson/version.go", OutsideDross: &OutsideDross{Paths: []string{"package.json"}, Why: "tracked package.json version kept in step with project.toml"}},
	{File: "internal/hooks/settings.go", OutsideDross: &OutsideDross{Paths: []string{userSettings}, Why: "env var block in the user-level Claude settings"}},
	{File: "internal/cmd/hooks.go", OutsideDross: &OutsideDross{Paths: []string{userSettings}, Why: "hook wiring in the user-level Claude settings"}},
	{File: "internal/cmd/statusline.go", OutsideDross: &OutsideDross{Paths: []string{userSettings}, Why: "statusline block in the user-level Claude settings"}},
	{File: "internal/cmd/install.go", OutsideDross: &OutsideDross{Paths: []string{"~/.claude/skills/<name>/SKILL.md", "~/.claude/dross/prompts/<name>.md"}, Why: "embedded skills and prompts re-linked into ~/.claude"}},
	{File: "internal/cmd/reviewer_agent.go", OutsideDross: &OutsideDross{Paths: []string{"~/.claude/agents/dross-<name>.md"}, Why: "embedded agent definitions (the solo task reviewer) installed where Claude Code reads user agents — $CLAUDE_CONFIG_DIR/agents when set"}},
	{File: "internal/defaults/defaults.go", OutsideDross: &OutsideDross{Paths: []string{"~/.claude/dross/defaults.toml"}, Why: "user-level defaults under ~/.claude/dross"}},
	{File: "internal/notify/config.go", OutsideDross: &OutsideDross{Paths: []string{"~/.claude/dross/notify.toml"}, Why: "user-level notification channels and the ntfy token, mode 0600; outside every repo, so a repo can never choose where notifications go"}},
	{File: "internal/notify/launchd.go", OutsideDross: &OutsideDross{Paths: []string{"~/Library/LaunchAgents/com.github.rivil.dross.notify.<id>.plist"}, Why: "the watcher's launchd job for one repo: paths, PATH and SSH_AUTH_SOCK, never a channel or the token"}},
	{File: "internal/telemetry/telemetry.go", OutsideDross: &OutsideDross{Paths: []string{"~/.claude/dross/telemetry.jsonl"}, Why: "append-only user-level telemetry log; never under a repo"}},
	{File: "internal/update/update.go", OutsideDross: &OutsideDross{Paths: []string{"<bin>/dross"}, Why: "the verified release binary, swapped in beside the running one"}},
	{File: "internal/remote/remote.go", OutsideDross: &OutsideDross{Paths: []string{"<tmp>/dross-rsync-exclude-*"}, Why: "an rsync exclude list in the OS temp dir, removed after the transfer"}},
	{File: "internal/remote/gitsync.go", OutsideDross: &OutsideDross{Paths: []string{"<tmp>/dross-gitsync-*/meta/*"}, Why: "a linked worktree's .git staged in the OS temp dir for a push to the granted host, removed after the transfer"}},
	{File: "internal/remotetest/fakehost.go", OutsideDross: &OutsideDross{Paths: []string{"<tmp>/dross-fakehost-*/bin/*"}, Why: "the ssh and rsync shims of the tests' fake host, in the OS temp dir for the length of one test"}},
	{File: "internal/gate/override.go", OutsideDross: &OutsideDross{Paths: []string{"~/.claude/dross/gate-overrides.json"}, Why: "the gates a human lifted with `dross gate off`, user-level and outside every repo so no repo can ship a lifted gate"}},
	{File: "internal/treefp/treefp.go", OutsideDross: &OutsideDross{Paths: []string{"<tmp>/dross-treefp-*/index"}, Why: "a scratch byte copy of the git index in the OS temp dir, staged into for a tree fingerprint and removed after the call"}},
	{File: "internal/compilefence/compilefence.go", OutsideDross: &OutsideDross{Paths: []string{"<tmp>/module/*.go"}, Why: "a throwaway build module in t.TempDir for must-not-compile fixtures"}},
	{File: "internal/memadvise/apply.go", OutsideDross: &OutsideDross{Paths: []string{"~/.claude/projects/<slug>/memory/MEMORY.md", "~/.claude/projects/<slug>/memory/<name>.md"}, Why: "`dross memory apply --yes` rewrites one MEMORY.md line and removes at most one memory file in the user's Claude memory dir — $CLAUDE_CONFIG_DIR when set"}},
	{File: "internal/pincheck/bump.go", OutsideDross: &OutsideDross{Paths: []string{"go.mod", ".node-version", ".github/actions/<name>/action.yml"}, Why: "rewrites a stale pin's version in place in the repo's own pin files"}},
	{File: "internal/cmd/root.go", OutsideDross: &OutsideDross{Why: "MustWriteFile is a generic parent-creating helper with no callers outside tests; it names no artifact of its own"}},
	{File: "internal/pathfence/pathfence.go", OutsideDross: &OutsideDross{Why: "the contained-write primitive itself: it writes whatever contained path a caller hands it, and the caller's own entry names the artifact"}},
}
