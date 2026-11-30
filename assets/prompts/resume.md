# /dross-resume

Pick up where you left off. Read the handoff `/dross-pause` left, replay the thread so you're back in the headspace fast, re-orient on the mechanical position (phase, branch, diff), then prune the items you've dealt with. The handoff is a **living document** — resume edits it in place, it doesn't archive it.

Use at the start of a session when a handoff exists (`dross status` nudges you when one does).

**Walk the handoff as a conversation, not a broadcast.** Follow the shared interaction playbook (`_interaction.md`, printed by `dross interaction show` in the pre-flight below): the §2 prune walks open loops one at a time, each a propose-and-react turn — never one batched dump.

## 0. Read the handoff

1. Run `dross rule show` and `dross interaction show`; treat the rules as MUST-FOLLOW and follow the printed interaction playbook for the §2 prune walk.
2. Read `.dross/handoff.md`.
   - **Missing** → there's nothing to resume. Say so in one line and fall back to `/dross-status` for a cold-start orientation. Stop.
   - **Present** → continue.
3. Read the mechanical position so you can cross-check the handoff against reality (it may be stale):
   ```
   dross status
   git symbolic-ref --short HEAD        # current branch
   git status --porcelain               # what's dirty now
   git diff --stat                      # what's changed since
   ```

## 1. Replay the thread

Narrate, don't just dump the file. In a short block:
- **Where you were** — the `## Thread`, in your own words (2-3 sentences). The goal is to re-load the headspace, not re-read the file verbatim.
- **The one next action** — surface the `## Next` item front and centre. This is the single most useful line; lead with it.
- **Open loops** — list them so nothing's forgotten.

Then reconcile handoff against reality and flag drift:
- **Branch mismatch** — handoff says `phase/<id>` but you're on a different branch. Offer to `dross phase checkout <id>` — the guarded checkout, which refuses rather than creating a branch that isn't there; if it refuses, surface it, don't guess.
- **Dirty drift** — `## Dirty` lists files but the tree is clean now (committed since?), or new dirty files appeared. Note it.
- **Stale next** — the `## Next` action looks already-done given the diff. Call it out rather than re-doing it.
- **Stale handoff** — `dross status`'s `handoff:` line ends in a drift note when HEAD has moved from the commit the handoff recorded (`head:`). Quote it as printed: `N commit(s) since` (plus `⚠ stale handoff` at 10 or more) — the thread is that far behind, so weigh `## Next` and the open loops against what landed; `off-lineage (recorded on <branch>)` — the recorded commit is not an ancestor of HEAD, so the handoff was written on another line of history: check the branch before trusting it; `recorded commit not found` — rebased or squashed away, so treat every item as unverified. Raise it here, before the prune walk.
- **Shipped, not merged** — `dross status` reads `shipped` and names the open PR plus the base it's waiting on. This is a **normal** mid-flight state, not drift: `dross ship` leaves `current_phase` set precisely because the phase isn't done until the PR merges. Don't treat it as finished, don't start a new phase on top of it, and don't "reconcile" it — the next step is the merge gate, then `dross phase complete <id>`. (A phase reading `completed` while its PR is unmerged is unreachable now that only a confirmed merge clears `current_phase`.)
- **Stale verdict** — `dross status` prints a `stale:` line: the phase's passing verdict predates files changed since its run, so `dross ship` refuses it and the merge has to wait. Route to `/dross-verify <phase-id>` before shipping or merging. Never pass `--force-unverified` on the user's behalf — that override is theirs to choose.
- **Diverged base** — `dross phase complete` aborts with a fast-forward failure, meaning local `<main>` has genuinely diverged from origin. Reconcile with the guarded verbs — `dross phase complete --recover`, or `dross ship recover` outside the merge loop — which reset and restore the `.dross/` tree behind `guardLiveState`. **Never** hand over a raw `git reset --hard` or `git checkout` here: those are exactly the unguarded switches that replay a tracked `state.json` over the live machine-local copy. Resume **never auto-mutates** state to resolve this — surface it and let the user choose.

If the handoff is older than a few days, say so — memory may have moved on.

## 2. Prune

The handoff is a checklist. Walk the items and close out what's done. Via `AskUserQuestion` (or just confirm in prose if it's obvious):
- For each `## Next` / `## Open loops` item: **done** (remove it) / **keep** (still open) / **edit** (reword).

Then prune `.dross/handoff.md` in place with `Edit`, one change at a time:
- A **done** item: `Edit` its line out. Items still open stay exactly as written.
- An **edit** item: `Edit` that line to the new wording.
- Refresh the `phase:` / `branch:` / `head:` header line and the `## Dirty` list from current reality, each with its own `Edit` — `head:` to the current `git rev-parse HEAD`, so a reconciled handoff stops reading stale.
- If **everything** is resolved → delete the file (`rm .dross/handoff.md`). The `dross status` nudge disappears; you're fully resumed onto a clean slate.

Never replace the whole file with `Write`. A pruned handoff is usually far smaller than the one you read, and the curated-file gate refuses a `Write` that cuts `handoff.md` below half its size. An `Edit` per change also leaves every line you didn't touch byte-for-byte intact.

Never silently drop an item the user didn't mark done. Pruning is the user's call, item by item.

## 3. Hand back to the workflow

Resume gets you oriented; it doesn't do the work. Point at the right next command based on the `## Next` action and `dross status`'s `next:` line:
- mid-task → `/dross-execute --from <task-id>`
- needs spec/plan → `/dross-spec` / `/dross-plan`
- ready to verify → `/dross-verify`

Stamp state:
```
dross state touch "resumed — <one-line of what's next>"
```

## 4. Wrap-up

Print:
```
Resumed.
  Thread:  <one-line recap of where you were>
  Next:    <the next action>
  Handoff: <N item(s) still open | cleared — handoff.md removed>

Next: <suggested command> — pick up where the handoff points.
```

## Hard rules

- **Read-mostly.** Resume edits exactly one file (`.dross/handoff.md`, to prune) and touches state. It does not commit, write code, or change branches *except* an explicit `dross phase checkout` the user okayed to get back onto the phase branch.
- **Handoff can be wrong.** It's a point-in-time note. Always cross-check against `dross status` + git, and trust reality over the note when they conflict — flag the drift, don't blindly follow a stale `## Next`.
- **Prune, don't archive.** Done items are deleted from the file. There is no archive — the living doc shrinks to what's still open, then vanishes when empty.
- **Don't re-do done work.** If the diff shows the `## Next` action already landed, say so and move to the next open loop instead of repeating it.
- **No editorialising.** Re-orient and hand off to the workflow; don't turn resume into a code review or a roadmap.
