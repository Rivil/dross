package remote

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Retiring a run while its sender is at work. The sender is a real process that
// really waits; only its curl is a stub, and only /proc is the test's own.

const down = "7 000 0.000000" // no connection, which is tried again

type retiring struct {
	*sweepHost
	p *pusher // the sender, on this host's run r-1
}

// newRetiring is a run that ended with one package unmeasured, whose job is
// still in /proc.
func newRetiring(t *testing.T, answers ...string) *retiring {
	t.Helper()
	r := &retiring{sweepHost: newSweepHost(t), p: newPusher(t, answers...)}
	r.failed()
	r.alive("r-1", 101)
	r.member(101, "S", 101)
	r.p.work, r.p.dir = r.work, r.runDir("r-1")
	r.p.configure(pushSpec)
	return r
}

// jobEnds ends the run's process in /proc.
func (r *retiring) jobEnds() error { return os.RemoveAll(filepath.Join(r.proc, "101")) }

// startSender runs the sender until the test ends at the latest, and the run's
// job ends with it. The channel gives its exit.
func (r *retiring) startSender() <-chan error {
	r.t.Helper()
	cmd := exec.Command(r.bash, "-s")
	cmd.Env = append(os.Environ(), "PATH="+r.p.bin+":"+os.Getenv("PATH"), "S="+r.p.stub)
	cmd.Stdin = strings.NewReader(pushFunc + r.p.call())
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if rmErr := r.jobEnds(); err == nil {
			err = rmErr
		}
		done <- err
	}()
	r.t.Cleanup(func() { _ = cmd.Process.Kill() }) // it has usually ended by itself
	return done
}

func (r *retiring) until(what string, ok func() bool) {
	r.t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("waited 5s for %s", what)
}

func (r *retiring) has(name string) bool {
	_, err := os.Lstat(filepath.Join(r.runDir("r-1"), name))
	return err == nil
}

// tokens lists the files below the workdir and the runs root with the token in.
func (r *retiring) tokens() []string {
	r.t.Helper()
	var found []string
	for _, root := range []string{r.work, r.root} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			if strings.Contains(string(b), pushToken) {
				found = append(found, p)
			}
			return err
		})
		if err != nil && !os.IsNotExist(err) {
			r.t.Fatal(err)
		}
	}
	return found
}

func (r *retiring) mustPlay(script string, err error) {
	r.t.Helper()
	if out, err := r.play(script, err); err != nil {
		r.t.Fatalf("%v\n%s%s", err, out, r.stderr)
	}
}

// TestRetiredRunSendsNothingMore: each script is run while the sender waits to
// try again. It would, 15 seconds after the first call.
func TestRetiredRunSendsNothingMore(t *testing.T) {
	const run = RunsDirName + "/r-1"
	for name, retire := range map[string]func(r *retiring){
		"drop": func(r *retiring) { r.mustPlay(DropScript(r.tgt, "r-1")) },
		"keep": func(r *retiring) {
			if said, ok := r.keep(); !ok {
				r.t.Errorf("keep refused: %q\n%s", said, r.stderr)
			}
			r.want("trees", r.leg, []string{"r-1"})
		},
		"cancel, killed": func(r *retiring) {
			// A job of its own number, which only the signal ends.
			r.remove(filepath.Join(r.proc, "101"))
			r.put(filepath.Join(r.runDir("r-1"), "pid"), "102\n")
			r.alive("r-1", 102)
			r.member(102, "S", 102)
			ends := "kill() { rm -rf " + shellQuote(filepath.Join(r.proc, "102")) + "; }\n"
			if got := cancelOn(r.t, r.bash, r.work, run, r.leg("r-1"), ends); got != CancelKilled {
				r.t.Errorf("cancel = %q, want killed", got)
			}
		},
		"cancel, could not confirm": func(r *retiring) {
			r.remove(filepath.Join(r.runDir("r-1"), "exit"))
			r.remove(filepath.Join(r.runDir("r-1"), "pid"))
			if got := cancelOn(r.t, r.bash, r.work, run, r.leg("r-1"), ""); got != CancelUnconfirmed {
				r.t.Errorf("cancel = %q, want could not confirm", got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRetiring(t, down)
			done := r.startSender()
			r.until("the first call", func() bool { return r.p.calls() == 1 })
			retire(r)
			calls := r.p.calls()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the sender is still at work after the run was retired")
			}
			if got := r.p.calls(); got != calls || calls != 1 {
				t.Errorf("%d calls when the script returned, %d in the end; want 1", calls, got)
			}
			if left := r.tokens(); len(left) > 0 {
				t.Errorf("the token is still in %q", left)
			}
		})
	}
}

// TestRetireWaitsForACallUnderWay: the call takes a second and leaves a file as
// it ends. Neither a drop nor a cancel returns before that.
func TestRetireWaitsForACallUnderWay(t *testing.T) {
	for name, retire := range map[string]func(r *retiring){
		"drop": func(r *retiring) { r.mustPlay(DropScript(r.tgt, "r-1")) },
		"cancel": func(r *retiring) {
			// With no pid on record it signals nothing, and so has no other wait.
			r.remove(filepath.Join(r.runDir("r-1"), "pid"))
			cancelOn(r.t, r.bash, r.work, RunsDirName+"/r-1", r.leg("r-1"), "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRetiring(t, "0 200 0.01")
			r.p.write(filepath.Join(r.p.stub, "during"), "sleep 1; : > \"$s/ended\"\n")
			done := r.startSender()
			r.until("the call", func() bool { return r.p.calls() == 1 })
			retire(r)
			if _, err := os.Stat(filepath.Join(r.p.stub, "ended")); err != nil {
				t.Errorf("returned with the call still under way: %v", err)
			}
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

// TestKeepGivesAnEndedJobAMomentToGo: its push is recorded and its process is
// still there. It ends as soon as the keep waits for it.
func TestKeepGivesAnEndedJobAMomentToGo(t *testing.T) {
	r := newRetiring(t)
	r.mkdir(filepath.Join(r.runDir("r-1"), pushClaimDir))
	r.put(filepath.Join(r.runDir("r-1"), pushResultFile), "stopped\n")
	r.put(filepath.Join(r.path, "sleep"), "#!"+r.bash+"\nrm -rf "+shellQuote(filepath.Join(r.proc, "101"))+"\n")
	if said, ok := r.keep(); !ok {
		t.Errorf("keep refused: %q", said)
	}
	r.want("trees", r.leg, []string{"r-1"})
}

// TestDropWaitsOnlyForASender, and for a dead one no longer than an attempt
// takes. The drop's sleep is a stub that adds up what it was asked for.
func TestDropWaitsOnlyForASender(t *testing.T) {
	waited := func(t *testing.T, lay func(r *retiring)) float64 {
		t.Helper()
		r := newRetiring(t)
		slept := filepath.Join(r.path, "slept")
		r.put(filepath.Join(r.path, "sleep"), "#!"+r.bash+"\necho \"$1\" >> "+shellQuote(slept)+"\n")
		lay(r)
		r.mustPlay(DropScript(r.tgt, "r-1"))
		if _, err := os.Lstat(r.runDir("r-1")); !os.IsNotExist(err) {
			t.Errorf("the run directory is still there (%v)", err)
		}
		var sum float64
		for _, line := range strings.Fields(r.p.read(slept)) {
			n, err := strconv.ParseFloat(line, 64)
			if err != nil {
				t.Fatal(err)
			}
			sum += n
		}
		return sum
	}
	claim := func(r *retiring) { r.mkdir(filepath.Join(r.runDir("r-1"), pushClaimDir)) }

	t.Run("its sender died", func(t *testing.T) {
		if got := waited(t, claim); got < pushAttemptLimit || got > pushAttemptEnd+0.01 {
			t.Errorf("waited %.1fs, want one attempt's %d to %d", got, pushAttemptLimit, pushAttemptEnd)
		}
	})
	for name, lay := range map[string]func(r *retiring){
		"no claim": func(*retiring) {},
		"already sent": func(r *retiring) {
			claim(r)
			r.put(filepath.Join(r.runDir("r-1"), pushResultFile), "delivered\n")
		},
		"claimed by the laptop": func(r *retiring) {
			claim(r)
			r.put(filepath.Join(r.runDir("r-1"), pushClaimDir, pushLaptopFile), "")
		},
		"an attached leg": func(r *retiring) {
			r.remove(r.runDir("r-1"))
			r.attached("r-1", "r-9")
		},
		"already gone": func(r *retiring) { r.remove(r.runDir("r-1")) },
	} {
		t.Run(name, func(t *testing.T) {
			if got := waited(t, lay); got != 0 {
				t.Errorf("waited %.1fs, want none", got)
			}
		})
	}
}

// TestRetireWritesNothingThroughALink that stands where a run directory should.
func TestRetireWritesNothingThroughALink(t *testing.T) {
	r := newRetiring(t)
	elsewhere := t.TempDir()
	r.remove(r.runDir("r-1"))
	if err := os.Symlink(elsewhere, r.runDir("r-1")); err != nil {
		t.Fatal(err)
	}
	r.mustPlay(DropScript(r.tgt, "r-1"))
	if left, err := os.ReadDir(elsewhere); err != nil || len(left) != 0 {
		t.Errorf("wrote %v through a link (%v)", left, err)
	}
}

// TestKeepRetiresARunWithNoTree, which a sweep has already taken.
func TestKeepRetiresARunWithNoTree(t *testing.T) {
	r := newRetiring(t)
	if err := r.jobEnds(); err != nil {
		t.Fatal(err)
	}
	r.remove(r.leg("r-1"))
	if said, ok := r.keep(); !ok {
		t.Fatalf("keep refused: %q", said)
	}
	if !r.has(pushOffFile) || r.has(pushConfFile) {
		t.Errorf("off %v, private copy %v; want the push stopped and the copy gone", r.has(pushOffFile), r.has(pushConfFile))
	}
}

// TestKeepSaysWhenThePushCannotBeStopped, and keeps the tree.
func TestKeepSaysWhenThePushCannotBeStopped(t *testing.T) {
	r := newRetiring(t)
	r.mkdir(filepath.Join(r.runDir("r-1"), pushOffFile, "in the way"))
	if said, ok := r.keep(); ok || !strings.Contains(said, "could not stop the notification of run r-1") {
		t.Errorf("keep said %q, ok %v", said, ok)
	}
	r.want("trees", r.leg, []string{"r-1"}, "r-1")
}

// TestRetiringSaysWhetherThePushIsStopped. The blocked run directory has directories
// with something in them where the files go, which stops root as well.
func TestRetiringSaysWhetherThePushIsStopped(t *testing.T) {
	scripts := map[string]func(r *retiring) (string, error){
		"keep":   func(r *retiring) (string, error) { return KeepScript(r.tgt, "r-1") },
		"drop":   func(r *retiring) (string, error) { return DropScript(r.tgt, "r-1") },
		"cancel": func(r *retiring) (string, error) { return CancelScript(r.tgt, RunsDirName+"/r-1", r.leg("r-1")) },
	}
	for _, tc := range []struct {
		name    string
		lay     func(r *retiring)
		stopped bool
	}{
		{"normal", func(*retiring) {}, true},
		{"missing", func(r *retiring) { r.remove(r.runDir("r-1")) }, true},
		{"the tree stays", func(r *retiring) {
			r.put(filepath.Join(r.path, "rm"), "#!"+r.bash+"\n"+
				"case \"$*\" in *"+shellQuote(r.leg("r-1"))+"*) exit 1 ;; esac\nexec /bin/rm \"$@\"\n")
		}, true},
		{"blocked", func(r *retiring) {
			for _, name := range []string{pushOffFile, pushConfFile} {
				r.remove(filepath.Join(r.runDir("r-1"), name))
				r.mkdir(filepath.Join(r.runDir("r-1"), name, "in the way"))
			}
		}, false},
	} {
		for name, build := range scripts {
			t.Run(tc.name+", "+name, func(t *testing.T) {
				r := newRetiring(t)
				if err := r.jobEnds(); err != nil {
					t.Fatal(err)
				}
				tc.lay(r)
				script, err := build(r)
				if err != nil {
					t.Fatal(err)
				}
				// A function is found ahead of the builtin, so no signal leaves the test.
				cmd := exec.Command(r.bash, "-s")
				cmd.Dir, cmd.Env = r.path, r.env()
				cmd.Stdin = strings.NewReader("kill() { :; }\n" + script)
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if got := SaidPushStopped(string(out)); got != tc.stopped {
					t.Errorf("said that the push is stopped: %v, want %v\n%s%s", got, tc.stopped, out, stderr.String())
				}
				if tc.name == "normal" && err != nil {
					t.Errorf("%v\n%s%s", err, out, stderr.String())
				}
				if tc.name == "the tree stays" && err == nil {
					t.Error("control: the script did not fail at the tree")
				}
			})
		}
	}
}

// TestCancelGoesOnWithNobodyListening: the connection is gone by the time the script
// says that the push is stopped. The run is stopped all the same.
func TestCancelGoesOnWithNobodyListening(t *testing.T) {
	r := newRetiring(t)
	script, err := CancelScript(r.tgt, RunsDirName+"/r-1", r.leg("r-1"))
	if err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer write.Close()
	if err := read.Close(); err != nil {
		t.Fatal(err)
	}
	signalled := filepath.Join(r.path, "signalled")
	cmd := exec.Command(r.bash, "-s")
	cmd.Dir, cmd.Env, cmd.Stdout = r.path, r.env(), write
	cmd.Stdin = strings.NewReader("sleep() { :; }\nkill() { : > " + shellQuote(signalled) + "; }\n" + script)
	runErr := cmd.Run() // it may well fail: it can't say its outcome either
	if _, err := os.Stat(signalled); err != nil {
		t.Errorf("the run was not signalled: %v (the script: %v)", err, runErr)
	}
}

// TestWhatIsKeptHoldsNoToken, after a keep and after a sweep of a dead run. The
// log and the reports are whole.
func TestWhatIsKeptHoldsNoToken(t *testing.T) {
	whole := func(r *retiring) {
		r.t.Helper()
		if left := r.tokens(); len(left) > 0 {
			r.t.Errorf("the token is still in %q", left)
		}
		r.wantFile(filepath.Join(r.runDir("r-1"), "log"), "the log\n")
		r.wantFile(filepath.Join(r.runDir("r-1"), "reports/gremlins/a.json"), "report a\n")
	}
	t.Run("keep", func(t *testing.T) {
		r := newRetiring(t)
		if err := r.jobEnds(); err != nil {
			t.Fatal(err)
		}
		if said, ok := r.keep(); !ok {
			t.Fatalf("keep refused: %q", said)
		}
		whole(r)
	})
	// Its news has not gone out, so the laptop must still be able to claim it.
	t.Run("sweep of a dead run", func(t *testing.T) {
		r := newRetiring(t)
		if err := r.jobEnds(); err != nil {
			t.Fatal(err)
		}
		r.remove(filepath.Join(r.runDir("r-1"), "exit"))
		r.put(filepath.Join(r.runDir("r-1"), "state"), "running")
		if len(r.tokens()) == 0 {
			t.Fatal("control: there was no private copy to remove")
		}
		r.clean()
		r.want("trees", r.leg, []string{"r-1"})
		whole(r)
		if r.has(pushOffFile) || r.has(pushClaimDir) {
			t.Errorf("off %v, claim %v; want neither", r.has(pushOffFile), r.has(pushClaimDir))
		}
		if got := r.p.claim(); got != PushWon {
			t.Errorf("the laptop's claim = %q, want won", got)
		}
	})
}
