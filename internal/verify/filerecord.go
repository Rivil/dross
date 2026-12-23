package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
)

// This file is the per-file record of a mutation leg: what each in-scope file
// scored, and the tree it was measured at. A later run reads it back to keep
// the results of files that have not changed since.

// FileResult is one in-scope file's result in a leg: its five counts, and where
// they came from.
//
// A row means the file was measured, so a file with nothing to mutate has a row
// of zeros. A file the tool left unmeasured has no row, and never an empty one:
// the two would read the same, and only one of them is clean.
type FileResult struct {
	Killed     int `json:"killed"`
	Survived   int `json:"survived"`
	Timeout    int `json:"timeout"`
	Errors     int `json:"errors"`
	NotCovered int `json:"not_covered"`

	// Tree and Commit are the tree the file was measured in and the HEAD it was
	// taken at (treefp.MeasuredTree). Empty when that is not known: outside git,
	// and for a reused report.
	Tree   string `json:"tree,omitempty"`
	Commit string `json:"commit,omitempty"`
	// MeasuredAt is when the run that measured the file started; for a detached
	// run, when it was dispatched. Zero, and left out, for a reused report. A
	// reader comparing times has to take that as unknown, not as long ago.
	MeasuredAt time.Time `json:"measured_at,omitzero"`
	// MeasuredOn is the machine that measured the file, spelled as a leg's is.
	// It is never several. Empty where the row cannot say: for a reused report,
	// and on a row from before the field whose leg does not name one machine.
	// PriorResult.MeasuredOn answers for those too.
	MeasuredOn string `json:"measured_on,omitempty"`
	// Carried is true when an earlier run measured the file and this one kept
	// the result.
	Carried bool `json:"carried,omitempty"`
}

// Origin is what a run knows about its measurement before any tool starts: the
// tree it measures, when, and the settings each tool runs under. It is taken up
// front and stamped on every result, so a file edited while a leg runs is
// recorded with the tree from before the edit.
type Origin struct {
	Commit string
	Tree   string
	// At is when the measurement started. RunMeasured fills a zero one with the
	// run's own start.
	At time.Time
	// Settings is SettingsFingerprints as of the run, by tool name.
	Settings map[string]string
}

// LegResult is a leg that finished, as NewLeg records it.
type LegResult struct {
	Tool string
	// Host is the machine the numbers came from, "" for this one.
	Host string
	// Files are the files the leg kept: handed to it and not excluded.
	Files  []string
	Plan   RangePlan
	Report *mutation.Report
	// Reused says the report was already on disk and the tool was not launched.
	Reused bool
	Wall   time.Duration
}

// NewLeg builds the record of a finished leg, and returns the survivors it
// found outside scope. The attached run and the collect of a detached one both
// go through it, so the two cannot come to record a leg differently.
//
// Nothing of o is stamped on a reused leg. Its report measured the tree, and
// ran under the settings, of some earlier moment nobody wrote down.
func NewLeg(r LegResult, scope *Scope, o Origin) (LanguageRun, []OutOfScopeMutant) {
	if r.Reused {
		o = Origin{}
	}
	language := adapterLanguage(r.Tool)
	kept, dropped := FilterReport(r.Report, scope, language)
	rows, unmeasured := fileResults(r, kept, scope, o)
	return LanguageRun{
		Name:        language,
		Tool:        r.Tool,
		MeasuredOn:  MeasuredOnHost(r.Host),
		Files:       r.Files,
		Mutation:    kept,
		FileResults: rows,
		NotMeasured: unmeasured,
		Settings:    o.Settings[r.Tool],
		Ranges:      r.Plan.Ranges,
		WholeFile:   r.Plan.WholeFile,
		Wall:        r.Wall,
	}, dropped
}

// fileResults is the leg's per-file table, keyed by the scope's form of each
// path whatever the tool called it, and the files that ought to have a row in it
// and do not. The rows add up to kept's aggregates.
//
// The table is nil only when there is no report. A leg that measured none of its files
// has an empty table, which is how a reader tells it from a leg recorded before
// there were tables.
func fileResults(r LegResult, kept *mutation.Report, scope *Scope, o Origin) (rows map[string]FileResult, unmeasured []string) {
	if kept == nil {
		return nil, nil
	}
	host := ""
	if !r.Reused {
		host = MeasuredOnHost(r.Host)
	}
	rows = map[string]FileResult{}
	add := func(file string, st mutation.FileStat) {
		key := rowKey(scope, file)
		row := rows[key]
		row.Tree, row.Commit, row.MeasuredAt, row.MeasuredOn = o.Tree, o.Commit, o.At, host
		row.Killed += st.Killed
		row.Survived += st.Survived
		row.Timeout += st.Timeout
		row.Errors += st.Errors
		row.NotCovered += st.NotCovered
		rows[key] = row
	}
	for file, st := range kept.Files {
		add(file, st)
	}
	mutable := mutableFiles(r.Tool, r.Files, scope)
	if !r.Reused {
		// Not for a reused report: nobody knows whether the run that wrote it was
		// asked about a file it does not name.
		for _, file := range mutable {
			add(file, mutation.FileStat{})
		}
	}
	for _, file := range r.Report.NotMeasured {
		delete(rows, rowKey(scope, file))
	}
	for _, file := range mutable {
		if _, measured := rows[file]; !measured {
			unmeasured = append(unmeasured, file)
		}
	}
	return rows, unmeasured
}

// rowKey is file as FileResults names it: repo-relative, slash-separated and
// without a leading "./". A path that is not in the repo keeps its own name.
func rowKey(scope *Scope, file string) string {
	root := ""
	if scope != nil {
		root = scope.Root
	}
	if key, ok := NormalizePath(root, file); ok {
		return key
	}
	return path.Clean(filepath.ToSlash(file))
}

// mutableFiles is the files of a leg that tool could have measured and scope
// answers for, as row keys, sorted. Test files and fixtures are in a leg's file
// list too, and no result for one of those is not a gap.
func mutableFiles(tool string, files []string, scope *Scope) []string {
	if tool == "gremlins" {
		// The adapter's own rule for what gremlins can mutate. A zero adapter
		// derives its steps from the paths alone, and reads and runs nothing. It
		// refuses only a package that looks like a flag, which a leg that ran
		// cannot hold.
		steps, _ := (&mutation.Gremlins{}).DetachSteps(files)
		files = nil
		for _, s := range steps {
			files = append(files, s.Files...)
		}
	}
	var out []string
	for _, f := range files {
		if IsTestdataPath(f) || (scope != nil && !scope.Contains(f)) {
			continue
		}
		out = append(out, rowKey(scope, f))
	}
	sort.Strings(out)
	return out
}

// notMeasuredFindings is one FLAG for each file the leg's tool left unmeasured.
// Such a file adds nothing to the counts, so without this it reads as clean.
func notMeasuredFindings(lr LanguageRun) []Finding {
	var out []Finding
	for _, f := range lr.NotMeasured {
		out = append(out, Finding{
			Severity: "FLAG",
			Text: fmt.Sprintf("%s did not measure %s: it has no result there, so the score leaves the file out "+
				"and any survivors in it are unknown", lr.Tool, f),
		})
	}
	return out
}

// MeasuredFiles is the files t holds a measurement of, results kept from
// earlier runs included, in the form rows are keyed by. A leg recorded before
// there were per-file results answers with its whole file list; a failed leg,
// having measured nothing, with none.
func MeasuredFiles(t *Tests) map[string]bool {
	out := map[string]bool{}
	eachMeasuredLeg(t, func(lr *LanguageRun) {
		if lr.FileResults == nil {
			for _, f := range lr.Files {
				out[rowKey(t.Scope, f)] = true
			}
			return
		}
		for f := range lr.FileResults {
			out[f] = true
		}
	})
	return out
}

// PriorResult is one file's recorded result and the leg that holds it, which is
// where the file's survivors, its ranges and the settings are.
type PriorResult struct {
	Row FileResult
	Leg *LanguageRun
}

// MeasuredOn is where the file was measured: the host its row names, or what its
// leg says when the row names none. The leg's answer may be several machines, one
// of which it was.
func (r PriorResult) MeasuredOn() string {
	if r.Row.MeasuredOn != "" {
		return r.Row.MeasuredOn
	}
	return r.Leg.MeasuredOn
}

// PriorResults is the newest result t holds for each file, from its legs and
// from what earlier runs left in LastMeasured. Between two of the same age the
// leg's wins. A leg without per-file results has none to give.
func PriorResults(t *Tests) map[string]PriorResult {
	out := map[string]PriorResult{}
	eachMeasuredLeg(t, func(lr *LanguageRun) {
		for f, row := range lr.FileResults {
			if was, ok := out[f]; !ok || row.MeasuredAt.After(was.Row.MeasuredAt) {
				out[f] = PriorResult{Row: row, Leg: lr}
			}
		}
	})
	return out
}

// eachMeasuredLeg hands f every leg of t that did not fail: the run's own
// first, then the ones in LastMeasured.
func eachMeasuredLeg(t *Tests, f func(*LanguageRun)) {
	if t == nil {
		return
	}
	for _, legs := range [][]LanguageRun{t.Languages, t.LastMeasured} {
		for i := range legs {
			if legs[i].Error == "" && legs[i].Mutation != nil {
				f(&legs[i])
			}
		}
	}
}

// SettingsFingerprints identifies the [mutation] settings each tool runs under,
// by tool name. A tool's fingerprint covers its own table and nothing else, so
// changing one tool's settings leaves the others' results usable. Every tool
// has one, with or without settings: a result with no fingerprint is one whose
// settings are unknown.
//
// The adapters allowlist is in none of them. It decides whether a tool runs,
// not what it finds.
func SettingsFingerprints(m project.Mutation) map[string]string {
	return map[string]string{
		"gremlins":    settingsFingerprint(m.Gremlins),
		"stryker":     settingsFingerprint(m.Stryker),
		"stryker-net": settingsFingerprint(struct{}{}),
	}
}

// settingsFingerprint hashes a settings table as JSON, where an unset key is
// left out: a setting added to dross later moves nothing until it is used.
func settingsFingerprint(table any) string {
	b, _ := json.Marshal(table) // never fails: the tables hold strings and numbers
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
