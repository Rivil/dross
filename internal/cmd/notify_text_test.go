package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/remote"
)

// TestPushTextMatchesTheLaptop: the host words a run's end in shell, and the
// laptop from judgeRun. Both read the same run directory here, the laptop
// through the real status script, and have to say the same to the byte.
func TestPushTextMatchesTheLaptop(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on PATH")
	}
	const now = 1_800_000_000
	started := fmt.Sprintf("%d\n", now-3*3600-5*60)
	run := notify.Run{Project: "shop", Phase: "cart-totals", Host: "helicon"}

	for _, tc := range []struct {
		name    string
		files   map[string]string // what the run left; nil packages is an earlier dross
		outcome runOutcome
		reason  string
	}{
		{"all reported", map[string]string{"exit": "0\n", "packages": "0 yes ./a\n10 yes ./b\n", "started": started},
			outcomeFinished, ""},
		{"nothing to mutate", map[string]string{"exit": "0\n", "packages": "0 no ./a\n", "started": started},
			outcomeFinished, ""},
		{"one with no report", map[string]string{"exit": "0\n", "packages": "0 yes ./a\n3 no ./b\n0 yes ./c\n", "started": started},
			outcomeFailedPackage, "no report from ./b (exit 3)"},
		{"three with no report", map[string]string{"exit": "1\n", "packages": "2 no ./a\n0 yes ./b\n3 no ./c\n137 no ./d\n", "started": started},
			outcomeFailedPackage, "no report from ./a (exit 2), ./c (exit 3), ./d (exit 137)"},
		{"a name for a shell", map[string]string{"exit": "0\n", "packages": "3 no ./it's a  \"dir\" $(x) `y` \\n *\n", "started": started},
			outcomeFailedPackage, "no report from ./it's a  \"dir\" $(x) `y` \\n * (exit 3)"},
		{"killed after two packages", map[string]string{"exit": "137\n", "packages": "0 yes ./a\n0 yes ./b\n", "started": started},
			outcomeFailedEarly, "exited 137 before all its packages had run (2 had)"},
		{"no report at all", map[string]string{"exit": "1\n", "packages": "", "started": started},
			outcomeFailedEarly, "exited 1 and no package wrote a report"},
		{"lock not taken", map[string]string{"exit": "126\n", "packages": ""},
			outcomeFailedEarly, "exited 126 and no package wrote a report"},
		{"no flock", map[string]string{"exit": "127\n", "packages": ""},
			outcomeFailedEarly, "exited 127 and no package wrote a report"},
		{"earlier dross", map[string]string{"exit": "1\n", "started": started},
			outcomeFinished, ""},
		{"exit code could not be written", map[string]string{"packages": "0 yes ./a\n", "started": started},
			outcomeDead, "process gone, and it recorded no exit code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not t.TempDir: its path carries the subtest's name.
			work, err := os.MkdirTemp("", "dross-pushtext-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.RemoveAll(work); err != nil {
					t.Error(err)
				}
			})
			const runDir = remote.RunsDirName + "/r-1"
			if err := os.MkdirAll(filepath.Join(work, runDir), 0o755); err != nil {
				t.Fatal(err)
			}
			tc.files["state"] = "running"
			for name, content := range tc.files {
				if err := os.WriteFile(filepath.Join(work, runDir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			sh := func(script string) string {
				t.Helper()
				cmd := exec.Command(bash, "-s")
				cmd.Dir = work
				cmd.Stdin = strings.NewReader(fmt.Sprintf("date() { echo %d; }\n", now) + script)
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v\n%s", err, script)
				}
				return string(out)
			}

			script, err := remote.StatusScript(remote.Target{Host: run.Host, Workdir: work}, runDir)
			if err != nil {
				t.Fatal(err)
			}
			st, err := remote.ParseStatus(sh(script))
			if err != nil {
				t.Fatal(err)
			}
			if tc.outcome == outcomeDead {
				// Only a host with the job's pid on record can say this one.
				st.Liveness = remote.LivenessDead
			}
			v := judgeRun(localstore.DetachedRun{Phase: run.Phase, Host: run.Host}, st)
			if v.outcome != tc.outcome || v.why != tc.reason {
				t.Fatalf("judgeRun = %v %q, want %v %q", v.outcome, v.why, tc.outcome, tc.reason)
			}
			end := notify.End{Run: run, Reason: v.why, Started: st.Started, Ended: st.Now}
			if v.outcome == outcomeFinished {
				end.Outcome = notify.Finished
			}
			title, body := end.Text()

			got := sh(remote.PushText(run) + "__dross_push_text " + runDir + "\nprintf '%s\\n%s' \"$__title\" \"$__body\"\n")
			if want := title + "\n" + body; got != want {
				t.Errorf("the host says\n%s\nthe laptop says\n%s", got, want)
			}
		})
	}
}
