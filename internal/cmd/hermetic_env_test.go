package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Rivil/dross/internal/defaults"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/pincheck"
	"github.com/Rivil/dross/internal/protect"
	"github.com/Rivil/dross/internal/ship"
	"github.com/Rivil/dross/internal/toolchain"
)

// ambientHome is the HOME this test binary inherited, captured before TestMain
// replaces it. Kept so TestHermeticHome_IsIsolated can assert the replacement
// actually happened rather than trust it.
var ambientHome = os.Getenv("HOME")

// ambientClaudeConfigDir is the CLAUDE_CONFIG_DIR this test binary inherited,
// captured before TestMain clears it.
var ambientClaudeConfigDir = os.Getenv("CLAUDE_CONFIG_DIR")

// TestMain pins HOME to an empty throwaway directory for the whole package.
//
// Without it, every test that runs `dross init` in a temp repo silently
// inherits the developer's real ~/.claude/dross/defaults.toml: seedRemote
// overlays those defaults onto the git-detected remote (init.go), so a machine
// whose defaults set remote.auth_env = BITBUCKET_TOKEN produced a scaffolded
// repo that doctor called unhealthy unless that token happened to be exported
// in the shell. Five doctor/validate tests were red on every other host. A test
// suite's verdict must not depend on the developer's home directory.
//
// This is the same isolation chdir already applies to DROSS_NO_TELEMETRY and
// CLAUDE_CONFIG_DIR, hoisted to the process because it has to be in place
// before any test body runs. Tests that need a populated home still override
// with t.Setenv("HOME", ...); that restores to this throwaway dir afterwards,
// never to the ambient one.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "dross-test-home-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "hermetic HOME: mkdtemp: %v\n", err)
		os.Exit(1)
	}
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintf(os.Stderr, "hermetic HOME: setenv: %v\n", err)
		os.Exit(1)
	}
	// CLAUDE_CONFIG_DIR outranks HOME for everything Claude Code reads —
	// settings.json and the agents directory install writes the solo reviewer
	// into. Cleared, it resolves under the throwaway HOME above, so a machine
	// that exports it never gets test agents or hooks written into its real
	// config. chdir() still pins a per-test one.
	if err := os.Unsetenv("CLAUDE_CONFIG_DIR"); err != nil {
		fmt.Fprintf(os.Stderr, "hermetic CLAUDE_CONFIG_DIR: unsetenv: %v\n", err)
		os.Exit(1)
	}
	// A suite run from inside a Claude Code session inherits its session id,
	// and the show-once marker keys on it: `dross rule show` would read the
	// developer's own .dross/gate/show/ records, or write a test's into a temp
	// repo under the developer's session. Tests that need an id set their own.
	for _, k := range []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION"} {
		if err := os.Unsetenv(k); err != nil {
			fmt.Fprintf(os.Stderr, "hermetic %s: unsetenv: %v\n", k, err)
			os.Exit(1)
		}
	}
	if err := pinGitConfig(home); err != nil {
		fmt.Fprintf(os.Stderr, "hermetic git config: %v\n", err)
		os.Exit(1)
	}
	pinResolver = countingPinResolver{}
	runtimeReleases = countingReleases{}
	stubBranchProtection()
	if err := guardNotifications(home); err != nil {
		fmt.Fprintf(os.Stderr, "hermetic notifications: %v\n", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := notificationErr(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	if err := pinDialErr(pinDials.Load()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	if err := releaseDialErr(releaseDials.Load()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	// The shared source program is loaded once per binary (srcprog_test.go); a
	// second load is a loader that bypassed the sync.Once, doubling the suite's
	// most expensive setup without any test noticing.
	if err := srcLoadCountErr(srcProgLoads.Load()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	_ = os.RemoveAll(home)
	os.Exit(code)
}

// pinGitConfig points GIT_CONFIG_GLOBAL at a throwaway config that switches off
// git's background maintenance for every git process this package spawns.
//
// The race it closes: git forks a detached auto-maintenance process after enough
// loose objects pile up, and that process can still be writing inside .git when
// t.TempDir() cleanup runs — RemoveAll then fails with ENOTEMPTY and testing
// reports the test as failed even though every assertion passed. It reddened
// TestShipAutoRequestsZeroReviewers (run 30791024530) and, after the first fix,
// TestShipAutoJSONComposable (run 31310028319).
//
// That first fix set gc.auto=0 per fixture. It was too narrow twice over: only
// three fixture helpers got it, out of ~75 git-init sites in the suite, and
// gc.auto disables the *gc task* while modern git triggers `git maintenance run
// --auto` where it used to trigger `git gc --auto`. Pinning the config for the
// whole process covers every fixture, including ones not written yet.
//
// GIT_CONFIG_SYSTEM is deliberately left alone: neutralising it would drop the
// runner's ownership settings too, and this is a targeted fix for background
// writers, not a full hermetic-git change. safe.directory is carried for the
// same reason — the tests that shell out to git against the real repo checkout
// must keep working under a replaced global config.
func pinGitConfig(home string) error {
	path := filepath.Join(home, "gitconfig")
	body := "[gc]\n\tauto = 0\n[maintenance]\n\tauto = false\n[safe]\n\tdirectory = *\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Setenv("GIT_CONFIG_GLOBAL", path); err != nil {
		return fmt.Errorf("setenv GIT_CONFIG_GLOBAL: %w", err)
	}
	return nil
}

// errHermeticGH is what every branch-protection write seam answers under
// TestMain: a test that wants a write to succeed installs its own stub.
var errHermeticGH = errors.New("hermetic test stub: no gh, no network")

// stubBranchProtection swaps every ship seam that would run `gh api` or
// `gh pr merge` for one that never dials. Reads answer "known, no rules" —
// an unprotected base — so every flow written before branch protection
// existed keeps its direct push; writes and auto-merge fail loudly. A test
// that needs a protected base, a successful write or an armed PR installs its
// own stub and restores this one. OpenPRFunc is left on OpenPR: the ship
// tests here already drive it through a stub gh on PATH. AdoptPRFunc answers
// ErrAdoptUnsupported, which ship narrates as a skip: a ship test whose lookup
// finds an open PR records it as before, and never edits a real PR.
func stubBranchProtection() {
	ship.BranchRulesFunc = func(ship.OpenOpts, string) ship.BranchRulesResult {
		return ship.BranchRulesResult{Known: true}
	}
	ship.RepoMergeSettingsFunc = func(ship.OpenOpts) ship.MergeSettings {
		return ship.MergeSettings{Reason: errHermeticGH.Error()}
	}
	ship.ListRulesetsFunc = func(ship.OpenOpts) ([]ship.RulesetSummary, error) { return nil, errHermeticGH }
	ship.CreateRulesetFunc = func(ship.OpenOpts, protect.Ruleset) (int64, error) { return 0, errHermeticGH }
	ship.UpdateRulesetFunc = func(ship.OpenOpts, int64, protect.Ruleset) error { return errHermeticGH }
	ship.SetAllowAutoMergeFunc = func(ship.OpenOpts, bool) error { return errHermeticGH }
	ship.AutoMergePRFunc = func(ship.OpenOpts, int, string) (ship.AutoMergeResult, error) {
		return ship.AutoMergeResult{}, fmt.Errorf("%w: %v", ship.ErrAutoMergeUnavailable, errHermeticGH)
	}
	// The azure-devops branch-policy read answers like BranchRules: known,
	// unprotected, so an ADO fixture keeps its direct push unless a test
	// installs its own stub.
	ship.ADOBranchProtectionFunc = func(ship.OpenOpts, string) ship.ADOProtection {
		return ship.ADOProtection{Known: true}
	}
	ship.AdoptPRFunc = func(ship.OpenOpts, int) (ship.AdoptResult, error) {
		return ship.AdoptResult{}, ship.ErrAdoptUnsupported
	}
}

// TestHermeticBranchProtection_NeverDials pins stubBranchProtection, so
// dropping it from TestMain fails here by name rather than as a test that
// shells out to the real gh and reads the developer's live repo settings.
func TestHermeticBranchProtection_NeverDials(t *testing.T) {
	for _, tc := range []struct {
		name       string
		seam, real any
	}{
		{"BranchRulesFunc", ship.BranchRulesFunc, ship.BranchRules},
		{"RepoMergeSettingsFunc", ship.RepoMergeSettingsFunc, ship.RepoMergeSettings},
		{"ListRulesetsFunc", ship.ListRulesetsFunc, ship.ListRulesets},
		{"CreateRulesetFunc", ship.CreateRulesetFunc, ship.CreateRuleset},
		{"UpdateRulesetFunc", ship.UpdateRulesetFunc, ship.UpdateRuleset},
		{"SetAllowAutoMergeFunc", ship.SetAllowAutoMergeFunc, ship.SetAllowAutoMerge},
		{"AutoMergePRFunc", ship.AutoMergePRFunc, ship.AutoMergePR},
		{"ADOBranchProtectionFunc", ship.ADOBranchProtectionFunc, ship.ADOBranchProtection},
		{"AdoptPRFunc", ship.AdoptPRFunc, ship.AdoptPR},
	} {
		if reflect.ValueOf(tc.seam).Pointer() == reflect.ValueOf(tc.real).Pointer() {
			t.Errorf("%s is still its gh implementation — TestMain must stub it", tc.name)
		}
	}
	if reflect.ValueOf(ship.OpenPRFunc).Pointer() != reflect.ValueOf(ship.OpenPR).Pointer() {
		t.Error("OpenPRFunc must keep its OpenPR default under TestMain")
	}

	opts := ship.OpenOpts{Provider: "github", URL: "https://github.com/Rivil/dross"}
	if got := ship.BranchRulesFunc(opts, "main"); !got.Known || len(got.Rules) != 0 {
		t.Errorf("stubbed BranchRules = %+v, want known with no rules (unprotected)", got)
	}
	ado := ship.OpenOpts{Provider: "azure-devops", URL: "https://dev.azure.com/o/p/_git/r"}
	if got := ship.ADOBranchProtectionFunc(ado, "main"); !got.Known || got.Protected {
		t.Errorf("stubbed ADOBranchProtection = %+v, want known and unprotected", got)
	}
	if got := ship.RepoMergeSettingsFunc(opts); got.Known {
		t.Errorf("stubbed RepoMergeSettings = %+v, want unknown", got)
	}
	if _, err := ship.AutoMergePRFunc(opts, 1, "merge"); !errors.Is(err, ship.ErrAutoMergeUnavailable) {
		t.Errorf("stubbed AutoMergePR err = %v, want ErrAutoMergeUnavailable", err)
	}
	if err := ship.SetAllowAutoMergeFunc(opts, true); err == nil {
		t.Error("stubbed SetAllowAutoMerge succeeded")
	}
	if _, err := ship.AdoptPRFunc(opts, 1); !errors.Is(err, ship.ErrAdoptUnsupported) {
		t.Errorf("stubbed AdoptPR err = %v, want ErrAdoptUnsupported (narrated as a skip)", err)
	}
}

// notificationLog has a line for every notification or launchd call that no stub
// caught. TestMain fails the binary when there is one.
var notificationLog string

// guardNotifications keeps the suite from showing a notification on the developer's
// Mac, loading a launchd job there, or pushing to anybody's phone.
//
// The two senders are replaced by ones that only log. launchctl and osascript are
// kept off by programs first on PATH as well, since internal/notify's own seams
// cannot be set from here: whatever way a test comes to them, it gets these. A
// test installs its stubs over the senders, or its own programs before these.
func guardNotifications(home string) error {
	notificationLog = filepath.Join(home, "notifications.log")
	bin := filepath.Join(home, "guard-bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"launchctl", "osascript"} {
		script := "#!/bin/sh\necho '" + name + "' \"$1\" >> '" + notificationLog + "'\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			return err
		}
	}
	if err := os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		return err
	}
	sendDesktop = func(title, _ string) notify.Result { return unstubbed("sendDesktop", title) }
	sendPush = func(_ notify.Ntfy, title, _ string) notify.Result { return unstubbed("sendPush", title) }
	return nil
}

// unstubbed logs a send that reached the guard, and fails it.
func unstubbed(seam, title string) notify.Result {
	f, err := os.OpenFile(notificationLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = fmt.Fprintf(f, "%s %q\n", seam, title)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		panic(fmt.Sprintf("hermetic test binary: %s reached without a stub, and that could not be logged: %v", seam, err))
	}
	return notify.Result{Reason: "hermetic test binary: " + seam + " has no stub"}
}

// notificationErr is TestMain's verdict on the log.
func notificationErr() error {
	b, err := os.ReadFile(notificationLog)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("hermetic notifications: %w", err)
	}
	return fmt.Errorf("hermetic notifications: a test reached these without a stub:\n%s", b)
}

// TestHermeticNotifications proves that the guard is in place and can fire. What it
// logs here is taken back, so the binary stays green.
func TestHermeticNotifications(t *testing.T) {
	if b, err := os.ReadFile(notificationLog); err == nil {
		t.Fatalf("an earlier test reached these without a stub:\n%s", b)
	}
	// The guard's own program, on every system. The real one is never started here.
	program := func(name string) func(*testing.T) bool {
		return func(t *testing.T) bool {
			p, err := exec.LookPath(name)
			if err != nil || filepath.Dir(p) != filepath.Join(filepath.Dir(notificationLog), "guard-bin") {
				t.Fatalf("%s is %q (%v), want the guard's", name, p, err)
			}
			return exec.Command(p, "print").Run() == nil
		}
	}
	for _, tc := range []struct {
		name  string
		reach func(*testing.T) bool // reports whether it was let through
	}{
		{"launchctl", program("launchctl")},
		{"osascript", program("osascript")},
		{"sendDesktop", func(*testing.T) bool { return sendDesktop("t", "b").Delivered }},
		{"sendPush", func(*testing.T) bool { return sendPush(notify.Ntfy{}, "t", "b").Delivered }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.reach(t) {
				t.Error("it succeeded")
			}
			if err := notificationErr(); err == nil || !strings.Contains(err.Error(), tc.name) {
				t.Errorf("TestMain's verdict = %v, want one naming %s", err, tc.name)
			}
			if err := os.Remove(notificationLog); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if err := notificationErr(); err != nil {
				t.Errorf("verdict on no log = %v", err)
			}
		})
	}
}

// TestHermeticGitConfig_DisablesBackgroundMaintenance pins the TestMain git
// hardening, so deleting it fails here by name instead of resurfacing months
// later as an intermittent ENOTEMPTY in an unrelated test.
//
// The repo is created with a bare `git init` rather than through gitInit on
// purpose: gitInit writes gc.auto=0 into the repo's own config, which would
// satisfy the gc.auto row no matter what the global config said. Reading both
// keys out of a fixture nobody configured locally is what proves the *global*
// mechanism is the one answering.
func TestHermeticGitConfig_DisablesBackgroundMaintenance(t *testing.T) {
	if os.Getenv("GIT_CONFIG_GLOBAL") == "" {
		t.Fatal("GIT_CONFIG_GLOBAL is unset — TestMain should have pinned it to a throwaway config")
	}

	dir := t.TempDir()
	mustGit(t, dir, "init", "-q")

	// --default keeps an absent key readable: without it a missing setting exits
	// 1 and mustGit turns that into an opaque fatal, which also stops the second
	// row from being checked at all.
	for _, tc := range []struct{ key, want string }{
		{"gc.auto", "0"},
		{"maintenance.auto", "false"},
	} {
		if got := mustGit(t, dir, "config", "--default", "<unset>", "--get", tc.key); got != tc.want {
			t.Errorf("%s = %q, want %q — background maintenance can still race TempDir cleanup", tc.key, got, tc.want)
		}
	}
}

// TestHermeticHome_IsIsolated pins the TestMain isolation itself, so removing
// it fails here by name instead of surfacing as an unrelated doctor complaint
// on whichever machine has the unlucky defaults.toml.
func TestHermeticHome_IsIsolated(t *testing.T) {
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("HOME is empty — TestMain should have pinned it to a throwaway dir")
	}
	if ambientHome != "" && home == ambientHome {
		t.Fatalf("HOME is still the ambient %q, so this package reads the developer's real ~/.claude", ambientHome)
	}

	dir, err := GlobalDir()
	if err != nil {
		t.Fatalf("GlobalDir: %v", err)
	}
	path := filepath.Join(dir, defaults.File)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s must not exist under the test HOME (stat err = %v) — init would overlay it", path, err)
	}
}

// TestHermeticSessionEnv: the package never sees the Claude Code session it
// was launched from, so no show-once record is read or written under it.
func TestHermeticSessionEnv(t *testing.T) {
	for _, k := range []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s is set (%d bytes) inside the cmd package — TestMain should have cleared it", k, len(v))
		}
	}
}

// TestHermeticHome_HostileGlobalDefaultsDoNotRedden reproduces the verify
// BLOCKING deterministically: a global defaults.toml naming a token that is not
// exported must not make a scaffolded repo fail its own health check. The
// scaffold configures remote.auth_env itself, so the ambient suggestion is
// never adopted; reverting that leaves init inheriting absentToken and doctor
// reporting it unset.
func TestHermeticHome_HostileGlobalDefaultsDoNotRedden(t *testing.T) {
	const absentToken = "DROSS_TEST_ABSENT_TOKEN" // dross:allow-secret
	t.Setenv(absentToken, "")                     // empty reads as unset to doctor's os.Getenv check

	home := t.TempDir()
	t.Setenv("HOME", home)
	mustWrite(t, filepath.Join(home, ".claude", "dross", defaults.File),
		"[remote_defaults]\nauth_env = \""+absentToken+"\"\n")

	// scaffoldDoctorRepo fatals if the repo it builds is not doctor-clean.
	dir := scaffoldDoctorRepo(t)

	if body := mustRead(t, filepath.Join(dir, ".dross", "project.toml")); strings.Contains(body, absentToken) {
		t.Errorf("the scaffold adopted the ambient defaults' auth_env %q:\n%s", absentToken, body)
	}
}

// TestHermeticHome_DoctorScaffoldOwnsItsToken keeps the scaffold's two halves
// in step: the env var it exports and the one it writes to project.toml must be
// the same name, or doctor reports an unset token for a var nothing set.
func TestHermeticHome_DoctorScaffoldOwnsItsToken(t *testing.T) {
	dir := scaffoldDoctorRepo(t)

	body := mustRead(t, filepath.Join(dir, ".dross", "project.toml"))
	if want := `auth_env = "` + doctorTokenEnv + `"`; !strings.Contains(body, want) {
		t.Errorf("project.toml does not carry %s:\n%s", want, body)
	}
	if os.Getenv(doctorTokenEnv) == "" {
		t.Errorf("the scaffold must export $%s, or doctor flags it as unset", doctorTokenEnv)
	}
}

// pinDials counts upstream lookups that reached doctor's default pin resolver.
var pinDials atomic.Int64

// countingPinResolver is the pin resolver every test in this binary gets
// unless it installs a stub. It never dials: it counts the lookup and answers
// with an error, and TestMain fails the binary if the count is non-zero after
// the run — a doctor test that would have reached proxy.golang.org or
// nodejs.org from a developer's laptop or CI is a test whose verdict depends on
// the network (locked decision doctor_net keeps doctor usable offline; its
// tests must be too).
type countingPinResolver struct{}

func (countingPinResolver) Releases(context.Context, pincheck.Site) ([]pincheck.Release, error) {
	pinDials.Add(1)
	return nil, errors.New("hermetic test binary: doctor's pin resolver would have reached the network — install a stub")
}

// pinDialErr is TestMain's verdict on the dial count.
func pinDialErr(n int64) error {
	if n == 0 {
		return nil
	}
	return fmt.Errorf("hermetic pin resolver: %d upstream lookup(s) reached doctor's default resolver — a test ran the Pin currency section without installing a stub (withPinResolver)", n)
}

// withPinResolver installs r as doctor's pin resolver for one test.
func withPinResolver(t *testing.T, r pincheck.Resolver) {
	t.Helper()
	prev := pinResolver
	pinResolver = r
	t.Cleanup(func() { pinResolver = prev })
}

// TestDialCounterTrips proves the guard can fire: a lookup through the default
// resolver increments the count TestMain gates on, and a non-zero count is an
// error. The one lookup made here is taken back so the binary stays green.
func TestDialCounterTrips(t *testing.T) {
	if _, ok := pinResolver.(countingPinResolver); !ok {
		t.Fatalf("pinResolver is %T — TestMain should have installed the counting resolver", pinResolver)
	}
	before := pinDials.Load()
	_, err := pinResolver.Releases(context.Background(), pincheck.Site{Kind: pincheck.KindNode, Name: "node", Version: "24.19.0", Pinned: true})
	if err == nil {
		t.Error("the counting resolver answered — it must fail every lookup")
	}
	if got := pinDials.Load(); got != before+1 {
		t.Errorf("dial count %d → %d, want one increment", before, got)
	}
	pinDials.Add(-1)
	if pinDialErr(1) == nil || pinDialErr(0) != nil {
		t.Error("pinDialErr must fail on a non-zero count and pass on zero")
	}
}

// releaseDials counts lookups that reached the default runtime releases.
var releaseDials atomic.Int64

// countingReleases is countingPinResolver for runtimeReleases: a test that has no
// stub would otherwise ask go.dev, nodejs.org or Microsoft.
type countingReleases struct{}

func (countingReleases) Lookup(context.Context, toolchain.Pin, toolchain.Platform) (toolchain.Release, error) {
	releaseDials.Add(1)
	return toolchain.Release{}, errors.New("hermetic test binary: the runtime release lookup would have reached the network — install a stub")
}

// releaseDialErr is TestMain's verdict on that count.
func releaseDialErr(n int64) error {
	if n == 0 {
		return nil
	}
	return fmt.Errorf("hermetic runtime releases: %d lookup(s) reached the default — a test planned a runtime install without a stub (withReleases)", n)
}

// withReleases installs r as the runtime release lookup for one test.
func withReleases(t *testing.T, r toolchain.Releases) {
	t.Helper()
	prev := runtimeReleases
	runtimeReleases = r
	t.Cleanup(func() { runtimeReleases = prev })
}

// TestReleaseDialsTrip proves that this guard is in place and can fire, as
// TestDialCounterTrips does for the other.
func TestReleaseDialsTrip(t *testing.T) {
	if _, ok := runtimeReleases.(countingReleases); !ok {
		t.Fatalf("runtimeReleases is %T — TestMain should have installed the counting one", runtimeReleases)
	}
	before := releaseDials.Load()
	if _, err := runtimeReleases.Lookup(context.Background(), toolchain.Pin{}, toolchain.Platform{}); err == nil {
		t.Error("the counting lookup answered — it must fail every one")
	}
	if got := releaseDials.Load(); got != before+1 {
		t.Errorf("dial count %d → %d, want one increment", before, got)
	}
	releaseDials.Add(-1)
	if releaseDialErr(1) == nil || releaseDialErr(0) != nil {
		t.Error("releaseDialErr must fail on a non-zero count and pass on zero")
	}
}
