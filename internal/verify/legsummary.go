package verify

import (
	"cmp"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"sort"

	"github.com/Rivil/dross/internal/mutation"
)

// LegLines are the lines printed beneath a mutation leg's counts line: one row
// per package (the directory of each file in Mutation.Files) and then each
// in-scope survivor as file:line:column (OP), grouped by file. They replace the tool's own
// per-mutant stream, which goes to the run log, so the conversation still sees
// where the score came from and what is left to answer for.
//
// Survived counts NOT COVERED mutants too, the way the leg line and tests.json
// count it, so each column sums to the leg's own total. A leg that failed or
// has no report gets no lines: its counts line already says so.
//
// Between the two, a leg holding carried results lists the files it re-measured
// and the ones it carried, each with the tree it was measured at.
func LegLines(lr LanguageRun) []string {
	m := lr.Mutation
	if lr.Error != "" || m == nil {
		return nil
	}
	rows := map[string]mutation.FileStat{}
	for file, st := range m.Files {
		dir := path.Dir(filepath.ToSlash(file))
		r := rows[dir]
		r.Killed += st.Killed
		r.Survived += st.Survived
		r.NotCovered += st.NotCovered
		r.Timeout += st.Timeout
		rows[dir] = r
	}
	dirs := make([]string, 0, len(rows))
	for d := range rows {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	var out []string
	for _, d := range dirs {
		r := rows[d]
		out = append(out, fmt.Sprintf("    %s: killed=%d survived=%d (not_covered=%d) timeout=%d",
			d, r.Killed, r.Survived, r.NotCovered, r.Timeout))
	}
	if hasCarried(lr) {
		measured, carried := fileSources(lr)
		out = append(out, sourceLines("re-measured", measured)...)
		out = append(out, sourceLines("carried", carried)...)
	}
	return append(out, survivorLines(m.Surviving)...)
}

// hasCarried reports whether any of the leg's results came from an earlier run.
func hasCarried(lr LanguageRun) bool {
	for _, row := range lr.FileResults {
		if row.Carried {
			return true
		}
	}
	return false
}

// carries reports whether the leg's result for file came from an earlier run.
func (lr LanguageRun) carries(scope *Scope, file string) bool {
	return lr.FileResults[rowKey(scope, file)].Carried
}

// fileSources lists the leg's files with a result, split into the ones its run
// measured and the ones it carried, as "file — tree" and sorted. The tree is
// each row's own: carried files need not share one.
func fileSources(lr LanguageRun) (measured, carried []string) {
	for f, row := range lr.FileResults {
		tree := row.Tree
		if tree == "" {
			tree = "tree not recorded"
		}
		if label := f + " — " + tree; row.Carried {
			carried = append(carried, label)
		} else {
			measured = append(measured, label)
		}
	}
	sort.Strings(measured)
	sort.Strings(carried)
	return measured, carried
}

// sourceLines is one fileSources list under a heading that counts it, and
// nothing for an empty one.
func sourceLines(heading string, files []string) []string {
	if len(files) == 0 {
		return nil
	}
	out := []string{fmt.Sprintf("    %s (%d):", heading, len(files))}
	for _, f := range files {
		out = append(out, "      "+f)
	}
	return out
}

// survivorLabel names one survivor the way every list of them prints it:
// file:line:column (OP), or file:line (OP) when no column is recorded.
func survivorLabel(file string, line, column int, op string) string {
	return fmt.Sprintf("%s (%s)", mutation.PosLabel(file, line, column), op)
}

// survivorLines lists the survivors sorted by file, line, column and operator,
// marking each one no test ever executed, and saying why where no test could.
// Rows equal in all four are mutants the reader cannot tell apart (Stryker
// tries several replacements at one position), so they share an entry marked
// ×N. The header counts mutants, not entries, so it agrees with the leg's own
// survived count.
func survivorLines(ms []mutation.Mutant) []string {
	type site struct {
		file   string
		line   int
		column int
		op     string
	}
	count := map[site]int{}
	// An entry is NOT COVERED only when every mutant folded into it is: one
	// that a test ran and missed makes it a test gap, not a blind spot.
	notCovered := map[site]bool{}
	// Likewise uncoverable only when every one of them is.
	noBlock := map[site]bool{}
	for _, m := range ms {
		s := site{filepath.ToSlash(m.File), m.Line, m.Column, m.Op}
		notCovered[s] = m.NotCovered && (count[s] == 0 || notCovered[s])
		noBlock[s] = m.Placement == mutation.PlacementNoBlock && (count[s] == 0 || noBlock[s])
		count[s]++
	}
	sites := make([]site, 0, len(count))
	for s := range count {
		sites = append(sites, s)
	}
	slices.SortFunc(sites, func(a, b site) int {
		return cmp.Or(
			cmp.Compare(a.file, b.file),
			cmp.Compare(a.line, b.line),
			cmp.Compare(a.column, b.column),
			cmp.Compare(a.op, b.op),
		)
	})
	out := make([]string, 0, len(sites)+1)
	if len(ms) > 0 {
		out = append(out, fmt.Sprintf("    survivors (%d):", len(ms)))
	}
	for _, s := range sites {
		l := "      " + survivorLabel(s.file, s.line, s.column, s.op)
		if n := count[s]; n > 1 {
			l += fmt.Sprintf(" ×%d", n)
		}
		if notCovered[s] {
			l += " NOT COVERED"
		}
		if noBlock[s] {
			l += " — no coverage block, so no test can kill it"
		}
		out = append(out, l)
	}
	return out
}
