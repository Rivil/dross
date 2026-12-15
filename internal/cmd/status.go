package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/debugsession"
	"github.com/Rivil/dross/internal/findings"
	"github.com/Rivil/dross/internal/gitrun"
	"github.com/Rivil/dross/internal/memadvise"
	"github.com/Rivil/dross/internal/milestone"
	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/verify"
)

// Status registers `dross status` — the situational-awareness command.
func Status() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Where am I — project, milestone, phase, last activity, next task",
		RunE: func(_ *cobra.Command, _ []string) error {
			root, err := FindRoot()
			if err != nil {
				// Hook target (c-2): status runs in whatever directory the
				// session opens in, so "not a dross repo" — absent or
				// incomplete alike — is a silent exit 0, not an error. The
				// branch lives here and not in a shared loader: `state show`
				// and friends must stay loud on the same input.
				if errors.Is(err, ErrNoRoot) {
					return nil
				}
				return err
			}

			proj, err := project.Load(filepath.Join(root, project.File))
			if err != nil {
				return err
			}
			st, err := state.Load(filepath.Join(root, state.File))
			if err != nil {
				return err
			}
			// One judgment of the current phase's verdict for the whole run:
			// the stale:, verified: and actions: lines and the footer all read
			// it, so they cannot disagree about a tree that moved between two
			// measurements, and the tree is measured once.
			j := judgeVerdict(root, proj, st)

			// Header — project + version
			name := proj.Project.Name
			if name == "" {
				name = "(unnamed)"
			}
			Printf("project:   %s  v%s\n", name, st.Version)

			mainBranch := proj.Repo.GitMainBranch
			if mainBranch == "" {
				mainBranch = "main"
			}

			// The milestone block, then what git confirms is wrong with it: a
			// recorded base gone from origin, a roadmap diverged from another
			// branch's copy (c-4, c-5). A check git cannot answer prints
			// nothing (c-10).
			if st.CurrentMilestone != "" {
				renderMilestone(root, st.CurrentMilestone)
				for _, w := range milestoneWarnings(root, filepath.Dir(root), mainBranch, st.CurrentMilestone) {
					Printf("warning:   %s\n", w)
				}
			}

			// Phase block
			// With no current phase, the milestone's roadmap says what comes
			// next — the same step the footer names, so the two lines cannot
			// point different ways.
			switch {
			case st.CurrentPhase != "":
				renderPhase(root, st)
			case st.CurrentMilestone != "":
				Printf("phase:     (none — try %s)\n", milestoneNext(root, filepath.Dir(root), st.CurrentMilestone).cmd)
			default:
				Print("phase:     (none — try `/dross-spec --new \"<title>\"`)")
			}

			// Standing branch-topology line, printed on every run — not gated
			// on an active phase. The doubt it answers ("is this milestone
			// branch correct-by-design, or stuck?") is felt later in a session
			// than the moment it was created, so the answer has to be available
			// whenever it is asked. Same renderer, same condition, as the
			// statement `dross phase complete` prints.
			if top, err := branchTopology(filepath.Dir(root), root, ""); err == nil {
				Printf("branch:    %s\n", renderTopologyLine(top))
			}

			// Shipped-but-unmerged window. Ship leaves current_phase set and
			// marks it `shipped`; only a confirmed merge clears it. That window
			// is now reachable and long-lived by design, so status names the
			// open PR and the base it waits on rather than warning about it.
			// Read-only; status never mutates.
			if sh, ok := shippedUnmergedPhase(root, st, mainBranch); ok {
				if sh.recordPending {
					// PR open, record not on origin: the shipped_timing
					// window. Not shipped — ship is the retry.
					Printf("pending:   phase/%s — PR #%d is open but its record has not reached origin; re-run `dross ship %s`\n", sh.phaseID, sh.pr, sh.phaseID)
				} else {
					Printf("shipped:   phase/%s — PR #%d not merged on origin/%s yet\n", sh.phaseID, sh.pr, sh.base)
					Printf("           merge it, then `dross phase complete %s` writes the completion record\n", sh.phaseID)
				}
			}

			// A pass that has not shipped yet: verified, not shipped (c-2).
			if line := verifiedLine(st.CurrentPhase, j); line != "" {
				Print(line)
			}

			// A pass that no longer covers the work tree: ship will refuse it,
			// so say so where the user is looking rather than at the push.
			if j.stale {
				Print(staleLine(j.fresh))
			}

			// Last activity
			if !st.LastActivity.IsZero() {
				when := st.LastActivity.Format("2006-01-02 15:04 UTC")
				if st.LastAction != "" {
					Printf("activity:  %s — %s\n", when, st.LastAction)
				} else {
					Printf("activity:  %s\n", when)
				}
			}

			// Pending verify verdicts across all phases. Passive nudge for
			// the forget-to-finalize hole — `dross verify` writes verify.toml
			// with verdict="" or "pending", and the user is supposed to
			// resolve it and run `dross verify finalize` later. Easy to
			// forget. Surface them here so every status check reminds.
			if pending := pendingVerdicts(root); len(pending) > 0 {
				Printf("pending:   %d unfinalized verdict(s): %s\n", len(pending), strings.Join(pending, ", "))
				Printf("           run `dross verify finalize <phase>` once verify.toml's verdict is filled in\n")
			}

			// Open handoff. /dross-pause leaves a living note at
			// .dross/handoff.md; surface it so you don't forget you paused.
			if hand := openHandoff(root); hand != "" {
				Printf("handoff:   %s\n", hand)
			}

			// Open debug sessions. A /dross-debug investigation left mid-probe
			// is as easy to forget as a pause; name every open one on one line.
			if line := debugNudge(openDebugSessions(root)); line != "" {
				Printf("debug:     %s\n", line)
			}

			// Memory-prune advice for the repo's Claude memory dir: the top
			// three suggestions by $/month and a pointer to the rest. It rides
			// on this output rather than a call of its own, so /dross-status
			// gains no round-trip (c-6). Nothing to say prints nothing.
			if block := statusMemory(filepath.Dir(root), time.Now()); block != "" {
				Print("memory:")
				Printf("%s", block)
			}

			// Non-spine action areas — surfaced only when the spine is idle
			// (between phases, or the current phase is done with nothing left
			// to do), so live work isn't cluttered (c-1, c-3).
			if spineIdle(root, proj, st, j) {
				ranked := rankAreas(loadAreaSignals(root, actionCatalog))
				if lines := renderActionAreas(ranked, time.Now().UTC()); len(lines) > 0 {
					Printf("actions:   %s\n", lines[0])
					for _, l := range lines[1:] {
						Printf("           %s\n", l)
					}
				}
			}

			// Fresh-session re-entry footer — the LAST line of status, byte-equal
			// to the line inside `dross reentry`'s hook envelope so re-orienting
			// after /clear reads the same text whichever surface the user (or
			// SessionStart hook) hits.
			Print("")
			Print(reentryLine(root, proj, st, j))
			return nil
		},
	}
}

// renderMilestone prints the milestone line, augmented with phase-level
// progress — how many of the milestone's phases are done out of the total it
// lists. This is the milestone view (N/M phases), distinct from the phase block
// below it (which shows the current phase's task count). Falls back to the bare
// name when the milestone toml is missing or lists no phases (e.g. a
// freshly-set current_milestone with no scoped toml yet).
//
// Doneness comes from phase.Done (internal/phase/done.go), the same reader `dross
// milestone progress` and `dross phase list` use — never from verify.toml's
// verdict. Counting verdicts here is what made the status bar disagree with
// milestone progress across all of v1.4: eleven phases carrying completion
// records and no verify.toml read 0/11 on this line while progress read 11/11.
func renderMilestone(root, version string) {
	m, err := milestone.Load(milestone.FilePath(root, version))
	if err != nil || len(m.Phases) == 0 {
		Printf("milestone: %s\n", version)
		return
	}
	done := 0
	for _, id := range m.Phases {
		if phase.Done(root, id) {
			done++
		}
	}
	total := len(m.Phases)
	if title := strings.TrimSpace(m.Milestone.Title); title != "" {
		Printf("milestone: %s — %s\n", version, title)
	} else {
		Printf("milestone: %s\n", version)
	}
	Printf("           %s %d/%d phases\n", progressBar(done, total, 20), done, total)
}

// renderPhase prints the phase line plus task progress if a plan exists.
func renderPhase(root string, st *state.State) {
	pos := phasePosition(root, st)
	planPath := filepath.Join(phase.Dir(root, st.CurrentPhase), "plan.toml")
	plan, err := phase.LoadPlan(planPath)
	if err != nil {
		// plan.toml missing — phase exists but isn't planned yet
		statusStr := st.CurrentPhaseStatus
		if statusStr == "" {
			statusStr = "spec / planning"
		}
		Printf("phase:     %s (%s)%s\n", st.CurrentPhase, statusStr, pos)
		return
	}
	pending, inProgress, done, failed := plan.Summary()
	total := pending + inProgress + done + failed
	statusStr := st.CurrentPhaseStatus
	if statusStr == "" {
		statusStr = "in plan"
	}
	bar := progressBar(done, total, 20)
	Printf("phase:     %s (%s)%s\n", st.CurrentPhase, statusStr, pos)
	Printf("           %s %d/%d done", bar, done, total)
	if inProgress > 0 {
		Printf(", %d in progress", inProgress)
	}
	if failed > 0 {
		Printf(", %d failed", failed)
	}
	if pending > 0 {
		Printf(", %d pending", pending)
	}
	Print("")
	if next := plan.NextRunnable(); next != nil {
		Printf("           next runnable: %s — %s\n", next.ID, next.Title)
	}
}

// phasePosition returns a " · N of M" suffix locating the current phase within
// its milestone's ordered phases array (N from phase.DisplayNumber, M the array
// length). Empty when there's no current milestone, no scoped array, or the
// phase isn't in it — the number is derived from array position, so it stays
// correct after a reorder.
func phasePosition(root string, st *state.State) string {
	if st.CurrentMilestone == "" {
		return ""
	}
	m, err := milestone.Load(milestone.FilePath(root, st.CurrentMilestone))
	if err != nil || len(m.Phases) == 0 {
		return ""
	}
	n := phase.DisplayNumber(m.Phases, st.CurrentPhase)
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" · %d of %d", n, len(m.Phases))
}

// suggestNext returns a one-line hint for "what to do now" based on state and
// the run's one judgment of the current phase's verdict.
func suggestNext(root string, proj *project.Project, st *state.State, j verdictJudgment) string {
	if proj.Project.Name == "" || proj.Runtime.Mode == "" {
		return "/dross-init or /dross-onboard — project.toml is incomplete"
	}
	if st.CurrentMilestone == "" {
		return "/dross-milestone v0.1 — scope the first milestone before clarifying phases"
	}
	mainBranch := proj.Repo.GitMainBranch
	if mainBranch == "" {
		mainBranch = "main"
	}
	// A merged-but-uncompleted phase outranks the current phase's own next
	// step, whichever phase is current: it is finished work whose branch is
	// still lying around. waitingPhases counts only a PR that has merged, so
	// the line is always real work — a scaffolded, in-progress or open-PR
	// branch is never in it. Each phase is named: one gets the direct command,
	// because a batch verb for one item is worse guidance, and more than one
	// get ONE batch verb rather than a chore list. Either way the ids are
	// exactly `dross phase reconcile`'s candidates from this tree.
	waiting := waitingPhases(root, filepath.Dir(root), mainBranch)
	switch len(waiting) {
	case 0:
	case 1:
		return "`dross phase complete " + waiting[0] + "` — the PR is merged; this writes the completion record"
	default:
		return fmt.Sprintf("%d phase branches are waiting on a completion (%s) — `dross phase reconcile`",
			len(waiting), strings.Join(waiting, ", "))
	}
	// No current phase: the milestone's roadmap names the next one, or the
	// close-out once every phase is done (c-1, c-8).
	if st.CurrentPhase == "" {
		return milestoneNext(root, filepath.Dir(root), st.CurrentMilestone).String()
	}
	dir := phase.Dir(root, st.CurrentPhase)
	hasSpec := fileExists(filepath.Join(dir, "spec.toml"))
	hasPlan := fileExists(filepath.Join(dir, "plan.toml"))
	hasVerify := fileExists(filepath.Join(dir, "verify.toml"))

	if !hasSpec {
		return "/dross-spec — clarify the current phase"
	}
	if !hasPlan {
		return "/dross-plan — break the spec into tasks"
	}
	plan, err := phase.LoadPlan(filepath.Join(dir, "plan.toml"))
	if err == nil {
		_, _, _, failed := plan.Summary()
		if plan.NextRunnable() != nil {
			return "/dross-execute — run the next task"
		}
		if failed > 0 {
			return fmt.Sprintf("review %d failed task(s) — `dross task show %s <id>`", failed, st.CurrentPhase)
		}
	}
	if !hasVerify {
		return "/dross-verify — check criterion coverage and test efficacy"
	}
	// What the PR is doing outranks the verdict switch below. That switch sees
	// a pass verdict and returns `/dross-ship`, so a phase whose PR has already
	// opened or landed never reaches any later branch — the reason this consult
	// sits HERE and not at the end.
	//
	// The merge state is keyed on the phase id rather than HEAD, so it answers
	// the same from main as from the phase branch. The SessionStart hook this
	// line feeds usually runs from main.
	//
	// Skipped once the phase's own record says complete: there is then nothing
	// left to write, and the phase's ordinary next step applies.
	if !j.complete {
		// A merged current phase waiting on its completion was named above, by
		// the lookup reconcile uses. One still merged here has its completion
		// recorded on another ref, or a copy of its record that cannot be read:
		// naming `dross phase complete` for it would name an id reconcile does
		// not, and re-verifying, merging or shipping work that has landed would
		// change nothing. So the line says what is known and names no verb.
		if j.merge == mergeMerged {
			return "the PR for " + st.CurrentPhase + " has merged and its completion record is on another branch or unreadable — nothing is left to verify or ship here"
		}
		// A pass that predates changes to the tree it would ship outranks every
		// step that leans on it — re-pushing a record, merging the open PR,
		// shipping. The reason is the stale: line's own words, so the two
		// cannot disagree about why.
		if j.stale {
			return "/dross-verify " + st.CurrentPhase + " — " + staleReason(j.fresh) + "; ship refuses it until it is re-measured"
		}
		// A PR whose record never reached origin sits between merged and
		// open on purpose: a merged PR is done whatever its record says (a
		// legacy record with no status is exactly this shape), but an open
		// one whose record is still local needs the record pushed before
		// anyone is told to merge it. Ship is the retry.
		if j.recordPending {
			return "`dross ship " + st.CurrentPhase + "` — push the PR record for #" + strconv.Itoa(j.recordPR)
		}
		if j.merge == mergeOpen {
			return "merge the open PR, then `dross phase complete " + st.CurrentPhase + "` — it writes the completion record"
		}
		// mergeNoPR and mergeUnknown fall through: nothing was observed that
		// outranks the phase's own next step.
	}
	// A shipped phase is waiting on a merge, not on another ship. Ship leaves
	// current_phase set now, so this state is reachable on every phase between
	// the push and the merge — and it is the answer whenever the oracle could
	// not see the merge for itself (no local branch, no origin ref, a base run
	// far past the fork). The tracked record's shipped marker counts as much
	// as state.json's: a fresh clone has only the record, and sending it to
	// /dross-ship would open a second PR.
	if st.CurrentPhaseStatus == "shipped" || (j.shipped && !j.complete) {
		return "merge the open PR, then `dross phase complete " + st.CurrentPhase + "` — it writes the completion record"
	}

	verdict := j.verdict
	// An unfinalized verdict is its own step, and this arm sits OUTSIDE any
	// `verdict != ""` guard on purpose: an empty verdict is the commonest shape
	// of the forget-to-finalize hole, and a guard would drop it straight past
	// here. The predicate is pendingVerdicts' own, so the `pending:` line four
	// lines up and this line cannot disagree about which phases are unfinalized.
	//
	// It names `dross verify finalize`, the verb that line already names — NOT
	// /dross-verify, which re-runs mutation over a verify.toml that is already
	// written.
	if verdict == "" || verdict == "pending" {
		return "`dross verify finalize " + st.CurrentPhase + "` — verify.toml carries no verdict yet"
	}
	if verdict == "fail" || verdict == "partial" {
		return "verify is " + verdict + " — /dross-execute " + st.CurrentPhase + " to amend, findings in " + filepath.Join(".dross/phases", st.CurrentPhase, "verify.toml")
	}
	// Everything left is a finalized non-failing verdict on a phase with no
	// merge to point at. Shipping is the step that writes the record whose
	// absence got us here.
	//
	// This deliberately has no `phase looks complete` fall-through. That branch
	// asserted a doneness no record carried: a verify verdict is not a
	// completion, and a phase can pass verification and never open a PR. Naming
	// the verb that would MAKE the record exist is the only honest answer, and
	// it keeps this line and the doneness readers on one truth source.
	return "/dross-ship — open the PR and complete the phase"
}

// spineIdle reports whether the spec→ship spine has no actionable step left —
// the moment to surface non-spine action areas (c-1/c-3). It derives the answer
// from the same real signals suggestNext uses (NextRunnable, failed tasks, the
// run's verdict judgment), NOT from the free-text CurrentPhaseStatus field
// alone, which isn't reliably set to a terminal value.
func spineIdle(root string, proj *project.Project, st *state.State, j verdictJudgment) bool {
	// Project/milestone setup still pending → the spine has a setup step.
	if proj.Project.Name == "" || proj.Runtime.Mode == "" {
		return false
	}
	if st.CurrentMilestone == "" {
		return false
	}
	// Between phases — the canonical idle moment.
	if st.CurrentPhase == "" {
		return true
	}
	dir := phase.Dir(root, st.CurrentPhase)
	if !fileExists(filepath.Join(dir, "spec.toml")) || !fileExists(filepath.Join(dir, "plan.toml")) {
		return false // spec/plan step still pending
	}
	if plan, err := phase.LoadPlan(filepath.Join(dir, "plan.toml")); err == nil {
		_, _, _, failed := plan.Summary()
		if plan.NextRunnable() != nil || failed > 0 {
			return false // execute / fix-failed step still pending
		}
	}
	// No runnable task and nothing failed, but verify is still a spine step
	// until it passes, and ship until it has shipped (c-2). A missing
	// verify.toml means verify hasn't run; any non-"pass" verdict
	// (empty/pending/partial/fail) leaves work to do; a pass that no longer
	// covers the tree leaves a re-verify; an unshipped pass leaves the ship.
	// (Between-phases idle is handled above by the empty current_phase.)
	if !fileExists(filepath.Join(dir, "verify.toml")) {
		return false // verify step still pending
	}
	return j.verdict == "pass" && j.shipped && !j.stale
}

// verdictJudgment is one run's reading of the current phase's verify verdict
// and of where its PR stands. status, reentry and the pause snapshot each take
// it once, up front, and hand the same value to every line that leans on it —
// stale:, verified:, the actions block and next: — so no two of them can judge
// a tree that moved between two measurements.
type verdictJudgment struct {
	// verdict is verify.toml's verdict field; "" when there is none.
	verdict string
	// complete: the phase's record in the work tree says complete.
	complete bool
	// merge is phaseMergeState's answer; "" when complete or no phase.
	merge string
	// recordPR and recordPending are recordPushPending's answer.
	recordPR      int
	recordPending bool
	// shipped: the phase's PR is open with its record pushed (either marker
	// reads shipped), it has merged, or the phase is complete.
	shipped bool
	// fresh is the verdict's freshness, and stale whether it no longer covers
	// the tree. Judged only for a pass on phase/<id> whose PR has not merged:
	// merged work has landed, and re-measuring it changes nothing.
	fresh verify.FreshnessReport
	stale bool
}

// judgeVerdict takes the run's verdict judgment. It is read-only and answers
// anything git or the files cannot settle with the quiet value — not stale,
// merge unknown — since status and reentry are hook targets and must never
// fail or warn on a check they could not make (c-10).
func judgeVerdict(root string, proj *project.Project, st *state.State) verdictJudgment {
	var j verdictJudgment
	id := st.CurrentPhase
	if id == "" {
		return j
	}
	j.verdict = readVerifyVerdict(filepath.Join(phase.Dir(root, id), "verify.toml"))
	if changes.Complete(root, id) {
		j.complete, j.shipped = true, true
		return j
	}
	mainBranch := proj.Repo.GitMainBranch
	if mainBranch == "" {
		mainBranch = "main"
	}
	repoDir := filepath.Dir(root)
	j.merge = phaseMergeState(root, repoDir, id, mainBranch)
	j.recordPR, j.recordPending = recordPushPending(root, st, id)
	// recordPushPending reads a PR number with either marker shipped as not
	// pending, so that shape is the shipped one; state.json's marker counts
	// on its own too, for a shipped phase whose record the oracle cannot see.
	j.shipped = j.merge == mergeMerged || stateShipped(st, id) || (j.recordPR != 0 && !j.recordPending)
	if j.verdict != "pass" || j.merge == mergeMerged {
		return j
	}
	// Freshness is judged only on phase/<id>: the session hook runs status
	// from main, whose tree is not the phase's.
	if cur, err := gitrun.Trim(repoDir, "symbolic-ref", "--short", "HEAD"); err != nil || cur != "phase/"+id {
		return j
	}
	r, err := verdictFreshness(root, repoDir, id)
	if err != nil {
		return j
	}
	j.fresh = r
	j.stale = r.State == verify.Stale || r.State == verify.Malformed
	return j
}

// verifiedLine is status's verified: line: the current phase passed verify and
// has not shipped (c-2). It names no command — the footer's next: does, and a
// stale pass's next step is a re-verify, not the ship. "" in every other case.
func verifiedLine(id string, j verdictJudgment) string {
	if id == "" || j.verdict != "pass" || j.shipped {
		return ""
	}
	return "verified:  " + id + " passed verify and is not yet shipped"
}

// openHandoff returns a one-line nudge if an unresolved handoff note exists
// (.dross/handoff.md, written by /dross-pause and pruned by /dross-resume).
// Returns "" when there's no handoff — the common case. Mirrors the
// pending-verdicts nudge: status is the natural place to remember you paused.
func openHandoff(root string) string {
	h, ok := readHandoff(root)
	if !ok {
		return ""
	}

	// "Paused when": prefer the timestamp the handoff header records
	// ("# Handoff — paused <ts>"); fall back to the file's mtime.
	when := h.mtime.Format("2006-01-02 15:04")
	first, _, _ := strings.Cut(h.text, "\n")
	if _, after, found := strings.Cut(first, "paused "); found {
		if ts := strings.TrimSpace(after); ts != "" {
			when = ts
		}
	}

	// Count still-open checklist items so the nudge reflects remaining work.
	line := fmt.Sprintf("⏸ open handoff (paused %s)", when)
	if open := strings.Count(h.text, "- [ ]"); open > 0 {
		line += fmt.Sprintf(", %d item(s) left", open)
	}
	if note, _ := h.drift(root); note != "" {
		line += " · " + note
	}
	return line + " — /dross-resume"
}

// handoffDoc is an open handoff note: its text, its mtime, and the commit and
// branch it was written against (see handoffAnchor; sha is "" when none).
type handoffDoc struct {
	text   string
	mtime  time.Time
	sha    string
	branch string
}

// readHandoff reads root's handoff.md and parses its anchor — the one read
// behind both status's handoff: line and the reentry marker. ok is false when
// there is no open handoff: absent, empty or unreadable.
func readHandoff(root string) (handoffDoc, bool) {
	path := filepath.Join(root, "handoff.md")
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return handoffDoc{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return handoffDoc{}, false
	}
	h := handoffDoc{text: string(b), mtime: info.ModTime()}
	h.sha, h.branch = handoffAnchor(h.text)
	return h, true
}

// drift is handoffDrift against the repo holding root; a handoff with no
// recorded SHA has no drift and runs no git.
func (h handoffDoc) drift(root string) (note string, flagged bool) {
	if h.sha == "" {
		return "", false
	}
	return handoffDrift(filepath.Dir(root), h.sha, h.branch)
}

// handoffStaleThreshold is how many commits past the recorded SHA make a
// handoff stale (locked stale_threshold: a constant, no project.toml knob).
const handoffStaleThreshold = 10

// handoffAnchor returns the commit a handoff was written against and the
// branch recorded beside it. The /dross-pause header line (line 2, `phase: … ·
// branch: … · head: …`) wins; the `## Auto-snapshot` section's `- head:` is
// used only when the header has none (locked sha_source), because pause --auto
// refreshes on every PreCompact and would silently un-stale an old thread. The
// branch always comes from the same source as the SHA. A value that is not a
// hex object name — `(no git)` — counts as no SHA, and so does a `head:` in
// any prose section.
func handoffAnchor(text string) (sha, branch string) {
	lines := strings.Split(text, "\n")
	if len(lines) > 1 && strings.HasPrefix(lines[1], "phase:") {
		fields := map[string]string{}
		for _, f := range strings.Split(lines[1], " · ") {
			if k, v, ok := strings.Cut(f, ": "); ok {
				fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		if isObjectName(fields["head"]) {
			return fields["head"], knownBranch(fields["branch"])
		}
	}

	start := headingStart(text)
	if start == -1 {
		return "", ""
	}
	section := text[start+len(autoSnapshotHeading):]
	if i := strings.Index(section, "\n## "); i != -1 {
		section = section[:i]
	}
	var snapBranch string
	for _, l := range strings.Split(section, "\n") {
		if v, ok := strings.CutPrefix(l, "- head: "); ok {
			sha = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(l, "- branch: "); ok {
			snapBranch = strings.TrimSpace(v)
		}
	}
	if !isObjectName(sha) {
		return "", ""
	}
	return sha, knownBranch(snapBranch)
}

// knownBranch drops the `(no git)` placeholder and any other non-name.
func knownBranch(b string) string {
	if b == "" || strings.HasPrefix(b, "(") {
		return ""
	}
	return b
}

// isObjectName reports whether s is a full hex object name: 40 characters
// (SHA-1) or 64 (SHA-256).
func isObjectName(s string) bool {
	return (len(s) == 40 || len(s) == 64) && isHexRun(s)
}

// handoffDrift says how far HEAD has moved from the recorded sha: "" at zero
// commits, a count (with a stale warning at handoffStaleThreshold or more), an
// off-lineage note when sha is not an ancestor of HEAD, or a not-found note
// when the repo no longer has it. flagged is true for the three notes that
// mean the handoff thread may not match HEAD — stale, off-lineage, not found;
// a bare count below the threshold is not flagged. Best-effort: no repo, no
// HEAD or any other git failure yields "", so status never fails on a handoff.
func handoffDrift(repoDir, sha, branch string) (note string, flagged bool) {
	if _, err := gitrun.Trim(repoDir, "rev-parse", "HEAD"); err != nil {
		return "", false
	}
	if gitrun.Quiet(repoDir, gitRefArgs("cat-file", []string{"-e"}, sha+"^{commit}")...) != nil {
		// The peel fails alike for a missing object and for one git cannot
		// read as a commit, so the bare probe tells them apart: exit 1 is
		// "no such object". Exit 0 (present but not a readable commit — a
		// corrupt object or pack) or any other git error is not evidence the
		// commit is gone, and drops the note. Git also exits 1 for an object
		// store it may not read, so that case still reads as not found.
		if gitrun.ExitCode(gitrun.Quiet(repoDir, gitRefArgs("cat-file", []string{"-e"}, sha)...)) == 1 {
			return "recorded commit not found", true
		}
		return "", false
	}
	ok, err := isAncestor(repoDir, sha, "HEAD")
	if err != nil {
		return "", false
	}
	if !ok {
		if branch != "" {
			return "off-lineage (recorded on " + branch + ")", true
		}
		return "off-lineage", true
	}
	out, err := gitrun.Trim(repoDir, gitRefArgs("rev-list", []string{"--count"}, sha+"..HEAD")...)
	if err != nil {
		return "", false
	}
	n, err := strconv.Atoi(out)
	if err != nil || n <= 0 {
		return "", false
	}
	note = fmt.Sprintf("%d commit(s) since", n)
	if n >= handoffStaleThreshold {
		return note + " ⚠ stale handoff", true
	}
	return note, false
}

// openDebugSessions returns the open /dross-debug sessions under root's
// project, most recently updated first; needs-replan counts as open. The
// nudges built on it are best-effort: a store that cannot be read — a regular
// file where the directory should be, an unreadable directory — yields none,
// and never fails status or the SessionStart hook.
func openDebugSessions(root string) []debugsession.Entry {
	entries, err := debugsession.Load(filepath.Dir(root))
	if err != nil {
		return nil
	}
	var open []debugsession.Entry
	for _, e := range entries {
		if s := e.Session.State(); s == debugsession.StateOpen || s == debugsession.StateNeedsReplan {
			open = append(open, e)
		}
	}
	return open
}

// debugNudge is status's `debug:` line: every open session with the command
// that resumes it, needs-replan labelled. "" when none is open.
func debugNudge(open []debugsession.Entry) string {
	parts := make([]string, len(open))
	for i, e := range open {
		label := e.Slug
		if e.Session.State() == debugsession.StateNeedsReplan {
			label += " (" + string(debugsession.StateNeedsReplan) + ")"
		}
		parts[i] = label + " — /dross-debug " + e.Slug
	}
	return strings.Join(parts, "; ")
}

// statusMemoryLimit is how many suggestions status lists before pointing at
// `dross memory advise` for the rest (locked status_surface).
const statusMemoryLimit = 3

// statusMemory is the body of status's `memory:` section for the repo whose
// top level is repo. A var so a test can turn the advisor off and compare.
var statusMemory = memoryAdvice

// memoryAdvice gathers and renders the memory-prune advice, capped at
// statusMemoryLimit. It is best-effort like the debug nudge: a missing memory
// dir, nothing to suggest and any failure to read the dir or count turns all
// yield "", so status still prints the rest and exits 0. Gather only reads the
// memory dir (c-3); its one write is the turn cache under .dross/memory/.
func memoryAdvice(repo string, now time.Time) string {
	r, err := memadvise.Gather(repo, now)
	if err != nil {
		return ""
	}
	return memadvise.Render(r, statusMemoryLimit)
}

// actionArea is one non-spine area of work surfaced when the spine is idle
// (security, quality, tech-debt). The catalog is fixed in code — no config.
// stateDir names the area's subdir under .dross holding its state.toml, the
// source of the store-level last_run signal status ranks by.
type actionArea struct {
	label     string
	command   string // slash command or CLI hint; "" when none exists yet
	stateDir  string // subdir under .dross with this area's state.toml; "" = no signal
	available bool
}

// actionCatalog is the fixed set of non-spine areas. All three are runnable
// slash commands. Each carries a state.toml under .dross/<stateDir>/ that
// records its last run, so status can rank them by staleness.
var actionCatalog = []actionArea{
	{label: "security", command: "/dross-secure", stateDir: "security", available: true},
	{label: "quality", command: "/dross-quality", stateDir: "quality", available: true},
	{label: "tech-debt", command: "/dross-techdebt", stateDir: "techdebt", available: true},
}

// areaSignal pairs an action area with its store-level last_run. A zero lastRun
// means the area has never run.
type areaSignal struct {
	area    actionArea
	lastRun time.Time
}

// loadAreaSignals reads each area's store-level last_run from
// .dross/<stateDir>/state.toml. A missing or garbled ledger degrades to a zero
// time (never-run) so status always renders — it never fails on a corrupt store.
func loadAreaSignals(root string, areas []actionArea) []areaSignal {
	out := make([]areaSignal, 0, len(areas))
	for _, a := range areas {
		var lr time.Time
		if a.stateDir != "" {
			if s, err := findings.LoadStore(filepath.Join(root, a.stateDir, "state.toml")); err == nil {
				lr = s.LastRun
			}
		}
		out = append(out, areaSignal{area: a, lastRun: lr})
	}
	return out
}

// rankAreas orders areas by run signal: never-run areas first (kept in stable
// catalog order), then ran areas oldest-last-run first — so the most-neglected
// area sits at the top. Identical timestamps keep catalog order (stable sort).
func rankAreas(sigs []areaSignal) []areaSignal {
	out := make([]areaSignal, len(sigs))
	copy(out, sigs)
	sort.SliceStable(out, func(i, j int) bool {
		zi, zj := out[i].lastRun.IsZero(), out[j].lastRun.IsZero()
		if zi != zj {
			return zi // never-run sorts before any ran area
		}
		if zi {
			return false // both never-run: preserve catalog order
		}
		return out[i].lastRun.Before(out[j].lastRun) // both ran: oldest first
	})
	return out
}

// formatRunSignal renders an area's run signal relative to now: "never run" for a
// zero time, otherwise "last run <age>". A future timestamp (clock skew) clamps
// to "just now" rather than rendering a negative age.
func formatRunSignal(now, lastRun time.Time) string {
	if lastRun.IsZero() {
		return "never run"
	}
	d := now.Sub(lastRun)
	if d < time.Minute {
		return "last run just now"
	}
	return "last run " + humanizeAge(d)
}

// humanizeAge renders a positive duration (>= 1 minute) as a coarse "<n>m/h/d ago".
func humanizeAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours())/24)
	}
}

// renderActionAreas formats the `actions:` block body for the ranked areas. An
// available area emits its runnable command plus its run-signal text; an
// unavailable one is marked "(planned)" and never presented as runnable (kept
// for forward-compat with areas whose command hasn't shipped). Returns nil for
// no areas.
func renderActionAreas(sigs []areaSignal, now time.Time) []string {
	if len(sigs) == 0 {
		return nil
	}
	// Align labels into a column so the block scans like the other status rows.
	width := 0
	for _, s := range sigs {
		if len(s.area.label) > width {
			width = len(s.area.label)
		}
	}
	var lines []string
	for _, s := range sigs {
		label := fmt.Sprintf("%-*s", width, s.area.label)
		var detail string
		switch {
		case s.area.available && s.area.command != "":
			detail = fmt.Sprintf("%s · %s", s.area.command, formatRunSignal(now, s.lastRun))
		case s.area.command != "":
			detail = s.area.command + " (planned)"
		default:
			detail = "(planned)"
		}
		lines = append(lines, fmt.Sprintf("%s — %s", label, detail))
	}
	return lines
}

// staleSquashScanLimit bounds the squash resolution below. `dross status` runs
// on every session start, and resolving a squash patch-ids one candidate commit
// at a time. When the base has run far ahead of the fork, the honest answer is
// silence rather than either a slow status or a warning taken on a guess.
const staleSquashScanLimit = 40

// shippedPhase is the answer shippedUnmergedPhase reports: which phase, which
// PR, and which base that PR is waiting to land on.
type shippedPhase struct {
	phaseID string
	pr      int
	base    string
	// recordPending: the PR is open but neither marker reads shipped — the
	// record commit never reached origin. Status names the retry, not the
	// merge.
	recordPending bool
}

// recordPushPending derives the "record pending" shape from the two markers,
// with no field of its own: the phase's record carries a PR number but not
// the shipped status, and state.json does not read shipped either. The
// shipped_timing decision flips both markers only after the push carrying the
// record lands, so this shape means exactly "PR opened, record push failed".
//
// A shipped state.json outranks a missing record status: records written
// before Status existed carry a PR number and nothing else, and the machine
// that shipped them still reads shipped. Complete is the caller's suppressor.
func recordPushPending(root string, st *state.State, phaseID string) (pr int, pending bool) {
	ch, err := changes.Load(changes.FilePath(root, phaseID), phaseID)
	if err != nil || ch == nil || ch.PR == 0 {
		return 0, false
	}
	if ch.Status == changes.StatusShipped || stateShipped(st, phaseID) {
		return ch.PR, false
	}
	return ch.PR, true
}

// stateShipped reports whether state.json names phaseID as the current phase
// and reads shipped.
func stateShipped(st *state.State, phaseID string) bool {
	return st != nil && st.CurrentPhase == phaseID && st.CurrentPhaseStatus == "shipped"
}

// shippedUnmergedPhase reports whether the working copy is sitting on a phase
// branch whose PR is open but not yet merged: HEAD is phase/<id>, the phase
// reads `shipped`, yet its work is nowhere on origin/<base>.
//
// This window used to be a warning — the phase read "completed" locally while
// its PR was still open, and status flagged the state as stale. It is not stale
// any more, and it is not reachable in that form: `dross ship` marks the phase
// `shipped` and leaves current_phase set, so nothing claims completion until
// `dross phase complete` confirms the merge. The window is now deliberate and
// long-lived, and status simply names it.
//
// The shipped signal is either marker — current_phase_status (machine-local)
// or the record's own status (tracked, so a fresh clone reads it). A PR
// number with neither is reported too, but as record-pending: the PR opened
// and the push carrying its record failed, so the retry is named instead of
// the merge.
//
// The merged-check is retained and is the reason this is not a bare status
// read: the post-merge/pre-complete window is exactly what this phase makes
// reachable, and without the check status would report a PR that already landed
// as still waiting. The answer is a LOCAL ref comparison — ancestry first, then
// the same squash-aware content check `dross milestone prune` uses, so a
// squash-merged branch reads as merged.
//
// Read-only and deliberately network-free: `dross status` answers from local
// refs alone. Returns ok=false on any uncertainty — not a phase branch, not
// shipped, no origin, or genuinely merged.
func shippedUnmergedPhase(root string, st *state.State, mainBranch string) (shippedPhase, bool) {
	var none shippedPhase
	repoDir := filepath.Dir(root)
	cur, err := gitrun.Trim(repoDir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return none, false
	}
	phaseID, ok := strings.CutPrefix(cur, "phase/")
	if !ok || phaseID == "" {
		return none, false
	}

	sh := shippedPhase{phaseID: phaseID, base: mainBranch}
	if ch, err := changes.Load(changes.FilePath(root, phaseID), phaseID); err == nil {
		sh.pr = ch.PR
		// The base the PR actually targets — under a milestone that is
		// milestone/<version>, not main. Checking the merge against main would
		// report every mid-milestone phase as unmerged forever.
		if ch.Base != "" {
			sh.base = ch.Base
		}
	}
	// The shipped signal is either marker: state.json (machine-local) or the
	// record's status (tracked, so a fresh clone reads it). A PR number with
	// neither is the record-pending shape — reported, but as a retry.
	if sh.pr == 0 {
		return none, false
	}
	_, sh.recordPending = recordPushPending(root, st, phaseID)
	// A completion record closes the question: complete confirmed the merge and
	// wrote it. The PR record above outlives that — it stays on the phase
	// branch — so without this a completed phase visited from its old branch
	// would still read as waiting. It is only a SUPPRESSOR here, never a
	// trigger.
	//
	// The record, not state.History's `completed <id>` breadcrumb: history is a
	// capped 50-entry window, so the breadcrumb read went silent again fifty
	// actions later and the line came back on a phase that finished long ago.
	// Narrower than phase.Done on purpose — `shipped` is precisely the state
	// this line exists to announce.
	if changes.Complete(root, phaseID) {
		return none, false
	}

	// No origin ref, no answer. Never a claim taken on a missing base.
	baseRef := "origin/" + sh.base
	if gitrun.Quiet(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, baseRef)...) != nil {
		return none, false
	}
	merged, err := isAncestor(repoDir, cur, baseRef)
	if err != nil {
		return none, false
	}
	if merged {
		return none, false
	}
	// Squash-merged counts as merged: the content is on the base under a commit
	// the base's history doesn't descend from, which ancestry cannot see.
	// "^cur" rather than "--not cur": --not is an option and would be read as
	// a revision behind the separator. The caret form is equivalent.
	count, err := gitrun.Trim(repoDir, gitRefArgs("rev-list", []string{"--count"}, baseRef, "^"+cur)...)
	if err != nil {
		return none, false
	}
	n, convErr := strconv.Atoi(count)
	if convErr != nil || n > staleSquashScanLimit {
		return none, false
	}
	squash, err := resolveSquashCommit(repoDir, cur, baseRef)
	if err != nil || squash != "" {
		return none, false
	}
	return sh, true
}

// The four answers phaseMergeState gives. They are a closed set: every path
// that is not a positive observation lands on mergeUnknown, never on mergeOpen.
const (
	// mergeNoPR: the phase's record carries no PR number, so there is nothing
	// to be merged or unmerged. Its own arm rather than a flavour of unknown —
	// "never shipped" is a fact, not an uncertainty.
	mergeNoPR = "no-pr"
	// mergeOpen: the recorded PR's work is observably not on origin/<base>.
	mergeOpen = "open"
	// mergeMerged: the phase branch is an ancestor of origin/<base>, or its
	// content landed there as a squash.
	mergeMerged = "merged"
	// mergeUnknown: not enough local evidence to say. Every git error, every
	// missing ref, and a base that has run past the squash scan limit.
	mergeUnknown = "unknown"
)

// phaseMergeState answers "has this NAMED phase's PR landed on its base?" from
// local refs alone.
//
// It is keyed on a phase id, not on HEAD, which is why it cannot be expressed
// as an inversion of shippedUnmergedPhase: that helper starts by reading HEAD
// and bails unless it is on phase/<id>, and its ok=false lumps together "not a
// phase branch, not shipped, no origin, or genuinely merged". The SessionStart
// hook that consumes this usually runs from main, about a phase that is not
// checked out — so both of those are disqualifying. The two deliberately stay
// separate rather than one absorbing the other: shippedUnmergedPhase's merge
// check is one clause of a HEAD-scoped question with its own suppressors, and
// folding this in would either drag those suppressors onto the re-entry line or
// strip them from the waiting-on-merge line.
//
// Two caveats follow from being network-free, and neither is a defect to fix
// here — `dross status` runs on every session start and must not fetch:
//
//   - mergeMerged means "merged as of the last fetch". It cannot go stale in
//     the dangerous direction (a merge does not un-merge), so this is safe.
//   - mergeOpen silently includes "merged, but this clone has not fetched the
//     base since". A caller acting on mergeOpen must be advising something that
//     is harmless when the PR has in fact landed.
//
// Uncertainty is always mergeUnknown: an unreadable record, a missing local
// refs/heads/phase/<slug> (which `dross phase complete` deletes, and a fresh
// clone never had), a missing origin/<base>, a base more than
// staleSquashScanLimit commits ahead of the branch, and every git error path.
func phaseMergeState(root, repoDir, slug, mainBranch string) string {
	ch, err := changes.Load(changes.FilePath(root, slug), slug)
	if err != nil || ch == nil {
		return mergeUnknown
	}
	return recordMergeState(repoDir, slug, ch.PR, ch.Base, mainBranch)
}

// recordMergeState is phaseMergeState over a PR number and recorded base the
// caller has already read, for a caller that gathers the record from more than
// the work tree (waitingPhases). Same answers, same caveats; an empty base is
// mainBranch.
func recordMergeState(repoDir, slug string, pr int, recordedBase, mainBranch string) string {
	if pr == 0 {
		return mergeNoPR
	}
	base := mainBranch
	if recordedBase != "" {
		base = recordedBase
	}
	branch := "phase/" + slug
	// The local branch is the only thing there is to compare against. `dross
	// phase complete` deletes it on the way out and a fresh clone never had it,
	// so its absence is genuinely "no local evidence" — not "unmerged".
	if gitrun.Quiet(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, "refs/heads/"+branch)...) != nil {
		return mergeUnknown
	}
	baseRef := "origin/" + base
	if gitrun.Quiet(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, baseRef)...) != nil {
		return mergeUnknown
	}
	merged, err := isAncestor(repoDir, branch, baseRef)
	if err != nil {
		return mergeUnknown
	}
	if merged {
		return mergeMerged
	}
	// Squash-merged counts as merged: the content is on the base under a commit
	// the base's history doesn't descend from, which ancestry cannot see. The
	// scan is per-commit, so a base that has run far ahead of the fork is
	// answered with silence rather than a slow status — see
	// staleSquashScanLimit.
	count, err := gitrun.Trim(repoDir, gitRefArgs("rev-list", []string{"--count"}, baseRef, "^"+branch)...)
	if err != nil {
		return mergeUnknown
	}
	n, convErr := strconv.Atoi(count)
	if convErr != nil || n > staleSquashScanLimit {
		return mergeUnknown
	}
	squash, err := resolveSquashCommit(repoDir, branch, baseRef)
	if err != nil {
		return mergeUnknown
	}
	if squash != "" {
		return mergeMerged
	}
	return mergeOpen
}

func progressBar(done, total, width int) string {
	if total == 0 {
		return "[" + strings.Repeat("·", width) + "]"
	}
	filled := done * width / total
	if filled > width {
		filled = width
	}
	return "[" + strings.Repeat("█", filled) + strings.Repeat("·", width-filled) + "]"
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// pendingVerdicts returns phase IDs whose verify.toml exists but has an
// unresolved verdict (empty or "pending"). Used by status to surface
// the forget-to-finalize hole. Returns nil if there are no phases or no
// verify.toml files yet — the empty case is the common one.
func pendingVerdicts(root string) []string {
	phases, err := phase.List(root)
	if err != nil || len(phases) == 0 {
		return nil
	}
	var pending []string
	for _, id := range phases {
		vp := filepath.Join(phase.Dir(root, id), "verify.toml")
		if !fileExists(vp) {
			continue
		}
		v := readVerifyVerdict(vp)
		if v == "" || v == "pending" {
			pending = append(pending, id)
		}
	}
	return pending
}

// readVerifyVerdict extracts the verdict field from verify.toml without
// pulling in the full verify package (which would create an import cycle
// risk later if verify ever imports cmd).
func readVerifyVerdict(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "verdict") {
			parts := strings.SplitN(line, "=", 2)
			if len(parts) != 2 {
				continue
			}
			v := strings.Trim(strings.TrimSpace(parts[1]), `"`)
			return v
		}
	}
	return ""
}

// staleLine renders the status line for a stale verdict.
func staleLine(r verify.FreshnessReport) string {
	return "stale:     " + staleReason(r) + " — re-verify with /dross-verify"
}

// staleReason says why a stale verdict no longer covers the tree, one arm per
// shape. Both the stale: line and the re-verify step quote it, so a malformed
// id is never reported as files changed.
func staleReason(r verify.FreshnessReport) string {
	switch {
	case r.State == verify.Malformed:
		return "the verdict's " + r.Field + " is not an object id"
	case r.ListErr != nil:
		return "the verdict is stale (changed files could not be listed)"
	default:
		return fmt.Sprintf("the verdict predates %d file(s) changed since its run", len(r.Changed))
	}
}
