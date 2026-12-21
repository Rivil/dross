package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/deferred"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// Survivor manages the accepted-survivor registry and routes survivors to a
// destination phase.
//
// The verbs hang off `dross survivor` rather than `dross verify` on purpose
// (the locked cli_namespace decision): the store is a registry whose records
// deliberately outlive the verify run that produced them, and nesting them
// under verify would imply a per-run artifact.
func Survivor() *cobra.Command {
	c := &cobra.Command{
		Use:   "survivor",
		Short: "Accept, route and list surviving mutants (the drain for out-of-diff debt)",
	}
	c.AddCommand(survivorAccept(), survivorRoute(), survivorList(), survivorRetire(), survivorDrain())
	return c
}

// locationForm is the argument accept and route take: a survivor's position as
// verify prints it. Their Use lines spell it out rather than build on this: the
// exec-consent audit finds a command only when its Use is a plain literal.
const locationForm = "<file>:<line>[:<column>]"

// survivorLocation is a resolved <file>:<line>[:<column>] argument: the repo
// root, the repo-relative path the store records, and the line. The column is
// not kept: identity is per line, so nothing after parsing could use it.
type survivorLocation struct {
	repoRoot string
	rel      string
	line     int
}

// parseLocation splits "<file>:<line>[:<column>]" and resolves the file against
// the working directory, returning it repo-relative so a record made from a
// nested subdirectory reads the same as one made from the root.
//
// The column is checked and then dropped. It is accepted so a position can be
// pasted straight from verify's output, not to narrow what is recorded.
func parseLocation(root, arg string) (survivorLocation, error) {
	file, last, ok := cutLast(arg)
	if !ok {
		return survivorLocation{}, fmt.Errorf("expected %s, got %q", locationForm, arg)
	}
	n, err := strconv.Atoi(last)
	if err != nil {
		return survivorLocation{}, fmt.Errorf("expected %s, got %q: %w", locationForm, arg, err)
	}
	line := n
	// Two trailing numbers are a line and a column.
	if rest, prev, ok := cutLast(file); ok {
		if l, err := strconv.Atoi(prev); err == nil {
			if n < 1 {
				return survivorLocation{}, fmt.Errorf("expected %s, got %q: columns count from 1", locationForm, arg)
			}
			file, line = rest, l
		}
	}
	repoRoot := filepath.Dir(root)
	abs, err := filepath.Abs(file)
	if err != nil {
		return survivorLocation{}, err
	}
	rel, err := filepath.Rel(repoRoot, abs)
	if err != nil {
		return survivorLocation{}, err
	}
	return survivorLocation{
		repoRoot: repoRoot,
		rel:      filepath.ToSlash(rel),
		line:     line,
	}, nil
}

// cutLast splits s around its last colon.
func cutLast(s string) (before, after string, found bool) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+1:], true
}

func survivorAccept() *cobra.Command {
	var op, reason, category string
	c := &cobra.Command{
		Use:   "accept <file>:<line>[:<column>]",
		Short: "Record a survivor as permanently accepted, with the reason why",
		Long: "Accept a surviving mutant into <repo>/.dross/survivors.toml. An acceptance is " +
			"the only lifecycle state that silences a survivor, so a reason is mandatory — " +
			"give --reason, or --category to reference shared prose (with --reason once to define it).\n\n" +
			"One acceptance covers every mutant of that operator on the line, whichever column is " +
			"named, so accept prints each one it covers and whether a test can reach it.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if op == "" {
				return errors.New("--op is required: the mutation operator is part of the survivor's identity")
			}
			// The reason gate runs before anything is read or written: a
			// reasonless acceptance must not leave a store behind.
			if reason == "" && category == "" {
				return errors.New("a reason is required to accept a survivor: pass --reason, or --category to reference shared prose")
			}
			root, err := FindRoot()
			if err != nil {
				return err
			}
			loc, err := parseLocation(root, args[0])
			if err != nil {
				return err
			}
			res, err := survivor.ResolveAt(loc.repoRoot, loc.rel, loc.line, op)
			if err != nil {
				return fmt.Errorf("resolve %s:%d: %w", loc.rel, loc.line, err)
			}
			if res.Occurrences > 1 {
				// Said out loud, because the acceptance is narrower than it
				// looks: it addresses ONE of several identical lines, and the
				// user should see which, and that an edit inside the same
				// declaration can renumber it.
				Printf("note: %s:%d shares its source text with %d other line(s) in this file, "+
					"so the key is scoped to occurrence %d of %q\n",
					loc.rel, loc.line, res.Occurrences-1, res.Ordinal, res.Scope)
			}

			s, err := state.Load(filepath.Join(root, state.File))
			if err != nil {
				return err
			}
			if err := survivor.Accept(survivor.Path(root), survivor.Acceptance{
				Key:        res.Key,
				File:       loc.rel,
				Op:         op,
				Text:       res.Text,
				Line:       loc.line,
				Reason:     reason,
				Category:   category,
				AcceptedIn: s.CurrentPhase,
			}); err != nil {
				return err
			}
			Printf("accepted %s:%d (%s) → %s\n", loc.rel, loc.line, op, res.Key)
			printCovered(root, s.CurrentPhase, loc, op, res.Key)
			return nil
		},
	}
	c.Flags().StringVar(&op, "op", "", "mutation operator, e.g. CONDITIONALS_NEGATION (required)")
	c.Flags().StringVar(&reason, "reason", "", "why this survivor is permanently acceptable")
	c.Flags().StringVar(&category, "category", "", "shared reason name; pass --reason once alongside it to define the prose")
	return c
}

// printCovered lists the mutants an acceptance covers and how each is placed.
// One acceptance covers every same-operator mutant on its line, so one written
// for a mutant no test can reach may also silence a neighbour a test could
// kill. That has to be seen when it is written.
//
// It reads only what is on disk: the current phase's recorded run or, when that
// has no such survivor, the source, which shows where the mutants are but not
// whether a test reaches them. The acceptance already stands, so nothing here
// is an error.
func printCovered(root, phaseID string, loc survivorLocation, op, key string) {
	recorded, why := recordedCovered(root, phaseID, key)
	if len(recorded) > 0 {
		Printf("  covers every %s mutant on that line; %s's recorded run left these alive:\n", op, phaseID)
		for _, l := range recorded {
			Printf("    %s\n", l)
		}
		return
	}

	// An error is not shown: for a file that is not Go it would be the Go
	// parser's complaint about another language's source.
	sites, _ := mutation.SitesOnLine(loc.repoRoot, loc.rel, loc.line)
	sites = slices.DeleteFunc(sites, func(s mutation.Site) bool { return s.Op != op })
	if len(sites) == 0 {
		Printf("  covers every %s mutant on that line; the source does not show their columns (placement unknown — %s)\n", op, why)
		return
	}
	Printf("  covers every %s mutant on that line:\n", op)
	for _, s := range sites {
		Printf("    %s: placement unknown — %s\n", mutation.PosLabel(s.File, s.Line, s.Column), why)
	}
}

// recordedCovered describes each survivor the phase's recorded run holds under
// key, one line each in position order. With none, why says what is missing.
func recordedCovered(root, phaseID, key string) (lines []string, why string) {
	const noRun = "no recorded run"
	if phaseID == "" {
		return nil, noRun
	}
	testsPath, _ := verify.FilePaths(root, phaseID)
	t, err := verify.LoadTests(testsPath)
	if err != nil {
		return nil, fmt.Sprintf("the recorded run cannot be read: %v", err)
	}
	if t == nil {
		return nil, noRun
	}

	type row struct {
		line, column int
		text         string
	}
	var rows []row
	add := func(file string, line, column int, placed string) {
		pos := mutation.PosLabel(file, line, column)
		if column <= 0 {
			pos += " (column not recorded)"
		}
		rows = append(rows, row{line, column, pos + ": " + placed})
	}
	for _, lr := range t.Languages {
		if lr.Mutation == nil {
			continue
		}
		for _, m := range lr.Mutation.Surviving {
			if m.Key == key {
				add(m.File, m.Line, m.Column, placedAs(m.NotCovered, m.Placement))
			}
		}
	}
	for _, m := range t.OutOfScope {
		if m.Key != key {
			continue
		}
		placed := placedAs(m.NotCovered, m.Placement)
		if m.Column <= 0 && !m.NotCovered {
			// An out-of-scope row gained its column and its NOT COVERED mark
			// together, so a row with neither may predate both.
			placed = "not recorded whether a test reaches it"
		}
		add(m.File, m.Line, m.Column, placed)
	}
	if len(rows) == 0 {
		return nil, "no recorded run holds this survivor"
	}

	slices.SortFunc(rows, func(a, b row) int {
		return cmp.Or(cmp.Compare(a.line, b.line), cmp.Compare(a.column, b.column), cmp.Compare(a.text, b.text))
	})
	// Equal rows are mutants the reader cannot tell apart (Stryker tries
	// several replacements at one position), so they share a line, as in verify.
	count := map[string]int{}
	for _, r := range rows {
		count[r.text]++
	}
	for _, r := range slices.Compact(rows) {
		l := r.text
		if n := count[r.text]; n > 1 {
			l += fmt.Sprintf(" ×%d", n)
		}
		lines = append(lines, l)
	}
	return lines, ""
}

// placedAs says in words whether a test can reach a recorded survivor. Only a
// mutant in no coverage block is out of reach; one nobody placed counts as
// reachable.
func placedAs(notCovered bool, p mutation.Placement) string {
	switch {
	case !notCovered:
		return "reached by tests, not killed"
	case p == mutation.PlacementNoBlock:
		return "NOT COVERED — no coverage block, so no test can kill it"
	case p == mutation.PlacementTestGap:
		return "NOT COVERED — a coverage gap, reachable by a test"
	default:
		return "NOT COVERED — placement not recorded, so it counts as reachable by a test"
	}
}

func survivorRoute() *cobra.Command {
	var op, target string
	c := &cobra.Command{
		Use:   "route <file>:<line>[:<column>]",
		Short: "Route a survivor to a destination phase as a deferred item",
		Long: "Route a surviving mutant to a destination phase. The first route appends a " +
			"[[deferred]] entry carrying its identity key and the target to the CURRENT phase's " +
			"spec.toml — deferred items live in the spec that deferred them. Routing it again " +
			"moves that same entry, wherever it lives, so a survivor keeps one entry and one " +
			"board card; routing it to where it already goes writes nothing. Routed debt stays " +
			"visible; only an acceptance earns silence.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if op == "" {
				return errors.New("--op is required: the mutation operator is part of the survivor's identity")
			}
			if target == "" {
				return errors.New("--target is required: a routed survivor must name where it is going")
			}
			root, err := FindRoot()
			if err != nil {
				return err
			}
			s, err := state.Load(filepath.Join(root, state.File))
			if err != nil {
				return err
			}
			if s.CurrentPhase == "" {
				return errors.New("no current phase: a deferred item lives in the spec of the phase that deferred it")
			}
			// Validate the destination BEFORE touching the spec, so routing to
			// a typo'd slug leaves nothing half-written behind.
			//
			// Through the SHARED gate, per the locked target_validation
			// decision: a slug parked in a milestone's phases array is a valid
			// destination even though nobody has scaffolded it yet. A phase
			// directory exists only once someone STARTS that phase, so a
			// stat-only check could accept only a phase already underway or
			// finished — the opposite of where debt belongs.
			if err := validDeferredTarget(root, target); err != nil {
				return err
			}
			if err := refuseCompleteTarget(root, target); err != nil {
				return err
			}
			specPath := filepath.Join(phase.Dir(root, s.CurrentPhase), "spec.toml")
			spec, err := phase.LoadSpec(specPath)
			if err != nil {
				return err
			}
			loc, err := parseLocation(root, args[0])
			if err != nil {
				return err
			}
			res, err := survivor.ResolveAt(loc.repoRoot, loc.rel, loc.line, op)
			if err != nil {
				return fmt.Errorf("resolve %s:%d: %w", loc.rel, loc.line, err)
			}

			// A survivor is routed once. Routing it again moves the entry that
			// already carries its key — same id, same board card — in whatever
			// spec it lives; a second entry would mint a second card for the
			// same mutant (feastahead carried 34 keys on 2-4 entries each).
			existing, err := deferred.FindBySurvivor(root, res.Key)
			if err != nil {
				return err
			}
			switch len(existing) {
			case 0:
				id, err := mintDeferredID(root)
				if err != nil {
					return err
				}
				spec.Deferred = append(spec.Deferred, phase.Deferred{
					ID:       id,
					Text:     fmt.Sprintf("survivor %s:%d (%s)", loc.rel, loc.line, op),
					Why:      "surviving mutant routed out of a verify run",
					Target:   target,
					Survivor: res.Key,
				})
				if err := spec.Save(specPath); err != nil {
					return err
				}
				Printf("routed %s:%d (%s) → %s [%s]\n", loc.rel, loc.line, op, target, res.Key)
				return nil
			case 1:
				e := existing[0]
				if e.Target == target {
					Printf("%s:%d (%s) is already routed to %s [%s]\n", loc.rel, loc.line, op, target, res.Key)
					return nil
				}
				src, srcPath, err := deferred.ResolveSource(root, e.Source)
				if err != nil {
					return err
				}
				src.Deferred[e.Index].Target = target
				if err := src.Save(srcPath); err != nil {
					return err
				}
				Printf("re-routed %s:%d (%s) %s deferred[%d] → %s [%s]\n", loc.rel, loc.line, op, e.Source, e.Index, target, res.Key)
				return nil
			default:
				handles := make([]string, len(existing))
				for i, e := range existing {
					handles[i] = fmt.Sprintf("%s %d", e.Source, e.Index)
				}
				return fmt.Errorf("survivor %s is already routed by %d entries (%s) — dismiss the duplicates before routing it again", res.Key, len(existing), strings.Join(handles, ", "))
			}
		},
	}
	c.Flags().StringVar(&op, "op", "", "mutation operator, e.g. CONDITIONALS_NEGATION (required)")
	c.Flags().StringVar(&target, "target", "", "destination phase slug (required)")
	return c
}

func survivorRetire() *cobra.Command {
	var stale bool
	c := &cobra.Command{
		Use:   "retire <key>...",
		Short: "Remove acceptances from the store (--stale for every acceptance whose subject is gone)",
		Long: "Retire acceptances from <repo>/.dross/survivors.toml by identity key. This is the " +
			"CLI path out of the store, so retiring an entry never means hand-editing the file. " +
			"--stale retires exactly the acceptances whose subject is gone; one that could not " +
			"be checked is left alone — \"I could not look\" is not \"it is gone\".",
		Args: cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			root, err := FindRoot()
			if err != nil {
				return err
			}
			path := survivor.Path(root)
			keys := args
			if stale {
				if len(args) > 0 {
					return errors.New("--stale retires every stale acceptance; do not also name keys")
				}
				store, err := survivor.Load(path)
				if err != nil {
					return err
				}
				for _, s := range survivor.StaleAcceptances(filepath.Dir(root), store).Stale {
					keys = append(keys, s.Key)
				}
				if len(keys) == 0 {
					Print("(no stale acceptances to retire)")
					return nil
				}
			}
			if len(keys) == 0 {
				return errors.New("name at least one acceptance key to retire, or pass --stale")
			}
			if err := survivor.Retire(path, keys...); err != nil {
				return err
			}
			Printf("retired %d acceptance(s): %s\n", len(keys), strings.Join(keys, ", "))
			return nil
		},
	}
	c.Flags().BoolVar(&stale, "stale", false, "retire every acceptance whose subject no longer exists")
	return c
}

func survivorList() *cobra.Command {
	var staleOnly, asJSON bool
	c := &cobra.Command{
		Use:   "list",
		Short: "List accepted survivors (--stale for those whose subject is gone)",
		RunE: func(_ *cobra.Command, _ []string) error {
			root, err := FindRoot()
			if err != nil {
				return err
			}
			store, err := survivor.Load(survivor.Path(root))
			if err != nil {
				return err
			}
			entries := store.Accepted
			if staleOnly {
				rec, runs, err := recordedSurvivors(root)
				if err != nil {
					return err
				}
				stale := survivor.StaleAcceptancesAgainst(filepath.Dir(root), store, rec)
				entries = nil
				for _, s := range stale.Stale {
					entries = append(entries, s.Acceptance)
				}
				// Said out loud, before the list. With no run to compare
				// against, or none that measured its file, an acceptance whose
				// source is intact cannot be judged orphaned — and reporting a
				// confident "(no stale acceptances)" would be the answer least
				// distinguishable from having checked.
				if runs == 0 && !asJSON {
					Print("note: no tests.json found — checked source existence only.")
					Print("      An acceptance whose survivor is gone but whose source line remains cannot be seen without a run.")
				} else if !asJSON {
					Printf("checked against %d survivor(s) from %d run(s).\n", len(rec.Observed), runs)
					if n := len(stale.Unmeasured); n > 0 {
						Printf("note: %d acceptance(s) not judged — no recorded run measured their file.\n", n)
					}
				}
			}

			if asJSON {
				// A bare array, never a `# <path>` header line: a `#` line is
				// not JSON and every consumer would have to strip it.
				if entries == nil {
					entries = []survivor.Acceptance{}
				}
				return emitJSON(entries)
			}
			if len(entries) == 0 {
				if staleOnly {
					Print("(no stale acceptances)")
				} else {
					Print("(no accepted survivors)")
				}
				return nil
			}
			Printf("%-18s %-40s %-24s %s\n", "KEY", "FILE:LINE", "OP", "REASON")
			for _, a := range entries {
				reason, err := store.ReasonFor(a)
				if err != nil {
					reason = "(unresolved: " + err.Error() + ")"
				}
				Printf("%-18s %-40s %-24s %s\n", a.Key, fmt.Sprintf("%s:%d", a.File, a.Line), a.Op, reason)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&staleOnly, "stale", false, "only acceptances whose subject no longer exists")
	c.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return c
}

// recordedSurvivors collects every survivor key the recorded runs reported and
// every file they measured, so staleness can ask "is this acceptance's survivor
// still there?" rather than only "does its source line still exist?". The count
// is how many runs were read: zero says nobody has run verify, which is not
// evidence about anything.
//
// Both halves are needed. A key no run reports is gone only if some run measured
// its file; a run that was skipped, failed, or covered other files says nothing.
// Results an earlier run left in LastMeasured count in both, since a later run
// that measured nothing does not undo them.
//
// Every phase's tests.json is read, not just the current phase's: an acceptance
// is repo-wide (that is what makes the drain work across phases), so judging it
// against one phase's run would call it orphaned wherever it did not appear.
//
// A run that cannot be read is an error and is never skipped: it may be the one
// that still reports a survivor the others do not.
func recordedSurvivors(root string) (survivor.Recorded, int, error) {
	rec := survivor.Recorded{Observed: map[string]bool{}, Measured: map[string]bool{}}
	phases, err := phase.List(root)
	if err != nil {
		return survivor.Recorded{}, 0, fmt.Errorf("list the recorded runs: %w", err)
	}
	runs := 0
	for _, id := range phases {
		testsPath, _ := verify.FilePaths(root, id)
		t, err := verify.LoadTests(testsPath)
		if err != nil {
			return survivor.Recorded{}, 0, fmt.Errorf("read the recorded run of phase %s: %w", id, err)
		}
		if t == nil {
			continue
		}
		runs++
		maps.Copy(rec.Measured, verify.MeasuredFiles(t))
		for _, lr := range slices.Concat(t.Languages, t.LastMeasured) {
			if lr.Mutation == nil {
				continue
			}
			for _, m := range lr.Mutation.Surviving {
				if m.Key != "" {
					rec.Observed[m.Key] = true
				}
			}
		}
		for _, m := range t.OutOfScope {
			if m.Key != "" {
				rec.Observed[m.Key] = true
			}
		}
	}
	return rec, runs, nil
}
