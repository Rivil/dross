package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
	"github.com/Rivil/dross/internal/verify"
)

// A phase is verified once straight through, and then again with runs that die on
// the way. The dispatches, the jobs, the log and the fetches are the real ones, on
// a fake host. Only gremlins and the host's clock are stand-ins.

// resumeHosts is a repo and two hosts whose gremlins dies where it is told to.
type resumeHosts struct {
	t       *testing.T
	dir, id string
	h       *remotetest.FakeHost
	// whole has a leg mutate whole packages, as a project gremlins config that sets
	// exclude-files does.
	whole bool
	// host is the one that is granted.
	host string
}

// resumeAnswers is what gremlins finds in each file, in the order its source has the
// mutants.
var resumeAnswers = map[string][2]string{
	"other/c.go": {"NOT COVERED", "KILLED"},
	"other/d.go": {"TIMED OUT", "NOT VIABLE"},
	"pkg/a.go":   {"KILLED", "LIVED"},
	"pkg/b.go":   {"KILLED", "LIVED"},
	"other/m.go": {"LIVED", "KILLED"},
	"pkg/n.go":   {"LIVED", "KILLED"},
}

// resumeNeighbours were there before the phase, which does not touch them.
var resumeNeighbours = []string{"other/m.go", "pkg/n.go"}

// resumeFiles is the files of the phase, in the order they are measured.
var resumeFiles = []string{"other/c.go", "other/d.go", "pkg/a.go", "pkg/b.go"}

// stubGremlins prints a result line a minute and writes its report at the end, as
// gremlins does. It names each point it gets to, and dies at the one in $root/death,
// with everything else of its run. "lie <file> <n>" is the host going down under
// mutant n: its test is killed, and gremlins takes that for a kill.
//
// Any other death comes long after the last result, so that the result is believed.
const stubGremlins = `
here=$(pwd); id=$(basename "$(dirname "$here")")
run="$here/../../../../dross/.dross-runs/$id"
excluded=
while [ $# -gt 0 ]; do
  case "$1" in --output) out=$2; shift ;; --exclude-files) excluded=$2; shift ;; ./*) pkg=${1#./} ;; esac
  shift
done
tick() {
  now=$(($(cat "$root/clock") + $1)); echo "$now" > "$root/clock.new"; mv "$root/clock.new" "$root/clock"
  : > "$root/tick"
  n=0
  until grep -q " beat $now\$" "$run/log"; do
    n=$((n+1)); if [ $n -gt 3000 ]; then echo "no beat came"; exit 97; fi
    sleep 0.01
  done
}
die() { kill -9 -- "-$(cat "$run/self")"; exit 98; }
at() { if [ "$(cat "$root/death")" = "$1" ]; then tick 500; die; fi; }

at "start $pkg"
echo "Gathering coverage... done"
files=; all=
for f in "$root/answers/$pkg"/*.go; do
  name=$(basename "$f")
  case "$excluded" in *"${name%.go}\\.go"*) continue ;; esac
  rows=; i=0
  while IFS='|' read -r status op line column; do
    i=$((i+1))
    if [ "$(cat "$root/death")" = "lie $pkg/$name $i" ]; then
      tick 500
      printf '%12s %s at %s:%s:%s\n' KILLED "$op" "$name" "$line" "$column"
      tick 5
      die
    fi
    printf '%12s %s at %s:%s:%s\n' "$status" "$op" "$name" "$line" "$column"
    tick 60
    at "after $pkg/$name $i"
    rows="$rows${rows:+,}{\"type\":\"$op\",\"status\":\"$status\",\"line\":$line,\"column\":$column}"
    all="$all$status
"
  done < "$f"
  files="$files${files:+,}{\"file_name\":\"$name\",\"mutations\":[$rows]}"
done
total() { printf '%s' "$all" | grep -c "^$1\$"; }
echo "Killed: $(total KILLED), Lived: $(total LIVED), Not covered: $(total 'NOT COVERED')"
echo "Timed out: $(total 'TIMED OUT'), Not viable: $(total 'NOT VIABLE'), Skipped: 0"
printf '{"go_module":"example.com/x","elapsed_time":60,"files":[%s]}' "$files" > "$out"
at "report $pkg"
exit 0
`

func newResumeHosts(t *testing.T, id string, whole bool) *resumeHosts {
	t.Helper()
	r := &resumeHosts{t: t, id: id, whole: whole}
	r.dir = carryRepo(t, id, resumeFiles...)
	// The neighbours go in below the phase, whose diff then does not have them.
	branch := mustGit(t, r.dir, "symbolic-ref", "--short", "HEAD")
	mustGit(t, r.dir, "stash", "-q", "-u")
	mustGit(t, r.dir, "checkout", "-q", "base")
	for _, f := range resumeNeighbours {
		writeScopeFile(t, r.dir, f, carrySource(f, "1 > 0"))
		mustGit(t, r.dir, "add", f)
	}
	mustGit(t, r.dir, "commit", "-qm", "the neighbours")
	mustGit(t, r.dir, "checkout", "-q", branch)
	mustGit(t, r.dir, "merge", "-q", "--no-edit", "base")
	mustGit(t, r.dir, "stash", "pop", "-q")
	writeScopeFile(t, r.dir, ".gitignore", "/reports/\n")
	if whole {
		writeScopeFile(t, r.dir, ".gremlins.yaml", "unleash:\n  exclude-files:\n    - generated\n")
	}

	r.h = remotetest.New(t)
	r.standIns()
	r.answers()
	r.set("clock", "1700000000")
	r.set("death", "")

	prev, status, spawn := configuredAdaptersFn, detachStatus, detachSpawn
	t.Cleanup(func() { configuredAdaptersFn, detachStatus, detachSpawn = prev, status, spawn })
	if runtime.GOOS == "darwin" {
		// /dev/fd/9 is not the file it has open there, so no lock ever looks held.
		// This is true of any file there is.
		detachSpawn = func(tg remote.Target, script string) (string, error) {
			return spawn(tg, strings.ReplaceAll(script, "-ef /dev/fd/9", "-nt /dev/null/none"))
		}
	}
	configuredAdaptersFn = func(*project.Project, string, bool, string, remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		tgt := &remote.Target{Host: r.host, Workdir: filepath.Join(r.h.Root, "srv", r.host, "dross")}
		if err := os.MkdirAll(tgt.Workdir, 0o755); err != nil {
			return nil, mutationTuning{}, err
		}
		g := &mutation.Gremlins{ProjectRoot: r.dir, Workers: 3, FileScoped: !whole, KeepUncovered: true, Remote: tgt}
		return []mutation.Adapter{g}, mutationTuning{Target: tgt}, nil
	}
	// With no /proc the host cannot say that a process is gone.
	detachStatus = func(tg remote.Target, runDir string) (remote.RunStatus, error) {
		st, err := status(tg, runDir)
		if err == nil && !st.HasExit && st.Liveness == remote.LivenessUnknown && st.PID > 0 &&
			exec.Command("kill", "-0", strconv.Itoa(st.PID)).Run() != nil {
			st.Liveness = remote.LivenessDead
		}
		return st, err
	}
	return r
}

// during has r report to the subtest t until it ends.
func (r *resumeHosts) during(t *testing.T) {
	was := r.t
	r.t = t
	t.Cleanup(func() { r.t = was })
}

func (r *resumeHosts) set(name, body string) {
	r.t.Helper()
	mustWrite(r.t, filepath.Join(r.h.Root, name), body)
}

// standIns puts the tools of both hosts on PATH. The clock is a file, and the beats
// of a run come when its gremlins asks for one instead of every ten seconds.
func (r *resumeHosts) standIns() {
	r.t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		r.t.Fatal(err)
	}
	tool := func(name, body string) {
		r.h.Tool(r.t, name, "#!"+bash+"\nroot='"+r.h.Root+"'\n"+body)
	}
	for _, name := range []string{"date", "sleep"} {
		real, err := exec.LookPath(name)
		if err != nil {
			r.t.Fatal(err)
		}
		body := `if [ "$*" = +%s ]; then exec cat "$root/clock"; fi` + "\n"
		if name == "sleep" {
			body = `if [ "$1" = 10 ]; then
n=0; while [ $n -lt 6000 ] && ! rm "$root/tick" 2>/dev/null; do n=$((n+1)); '` + real + `' 0.01; done; exit 0
fi` + "\n"
		}
		tool(name, body+"exec '"+real+"' \"$@\"\n")
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		perl, err := exec.LookPath("perl")
		if err != nil {
			r.t.Skip("neither setsid nor perl is on PATH, so no job can lead a group of its own")
		}
		tool("setsid", "exec '"+perl+`' -e 'use POSIX (); POSIX::setsid(); exec @ARGV' "$@"`+"\n")
	}
	tool("gremlins", stubGremlins)

	// The fake host has one name. These two are both it, in workdirs of their own.
	for name, body := range map[string]string{
		"ssh": `case "$1" in helicon|anachryon) shift; set -- ` + remotetest.HostName + ` "$@" ;; esac` + "\n",
		"rsync": `n=$#; for a in "$@"; do
case "$a" in helicon:*|anachryon:*) a=` + remotetest.HostName + `:${a#*:} ;; esac
set -- "$@" "$a"
done
shift "$n"` + "\n",
	} {
		shim := filepath.Join(r.h.Bin, name)
		if err := os.Rename(shim, shim+"-shim"); err != nil {
			r.t.Fatal(err)
		}
		tool(name, body+"exec '"+shim+"-shim' \"$@\"\n")
	}
}

// answers has the stub find resumeAnswers, at the places the sources really have
// mutants.
func (r *resumeHosts) answers() {
	r.t.Helper()
	for file, statuses := range resumeAnswers {
		sites, err := mutation.SourceSites(filepath.Base(file), []byte(mustRead(r.t, filepath.Join(r.dir, file))))
		if err != nil || len(sites) != len(statuses) {
			r.t.Fatalf("fixture: %s has the sites %v (%v), want %d", file, sites, err, len(statuses))
		}
		var rows strings.Builder
		for i, s := range sites {
			fmt.Fprintf(&rows, "%s|%s|%d|%d\n", statuses[i], s.Op, s.Line, s.Column)
		}
		r.set(filepath.Join("answers", file), rows.String())
	}
}

// dispatch has host run a verify --detach that dies at death, or gets to its end
// when that is empty, and waits for it. The run is nil when nothing was dispatched.
func (r *resumeHosts) dispatch(host, death string) (*localstore.DetachedRun, string) {
	r.t.Helper()
	r.host = host
	r.set("death", death)
	out := carryVerify(r.t, r.id, "--detach")
	rec, err := findDetachedRun(filepath.Join(r.dir, RootDirName), r.dir, r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	if rec == nil {
		return nil, out
	}
	waitFor(r.t, "run "+rec.RunID+" to end", func() bool {
		st, err := detachStatus(remote.Target{Host: rec.Host, Workdir: rec.Workdir}, rec.RunDir)
		if err != nil {
			r.t.Fatal(err)
		}
		if st.HasExit && death != "" {
			r.t.Fatalf("the run was to die at %q, and got to its end:\n%s", death,
				mustRead(r.t, filepath.Join(rec.Workdir, rec.RunDir, "log")))
		}
		return st.HasExit || st.Liveness == remote.LivenessDead && !st.GroupLeft
	})
	return rec, out
}

// resumeRecord is a phase's two files as they are on disk, and tests.json as dross
// reads it.
type resumeRecord struct {
	tests        *verify.Tests
	json, inTOML map[string]any
}

// record takes the phase's record away, so that the next verify starts from none.
func (r *resumeHosts) record() resumeRecord {
	r.t.Helper()
	var out resumeRecord
	out.tests, _ = carryRecord(r.t, r.dir, r.id)
	testsPath, tomlPath := verify.FilePaths(filepath.Join(r.dir, RootDirName), r.id)
	if err := json.Unmarshal([]byte(mustRead(r.t, testsPath)), &out.json); err != nil {
		r.t.Fatal(err)
	}
	if _, err := toml.Decode(mustRead(r.t, tomlPath), &out.inTOML); err != nil {
		r.t.Fatal(err)
	}
	for _, p := range []string{testsPath, tomlPath} {
		if err := os.Remove(p); err != nil {
			r.t.Fatal(err)
		}
	}
	return out
}

// mayDiffer is every field in which a resumed record and an uninterrupted one of the
// same sources may say something else. Anything not named here has to be the same.
var mayDiffer = []string{
	"generated_at",
	"carried", "tree", "commit", "measured_at", "measured_on",
	"measured", // verify.toml's list of what was measured again
}

func withoutFields(v any, fields []string) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range v {
			if !slices.Contains(fields, k) {
				out[k] = withoutFields(val, fields)
			}
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = withoutFields(v[i], fields)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = withoutFields(v[i], fields)
		}
		return out
	}
	return v
}

func wantSameFields(t *testing.T, what string, got, want map[string]any) {
	t.Helper()
	g, w := withoutFields(got, mayDiffer), withoutFields(want, mayDiffer)
	if !reflect.DeepEqual(g, w) {
		gj, gerr := json.MarshalIndent(g, "", " ")
		wj, werr := json.MarshalIndent(w, "", " ")
		if err := errors.Join(gerr, werr); err != nil {
			t.Fatalf("%s of the resumed run differs, and could not be printed: %v", what, err)
		}
		t.Errorf("%s of the resumed run is\n%s\nwant the uninterrupted one's\n%s", what, gj, wj)
	}
}

// withoutNeighbour is the record without the out_of_scope row of file, and without what
// verify.toml says of that row: a survivor, a flag, and one in the count of its note.
// A package that is reused in full leaves its neighbours' rows out (locked
// neighbour_survivors).
func (rec resumeRecord) withoutNeighbour(t *testing.T, file string) resumeRecord {
	t.Helper()
	out := resumeRecord{tests: rec.tests, json: maps.Clone(rec.json), inTOML: maps.Clone(rec.inTOML)}
	isOf := func(row map[string]any) bool { return row["file"] == file }

	rows, _ := rec.json["out_of_scope"].([]any)
	left := slices.DeleteFunc(slices.Clone(rows), func(row any) bool { return isOf(row.(map[string]any)) })
	survivors, _ := rec.inTOML["survivor"].([]map[string]any)
	leftSurvivors := slices.DeleteFunc(slices.Clone(survivors), isOf)
	flag := "out-of-scope survivor: " + file + ":"
	was, now := fmt.Sprintf("filtered %d out-of-scope", len(rows)), fmt.Sprintf("filtered %d out-of-scope", len(left))
	flags, notes := 0, 0
	var findings []map[string]any
	all, _ := rec.inTOML["finding"].([]map[string]any)
	for _, f := range all {
		text, _ := f["text"].(string)
		if strings.Contains(text, flag) {
			flags++
			continue
		}
		if strings.Contains(text, was) {
			notes++
			f = maps.Clone(f)
			f["text"] = strings.Replace(text, was, now, 1)
		}
		findings = append(findings, f)
	}
	if len(rows) != len(resumeNeighbours) || len(left) != len(rows)-1 || len(leftSurvivors) != len(survivors)-1 || flags != 1 || notes != 1 {
		t.Fatalf("fixture: want %s once in each place, and another neighbour beside it:\n%v\n%v\n%v", file, rows, survivors, all)
	}
	out.json["out_of_scope"], out.inTOML["survivor"], out.inTOML["finding"] = left, leftSurvivors, findings
	return out
}

// wantRowsOf checks that each file's row is from the run it should be: by has that
// run's index in runs.
func wantRowsOf(t *testing.T, tests *verify.Tests, runs []*localstore.DetachedRun, by [4]int) {
	t.Helper()
	for i, f := range resumeFiles {
		row, run := rowOf(tests, f), runs[by[i]]
		if row.Tree != run.MeasuredTree || row.Commit != run.MeasuredCommit || !row.MeasuredAt.Equal(run.DispatchedAt) || row.MeasuredOn != run.Host {
			t.Errorf("%s = %+v, want it measured by run %d: %s at %v on %s", f, row, by[i], run.MeasuredTree, run.DispatchedAt, run.Host)
		}
		if reused := by[i] != len(runs)-1; row.Carried != reused {
			t.Errorf("%s: carried is %v, want %v", f, row.Carried, reused)
		}
	}
}

// TestResumedRunRecordsWhatAnUninterruptedOneDoes, wherever the run died, and however
// often.
//
// In the case of the lie, b.go has a result for each mutant when its run dies, and the
// last is wrong: that mutant survives. Were it believed, the record would lose a
// survivor.
func TestResumedRunRecordsWhatAnUninterruptedOneDoes(t *testing.T) {
	for _, whole := range []bool{false, true} {
		name := "file-scoped"
		if whole {
			name = "whole packages"
		}
		t.Run(name, func(t *testing.T) {
			r := newResumeHosts(t, "equalresume", whole)
			r.dispatch("helicon", "")
			collectCapturing(t, r.id)
			straight := r.record()
			var survivors []string
			for _, m := range straight.tests.Languages[0].Mutation.Surviving {
				survivors = append(survivors, fmt.Sprintf("%s:%d %s", m.File, m.Line, m.Op))
			}
			slices.Sort(survivors)
			// The same in both modes.
			if want := []string{"other/c.go:3 CONDITIONALS_BOUNDARY", "pkg/a.go:3 CONDITIONALS_NEGATION", "pkg/b.go:3 CONDITIONALS_NEGATION"}; !slices.Equal(survivors, want) {
				t.Fatalf("the phase's survivors are %q, want %q", survivors, want)
			}

			for _, tc := range []struct {
				name   string
				deaths []string
				// by is the run each of resumeFiles is measured by in the end.
				by, byWhole [4]int
			}{
				{"in coverage", []string{"start other"}, [4]int{1, 1, 1, 1}, [4]int{1, 1, 1, 1}},
				{"in a file", []string{"after other/d.go 1"}, [4]int{0, 1, 1, 1}, [4]int{1, 1, 1, 1}},
				{"between files", []string{"after pkg/a.go 2"}, [4]int{0, 0, 0, 1}, [4]int{0, 0, 1, 1}},
				{"between packages", []string{"start pkg"}, [4]int{0, 0, 1, 1}, [4]int{0, 0, 1, 1}},
				{"after the last report", []string{"report pkg"}, [4]int{0, 0, 0, 0}, [4]int{0, 0, 1, 1}},
				{"under a mutant that survives", []string{"lie pkg/b.go 2"}, [4]int{0, 0, 0, 1}, [4]int{0, 0, 1, 1}},
				{"twice", []string{"after other/c.go 2", "after pkg/a.go 2"}, [4]int{0, 1, 1, 2}, [4]int{1, 1, 2, 2}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r.during(t)
					by := tc.by
					if whole {
						by = tc.byWhole
					}
					var runs []*localstore.DetachedRun
					for _, death := range tc.deaths {
						run, _ := r.dispatch("helicon", death)
						runs = append(runs, run)
					}
					last, out := r.dispatch("helicon", "")
					if left := slices.Max(by[:]) == len(tc.deaths); (last != nil) != left {
						t.Fatalf("a run was dispatched: %v, want %v:\n%s", last != nil, left, out)
					}
					// With nothing dispatched the record is there already. Its place
					// among the runs is still taken: every row is a reused one.
					runs = append(runs, last)
					if last != nil {
						collectCapturing(t, r.id)
					}

					got, want := r.record(), straight
					wantRowsOf(t, got.tests, runs, by)
					if whole && by[0] != len(tc.deaths) {
						want = straight.withoutNeighbour(t, "other/m.go")
					}
					wantSameFields(t, "tests.json", got.json, want.json)
					wantSameFields(t, "verify.toml", got.inTOML, want.inTOML)
				})
			}
		})
	}
}

// TestResumeOnAnotherHost: the run dies on helicon, a file no tool looks at changes,
// and anachryon does the rest.
func TestResumeOnAnotherHost(t *testing.T) {
	r := newResumeHosts(t, "otherhost", false)
	first, _ := r.dispatch("helicon", "after pkg/a.go 2")
	writeScopeFile(t, r.dir, "notes.txt", "changed\n")
	second, _ := r.dispatch("anachryon", "")
	if first.MeasuredTree == second.MeasuredTree {
		t.Fatal("fixture: both runs measured one tree")
	}
	collectCapturing(t, r.id)
	got := r.record()
	wantRowsOf(t, got.tests, []*localstore.DetachedRun{first, second}, [4]int{0, 0, 0, 1})
	for _, host := range []string{"helicon", "anachryon"} {
		if !strings.Contains(got.tests.MeasuredOn, host) || !strings.Contains(got.tests.Languages[0].MeasuredOn, host) {
			t.Errorf("the record is from %q and its leg from %q, want both to name %s", got.tests.MeasuredOn, got.tests.Languages[0].MeasuredOn, host)
		}
	}
}
