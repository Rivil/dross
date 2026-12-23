package mutation

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Reading results out of the log of a gremlins leg that did not end well.
//
// The log says what gremlins printed and never that it was done with a file, so
// a file counts as finished only when the log has a result for every mutant its
// source holds.

// salvageWindow is how much of the end of a leg is not believed. A host on its
// way down kills tests, and gremlins takes a test that was killed for a mutant
// that was caught, or for one that survived.
const salvageWindow = 120 * time.Second

// LogSalvage is what SalvageLog judges.
type LogSalvage struct {
	Log GremlinsLog
	// Steps is what the leg was dispatched to do.
	Steps []PackageStep
	// Source returns what a project-relative path held in the tree the leg
	// measured. ok is false when that tree has no such file.
	Source func(file string) (src []byte, ok bool, err error)
	// CutShort is whether the leg stopped before it had run all its packages: it
	// died, or it ended early. Whatever stopped it may have spoiled the results
	// just before, whichever package they are in.
	CutShort bool
}

// Salvaged is what a log is good for.
type Salvaged struct {
	// Report holds the finished files and nothing else, as Collect would have
	// reported them with KeepUncovered. It is never nil.
	Report *Report
	// Finished has the finished files in the order the steps have them, those
	// with no mutants included, which Report cannot show.
	Finished []string
	// Unfinished has every other file the leg was handed.
	Unfinished []UnfinishedFile
}

// UnfinishedFile is a file whose results cannot be used.
type UnfinishedFile struct {
	File string
	// Reason says why, to follow the file's name.
	Reason string
}

// SalvageLog finds the files a leg finished, by its log.
//
// A file is finished when, in every step that mutated it, each of its mutants has
// one result, and all of them can be believed. That holds for a package that
// ended with a report too: the log is the only evidence read here.
//
// A result can be believed when a mark after it says it was written before the
// window at the end. In a leg that was cut short the window ends at the last mark
// and covers all packages. Otherwise only a package that failed has one, and it
// is that package's own.
//
// The marks are the host's wall clock. A clock set back makes results look later
// than they were, which costs files. One set forward by more than the window,
// just before the end, would do the opposite, and is not noticed.
//
// A project gremlins config can change which mutants there are, and what is
// printed about them. The sources then no longer say what to expect, so a package
// counts only when it ended with a report and gremlins' own totals agree with
// the lines above them.
func SalvageLog(in LogSalvage) Salvaged {
	configured := in.configured()
	legs := make([]stepLog, len(in.Steps))
	for i, s := range in.Steps {
		legs[i] = in.readStep(s.Package, configured)
	}

	out := Salvaged{Report: &Report{Tool: "gremlins"}}
	finished := map[string]bool{}
	for _, s := range in.Steps {
		for _, f := range s.Files {
			f = cleanRel(f)
			if _, seen := finished[f]; seen {
				continue
			}
			why := in.judge(f, legs, configured)
			finished[f] = why == ""
			if why == "" {
				out.Finished = append(out.Finished, f)
			} else {
				out.Unfinished = append(out.Unfinished, UnfinishedFile{File: f, Reason: why})
			}
		}
	}

	lines := &constLineCache{read: func(file string) ([]byte, error) {
		src, ok, err := in.Source(file)
		if err == nil && !ok {
			err = fmt.Errorf("%s is not in the measured tree", file)
		}
		return src, err
	}}
	for i, s := range in.Steps {
		rep := legs[i].raw(s, finished).toReport()
		RePrefixGremlinsFiles(rep, s.Package)
		dropInapplicable(rep, lines)
		mergeInto(out.Report, rep)
	}
	return out
}

// configured reports whether the measured tree has a project gremlins config.
// One that cannot be looked for may be there.
func (in LogSalvage) configured() bool {
	return slices.ContainsFunc(GremlinsConfigNames, func(name string) bool {
		_, ok, err := in.Source(name)
		return ok || err != nil
	})
}

// judge says why file is not finished, or "".
func (in LogSalvage) judge(file string, legs []stepLog, configured bool) string {
	src, ok, err := in.Source(file)
	if err != nil {
		return "its measured source could not be read: " + err.Error()
	}
	if !ok {
		return "it is not in the measured tree"
	}
	sites, err := SourceSites(file, src)
	if err != nil {
		return "its measured source could not be read: " + err.Error()
	}
	for i, s := range in.Steps {
		if !s.mutates(file) {
			continue
		}
		if why := legs[i].judge(file, sites, configured); why != "" {
			return why
		}
	}
	return ""
}

// mutates reports whether the step mutates file. A whole-package step takes in
// every directory below its own, so two steps can mutate the same file.
func (s PackageStep) mutates(file string) bool {
	if s.scope.regex != "" {
		return slices.ContainsFunc(s.Files, func(f string) bool { return cleanRel(f) == file })
	}
	dir := cleanRel(s.Package)
	return dir == "." || strings.HasPrefix(path.Dir(file)+"/", dir+"/")
}

// stepLog is one step's part of the log.
type stepLog struct {
	// why is set when nothing in it can be used.
	why string
	// results are by project-relative file, in log order.
	results map[string][]stepResult
	// clean is whether the package ended with exit code 0, and believed whether
	// any result in it can be believed. Either is proof that gremlins got as far
	// as looking at the package's files.
	clean, believed bool
}

type stepResult struct {
	*LogResult
	late bool // too close to the end to be believed
}

// mutationErrorRe is gremlins saying that a mutant was not put into its copy of
// the sources, or not taken out again. That copy is used for later mutants, so
// from then on a result can be about more than the mutant it names.
var mutationErrorRe = regexp.MustCompile(`failed to (?:apply|restore) mutation at `)

// readStep reads pkg's part of the log.
func (in LogSalvage) readStep(pkg string, configured bool) stepLog {
	var section *LogSection
	for i := range in.Log.Sections {
		if in.Log.Sections[i].Package != pkg {
			continue
		}
		if section != nil {
			return stepLog{why: "its package is in the log more than once"}
		}
		section = &in.Log.Sections[i]
	}
	if section == nil {
		return stepLog{why: "its package was never started"}
	}
	if configured {
		if !section.Closed || !section.Reported {
			return stepLog{why: "its package did not end with a report, and the project's gremlins config may change what to expect of it"}
		}
		if !section.summaryAgrees() {
			return stepLog{why: "its package's results in the log are not the ones gremlins counted"}
		}
	}

	st := stepLog{results: map[string][]stepResult{}, clean: section.Closed && section.ExitCode == 0}
	late := in.lateIn(section)
	for _, e := range section.Entries {
		if e.Result == nil {
			if mutationErrorRe.MatchString(e.Text) {
				break
			}
			continue
		}
		r := stepResult{LogResult: e.Result, late: late(e)}
		file := cleanRel(inPackage(pkg, e.Result.File))
		st.results[file] = append(st.results[file], r)
		st.believed = st.believed || !r.late
	}
	return st
}

// lateIn returns the test for whether a line of section s is in the window at
// the end. A line is as late as the first mark after it, and in the window when
// there is none.
//
// The end of a package that failed in a leg that went on is taken to be the first
// mark after its last line, which is the earliest it can have been.
func (in LogSalvage) lateIn(s *LogSection) func(LogEntry) bool {
	marks := in.Log.Marks
	end := len(marks) - 1
	if !in.CutShort {
		failed := !s.Closed || (s.ExitCode != 0 && !s.Reported)
		if !failed || len(s.Entries) == 0 {
			return func(LogEntry) bool { return false }
		}
		end = min(end, s.Entries[len(s.Entries)-1].Mark+1)
	}
	return func(e LogEntry) bool {
		next := e.Mark + 1
		return next > end || marks[next].After(marks[end].Add(-salvageWindow))
	}
}

// summaryRe is one total in the summary gremlins ends a package with.
var summaryRe = regexp.MustCompile(`(Killed|Lived|Not covered|Timed out|Not viable|Skipped): (\d+)`)

// summaryAgrees reports whether every total gremlins printed is there, and is the
// number of lines the section has with that status. It is not when a config
// silenced the results, all of them or those of one status.
func (s *LogSection) summaryAgrees() bool {
	lines := map[string]int{}
	totals := map[string]int{}
	for _, e := range s.Entries {
		if e.Result != nil {
			lines[e.Result.Status]++
			continue
		}
		for _, m := range summaryRe.FindAllStringSubmatch(e.Text, -1) {
			n, err := strconv.Atoi(m[2])
			if err != nil {
				return false
			}
			totals[strings.ToUpper(m[1])] = n
		}
	}
	for _, status := range []string{"KILLED", "LIVED", "NOT COVERED", "TIMED OUT", "NOT VIABLE", "SKIPPED"} {
		if n, ok := totals[status]; !ok || n != lines[status] {
			return false
		}
	}
	return true
}

// judge says why the step has not finished file, whose source holds sites, or "".
func (st stepLog) judge(file string, sites []Site, configured bool) string {
	if st.why != "" {
		return st.why
	}
	results := st.results[file]
	if len(sites) == 0 && len(results) == 0 {
		if st.clean || st.believed {
			return ""
		}
		return "its package failed before any result that can be believed"
	}

	type mutant struct {
		op           string
		line, column int
	}
	expected := map[mutant]bool{}
	for _, s := range sites {
		expected[mutant{s.Op, s.Line, s.Column}] = true
	}
	seen := map[mutant]bool{}
	late, untried := 0, 0
	for _, r := range results {
		m := mutant{r.Type, r.Line, r.Column}
		if !configured && !expected[m] {
			return fmt.Sprintf("the log has a result for %s, where its source has no such mutant", PosLabel(file, r.Line, r.Column))
		}
		if seen[m] {
			return fmt.Sprintf("the log has two results for the mutant at %s", PosLabel(file, r.Line, r.Column))
		}
		seen[m] = true
		switch {
		case r.Status == "SKIPPED" || r.Status == "RUNNABLE":
			untried++
		case r.late:
			late++
		}
	}
	switch missing := len(expected) - len(seen); {
	case untried > 0:
		return fmt.Sprintf("%d of its mutants were not tried", untried)
	case configured && len(results) == 0:
		return "it holds mutants and has no result"
	case !configured && missing > 0:
		return fmt.Sprintf("%d of its %d mutants have no result", missing, len(expected))
	case late > 0:
		return fmt.Sprintf("%d of its results came in the last %s, when a test can fail for other reasons", late, salvageWindow)
	}
	return ""
}

// raw is the step's results for the finished files, as gremlins' own report would
// have them.
func (st stepLog) raw(s PackageStep, finished map[string]bool) *gremlinsReport {
	raw := &gremlinsReport{}
	for file, results := range st.results {
		if !finished[file] || !s.mutates(file) {
			continue
		}
		f := gremlinsFile{Filename: results[0].File}
		for _, r := range results {
			f.Mutations = append(f.Mutations, r.gremlinsMutation)
		}
		raw.Files = append(raw.Files, f)
	}
	slices.SortFunc(raw.Files, func(a, b gremlinsFile) int { return strings.Compare(a.Filename, b.Filename) })
	return raw
}
