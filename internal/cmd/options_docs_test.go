package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Rivil/dross/assets"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
	"github.com/spf13/pflag"
)

// optionsPrompt reads the /dross-options prompt, which is the only surface that
// claims to reach EVERY dross-managed setting, expanded with its partials so a
// setting documented in one is still seen.
func optionsPrompt(t *testing.T) string {
	t.Helper()
	return expandedPrompt(t, "options.md")
}

// rawOptionsBase is base options.md alone, without its partials: what an
// options walk loads before it fetches anything.
func rawOptionsBase(t *testing.T) string {
	t.Helper()
	b, err := assets.FS.ReadFile("prompts/options.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestOptionsNamesEveryLocalKeyInline (c-2): §14 of the BASE prompt names every
// local.toml key, so a walk that only reads settings sees them all without a
// fetch. The partials carry how to change a key; the base must still say it
// exists. The consent keys are listed by hand because localKeys holds only the
// keys `dross local set` writes, and those three are the ones it refuses.
func TestOptionsNamesEveryLocalKeyInline(t *testing.T) {
	section := sectionOf(rawOptionsBase(t), "## 14. ", "## 15. ")
	if section == "" {
		t.Fatal("base options.md has no §14 ending at §15")
	}
	keys := []string{"mutation_remote_host", "mutation_remote_workdir", "trusted_test_command"}
	for key := range localKeys {
		keys = append(keys, key)
	}
	for _, key := range keys {
		if !strings.Contains(section, "`"+key+"`") {
			t.Errorf("base options.md §14 does not name the local.toml key %q", key)
		}
	}
}

// TestOptionsCommonPathFetchesNothing (c-2): a walk that only reads settings
// fetches no partial; editing test lanes and changing the remote grant or a
// tuning knob each fetch exactly their own.
func TestOptionsCommonPathFetchesNothing(t *testing.T) {
	common, err := assets.Fetched(promptFS, "options", assets.CommonPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(common) != 0 {
		t.Errorf("an options walk fetches %v on the common path; want nothing", common)
	}
	for _, c := range []struct{ key, value, want string }{
		{"lanes", "editing", "lanes"},
		{"remote", "changing", "remote"},
		{"provider", "azure-devops", "ado-remote,ado-board"},
	} {
		facts := assets.CommonPath()
		facts[c.key] = c.value
		got, err := assets.Fetched(promptFS, "options", facts)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("options under %s=%s fetches %v; want [%s]", c.key, c.value, got, c.want)
		}
	}
}

// TestOptionsCoversEveryLocalKey walks localKeys itself rather than a hand-typed
// list, so a key added to the store without a line in the prompt fails here.
//
// The store is the case that motivated this test: .dross/local.toml is
// gitignored, absent from `dross project show`, and every value in it was
// written by a one-shot command. If the settings surface does not name a key,
// nothing else will, and the user finds out it exists by reading source.
func TestOptionsCoversEveryLocalKey(t *testing.T) {
	prompt := optionsPrompt(t)
	for key := range localKeys {
		if !strings.Contains(prompt, key) {
			t.Errorf("options.md does not mention the settable local key %q", key)
		}
	}
}

// TestOptionsCoversTheConsentVerbs pins the keys `dross local set` deliberately
// REFUSES.
//
// They are the ones a settings surface is most likely to miss, precisely
// because the generic key-writer cannot reach them — and the ones whose absence
// costs most, since a stale grant or a lapsed trust is silent until a verify
// refuses to run.
func TestOptionsCoversTheConsentVerbs(t *testing.T) {
	prompt := optionsPrompt(t)
	for _, want := range []string{
		"mutation remote grant",
		"mutation remote revoke",
		"mutation remote status",
		"dross trust",
		"trusted_test_command",
		"mutation_remote_host",
		// The lane grant is the newest member of the same family, and the
		// one a settings surface is most likely to miss: it is keyed per
		// lane, so a user who never opens local.toml has no way to learn
		// that renaming a lane silently untrusts it.
		"dross test lane add",
		"dross trust --lane",
		"trusted_lane_commands",
		// --selector changes what a consented lane spawns, so a settings
		// surface claiming to reach every dross-managed setting cannot omit
		// the one field that does that.
		"--selector",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("options.md does not mention %q", want)
		}
	}
	// ...and it must not tell the user to write a grant key through the generic
	// writer, which would be the consent_model decision inverted.
	for _, forbidden := range []string{
		"local set mutation_remote_host",
		"local set mutation_remote_workdir",
		"local set trusted_test_command",
		"local set trusted_lane_commands",
	} {
		if strings.Contains(prompt, forbidden) {
			t.Errorf("options.md tells the user to write a consent key via the generic key-writer: %q", forbidden)
		}
	}
}

// TestOptionsCoversEveryProjectSection is the drift guard for project.toml.
//
// options.md instructs the reader to STOP on a field it does not cover, calling
// that a schema-vs-prompt drift bug. That instruction was itself unenforced:
// [board] and [mutation] were printed by `dross project show` while the prompt
// named neither. This asserts the top-level sections; adding a new one to the
// Project struct without a section here fails.
func TestOptionsCoversEveryProjectSection(t *testing.T) {
	prompt := optionsPrompt(t)
	for _, section := range []string{
		"project.", "stack.", "runtime.", "repo.", "remote.",
		"board.", "mutation.", "paths.", "env.", "goals.",
		"constraints", "competition",
	} {
		if !strings.Contains(prompt, section) {
			t.Errorf("options.md does not cover the project.toml section %q", section)
		}
	}
}

// TestOptionsCoversTheProviderConditionalRemoteFields.
//
// These three are the fields a reader skims past because they are empty in the
// common case — and each one is load-bearing for exactly one provider, where a
// missing value produces an auth failure that names nothing useful.
func TestOptionsCoversTheProviderConditionalRemoteFields(t *testing.T) {
	prompt := optionsPrompt(t)
	for _, want := range []string{
		"remote.auth_user", "remote.auth_scheme", "remote.project_id", "remote.api_version",
		"azure-devops",
		"board.auth_user", "board.github_project", "board.milestone_mode",
		"stack.profile",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("options.md does not mention %q", want)
		}
	}

	// The azure-devops auth guidance follows the auth_scheme lock: Basic :PAT by
	// default, bearer for Entra, private-token/basic ineffective, auth_user
	// ignored. The api_version bullet carries its default and the Server caps.
	// It lives in the ado-remote partial, which only an azure-devops walk loads.
	ado, err := assets.Partial(promptFS, "options", "ado-remote")
	if err != nil {
		t.Fatal(err)
	}
	for key, wants := range map[string][]string{
		"remote.auth_scheme": {"azure-devops", "`bearer` sends an Entra ID token", "`private-token` and `basic` have no effect"},
		"remote.auth_user":   {"azure-devops ignores it"},
		"remote.api_version": {"azure-devops", "`7.1`", "`5.0`", "`6.0`", "`7.0`"},
	} {
		bullet := optionsBullet(string(ado), key)
		if bullet == "" {
			t.Errorf("the ado-remote partial has no `- `%s`` bullet", key)
			continue
		}
		for _, want := range wants {
			if !strings.Contains(bullet, want) {
				t.Errorf("the %s bullet does not say %q: %s", key, want, bullet)
			}
		}
	}
}

// TestOptionsCoversADOBoardFields: §12 documents the azure-devops board — the
// provider value, the four keys that apply to it alone (each as its own bullet
// carrying what makes it actionable), and the rule that [board] never inherits
// from [remote], which is what a reader beside an Azure Repos remote gets
// wrong first.
func TestOptionsCoversADOBoardFields(t *testing.T) {
	section := optionsSection(t, 12)
	if !strings.Contains(section, "github · azure-devops)") {
		t.Errorf("§12 does not list azure-devops among the board.provider values:\n%s", section)
	}
	for key, wants := range map[string][]string{
		"board.api_version":    {"`7.1`", "`5.0`", "`6.0`", "`7.0`"},
		"board.auth_scheme":    {"`bearer`", "Entra ID", "empty user"},
		"board.area_path":      {"backslash", "default area"},
		"board.iteration_path": {"backslash", "default iteration"},
	} {
		bullet := optionsBullet(section, key)
		if bullet == "" {
			t.Errorf("§12 has no `- `%s`` bullet", key)
			continue
		}
		for _, want := range wants {
			if !strings.Contains(bullet, want) {
				t.Errorf("the %s bullet does not say %q: %s", key, want, bullet)
			}
		}
	}
	if !strings.Contains(section, "`[board]` never inherits from `[remote]`") {
		t.Errorf("§12 does not say [board] never inherits from [remote]:\n%s", section)
	}
	if !strings.Contains(section, "milestones are always Epics") {
		t.Errorf("§12 does not say milestone_mode is ignored on azure-devops (milestones are Epics)")
	}
}

// optionsBullet returns the options.md bullet line that documents key.
func optionsBullet(prompt, key string) string {
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "- `"+key+"` —") {
			return line
		}
	}
	return ""
}

// TestOptionsSaysMutationIsNotSettableThroughProjectSet.
//
// `dross project set mutation.adapters` fails — there is no dotted-path writer
// for [mutation]. A prompt that listed the field without that caveat would send
// the user into an error and leave the adapters allowlist unset, which is the
// state that makes `dross doctor` probe every toolchain and fail a Go-only repo
// over a missing npx.
func TestOptionsSaysMutationIsNotSettableThroughProjectSet(t *testing.T) {
	prompt := optionsPrompt(t)
	idx := strings.Index(prompt, "## 13. Mutation adapters")
	if idx < 0 {
		t.Fatal("options.md has no mutation adapters section")
	}
	section := prompt[idx:]
	if end := strings.Index(section[3:], "\n## "); end >= 0 {
		section = section[:end+3]
	}
	if !strings.Contains(section, "not settable") {
		t.Error("the mutation section does not say the fields are unsettable through `dross project set`")
	}
	if !strings.Contains(section, "mutation.adapters") {
		t.Error("the mutation section does not name mutation.adapters")
	}
}

// TestOptionsSectionNumbersAreContiguous keeps the numbering honest: the prompt
// cross-references sections by number ("see §11", "see §14"), and a duplicated
// or skipped heading silently points the reader at the wrong one.
//
// The base prompt is checked alone, because every heading must stay there for
// the section-pick gate to offer it without a fetch; the expanded prompt is
// checked too, so a partial cannot add a numbered heading that breaks the run.
func TestOptionsSectionNumbersAreContiguous(t *testing.T) {
	for name, prompt := range map[string]string{
		"base options.md":     rawOptionsBase(t),
		"expanded options.md": optionsPrompt(t),
	} {
		for _, problem := range sectionNumberProblems(prompt) {
			t.Errorf("%s: %s", name, problem)
		}
	}
}

// sectionNumberProblems reports each "## N." heading of prompt that breaks the
// sequence 0, 1, 2, …, and a sequence that stops short of §17.
func sectionNumberProblems(prompt string) []string {
	var problems []string
	seen := 0
	for _, line := range strings.Split(prompt, "\n") {
		if !strings.HasPrefix(line, "## ") {
			continue
		}
		rest := strings.TrimPrefix(line, "## ")
		dot := strings.Index(rest, ".")
		if dot <= 0 {
			continue // "## Section pick" and friends carry no number
		}
		n, err := strconv.Atoi(rest[:dot])
		if err != nil {
			continue
		}
		if n != seen {
			problems = append(problems, fmt.Sprintf("section heading %q breaks the sequence: expected %d", line, seen))
		}
		seen = n + 1
	}
	if seen < 17 {
		problems = append(problems, fmt.Sprintf("only %d numbered sections; the settings surface lost one", seen))
	}
	return problems
}

// TestReadmeDocumentsTestLanes is the documentation half of the lane surface,
// on the TestDocsCoverAllowHosts precedent: a flag nobody can find is a flag
// that does not exist.
//
// It names the two refusal exit codes as well as the verbs. Those are the
// codes a caller reads when a run did NOT happen, and an agent that treats an
// undocumented non-zero as a red suite is one commit away from the false-green
// the whole exit contract exists to prevent.
func TestReadmeDocumentsTestLanes(t *testing.T) {
	root := repoRootForDocs(t)
	b, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(b)
	for _, want := range []string{
		"dross test --files",
		"dross test lane add",
		"dross test lane remove",
		"runtime.test_lane",
		"dross trust --lane",
		// The pre-selector wording, kept intact: it is still one of the two
		// ways a run measures nothing, and an agent reading only the new
		// clause would have no name for the plain no-lane case.
		"matched no lane",
		// The selector surface. A shipped flag with no README line is a flag
		// nobody can find, which is the same rule `dross test --files`
		// already answers to.
		"--selector",
		"go-package",
		"--empty-exit",
		"selector miss",
		// The prepare surface. A bootstrap line is code the repo asks this
		// machine to run before its tests, so a reader who cannot find it
		// documented cannot know it exists to review.
		"--prepare",
		"dross test lane edit",
		// The template surface. It reaches runners the closed selector enum
		// cannot shape, and it is the one scoping field that changes the
		// consent line — a reader who cannot find it documented cannot know
		// why their granted lane went stale.
		"--selector-template",
		"--selector-join",
		"{path}",
		"{paths}",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md does not document %q", want)
		}
	}
	// The c-4 warning, in the README as well as at the two surfaces that print
	// it. It describes a lane that VALIDATES and still measures the whole
	// suite, so a reader who never meets the wording has no name for the one
	// failure a green scoped run can hide.
	for _, want := range []string{"./...", "runs the union"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md does not document the whole-tree warning: %q missing", want)
		}
	}
	// Exit 5 now has two causes, and an agent that only ever learned the first
	// reads an all-miss run as an unexplained non-zero — which is exactly the
	// state the exit contract exists to keep it out of.
	if !strings.Contains(readme, "every matched lane's selector collected nothing") {
		t.Error("README.md's exit-5 contract does not cover the all-miss run")
	}
	// Exit 7 is documented AND placed. The position is the contract: an agent
	// that read 7 as ranking below a red suite would commit on a run where a
	// lane never got as far as being measured.
	if !strings.Contains(readme, "`7`") {
		t.Fatal("README.md's `dross test` row does not name exit 7")
	}
	order := []string{"transport", "partial", "prepare", "red", "refused", "nothing-measured"}
	at := -1
	for _, name := range order {
		i := strings.Index(readme, "> "+name)
		if name == "transport" {
			i = strings.Index(readme, "mislead: transport")
		}
		if i < 0 {
			t.Fatalf("README.md's stated precedence order omits %q", name)
		}
		if i <= at {
			t.Errorf("README.md states %q out of precedence order", name)
		}
		at = i
	}
}

// TestOptionsDocumentsTheSelectorSurfaceCorrectly guards the two ways the
// settings prompt could describe this surface wrongly: by sending the reader to
// hand-edit project.toml, or by advertising a flag the command does not
// register.
//
// The remove-then-re-add assertion is RE-POINTED rather than dropped. It used
// to require the prompt to route match, command, selector and empty_exit
// through remove-then-re-add; lane-selector-custom made all four editable in
// place, so a doc still saying that sends the reader to a workaround that
// DROPS the lane's grant. What the guard protects is unchanged — a doc must
// never route a lane change around the CLI's refusals — so it now requires the
// prompt to name the in-place field set, and still refuses any instruction to
// open the [[runtime.test_lane]] block by hand.
func TestOptionsDocumentsTheSelectorSurfaceCorrectly(t *testing.T) {
	prompt := optionsPrompt(t)

	// Only the lane's NAME is remove-then-re-add now, and the prompt has to
	// say so: it keys the consent store, so it cannot move without the grant
	// moving with it.
	if !strings.Contains(prompt, "remove-then-re-add") {
		t.Error("options.md no longer says which lane change is remove-then-re-add")
	}
	if !strings.Contains(prompt, "dross test lane edit") {
		t.Error("options.md does not name `dross test lane edit`")
	}
	// Every field the edit verb writes must be named. A prompt that omitted
	// one would leave the reader believing that field still needs the
	// grant-dropping workaround.
	for _, field := range []string{
		"--match", "--command", "--prepare", "--selector",
		"--selector-template", "--selector-join", "--empty-exit",
		"--toolchain", "--install", "--vouch", "--relate",
	} {
		if !strings.Contains(prompt, field) {
			t.Errorf("options.md does not name the in-place-editable field %q", field)
		}
	}
	// The claim the phase falsified must be gone: a SENTENCE that routes one
	// of those four fields through remove-then-re-add is the failure this
	// guard was re-pointed to catch. Sentences, not lines — a markdown
	// paragraph is one line, and this one legitimately says "a blank command"
	// and "an empty match list" describing what the refusal gate catches.
	//
	// Word-bounded, so `trusted_lane_commands` is not read as the word
	// "command": the key name has to appear in the very sentence that explains
	// why the lane's NAME is the exception.
	editable := regexp.MustCompile(`\b(match|command|selector|empty_exit)\b`)
	namesTheException := false
	for _, sentence := range strings.Split(prompt, ". ") {
		if !strings.Contains(sentence, "remove-then-re-add") {
			continue
		}
		if got := editable.FindString(sentence); got != "" {
			t.Errorf("options.md still routes %s through remove-then-re-add: %q", got, sentence)
		}
		if regexp.MustCompile(`\bname\b`).MatchString(sentence) {
			namesTheException = true
		}
	}
	if !namesTheException {
		t.Error("options.md does not say that the lane's NAME is the one field remove-then-re-add still applies to")
	}
	for _, forbidden := range []string{
		"hand-edit runtime.test_lane",
		"edit the [[runtime.test_lane]] block",
		"edit runtime.test_lane",
	} {
		if strings.Contains(prompt, forbidden) {
			t.Errorf("options.md tells the reader to hand-edit a lane: %q", forbidden)
		}
	}

	// Every --flag advertised for a lane verb, in options.md AND in the
	// README, has to be one the cobra command actually registers. A doc naming
	// a flag that does not exist sends the user to a refusal.
	//
	// Both verbs are parsed, not just `lane add`: the edit verb now carries the
	// larger flag set, so a guard reading only the add examples would leave the
	// half most likely to drift unchecked.
	addFlags := map[string]bool{}
	testLaneAdd().Flags().VisitAll(func(f *pflag.Flag) { addFlags[f.Name] = true })
	editFlags := map[string]bool{}
	testLaneEdit().Flags().VisitAll(func(f *pflag.Flag) { editFlags[f.Name] = true })

	root := repoRootForDocs(t)
	readmeBytes, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	docs := []struct{ name, body string }{
		{"options.md", prompt},
		{"README.md", string(readmeBytes)},
	}
	for _, verb := range []struct {
		name       string
		registered map[string]bool
	}{
		{"dross test lane add", addFlags},
		{"dross test lane edit", editFlags},
	} {
		flagRe := regexp.MustCompile(regexp.QuoteMeta(verb.name) + `[^\n` + "`" + `]*`)
		checked := 0
		for _, doc := range docs {
			for _, example := range flagRe.FindAllString(doc.body, -1) {
				for _, tok := range strings.Fields(example) {
					if !strings.HasPrefix(tok, "--") {
						continue
					}
					name := strings.TrimPrefix(strings.SplitN(tok, "=", 2)[0], "--")
					name = strings.Trim(name, "`*_,.|")
					if name == "" {
						continue
					}
					checked++
					if !verb.registered[name] {
						t.Errorf("%s advertises `%s --%s`, which the command does not register (in %q)", doc.name, verb.name, name, example)
					}
				}
			}
		}
		if checked == 0 {
			t.Errorf("no `%s` flag example was found in either doc — the guard is vacuous for that verb", verb.name)
		}
	}
}

// lanesPartial reads the lanes partial alone, so a claim made only in base
// options.md cannot satisfy a test about what a lane editor is told.
func lanesPartial(t *testing.T) string {
	t.Helper()
	b, err := assets.FS.ReadFile("prompts/_options.lanes.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// lanesParagraph returns the partial's one paragraph opening with lead. Each
// claim is held to its own paragraph, so a stray mention elsewhere cannot stand
// in for the statement a reader goes looking for.
func lanesParagraph(t *testing.T, lead string) string {
	t.Helper()
	for _, para := range strings.Split(lanesPartial(t), "\n\n") {
		if strings.HasPrefix(para, lead) {
			return para
		}
	}
	t.Fatalf("_options.lanes.md has no paragraph opening %q", lead)
	return ""
}

// TestLanesPartialDocumentsVouching: each of these is a rule the CLI refuses on,
// so a reader who cannot find it meets it first as a refusal.
func TestLanesPartialDocumentsVouching(t *testing.T) {
	para := lanesParagraph(t, "**Letting a lane vouch for a commit.**")
	for _, want := range []string{
		"Only `path` lanes can vouch",
		"`go test` exits 0 on `[no test files]`",
		"both flags in one edit",
		"`--vouch=false` removes `vouch` and `relate` together",
		"`runtime.test_command`",
	} {
		if !strings.Contains(para, want) {
			t.Errorf("the vouching paragraph does not say %q:\n%s", want, para)
		}
	}
}

// TestLanesPartialDocumentsRelateContract: relate is a script the repo writes, so
// this paragraph is its specification. Each row is a way to write one that admits
// a commit nothing measured.
func TestLanesPartialDocumentsRelateContract(t *testing.T) {
	para := lanesParagraph(t, "**What `relate` must do.**")
	for _, want := range []string{
		"appended to it as shell-quoted arguments",
		"`--selector-template` shapes `command` only",
		"`<path><TAB><test>`",
		"A path it omits stays uncovered",
		"refuses the whole output",
		"`relate` vouches every test it names is collectable",
	} {
		if !strings.Contains(para, want) {
			t.Errorf("the relate paragraph does not say %q:\n%s", want, para)
		}
	}
}

// TestLanesPartialDocumentsExitContract: the runner's exit status is all dross
// reads, so a runner that passes on an empty set is a green that measured nothing.
func TestLanesPartialDocumentsExitContract(t *testing.T) {
	para := lanesParagraph(t, "**The exit contract.**")
	for _, want := range []string{
		"a runner must not exit 0 on collecting nothing",
		"`--empty-exit` is optional on a vouching lane",
		"it may not list `1`",
	} {
		if !strings.Contains(para, want) {
			t.Errorf("the exit contract does not say %q:\n%s", want, para)
		}
	}
}

// TestLanesPartialDocumentsTheGrants: declaring is not consenting, so a reader told
// only about the flags would set both and find neither does anything.
func TestLanesPartialDocumentsTheGrants(t *testing.T) {
	para := lanesParagraph(t, "**Vouch and `test_exempt` need `dross trust`.**")
	for _, want := range []string{
		"`dross trust --lane <name>`",
		"`dross trust --test-exempt`",
		"`dross project set runtime.test_exempt docs/**,*.md`",
		"never run either on the user's behalf",
	} {
		if !strings.Contains(para, want) {
			t.Errorf("the grants paragraph does not say %q:\n%s", want, para)
		}
	}
}

// TestLanesPartialKeepsTheVouchFlagsInTheirOwnSpan: the recorded `lane edit` span
// is a conservation row, so folding the new flags into it would lose the row.
func TestLanesPartialKeepsTheVouchFlagsInTheirOwnSpan(t *testing.T) {
	partial := lanesPartial(t)
	if !strings.Contains(partial, "`dross test lane edit <name> --vouch --relate \"<cmd>\"`") {
		t.Error("_options.lanes.md has no span of its own for the opt-in")
	}
	for _, line := range strings.Split(partial, "\n") {
		if strings.HasPrefix(line, "- **Edit any field**") && strings.Contains(line, "--vouch") {
			t.Errorf("the recorded `lane edit` span gained a flag: %s", line)
		}
	}
}

// TestLanesPartialToolchainNamesRelate: relate spawns on the lane's host, so a
// toolchain rule naming only the other two lines would leave its binary unprobed.
func TestLanesPartialToolchainNamesRelate(t *testing.T) {
	para := lanesParagraph(t, "**Choosing which machine a lane runs on.**")
	if !strings.Contains(para, "`command`, `prepare` and `relate`") {
		t.Errorf("the toolchain paragraph does not name relate beside command and prepare:\n%s", para)
	}
}

// TestOptionsRuntimeFieldsNameTestExempt: read from base options.md's field list,
// because a walk offers the fields it lists there and fetches no partial to do it.
func TestOptionsRuntimeFieldsNameTestExempt(t *testing.T) {
	section := sectionOf(rawOptionsBase(t), "## 3. ", "## 4. ")
	if section == "" {
		t.Fatal("base options.md has no §3 ending at §4")
	}
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "Fields:") {
			if !strings.Contains(line, "`runtime.test_exempt`") {
				t.Errorf("the runtime field list does not name runtime.test_exempt: %s", line)
			}
			return
		}
	}
	t.Fatal("§3 has no Fields: line")
}

// TestReadmeDocumentsDetachedRuns: a shipped verb with no README line is a verb
// nobody can find, which is the rule `dross test --files` already answers to.
//
// The exit codes matter most. `verify results` reports five states through five
// codes precisely so a caller can poll without parsing prose, and a contract
// nobody wrote down is one every caller re-derives differently — the same
// argument the `dross test` exit table already carries.
func TestReadmeDocumentsDetachedRuns(t *testing.T) {
	root := repoRootForDocs(t)
	b, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(b)
	for _, want := range []string{
		"--detach",
		"dross verify results",
		"dross verify status",
		"--cancel",
		// The scheduling half. An --at with no documented meaning leaves the
		// reader guessing whose clock it is on, which is the one thing that
		// decides whether an off-hours run lands off-hours.
		"--at",
		"host's clock",
		// The provenance rule the whole fetch rests on.
		"recorded at dispatch",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md does not document %q", want)
		}
	}
	// The states are the contract a poller reads. Documented as a set, because
	// a reader who learned only "finished" treats every other code as failure —
	// including the two that mean the run is alive and fine.
	for _, state := range []string{"scheduled", "running", "finished", "unreachable", "gone"} {
		if !strings.Contains(readme, state) {
			t.Errorf("README.md does not document the %q result state", state)
		}
	}
}

// TestReadmeDocumentsLaneHostAffinity is the documentation half of per-lane
// routing, on the TestDocsCoverAllowHosts precedent: a behaviour nobody can
// find documented is one a reader meets first as a surprise.
//
// The announcement contract is the part that most needs writing down. A run
// whose lanes landed on two machines LOOKS like a fault the first time you see
// it — and without a line saying it is expected, the reader's next move is to
// revoke a grant to make the transcript legible again, which is precisely the
// workaround this whole surface exists to end.
func TestReadmeDocumentsLaneHostAffinity(t *testing.T) {
	root := repoRootForDocs(t)
	b, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(b)

	for _, want := range []string{
		// The pool itself. It was reachable from `--add` and from the store
		// and documented in neither, so a reader had no way to learn that a
		// second host could be authorized at all.
		"--add",
		"[[remote_pool]]",
		"candidate zero",
		// c-1: a lane moves rather than coming home.
		"local is the last resort",
		"one probe per candidate",
		// c-4: the split flag, and that it is expected rather than a fault.
		"split across",
		"not interchangeable evidence",
		// c-2: the four surfaces that must agree, named, so a reader can tell
		// the guarantee from a coincidence.
		"granted, but unreachable",
		"can never name a machine the next run would not use",
		// c-3: bootstrap spans the pool.
		"provisions **every** granted candidate",
		"could not be reached",
		// c-4's persisted half.
		"measured_on",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md does not document %q", want)
		}
	}

	// The four surfaces c-2 names are named individually: a sentence promising
	// "every surface agrees" without listing them is a claim the reader cannot
	// check, and the one that is missing is the one that drifted.
	agree := strings.Index(readme, "can never name a machine the next run would not use")
	if agree < 0 {
		t.Fatal("README.md states no resolution guarantee at all")
	}
	// The window ends AT the phrase: the enumeration precedes it, and reaching
	// past it would let a mention further down the row stand in for a name
	// missing from the guarantee itself.
	clause := readme[max(0, agree-700):agree]
	for _, surface := range []string{"dross doctor", "dross remote status", "dross remote bootstrap", "dross test lane install"} {
		if !strings.Contains(clause, surface) {
			t.Errorf("the resolution guarantee does not name %q — the unnamed surface is the one that drifts", surface)
		}
	}
}

// TestVerifyPromptTeachesTheDetachedPath: the prompt is what an agent reads
// before deciding how to run a two-hour leg. One that only describes the
// attached form will keep holding a session for the length of the run, which is
// the entire problem this phase exists to remove — the feature would ship and
// never be used.
func TestVerifyPromptTeachesTheDetachedPath(t *testing.T) {
	prompt := expandedPrompt(t, "verify.md")
	for _, want := range []string{
		"--detach",
		"dross verify results",
		"dross verify status",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("assets/prompts/verify.md does not name %q", want)
		}
	}
	// The exit codes that mean "no verdict was produced" must be called out,
	// or an agent reads a still-running run as a failed one and sends the user
	// to fix code that was never measured — the same false-red the `dross test`
	// exit contract exists to prevent.
	if !strings.Contains(prompt, "did not report") && !strings.Contains(prompt, "not a verdict") {
		t.Error("assets/prompts/verify.md does not tell the agent that a non-finished " +
			"result state is not a verdict about the code")
	}
	// The host lock's reading, beside the detached strings: a scheduled run
	// naming a holder is a wait, not a stall, and --no-wait is for an
	// unattended probe — an agent that cancelled a waiting run, or reached
	// for --no-wait to "speed it up", would be acting on the opposite reading.
	for _, want := range []string{"waiting on", "not a failure", "--no-wait"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("assets/prompts/verify.md does not teach %q beside the detached path", want)
		}
	}
}

// TestReadmeDocumentsTheHostLock pins the facts a reader of the README needs
// to predict a wait: where the lock is, that a leg waits and can refuse, that
// the suite waits up to a cap and then shares the host, how a wait is named,
// and that a dead holder leaves nothing to clear.
func TestReadmeDocumentsTheHostLock(t *testing.T) {
	root := repoRootForDocs(t)
	b, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	readme := string(b)
	for _, want := range []string{
		"/tmp/dross-host.lock",
		"waiting on",
		"running alongside",
		"--wait",
		"default `1m`",
		"--wait 0",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md does not document %q", want)
		}
	}
	if !strings.Contains(readme, "no stale lock") && !strings.Contains(readme, "nothing to clear") {
		t.Error("README.md does not say a dead holder leaves nothing to clear")
	}
	verifyRow := readmeRow(t, "dross verify <phase>`")
	if !strings.Contains(verifyRow, "--no-wait") || !strings.Contains(verifyRow, "`15`") {
		t.Errorf("the dross verify row does not document --no-wait with exit 15:\n%s", verifyRow)
	}
	testRow := readmeRow(t, "dross test [selector...]")
	if !strings.Contains(testRow, "--wait") || !strings.Contains(testRow, "default `1m`") || !strings.Contains(testRow, "--wait 0") {
		t.Errorf("the dross test row does not document --wait / default `1m` / --wait 0:\n%s", testRow)
	}
	doctorRow := readmeRow(t, "dross doctor`")
	if !strings.Contains(doctorRow, "flock") || !strings.Contains(doctorRow, "host busy") {
		t.Errorf("the dross doctor row does not document flock and host busy:\n%s", doctorRow)
	}
}

// TestResultsRowStillEnumeratesTenToFourteen: the waiting state is documented
// as exit 10 with a holder reason, not as a new code (locked
// detached_waiting_state). The row's backticked numbers are the contract a
// poller reads, and they must be exactly 10–14.
func TestResultsRowStillEnumeratesTenToFourteen(t *testing.T) {
	row := readmeRow(t, "dross verify results <phase>")
	codes := map[string]bool{}
	for _, m := range regexp.MustCompile("`([0-9]+)`").FindAllStringSubmatch(row, -1) {
		codes[m[1]] = true
	}
	want := []string{"10", "11", "12", "13", "14"}
	for _, c := range want {
		if !codes[c] {
			t.Errorf("results row does not enumerate exit %s", c)
		}
	}
	if len(codes) != len(want) {
		t.Errorf("results row enumerates %v, want exactly 10–14", codes)
	}
}

// TestArchitectureDocumentsTheHostLock pins the facts a future editor would
// simplify away and break c-7 or c-4 with: the path, the protected_regular
// open rule, the conv=nocreat write, and the read -t lease.
func TestArchitectureDocumentsTheHostLock(t *testing.T) {
	root := repoRootForDocs(t)
	b, err := os.ReadFile(filepath.Join(root, "ARCHITECTURE.md"))
	if err != nil {
		t.Fatalf("read ARCHITECTURE.md: %v", err)
	}
	doc := string(b)
	for _, want := range []string{"/tmp/dross-host.lock", "protected_regular", "conv=nocreat", "read -t"} {
		if !strings.Contains(doc, want) {
			t.Errorf("ARCHITECTURE.md does not document %q", want)
		}
	}
}

// TestReadmeStatusRowDocumentsRunStates: TestDocsQuoteWhatStatusPrints compares
// the phrases themselves with what status prints. This is what the row says about
// them.
func TestReadmeStatusRowDocumentsRunStates(t *testing.T) {
	row := readmeRow(t, "dross verify status")
	for _, want := range []string{
		"A run that ended with nothing to collect is failed, with the reason",
		"lists every package that failed before its report",
		"the state is `can't be confirmed`, never failed",
		"when the recorded holder is stale",
		// What --cancel does about a process that is not the run's.
		"whose id now belongs to something else, is never signalled",
	} {
		if !strings.Contains(row, want) {
			t.Errorf("the status row does not say %q:\n%s", want, row)
		}
	}
}

// TestReadmeSaysWhatASecondDetachDoes: a dead run is replaced, so a README that
// only says a second dispatch is refused sends its reader to --cancel for nothing.
func TestReadmeSaysWhatASecondDetachDoes(t *testing.T) {
	const refused = "a second `--detach` is refused"
	for _, after := range strings.Split(readDoc(t, "README.md"), refused)[1:] {
		if !strings.HasPrefix(after, " while the recorded run is ") {
			t.Errorf("README.md says %s whatever the recorded run has come to:%.120s", refused, after)
		}
	}
	row := readmeRow(t, "dross verify <phase> --detach")
	for _, want := range []string{
		refused + " while the recorded run is scheduled, running, finished but not collected, unconfirmed, gone from its host, or on a host that does not answer",
		"A host that does not answer still refuses the dispatch unless dross has already seen the run dead or failed, and so does a connection lost while the run's results are read",
		"A recorded run that died or failed, or whose reports a collect found missing or empty, is **replaced**",
		"One that died or failed is also **resumed**, with no flag",
		"When it had finished every in-scope file, nothing is dispatched and the record is written here",
		"names the run it replaced",
	} {
		if !strings.Contains(row, want) {
			t.Errorf("the --detach row does not say %q:\n%s", want, row)
		}
	}
}

// TestReadmeSaysWhatEndsADeadRun: a reader who cancels one loses what it finished, and
// one who verifies in between has to know which result stands.
func TestReadmeSaysWhatEndsADeadRun(t *testing.T) {
	for cmd, want := range map[string]string{
		"dross verify <phase>`":        "once the record is written that run is over, and what it left on its host is removed",
		"dross verify results <phase>": "a newer result that another verify recorded in between is kept",
		"dross verify status":          "throws away the files it finished",
	} {
		if row := readmeRow(t, cmd); !strings.Contains(row, want) {
			t.Errorf("the `%s row does not say %q:\n%s", cmd, want, row)
		}
	}
}

// TestArchitectureShowsTheLogFormat: the marks as the entry shows them, filled in,
// must be marks to the reader of the log.
func TestArchitectureShowsTheLogFormat(t *testing.T) {
	entry := sectionOf(readDoc(t, "ARCHITECTURE.md"), "### Resuming a detached run", "### ")
	_, rest, _ := strings.Cut(entry, "```text\n")
	marks, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatalf("ARCHITECTURE.md has no Resuming entry that shows the marks:\n%s", entry)
	}
	filled := strings.NewReplacer("<run id>", "r-1", "<epoch>", "1000", "<exit code>", "3", "<yes|no>", "yes", "<package>", "./pkg").Replace(marks)
	got := mutation.ParseGremlinsLog([]byte(filled), "r-1")
	if len(got.Marks) != 3 || len(got.Sections) != 1 {
		t.Fatalf("%d marks and %d packages are read from what is shown, want 3 and 1:\n%s", len(got.Marks), len(got.Sections), filled)
	}
	if s := got.Sections[0]; s.Package != "./pkg" || !s.Closed || s.ExitCode != 3 || !s.Reported {
		t.Errorf("the package is read back as %+v", s)
	}
	for _, want := range []string{
		"locked `failed_run_retention`",
		"until a collect or a cancel",
		"a collect, an attached verify, or a `--detach` with nothing left to dispatch",
		"when the connection was lost before its log was read and a file still has no result",
		"only a package that ended with a report counts, not single files",
		"leaves its neighbours' `out_of_scope` rows, and their flags in verify.toml, out of the record",
	} {
		if !strings.Contains(entry, want) {
			t.Errorf("the Resuming entry does not say %q", want)
		}
	}
}

// TestReadmeResultsRowSaysWhatTwelveAndThirteenCover: each code covers runs that
// "nothing measurable" and "unreachable" do not suggest.
func TestReadmeResultsRowSaysWhatTwelveAndThirteenCover(t *testing.T) {
	row := readmeRow(t, "dross verify results <phase>")
	for _, c := range []struct {
		code int
		want []string
	}{
		{exitResultsFailed, []string{"its process died", "a package failed before its report"}},
		{exitResultsUnreachable, []string{"can't be confirmed"}},
	} {
		// The row gives the codes in order, so this one's text ends at the next.
		_, rest, _ := strings.Cut(row, "`"+strconv.Itoa(c.code)+"`")
		said, _, ok := strings.Cut(rest, "`"+strconv.Itoa(c.code+1)+"`")
		if !ok {
			t.Fatalf("the results row does not enumerate %d and then %d:\n%s", c.code, c.code+1, row)
		}
		for _, want := range c.want {
			if !strings.Contains(said, want) {
				t.Errorf("the results row does not say that exit %d covers %q: %s", c.code, want, said)
			}
		}
	}
}

// TestDocsKeepNoStaleLockBesideAStaleHolder: "stale record" beside a held lock
// reads like an invitation to remove the lock file. What says there is no such
// thing to clear has to come right before it.
func TestDocsKeepNoStaleLockBesideAStaleHolder(t *testing.T) {
	for doc, body := range map[string]string{
		"README's verify row": readmeRow(t, "dross verify <phase>`"),
		"_verify.detached.md": detachedPartial(t),
	} {
		lock := strings.Index(body, "there is no stale lock to ")
		holder := strings.Index(body, "`waiting on "+quotedStaleHolder+"`")
		switch {
		case lock < 0:
			t.Errorf("%s no longer says that there is no stale lock to clear", doc)
		case holder < 0:
			t.Errorf("%s does not show how a stale holder is named", doc)
		case holder < lock || holder-lock > 300:
			t.Errorf("%s has the stale holder %d bytes after the stale lock, want it to follow closely", doc, holder-lock)
		}
	}
}

// TestReadmeDoctorRowShowsBothHolders: the row's two advisories are the two that
// doctor prints for a lock that is held by a recorded run, and by no such run.
func TestReadmeDoctorRowShowsBothHolders(t *testing.T) {
	row := readmeRow(t, "dross doctor`")
	if !strings.Contains(row, "`host busy: held by <project>/<phase> run <id> (user, pid) since <time>` naming the current holder") {
		t.Errorf("the doctor row does not show a live holder:\n%s", row)
	}
	const quote = "host busy: the host lock is in use by " + quotedStaleHolder
	if !strings.Contains(row, "When the recorded holder is stale") || !strings.Contains(row, "`"+quote+"`") {
		t.Errorf("the doctor row does not show a stale holder as `%s`:\n%s", quote, row)
	}
	for _, c := range []struct {
		holder remote.Holder
		want   string
	}{
		{otherHolder(), "host busy: held by proj-b/phase-x run r-other (user "},
		{staleHolder(), quoteFilled.Replace(quote) + "\n"},
	} {
		fakeLockStatus(t, remote.LockStatus{Held: true, Holder: c.holder}, nil)
		out := captureStdout(t, func() { reportHostLock(remote.Target{Host: "helicon", Workdir: "/srv/x"}) })
		if !strings.Contains(out, c.want) {
			t.Errorf("doctor no longer prints %q, which the README shows:\n%s", c.want, out)
		}
	}
}

// TestDocsSayWhereLegsKeepTheirTrees: somebody short of disk space on a host goes
// by these paths, so they are compared with the one dross uses.
func TestDocsSayWhereLegsKeepTheirTrees(t *testing.T) {
	const quoted = "<granted parent>/.dross-cache/<workdir name>.runs/"
	root, err := remote.RunsRoot(remote.Target{Host: "helicon", Workdir: "/srv/app"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.NewReplacer("<granted parent>", "/srv", "<workdir name>", "app").Replace(quoted); got != root+"/" {
		t.Fatalf("the runs root is %s, and the docs show it as %s", root, quoted)
	}
	for _, c := range []struct {
		doc, body string
		want      []string
	}{
		{"README's verify row", readmeRow(t, "dross verify <phase>`"),
			[]string{quoted, "seed/", "deps/"}},
		{"README's --detach row", readmeRow(t, "dross verify <phase> --detach"),
			[]string{quoted + "<run id>/tree", ".dross-runs/<run id>/"}},
		{"ARCHITECTURE's detached entry", sectionOf(readDoc(t, "ARCHITECTURE.md"), "### Detached mutation runs", "### "),
			[]string{"<granted workdir>/.dross-runs/<run id>/", quoted + "<run id>/tree/", quoted + "seed/", quoted + "deps/"}},
	} {
		for _, want := range c.want {
			if !strings.Contains(c.body, "`"+want+"`") {
				t.Errorf("%s does not name `%s`", c.doc, want)
			}
		}
	}
}

// TestArchitectureDocumentsTheDependencyCache: the first list answers why a
// project installs on every leg, the second why something in node_modules is out of
// date. A user with either question has nowhere else to look.
func TestArchitectureDocumentsTheDependencyCache(t *testing.T) {
	entry := sectionOf(readDoc(t, "ARCHITECTURE.md"), "### Dependency cache", "### ")
	_, rest, hasAlways := strings.Cut(entry, "**These always reinstall:**")
	always, stale, hasStale := strings.Cut(rest, "**A kept copy can be out of date in two ways**")
	if !hasAlways || !hasStale {
		t.Fatalf("ARCHITECTURE.md has no Dependency cache entry with both its lists:\n%s", entry)
	}
	for _, c := range []struct {
		list, body string
		lines      []string
	}{
		{"what always reinstalls", always, []string{
			"| bun |",
			"| yarn classic |",
			"| yarn with scripts off (`enableScripts: false`) |",
			"| a lockfile with a package copied from a local directory |",
			"| one with a `binding.gyp` of its own |",
		}},
		{"how a copy goes out of date", stale, []string{
			"1. A dependency's install script that finds the project without one of those path variables",
			"2. A dependency patch that is edited or deleted while the lockfile stays the same is not noticed",
		}},
	} {
		for _, line := range c.lines {
			if !strings.Contains(c.body, "\n"+line) {
				t.Errorf("the list of %s has no line that starts %q:\n%s", c.list, line, c.body)
			}
		}
	}
}
