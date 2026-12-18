package mutation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// TestScratchRefusesAFullVolume is the incident, inverted into a test: a run
// whose scratch volume is nearly full must refuse BEFORE it writes anything,
// rather than discover the problem by filling the disk.
func TestScratchRefusesAFullVolume(t *testing.T) {
	base := filepath.Join(t.TempDir(), "cache")
	// A floor far above any real free space, which is how you make a
	// tmpdir look full without one.
	t.Setenv(ScratchMinFreeEnv, "999999")

	s, err := newScratch(base, []string{"GOCACHE"}, os.Stderr)
	if err == nil {
		t.Fatal("a full volume must refuse the run")
	}
	if s != nil {
		t.Error("a refusal returned a scratch anyway")
	}
	// Nothing may be created by a run that declined to start.
	if _, statErr := os.Stat(base); !os.IsNotExist(statErr) {
		t.Errorf("the refusal created %s anyway (stat err = %v)", base, statErr)
	}
	for _, want := range []string{base, ScratchBaseEnv, ScratchMinFreeEnv, "GB free"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal must name %q — all three are needed to act on it:\n%v", want, err)
		}
	}
}

func TestScratchRunsWhenThereIsRoom(t *testing.T) {
	base := filepath.Join(t.TempDir(), "cache")
	t.Setenv(ScratchMinFreeEnv, "1")
	s, err := newScratch(base, []string{"GOCACHE"}, os.Stderr)
	if err != nil {
		t.Fatalf("a volume with room must run: %v", err)
	}
	if s.Dir == "" {
		t.Error("no scratch was created")
	}
}

// TestScratchFloorZeroDisables: an operator who knows their volume better than
// a default can must be able to say so.
func TestScratchFloorZeroDisables(t *testing.T) {
	t.Setenv(ScratchMinFreeEnv, "0")
	if err := checkScratchSpace(t.TempDir()); err != nil {
		t.Errorf("0 must disable the floor: %v", err)
	}
}

// TestScratchFloorTypoDoesNotDisable: an unparseable value is a typo, not
// consent to run without a floor. The opposite reading turns a slip into a
// silently disabled guard.
func TestScratchFloorTypoDoesNotDisable(t *testing.T) {
	t.Setenv(ScratchMinFreeEnv, "twenty")
	if got := scratchMinFreeBytes(); got != defaultScratchMinFreeGB*bytesPerGB {
		t.Errorf("floor = %d, want the default — a typo must not disable the check", got)
	}
}

// TestScratchBaseOverrideMovesTheCache is the other half: the operator can
// point the scratch at a chosen volume without relocating the checkout, which
// was the only lever before.
func TestScratchBaseOverrideMovesTheCache(t *testing.T) {
	chosen := t.TempDir()
	t.Setenv(ScratchBaseEnv, chosen)
	got := scratchDirFor("/somewhere/else/myrepo")
	want := filepath.Join(chosen, ".dross-cache", "myrepo")
	if got != want {
		t.Errorf("scratch dir = %q, want %q", got, want)
	}
}

func TestScratchBaseDefaultIsUnchanged(t *testing.T) {
	t.Setenv(ScratchBaseEnv, "")
	got := scratchDirFor("/home/u/myrepo")
	if want := filepath.Join("/home/u", ".dross-cache", "myrepo"); got != want {
		t.Errorf("default placement moved: got %q, want %q", got, want)
	}
}

// TestScratchBaseIgnoresARelativePath: the scratch is later removed wholesale,
// and resolving a relative path against a working directory that varies per
// adapter is how an rm -rf finds somewhere nobody meant.
func TestScratchBaseIgnoresARelativePath(t *testing.T) {
	t.Setenv(ScratchBaseEnv, "some/relative/dir")
	if got := ScratchBaseOverride(); got != "" {
		t.Errorf("override = %q, want it ignored", got)
	}
}

func TestParseDfAvailBytes(t *testing.T) {
	out := "Filesystem     1024-blocks      Used Available Capacity Mounted on\n" +
		"/dev/mapper/x     78620712  71000000   3145728      96% /\n"
	got, ok := parseDfAvailBytes(out)
	if !ok {
		t.Fatal("failed to parse a normal df -Pk")
	}
	if want := uint64(3145728) * 1024; got != want {
		t.Errorf("avail = %d, want %d", got, want)
	}
	if _, ok := parseDfAvailBytes("garbage"); ok {
		t.Error("garbage parsed as a free-space figure")
	}
}

// TestRemoteScratchSpaceRefusesAFullHost is the half that matters most: the
// volume that filled was the HOST's, and a check that only measured the laptop
// would have missed the incident entirely.
func TestRemoteScratchSpaceRefusesAFullHost(t *testing.T) {
	t.Setenv(ScratchMinFreeEnv, "20")
	orig := remoteSpaceProbe
	remoteSpaceProbe = func(_ remote.Target, argv []string) (string, error) {
		if len(argv) == 0 || argv[0] != "df" {
			t.Errorf("probe spawned %v, want a df", argv)
		}
		return "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/x 78620712 71000000 3145728 96% /\n", nil
	}
	t.Cleanup(func() { remoteSpaceProbe = orig })

	l := &Launcher{
		Target:    &remote.Target{Host: "h", Workdir: "/home/u/dross", Lock: testLock()},
		CacheVars: []string{"GOCACHE"},
	}
	err := l.checkRemoteScratchSpace()
	if err == nil {
		t.Fatal("a nearly-full host must refuse the run")
	}
	if !strings.Contains(err.Error(), "refusing to start on h ") || !strings.Contains(err.Error(), "dross remote grant") {
		t.Errorf("the refusal must name the host and the way to move the run:\n%v", err)
	}
	// Moving the cache alone would run into the same refusal: the leg's tree
	// stays on this volume.
	if strings.Contains(err.Error(), "remote_scratch_base") {
		t.Errorf("the refusal advises moving only the cache:\n%v", err)
	}
}

// hostVolumes fakes a host's df: kb is what is free at each directory there, and
// any other directory does not exist. It returns what was asked, as
// "<directory it was asked from> <directory>".
func hostVolumes(t *testing.T, kb map[string]int) *[]string {
	t.Helper()
	t.Setenv(ScratchMinFreeEnv, "20")
	t.Setenv(ScratchBaseEnv, "")
	var asked []string
	orig := remoteSpaceProbe
	remoteSpaceProbe = func(tgt remote.Target, argv []string) (string, error) {
		dir := argv[len(argv)-1]
		asked = append(asked, tgt.Workdir+" "+dir)
		free, ok := kb[dir]
		if !ok {
			return "", remote.Classify("ssh", tgt.Host, 1)
		}
		return fmt.Sprintf("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/x 9 9 %d 9%% /\n", free), nil
	}
	t.Cleanup(func() { remoteSpaceProbe = orig })
	return &asked
}

// TestRemoteSpaceCoversTheScratchAndTheTree: remote_scratch_base moves the build
// cache and nothing else, so the volume the leg's tree goes on is asked about
// too, and each refusal names the setting that helps. A host no leg has run on
// has no .dross-cache yet, and the directory it will be made in answers for it.
func TestRemoteSpaceCoversTheScratchAndTheTree(t *testing.T) {
	const full, roomy = 1024, 900 << 20
	const tree, scratch = "/home/u/.dross-cache", "/big/.dross-cache"
	for _, tc := range []struct {
		name        string
		scratchBase string
		kb          map[string]int
		asked       []string
		refusal     []string // in the error; none means the run starts
	}{
		{"room on both", "/big", map[string]int{scratch: roomy, tree: roomy}, []string{scratch, tree}, nil},
		{"the scratch volume is full", "/big", map[string]int{scratch: full, tree: roomy}, []string{scratch},
			[]string{scratch, "the scratch build cache would", "remote_scratch_base"}},
		{"the tree's volume is full", "/big", map[string]int{scratch: roomy, tree: full}, []string{scratch, tree},
			[]string{tree, "copy of the sources", "dross remote grant"}},
		{"first leg, the tree's volume is full", "/big", map[string]int{scratch: roomy, "/home/u": full}, []string{scratch, tree, "/home/u"},
			[]string{tree, "copy of the sources", "dross remote grant"}},
		{"first leg, one full volume for both", "", map[string]int{"/home/u": full}, []string{tree, "/home/u"},
			[]string{tree, "the scratch build cache and this leg's copy of the sources"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := hostVolumes(t, tc.kb)
			l, err := newLauncher("stryker", "",
				&remote.Target{Host: "h", Workdir: "/home/u/dross", ScratchBase: tc.scratchBase, Lock: testLock()},
				t.TempDir(), "web", []string{"GOCACHE"})
			if err != nil {
				t.Fatal(err)
			}
			err = l.checkRemoteScratchSpace()
			if (err != nil) != (tc.refusal != nil) {
				t.Fatalf("the check answered %v, want a refusal: %v", err, tc.refusal != nil)
			}
			for _, want := range tc.refusal {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q:\n%v", want, err)
				}
			}
			var want []string
			for _, dir := range tc.asked {
				want = append(want, "/home/u/dross "+dir)
			}
			if !reflect.DeepEqual(*asked, want) {
				t.Errorf("asked %q, want %q — always from the granted workdir", *asked, want)
			}
		})
	}
}

// TestRemoteSpaceStopsAtALostConnection: the second directory is for a first one
// that is not there, not for a host that does not answer.
func TestRemoteSpaceStopsAtALostConnection(t *testing.T) {
	asked := hostVolumes(t, nil)
	inner := remoteSpaceProbe
	remoteSpaceProbe = func(tgt remote.Target, argv []string) (string, error) {
		_, _ = inner(tgt, argv)
		return "", remote.Classify("ssh", tgt.Host, 255)
	}
	l := &Launcher{Target: &remote.Target{Host: "h", Workdir: "/home/u/dross", Lock: testLock()}, CacheVars: []string{"GOCACHE"}}
	if err := l.checkRemoteScratchSpace(); err != nil {
		t.Errorf("a host that did not answer was read as full: %v", err)
	}
	if len(*asked) != 1 {
		t.Errorf("an unreachable host was asked %d times: %q", len(*asked), *asked)
	}
}

// TestRemoteScratchSpaceAllowsARoomyHost, and asks only once.
func TestRemoteScratchSpaceAsksOnce(t *testing.T) {
	t.Setenv(ScratchMinFreeEnv, "1")
	calls := 0
	orig := remoteSpaceProbe
	remoteSpaceProbe = func(remote.Target, []string) (string, error) {
		calls++
		return "F 1024-blocks Used Available Capacity M\n/dev/x 1 1 999999999 1% /\n", nil
	}
	t.Cleanup(func() { remoteSpaceProbe = orig })

	l := &Launcher{Target: &remote.Target{Host: "h", Workdir: "/home/u/dross", Lock: testLock()}, CacheVars: []string{"GOCACHE"}}
	for i := 0; i < 3; i++ {
		if err := l.checkRemoteScratchSpace(); err != nil {
			t.Fatalf("a roomy host must run: %v", err)
		}
	}
	if calls != 1 {
		t.Errorf("probed %d times, want once — each extra is a round trip re-learning the same answer", calls)
	}
}

// TestRemoteScratchSpaceUnknownIsNotARefusal: an unanswerable check must not
// become a new way for a run not to happen.
func TestRemoteScratchSpaceUnknownIsNotARefusal(t *testing.T) {
	t.Setenv(ScratchMinFreeEnv, "20")
	orig := remoteSpaceProbe
	remoteSpaceProbe = func(remote.Target, []string) (string, error) {
		return "", errors.New("df: command not found")
	}
	t.Cleanup(func() { remoteSpaceProbe = orig })

	l := &Launcher{Target: &remote.Target{Host: "h", Workdir: "/home/u/dross", Lock: testLock()}, CacheVars: []string{"GOCACHE"}}
	if err := l.checkRemoteScratchSpace(); err != nil {
		t.Errorf("a df that failed must not refuse the run: %v", err)
	}
}

// TestRemoteScratchBaseMovesTheHostCache pins the remote override.
func TestRemoteScratchBaseMovesTheHostCache(t *testing.T) {
	l := &Launcher{
		Target:    &remote.Target{Host: "h", Workdir: "/home/u/dross", ScratchBase: "/var/lib/buildcache", Lock: testLock()},
		CacheVars: []string{"GOCACHE"},
	}
	if got, want := l.remoteScratch(), "/var/lib/buildcache/.dross-cache/dross"; got != want {
		t.Errorf("remote scratch = %q, want %q", got, want)
	}
}

// TestScratchBaseOfThisMachineMovesNothingOnTheHost: the variable names a volume
// here, and the host may have nothing at that path.
func TestScratchBaseOfThisMachineMovesNothingOnTheHost(t *testing.T) {
	t.Setenv(ScratchBaseEnv, "/Volumes/here")
	l := &Launcher{
		Target:    &remote.Target{Host: "h", Workdir: "/home/u/dross", Lock: testLock()},
		CacheVars: []string{"GOCACHE"},
	}
	if got, want := l.remoteScratch(), "/home/u/.dross-cache/dross"; got != want {
		t.Errorf("remote scratch = %q, want %q", got, want)
	}
	if got, want := scratchDirFor("/src/dross"), "/Volumes/here/.dross-cache/dross"; got != want {
		t.Errorf("local scratch = %q, want %q", got, want)
	}
}
