package cmd

// Docs coverage for both install surfaces.
//
// This file exists because the sweep that would otherwise catch the drift walks
// localKeys, and `trusted_lane_installs` is deliberately absent from it — so
// nothing else in this repo would notice options.md never mentioning the grant.
// A verb the docs do not name is one nobody finds.

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/remote"
)

// docsBody reads one repo doc from the module root, which is where the tests'
// working directory is not.
func docsBody(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{repoRootForDocs(t)}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestReadmeDocumentsTheLaneInstallVerb: the README table is the surface a
// reader scans first, and both flags change what the verb does to a machine.
func TestReadmeDocumentsTheLaneInstallVerb(t *testing.T) {
	body := docsBody(t, "README.md")
	// Located by the row's own heading, not by the verb's name: the remote row
	// now cross-references `dross test lane install` among the surfaces that
	// must agree about the host, and matching on that would assert against it.
	row := readmeRowContaining(t, body, "dross test lane {")
	for _, want := range []string{"--apply", "--local"} {
		if !strings.Contains(row, want) {
			t.Errorf("the `dross test lane install` row does not name %s", want)
		}
	}
}

// TestReadmeDocumentsTheInstallGrant: a grant nobody knows exists is a refusal
// nobody can act on.
func TestReadmeDocumentsTheInstallGrant(t *testing.T) {
	body := docsBody(t, "README.md")
	row := readmeRowContaining(t, body, "`dross trust [")
	if !strings.Contains(row, "--lane-install") {
		t.Errorf("the `dross trust` row does not name --lane-install:\n%s", row)
	}
}

// TestReadmeDocumentsBootstrapsLaneCoverage is c-2 at the docs layer: a reader
// told bootstrap covers adapters alone still believes lane readiness is a
// second question they have to ask somewhere else.
func TestReadmeDocumentsBootstrapsLaneCoverage(t *testing.T) {
	body := docsBody(t, "README.md")
	row := readmeRowContaining(t, body, "dross remote bootstrap [--apply]")
	if !strings.Contains(row, "test_lane") && !strings.Contains(row, "declared lane") {
		t.Errorf("the bootstrap row does not say it covers declared lanes:\n%s", row)
	}
}

// TestOptionsDocumentsTheInstallGrant: options.md is the one place the
// machine-local keys are enumerated for a reader, and this key is deliberately
// out of localKeys — so the sweep that keeps that enumeration honest cannot see
// it.
func TestOptionsDocumentsTheInstallGrant(t *testing.T) {
	body := expandedPrompt(t, "options.md")
	for _, want := range []string{"dross trust --lane-install", "trusted_lane_installs", "dross test lane install"} {
		if !strings.Contains(body, want) {
			t.Errorf("options.md does not mention %q", want)
		}
	}
}

// TestOptionsNeverTellsTheUserToSetTheGrantDirectly is the negative arm the
// toolchain precedent carries. A doc offering `dross local set
// trusted_lane_installs` would be teaching a gesture the CLI refuses — and one
// that, if it worked, would authorize changing a machine without showing the
// line.
func TestOptionsNeverTellsTheUserToSetTheGrantDirectly(t *testing.T) {
	body := expandedPrompt(t, "options.md")
	if strings.Contains(body, "local set trusted_lane_installs") {
		t.Error("options.md tells the user to set the install grant through `dross local set`")
	}
}

// TestDocumentedFlagsResolve: a README naming a flag the binary lacks is worse
// than no documentation — the reader types it and gets an error they cannot
// distinguish from their own mistake.
func TestDocumentedFlagsResolve(t *testing.T) {
	root := &cobra.Command{Use: "dross"}
	root.AddCommand(Test(), Trust(), Remote())

	for _, tc := range []struct {
		path  []string
		flags []string
	}{
		{[]string{"test", "lane", "install"}, []string{"apply", "local"}},
		{[]string{"trust"}, []string{"lane-install", "lane", "check"}},
		{[]string{"remote", "bootstrap"}, []string{"apply"}},
		{[]string{"remote", "clean"}, []string{"apply", "all"}},
	} {
		found, _, err := root.Find(tc.path)
		if err != nil {
			t.Errorf("`dross %s` does not resolve: %v", strings.Join(tc.path, " "), err)
			continue
		}
		for _, flag := range tc.flags {
			if found.Flags().Lookup(flag) == nil {
				t.Errorf("`dross %s` has no --%s, but the README names it", strings.Join(tc.path, " "), flag)
			}
		}
	}
}

// manMacro is the start of a man page line that only sets its font.
var manMacro = regexp.MustCompile(`(?m)^\.(B|I|BR|IR|RI) `)

// toolchainDocs are the docs that say what dross installs, by name and normalised
// as docText does.
func toolchainDocs(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"README.md":         normaliseDoc(docsBody(t, "README.md")),
		"docs/dross.1":      normaliseDoc(manMacro.ReplaceAllString(docsBody(t, "docs", "dross.1"), "")),
		"ARCHITECTURE.md":   normaliseDoc(docsBody(t, "ARCHITECTURE.md")),
		"_options.lanes.md": normaliseDoc(lanesPartial(t)),
	}
}

// staleToolchainClaims match, in normalised text, that dross never installs a
// language runtime, or that what a lane's recipe installs has no fixed version.
// Dross still installs none on this machine, and how the docs say that is matched
// by none of them.
var staleToolchainClaims = []*regexp.Regexp{
	regexp.MustCompile(`never installs? (a |any )?(missing )?(language )?runtimes?\b`),
	regexp.MustCompile(`\bruntimes? (\([^)]*\) )?(is |are )?refused by name`),
	regexp.MustCompile(`refuses (a|any) missing (language )?runtime`),
	regexp.MustCompile(`runtime that (already exists|is already there)`),
	regexp.MustCompile(`version policy and path ownership`),
	regexp.MustCompile(`versions are (unpinned|not pinned|whatever)`),
	regexp.MustCompile(`pinning lane toolchains is`),
}

// staleToolchainClaim is the first such claim in normalised text, or "".
func staleToolchainClaim(text string) string {
	for _, re := range staleToolchainClaims {
		if m := re.FindString(text); m != "" {
			return m
		}
	}
	return ""
}

// TestNoDocDeniesPinnedInstalls: a reader told that dross never installs a runtime
// installs one by hand, at a version the next run may not use.
func TestNoDocDeniesPinnedInstalls(t *testing.T) {
	for name, text := range toolchainDocs(t) {
		if claim := staleToolchainClaim(text); claim != "" {
			t.Errorf("%s still says %q", name, claim)
		}
	}
}

// TestStaleToolchainClaimsAreRecognised holds the patterns to the sentences the
// docs carried, and to true ones that sound like them.
func TestStaleToolchainClaimsAreRecognised(t *testing.T) {
	for _, tc := range []struct {
		text  string
		stale bool
	}{
		{"It never installs a language runtime: a host missing", true},
		{"while a missing language **runtime** (go, node, dotnet) is refused by name for its owner to install", true},
		{"a language runtime is refused by name for the host's owner to install", true},
		{"and refuses a missing language **runtime** by name", true},
		{"package-class tools going into a runtime that already exists", true},
		{"since that is version policy\nand PATH ownership", true},
		{"Versions are whatever a recipe resolves", true},
		{"pinning lane toolchains is an explicit milestone non-goal", true},
		{"Lane tool versions are unpinned", true},
		{"on this machine it names the missing runtime and leaves it to you", false},
		{"A runtime the repo pins nowhere is refused, naming the file to add", false},
	} {
		if claim := staleToolchainClaim(normaliseDoc(tc.text)); (claim != "") != tc.stale {
			t.Errorf("%q: found %q, want a stale claim: %v", tc.text, claim, tc.stale)
		}
	}
}

// TestDocsSayWhatIsInstalledAtWhichVersion: with the old claims gone, each doc
// still has to say what is true instead.
func TestDocsSayWhatIsInstalledAtWhichVersion(t *testing.T) {
	docs := toolchainDocs(t)
	for name, want := range map[string][]string{
		"README.md":         {"at the version the repo pins or else the one dross ships", "a runtime the repo needs but pins nowhere is refused"},
		"docs/dross.1":      {"a language runtime is installed at the version the repo pins", "a tool is installed at the version the repo pins, or else the one dross ships"},
		"ARCHITECTURE.md":   {"the repo's pin decides a runtime's version, never dross", "the repo's own pin where it declares one, else the one dross ships"},
		"_options.lanes.md": {"installs a language runtime there: go, node or the .net sdk, at the version the repo pins", "at the version the repo pins or else the one dross ships"},
	} {
		for _, w := range want {
			if !strings.Contains(docs[name], w) {
				t.Errorf("%s does not say %q", name, w)
			}
		}
	}
}

// hostToolchainSection is the README's own section on what dross installs.
func hostToolchainSection(t *testing.T) string {
	t.Helper()
	section := sectionOf(docsBody(t, "README.md"), "## Toolchains on a granted host", "## ")
	if section == "" {
		t.Fatal("README.md has no section on the toolchains on a granted host")
	}
	return section
}

// TestReadmeNamesThePinFiles: the pin is the user's to write, so the README has to
// say in which file, and which one counts when two of them do.
func TestReadmeNamesThePinFiles(t *testing.T) {
	section := hostToolchainSection(t)
	for runtime, want := range map[string][]string{
		"Go":       {"`go.mod`", "The `toolchain` line, which wins over the `go` line"},
		"Node":     {"`.nvmrc`", "`engines.node` in `package.json`", "`.nvmrc` wins over `engines`"},
		".NET SDK": {"`global.json`", "Exactly `sdk.version`", "`rollForward` is ignored"},
	} {
		_, row, ok := strings.Cut(section, "\n| "+runtime+" |")
		if !ok {
			t.Errorf("the pin table has no row for %s", runtime)
			continue
		}
		row, _, _ = strings.Cut(row, "\n")
		for _, w := range want {
			if !strings.Contains(row, w) {
				t.Errorf("the %s row does not say %q:\n%s", runtime, w, row)
			}
		}
	}
	if !strings.Contains(section, "is refused, naming both files") {
		t.Error("the README does not say what becomes of an .nvmrc that contradicts engines")
	}
}

// TestReadmeRemoteRowListsClean: the row is where a reader looks for the undo.
func TestReadmeRemoteRowListsClean(t *testing.T) {
	row := readmeRowContaining(t, docsBody(t, "README.md"), "`dross remote {")
	if !strings.Contains(firstCell(row), "clean") {
		t.Errorf("the remote row does not list clean: %s", firstCell(row))
	}
	if !strings.Contains(row, "`dross remote clean [--all] [--apply]`") {
		t.Error("the remote row does not show clean with its flags")
	}
}

// TestDocsSayWhatCleanCannotUndo: a reader who takes clean for a full undo leaves
// what an install line put elsewhere on somebody else's machine. One who revokes
// first cannot clean at all.
func TestDocsSayWhatCleanCannotUndo(t *testing.T) {
	man := sectionOf(docsBody(t, "docs", "dross.1"), ".B dross remote clean [--all] [--apply]", ".TP")
	for name, text := range map[string]string{
		"README.md":    normaliseDoc(hostToolchainSection(t)),
		"docs/dross.1": normaliseDoc(manMacro.ReplaceAllString(man, "")),
	} {
		for _, want := range []*regexp.Regexp{
			regexp.MustCompile(`clean does not undo what a lane's install line put outside`),
			regexp.MustCompile(`must be removed by hand`),
			regexp.MustCompile(`clean before (you revoke|"dross remote revoke")`),
		} {
			if !want.MatchString(text) {
				t.Errorf("%s does not say %q", name, want)
			}
		}
	}
}

// TestDocsSayWhereTheToolchainIs takes the README's example from the code, so that
// moving the directory fails here.
func TestDocsSayWhereTheToolchainIs(t *testing.T) {
	const workdir = "/srv/build/app"
	dir, err := remote.ToolchainDir(remote.Target{Host: "box", Workdir: workdir})
	if err != nil {
		t.Fatal(err)
	}
	section := hostToolchainSection(t)
	for _, want := range []string{"`" + workdir + "`", "`" + dir + "`"} {
		if !strings.Contains(section, want) {
			t.Errorf("the README's example does not show %s", want)
		}
	}
	docs := toolchainDocs(t)
	for name, want := range map[string]string{
		"README.md":       "<workdir's parent>/.dross-cache/<workdir's name>.toolchain",
		"docs/dross.1":    `<parent>/.dross-cache/<workdir\ name>.toolchain`,
		"ARCHITECTURE.md": "<workdir's parent>/.dross-cache/<workdir's name>.toolchain",
	} {
		if !strings.Contains(docs[name], want) {
			t.Errorf("%s does not say where the toolchain directory is: want %s", name, want)
		}
	}
}

// drossSpan is a dross command in backticks.
var drossSpan = regexp.MustCompile("`(dross [^`]+)`")

// TestSnapshotListsTheLanesCommands: the instruction snapshot guards only what is
// listed in it, so every command of the lanes partial has to have its row. One that
// is changed without its row fails here, and the row it had fails
// TestPromptInstructionsConserved.
func TestSnapshotListsTheLanesCommands(t *testing.T) {
	rows := strings.Split(docsBody(t, "assets", "testdata", "prompt_instructions.txt"), "\n")
	var commands []string
	for _, m := range drossSpan.FindAllStringSubmatch(lanesPartial(t), -1) {
		commands = append(commands, m[1])
	}
	if !slices.Contains(commands, "dross remote clean") {
		t.Error("the lanes partial does not name `dross remote clean`")
	}
	for _, command := range commands {
		if row := "options.md\t" + command; !slices.Contains(rows, row) {
			t.Errorf("prompt_instructions.txt has no row %q", row)
		}
	}
}

// readmeRowContaining returns the single README table row carrying want.
func readmeRowContaining(t *testing.T, body, want string) string {
	t.Helper()
	// The row whose FIRST CELL names it wins, before any row that merely
	// mentions it. The README is one long table and rows cross-reference each
	// other — the remote row names `dross test lane install` among the surfaces
	// that must agree about the host — so a plain body match hands back
	// whichever row happens to come first and silently asserts against the
	// wrong one.
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		lines = append(lines, line)
		if strings.Contains(firstCell(line), want) {
			return line
		}
	}
	// A caller may legitimately name something documented in a row's body
	// rather than its heading (`dross remote bootstrap [--apply]` lives inside
	// the `dross remote {…}` row), so the body match stays as the fallback.
	for _, line := range lines {
		if strings.Contains(line, want) {
			return line
		}
	}
	t.Fatalf("no README table row mentions %q", want)
	return ""
}
