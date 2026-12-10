package cmd

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/Rivil/dross/internal/boardsync"
	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/ship"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/telemetry"
)

// allowBoardHost adds the board fake's address to this machine's allowlist,
// next to whatever is already there (the forge mock, in the ship fixture).
func allowBoardHost(t *testing.T, dir string, f *taskCloseFake) {
	t.Helper()
	var local struct {
		AllowHosts string `toml:"allow_hosts"`
	}
	if _, err := toml.DecodeFile(filepath.Join(dir, ".dross", LocalFile), &local); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	hosts := f.srv.Listener.Addr().String()
	if local.AllowHosts != "" {
		hosts = local.AllowHosts + "," + hosts
	}
	if err := runCmd(t, Local(), "set", "allow_hosts", hosts); err != nil {
		t.Fatal(err)
	}
}

// pointBoardAt makes [board] f, in the dialect f.provider names — forgejo when
// the test set none.
func pointBoardAt(t *testing.T, f *taskCloseFake, on bool, authEnv string) {
	t.Helper()
	f.mu.Lock()
	if f.provider == "" {
		f.provider = "forgejo"
	}
	provider := f.provider
	f.mu.Unlock()
	for _, kv := range [][2]string{
		{"board.provider", provider},
		{"board.base_url", f.srv.URL},
		{"board.auth_env", authEnv},
		{"board.project", "me/proj"},
		{"board.enabled", strconv.FormatBool(on)},
	} {
		mustRunSet(t, kv[0], kv[1])
	}
}

// boardCompleteFixture ships phase x — now carrying a two-task plan — through
// the mock forge, squash-merges it on origin, and points [board] at f. It
// stops just before `dross phase complete`.
func boardCompleteFixture(t *testing.T, f *taskCloseFake, on bool, authEnv string) string {
	t.Helper()
	dir := shipFixture(t, "https://forge.example/me/p.git")
	shipMockFlow(t, dir)
	stubPRMerged(t, true)
	t.Setenv("MOCK_TOKEN", "secret")
	allowBoardHost(t, dir, f)
	pointBoardAt(t, f, on, authEnv)
	writePlan(t, dir, "x", "task_seq = 2\n\n[phase]\n  id = \"x\"\n\n[[task]]\n  id = \"t-1\"\n  wave = 1\n  title = \"one\"\n  status = \"done\"\n\n[[task]]\n  id = \"t-2\"\n  wave = 1\n  title = \"two\"\n  status = \"done\"\n")
	gitCommit(t, dir, "test: board config and a plan")

	mustGit(t, dir, "push", "-q", "origin", "main:main")
	mustGit(t, dir, "fetch", "-q", "origin")
	if err := runCmd(t, Ship()); err != nil {
		t.Fatalf("ship: %v", err)
	}
	simulateSquashMerge(t, dir, "phase/x", "main")
	return dir
}

// phaseCards splits the fake's cards for phase id into the phase card and the
// task cards. A card whose identity labels were collected still counts as
// what it was minted as.
func phaseCards(t *testing.T, f *taskCloseFake, id string) (phaseCard string, tasks []string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, labels := range f.issues {
		isPhase, isTask := false, false
		for _, l := range append(append([]string(nil), labels...), f.stripped[key]...) {
			isPhase = isPhase || l == "dross/phase:"+id
			isTask = isTask || strings.HasPrefix(l, "dross/task:"+id+"/")
		}
		switch {
		case isTask:
			tasks = append(tasks, key)
		case isPhase:
			phaseCard = key
		}
	}
	return phaseCard, tasks
}

func wantCardTerminal(t *testing.T, f *taskCloseFake, key, status string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed[key] {
		t.Errorf("card %s reads open", key)
	}
	if !slicesHas(f.issues[key], "dross/status:"+status) {
		t.Errorf("card %s labels = %v, want dross/status:%s", key, f.issues[key], status)
	}
}

func wantBoardFinalized(t *testing.T, f *taskCloseFake) {
	t.Helper()
	phaseCard, tasks := phaseCards(t, f, "x")
	if phaseCard == "" || len(tasks) != 2 {
		t.Fatalf("cards: phase %q, tasks %v — want one phase card and two task cards", phaseCard, tasks)
	}
	for _, k := range tasks {
		wantCardTerminal(t, f, k, "task-complete")
	}
	wantCardTerminal(t, f, phaseCard, "complete")
}

// TestCompleteFinalizesTheBoard: `dross phase complete` leaves every card
// closed at its terminal state, a clean tree, and the base level with origin.
func TestCompleteFinalizesTheBoard(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	if err := runCmd(t, Phase(), "complete", "x"); err != nil {
		t.Fatalf("complete: %v", err)
	}
	wantBoardFinalized(t, f)
	if out := mustGit(t, dir, "status", "--porcelain"); out != "" {
		t.Errorf("complete left the tree dirty:\n%s", out)
	}
	if local, origin := mustGit(t, dir, "rev-parse", "main"), mustGit(t, dir, "rev-parse", "origin/main"); local != origin {
		t.Errorf("main %s is not level with origin/main %s", local, origin)
	}
}

// TestCompleteBoardFailureKeepsCompletion: a board that refuses leaves the
// completion standing — record written, status complete, branches gone, the
// completed and branch lines printed, the outcome event recorded — and the
// error names the retry, which then finishes the job.
func TestCompleteBoardFailureKeepsCompletion(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	f.mu.Lock()
	f.refuse["1"] = true // the phase card is created first
	f.mu.Unlock()
	t.Setenv("DROSS_NO_TELEMETRY", "")
	// Telemetry lands under the package-wide test HOME, so count this run's
	// event rather than trusting one some earlier test may have left behind.
	before := phaseCompleteEvents(t)

	var err error
	out := captureStdout(t, func() { err = runCmd(t, Phase(), "complete", "x") })
	if err == nil || !strings.Contains(err.Error(), "dross issue phase finalize x") {
		t.Fatalf("err = %v, want the finalize retry named", err)
	}
	for _, want := range []string{"completed x", "branch:"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q — the board failure replaced the completion narration:\n%s", want, out)
		}
	}
	root := filepath.Join(dir, ".dross")
	s, lerr := state.Load(filepath.Join(root, state.File))
	if lerr != nil || !hasAction(s, "completed x") {
		t.Errorf("the completion record is missing (load err %v)", lerr)
	}
	if ch, cerr := changes.Load(changes.FilePath(root, "x"), "x"); cerr != nil || !ch.Complete() {
		t.Errorf("changes.json does not read complete (err %v)", cerr)
	}
	if _, gerr := gitOut(dir, "rev-parse", "--verify", "--quiet", "refs/heads/phase/x"); gerr == nil {
		t.Error("phase/x still exists locally")
	}
	if remote := mustGit(t, dir, "ls-remote", "--heads", "origin", "phase/x"); remote != "" {
		t.Errorf("phase/x still exists on origin: %s", remote)
	}
	if got := phaseCompleteEvents(t); got != before+1 {
		t.Errorf("phase_complete outcome events %d → %d, want one recorded by this run", before, got)
	}

	f.mu.Lock()
	f.refuse = map[string]bool{}
	f.mu.Unlock()
	if err := runCmd(t, Issue(), "phase", "finalize", "x"); err != nil {
		t.Fatalf("the finalize retry: %v", err)
	}
	wantBoardFinalized(t, f)
}

// TestCompleteBoardOffMakesNoCall: with board sync off, complete builds no
// client, sends nothing, and says nothing about a board.
func TestCompleteBoardOffMakesNoCall(t *testing.T) {
	f := newTaskCloseFake(t)
	boardCompleteFixture(t, f, false, "MOCK_TOKEN")
	var err error
	out := captureStdout(t, func() { err = runCmd(t, Phase(), "complete", "x") })
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	f.mu.Lock()
	requests := f.requests
	f.mu.Unlock()
	if requests != 0 {
		t.Errorf("board sync off, yet complete sent %d board request(s)", requests)
	}
	if strings.Contains(out, "board") {
		t.Errorf("board sync off, yet complete printed a board line:\n%s", out)
	}
}

// TestCompleteRerunIsReadOnly: re-running complete over a finished board only
// reads — no write request, no chore commit, board.json byte-identical.
func TestCompleteRerunIsReadOnly(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	if err := runCmd(t, Phase(), "complete", "x"); err != nil {
		t.Fatalf("complete: %v", err)
	}
	writes := 0
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
		}
		f.handle(w, r)
	})
	head := mustGit(t, dir, "rev-parse", "HEAD")
	boardPath := filepath.Join(dir, ".dross", "board.json")
	before := mustRead(t, boardPath)

	if len(f.deletedLabels()) == 0 {
		t.Fatal("the first complete collected no tag — the re-run below would prove nothing")
	}
	// The forge seams a re-run must never reach: a chore PR opened or armed
	// means it found something to publish.
	prevOpen, prevAuto := ship.OpenPRFunc, ship.AutoMergePRFunc
	t.Cleanup(func() { ship.OpenPRFunc, ship.AutoMergePRFunc = prevOpen, prevAuto })
	opened, armed := 0, 0
	ship.OpenPRFunc = func(o ship.OpenOpts) (*ship.OpenResult, error) {
		opened++
		return prevOpen(o)
	}
	ship.AutoMergePRFunc = func(o ship.OpenOpts, n int, method string) (ship.AutoMergeResult, error) {
		armed++
		return prevAuto(o, n, method)
	}

	for _, rerun := range [][]string{{"phase", "complete", "x"}, {"issue", "phase", "finalize", "x"}} {
		cmd := Phase()
		if rerun[0] == "issue" {
			cmd = Issue()
		}
		if err := runCmd(t, cmd, rerun[1:]...); err != nil {
			t.Fatalf("re-running %v: %v", rerun, err)
		}
		if writes != 0 {
			t.Errorf("re-running %v sent %d write request(s) to the board", rerun, writes)
		}
		if got := mustGit(t, dir, "rev-parse", "HEAD"); got != head {
			t.Errorf("re-running %v committed: HEAD %s → %s", rerun, head, got)
		}
		if mustRead(t, boardPath) != before {
			t.Errorf("re-running %v changed board.json", rerun)
		}
	}
	if opened != 0 || armed != 0 {
		t.Errorf("a re-run opened %d chore PR(s) and armed %d", opened, armed)
	}
}

// TestCompleteUnreachableBoardNamesRetry: a board dross cannot even open — its
// token variable unset — fails complete only after the completion is written.
func TestCompleteUnreachableBoardNamesRetry(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "DROSS_TEST_UNSET_BOARD_TOKEN")
	err := runCmd(t, Phase(), "complete", "x")
	if err == nil || !strings.Contains(err.Error(), "dross issue phase finalize x") {
		t.Fatalf("err = %v, want the finalize retry named", err)
	}
	s, lerr := state.Load(filepath.Join(dir, ".dross", state.File))
	if lerr != nil || !hasAction(s, "completed x") {
		t.Errorf("the completion record was not written before the board was opened (load err %v)", lerr)
	}
}

// TestIssuePhaseFinalizeGuards: with board sync off the verb does nothing and
// sends nothing; with it on, it refuses to run off the phase's recorded base.
func TestIssuePhaseFinalizeGuards(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	if err := runCmd(t, Phase(), "complete", "x"); err != nil {
		t.Fatalf("complete: %v", err)
	}

	mustGit(t, dir, "switch", "-q", "-c", "elsewhere")
	err := runCmd(t, Issue(), "phase", "finalize", "x")
	if err == nil || !strings.Contains(err.Error(), "HEAD is on elsewhere") {
		t.Errorf("off the recorded base: err = %v, want a refusal naming the branch", err)
	}

	mustRunSet(t, "board.enabled", "false")
	f.mu.Lock()
	f.requests = 0
	f.mu.Unlock()
	if err := runCmd(t, Issue(), "phase", "finalize", "x"); err != nil {
		t.Errorf("board off: err = %v, want a silent exit 0", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.requests != 0 {
		t.Errorf("board off, yet finalize sent %d request(s)", f.requests)
	}
}

// TestFinalizeBoardRoutesThroughChorePR: on a protected base, the board.json
// the finalizer writes goes out through the chore-PR path — into the open
// completion-record chore PR, not a second one — and main is never pushed.
func TestFinalizeBoardRoutesThroughChorePR(t *testing.T) {
	f := newTaskCloseFake(t)
	dir, origin := setupMilestoneRepo(t)
	setProtectRemote(t, dir, "github", "")
	t.Setenv("MOCK_TOKEN", "secret")
	allowBoardHost(t, dir, f)
	pointBoardAt(t, f, true, "MOCK_TOKEN")
	writeSpec(t, dir, "p", "[phase]\n  id = \"p\"\n  title = \"P\"\n")
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "p", "changes.json"), `{"phase":"p","status":"complete","tasks":{}}`)
	mustGit(t, dir, "add", ".dross")
	mustGit(t, dir, "commit", "-q", "-m", "phase p complete")
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")
	choreCommit(t, dir, "completion-record.md") // already out in an open chore PR

	log := protectedOrigin(t, origin, false)
	stubBranchRules(t, protectedRules(t))
	s := &choreSeams{open: &ship.OpenResult{Number: 40, URL: "https://github.com/o/r/pull/40"}, autoRes: ship.AutoMergeResult{AutoEnabled: true}}
	stubChoreSeams(t, s)

	if err := finalizeBoard(dir, "p", "main"); err != nil {
		t.Fatalf("finalizeBoard: %v", err)
	}
	if len(s.opened) != 0 {
		t.Errorf("opened %d new chore PR(s), want the open one reused", len(s.opened))
	}
	if got := baseUpdates(t, log); len(got) != 0 {
		t.Errorf("main was offered directly: %v", got)
	}
	if out := mustGit(t, dir, "status", "--porcelain"); out != "" {
		t.Errorf("the tree is dirty after finalizing:\n%s", out)
	}
	if got := originRef(t, origin, "refs/heads/dross-chores/main"); got != mustGit(t, dir, "rev-parse", "main") {
		t.Errorf("dross-chores/main = %q, want local main's tip carrying board.json", got)
	}
	phaseCard, _ := phaseCards(t, f, "p")
	if phaseCard == "" {
		t.Fatal("no phase card was created")
	}
	wantCardTerminal(t, f, phaseCard, "complete")
}

// TestCompleteBoardHTTPErrorKeepsCompletion: a tracker answering 500 to the
// close is a failure like any other — the completion stands and the retry is
// named.
func TestCompleteBoardHTTPErrorKeepsCompletion(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		f.handle(w, r)
	})
	err := runCmd(t, Phase(), "complete", "x")
	if err == nil || !strings.Contains(err.Error(), "dross issue phase finalize x") {
		t.Fatalf("err = %v, want the finalize retry named", err)
	}
	s, lerr := state.Load(filepath.Join(dir, ".dross", state.File))
	if lerr != nil || !hasAction(s, "completed x") {
		t.Errorf("the completion record is missing after a board 500 (load err %v)", lerr)
	}
}

// TestIssuePhaseFinalizeTakesBase: a phase with no recorded base — completed
// with --base — is finalized by naming the base the same way.
func TestIssuePhaseFinalizeTakesBase(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	if err := runCmd(t, Phase(), "complete", "x"); err != nil {
		t.Fatalf("complete: %v", err)
	}
	// Drop the recorded base: the shape a --base completion leaves behind.
	cpath := filepath.Join(dir, ".dross", "phases", "x", "changes.json")
	mustWrite(t, cpath, strings.Replace(mustRead(t, cpath), `"base": "main"`, `"base": ""`, 1))
	mustGit(t, dir, "commit", "-q", "-am", "test: no recorded base")

	if err := runCmd(t, Issue(), "phase", "finalize", "x"); err == nil {
		t.Fatal("finalize with no recorded base and no --base succeeded")
	}
	if err := runCmd(t, Issue(), "phase", "finalize", "x", "--base", "main"); err != nil {
		t.Fatalf("finalize --base main: %v", err)
	}
}

// phaseCompleteEvents counts the phase_complete outcome events in telemetry.
func phaseCompleteEvents(t *testing.T) int {
	t.Helper()
	evs, err := telemetry.Load(telemetryPath())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Kind == "outcome" && e.Command == "phase_complete" {
			n++
		}
	}
	return n
}

// finalizeStepFixture is TestFinalizeBoardRoutesThroughChorePR's protected
// base — phase p complete, main refusing direct pushes, board on f — with no
// open chore PR, so publishing board.json opens one. publishFails makes that
// open fail.
func finalizeStepFixture(t *testing.T, f *taskCloseFake, publishFails bool) string {
	t.Helper()
	dir, origin := setupMilestoneRepo(t)
	setProtectRemote(t, dir, "github", "")
	t.Setenv("MOCK_TOKEN", "secret")
	allowBoardHost(t, dir, f)
	pointBoardAt(t, f, true, "MOCK_TOKEN")
	writeSpec(t, dir, "p", "[phase]\n  id = \"p\"\n  title = \"P\"\n")
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "p", "changes.json"), `{"phase":"p","status":"complete","tasks":{}}`)
	mustGit(t, dir, "add", ".dross")
	mustGit(t, dir, "commit", "-q", "-m", "phase p complete")
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")

	protectedOrigin(t, origin, false)
	stubBranchRules(t, protectedRules(t))
	stubChoreSeams(t, &choreSeams{autoRes: ship.AutoMergeResult{AutoEnabled: true}})
	if publishFails {
		ship.OpenPRFunc = func(ship.OpenOpts) (*ship.OpenResult, error) {
			return nil, errors.New("forge said no")
		}
	}
	return dir
}

// TestCompletePublishOnlyFailureNamesThePublishStep (c-3): every card closed,
// only board.json's chore publish failed — the error names the publish step
// and its retry, and never says the board was not finalized.
func TestCompletePublishOnlyFailureNamesThePublishStep(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := finalizeStepFixture(t, f, true)
	err := boardNotFinalized("p", finalizeBoard(dir, "p", "main"))
	for _, want := range []string{"publish board.json", "dross issue phase finalize p", "every board card is closed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "was not finalized") {
		t.Errorf("err = %q says the board was not finalized, yet every card closed", err)
	}
	phaseCard, _ := phaseCards(t, f, "p")
	if phaseCard == "" {
		t.Fatal("no phase card was created")
	}
	wantCardTerminal(t, f, phaseCard, "complete")
}

// TestCompleteCardFailureStillNotFinalized: a refused card with the publish
// fine is still "board was not finalized" — not every failure is a publish.
func TestCompleteCardFailureStillNotFinalized(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := finalizeStepFixture(t, f, false)
	f.mu.Lock()
	f.refuse["1"] = true // the phase card is created first
	f.mu.Unlock()
	err := boardNotFinalized("p", finalizeBoard(dir, "p", "main"))
	if !strings.Contains(err.Error(), "board was not finalized") || !strings.Contains(err.Error(), "dross issue phase finalize p") {
		t.Errorf("err = %q, want the not-finalized text and its retry", err)
	}
	if strings.Contains(err.Error(), "every board card is closed") || strings.Contains(err.Error(), "publish board.json") {
		t.Errorf("err = %q blames the publish for a refused card", err)
	}
}

// TestCompleteCardAndPublishFailureNamesBoth: a refused card AND a failed
// publish — the message names the card and the publish step.
func TestCompleteCardAndPublishFailureNamesBoth(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := finalizeStepFixture(t, f, true)
	f.mu.Lock()
	f.refuse["1"] = true
	f.mu.Unlock()
	err := boardNotFinalized("p", finalizeBoard(dir, "p", "main"))
	for _, want := range []string{"board was not finalized", "publish board.json", "phase 1", "dross issue phase finalize p"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}
}

// TestBoardNotFinalizedClassifiesSteps pins the classifier over each shape
// finalizeBoard returns.
func TestBoardNotFinalizedClassifiesSteps(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name         string
		err          error
		notFinalized bool
		names        string
	}{
		{"board unreachable", errors.New("YOUTRACK_TOKEN is unset"), true, ""},
		{"cards", &finalizeStepError{Step: stepCloseCards, Err: boom}, true, ""},
		{"commit only", errors.Join(nil, &finalizeStepError{Step: stepCommitBoard, Err: boom}), false, "commit board.json failed"},
		{"publish only", errors.Join(nil, &finalizeStepError{Step: stepPublishBoard, Err: boom}), false, "publish board.json failed"},
		{"cards and publish", errors.Join(&finalizeStepError{Step: stepCloseCards, Err: boom}, &finalizeStepError{Step: stepPublishBoard, Err: boom}), true, "publish board.json failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := boardNotFinalized("x", tc.err).Error()
			if got := strings.Contains(msg, "was not finalized"); got != tc.notFinalized {
				t.Errorf("msg = %q, not-finalized = %v, want %v", msg, got, tc.notFinalized)
			}
			if tc.names != "" && !strings.Contains(msg, tc.names) {
				t.Errorf("msg = %q, want %q", msg, tc.names)
			}
			if !strings.Contains(msg, "dross issue phase finalize x") {
				t.Errorf("msg = %q, want the retry named", msg)
			}
		})
	}
}

// finalizeTagsLeft is every identity tag of phase id still on f: in its label
// index or on any card.
func finalizeTagsLeft(f *taskCloseFake, id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	isIdentity := func(l string) bool {
		return l == boardsync.PhaseLabel(id) || strings.HasPrefix(l, boardsync.TaskLabel(id, ""))
	}
	var left []string
	for name := range f.labelIDs {
		if isIdentity(name) {
			left = append(left, "index: "+name)
		}
	}
	for key, labels := range f.issues {
		for _, l := range labels {
			if isIdentity(l) {
				left = append(left, "card "+key+": "+l)
			}
		}
	}
	return left
}

// finalizeTagsIdentity is phase x's three identity tags: the phase's and its
// two tasks'.
var finalizeTagsIdentity = []string{"dross/phase:x", "dross/task:x/t-1", "dross/task:x/t-2"}

// TestCompleteCollectsPhaseTags (c-5, c-7): on the forgejo and gitlab
// dialects, complete closes every card and then deletes the phase's identity
// tags — none is left in the index or on a card — and a reap run afterwards
// finds every card through board.json: nothing missing, nothing unclassifiable.
func TestCompleteCollectsPhaseTags(t *testing.T) {
	for _, provider := range []string{"forgejo", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			f := newTaskCloseFake(t)
			f.mu.Lock()
			f.provider = provider
			f.mu.Unlock()
			boardCompleteFixture(t, f, true, "MOCK_TOKEN")
			var err error
			out := captureStdout(t, func() { err = runCmd(t, Phase(), "complete", "x") })
			if err != nil {
				t.Fatalf("complete: %v", err)
			}
			wantBoardFinalized(t, f)
			if left := finalizeTagsLeft(f, "x"); len(left) != 0 {
				t.Errorf("identity tags left on the board after complete: %v", left)
			}
			deleted := f.deletedLabels()
			for _, tag := range finalizeTagsIdentity {
				if !slicesHas(deleted, tag) {
					t.Errorf("deleted labels %v lack %s", deleted, tag)
				}
			}
			if !strings.Contains(out, "board tags: collected 3, kept 0") {
				t.Errorf("stdout lacks the collect narration:\n%s", out)
			}

			var reapErr error
			reap := captureStdout(t, func() { reapErr = runCmd(t, Issue(), "reap") })
			if reapErr != nil {
				t.Fatalf("reap: %v", reapErr)
			}
			if strings.Contains(reap, "Missing") || strings.Contains(reap, "Unclassifiable") {
				t.Errorf("reap after the collecting complete found cards missing or unclassifiable:\n%s", reap)
			}
		})
	}
}

// TestCompletePublishFailureLeavesTagsForTheRetry: a board.json publish that
// fails collects nothing — the links that would replace the tags are not out
// — and the finalize retry, with the publish working, collects them.
func TestCompletePublishFailureLeavesTagsForTheRetry(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := finalizeStepFixture(t, f, true)
	err := boardNotFinalized("p", finalizeBoard(dir, "p", "main"))
	if err == nil || !strings.Contains(err.Error(), "publish board.json") {
		t.Fatalf("err = %v, want the publish step named", err)
	}
	if got := f.deletedLabels(); len(got) != 0 {
		t.Errorf("a failed publish still deleted %v", got)
	}
	if left := finalizeTagsLeft(f, "p"); len(left) == 0 {
		t.Fatal("the fixture minted no identity tag — the retry below would prove nothing")
	}

	stubChoreSeams(t, &choreSeams{autoRes: ship.AutoMergeResult{AutoEnabled: true}})
	if err := runCmd(t, Issue(), "phase", "finalize", "p", "--base", "main"); err != nil {
		t.Fatalf("the finalize retry: %v", err)
	}
	if got := f.deletedLabels(); !slicesHas(got, "dross/phase:p") {
		t.Errorf("the retry deleted %v, want dross/phase:p", got)
	}
	if left := finalizeTagsLeft(f, "p"); len(left) != 0 {
		t.Errorf("identity tags left after the retry: %v", left)
	}
}

// TestCompleteTagDeleteFailureNamesCollectStep: a tracker answering 500 to the
// label DELETE fails complete naming the collect step and its retry, never
// "was not finalized" — every card is closed.
func TestCompleteTagDeleteFailureNamesCollectStep(t *testing.T) {
	f := newTaskCloseFake(t)
	boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		f.handle(w, r)
	})
	err := runCmd(t, Phase(), "complete", "x")
	if err == nil {
		t.Fatal("complete succeeded with every label DELETE refused")
	}
	for _, want := range []string{"collect tags", "dross issue phase finalize x"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "was not finalized") {
		t.Errorf("err = %q says the board was not finalized, yet every card closed", err)
	}
	wantBoardFinalized(t, f)
}

// TestCompleteKeepsATagAForeignCardCarries: a card board.json does not link —
// filed by hand, carrying dross/phase:x — keeps that tag; complete still exits
// 0, collects the task tags, and names the kept tag and the card.
func TestCompleteKeepsATagAForeignCardCarries(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := boardCompleteFixture(t, f, true, "MOCK_TOKEN")
	// The cards exist and are linked before complete, as after any phase
	// that synced its board; only then does the foreign card appear.
	for _, sync := range [][]string{{"phase", "sync", "x"}, {"task", "sync", "x"}} {
		if err := runCmd(t, Issue(), sync...); err != nil {
			t.Fatalf("issue %v: %v", sync, err)
		}
	}
	gitCommit(t, dir, "test: the board synced")
	f.mu.Lock()
	f.issues["900"] = []string{"dross/phase:x"}
	f.mu.Unlock()

	var err error
	out := captureStdout(t, func() { err = runCmd(t, Phase(), "complete", "x") })
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "board tags:") {
			line = l
		}
	}
	if !strings.Contains(line, "kept 1") || !strings.Contains(line, "dross/phase:x") || !strings.Contains(line, "900") {
		t.Errorf("board tags line = %q, want the kept dross/phase:x and card 900 named\n%s", line, out)
	}
	if got := f.labelsOf("900"); !slicesHas(got, "dross/phase:x") {
		t.Errorf("the foreign card's labels = %v, want dross/phase:x kept", got)
	}
	if deleted := f.deletedLabels(); slicesHas(deleted, "dross/phase:x") || !slicesHas(deleted, "dross/task:x/t-1") || !slicesHas(deleted, "dross/task:x/t-2") {
		t.Errorf("deleted %v, want both task tags and not the phase tag", deleted)
	}
}

// TestCompleteCollectsADOTags (c-5): on Azure Boards the tags go through
// _apis/wit/tags — the fake fails the run on a DELETE it does not route — and
// no work item or tag definition keeps one of phase x's.
func TestCompleteCollectsADOTags(t *testing.T) {
	f := newADOFake(t)
	adoCompleteFixture(t, f)
	if err := runCmd(t, Phase(), "complete", "x"); err != nil {
		t.Fatalf("complete: %v", err)
	}
	deleted := f.deletedTags()
	for _, tag := range finalizeTagsIdentity {
		if !slicesHas(deleted, tag) {
			t.Errorf("deleted tags %v lack %s", deleted, tag)
		}
	}
	for _, def := range f.definedTags() {
		if def == "dross/phase:x" || strings.HasPrefix(def, "dross/task:x/") {
			t.Errorf("tag definition %s survived complete", def)
		}
	}
	for _, id := range append(f.idsOf(adoFakeRequirement), f.idsOf("Task")...) {
		if tags := f.tagsOf(id); strings.Contains(tags, "dross/phase:x") || strings.Contains(tags, "dross/task:x/") {
			t.Errorf("work item %d still carries %q", id, tags)
		}
	}
}
