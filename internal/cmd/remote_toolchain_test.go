package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/toolchain"
)

// pinned is one runtime as a repo pins it, and versions for a host to have.
type pinned struct {
	rt                 toolchain.Runtime
	file, body         string
	text, match, other string
}

var pinnedRuntimes = []pinned{
	{toolchain.Go, "go.mod", "module x\n\ngo 1.27.5\n", "1.27.5", "1.27.5", "1.24.1"},
	{toolchain.Node, ".nvmrc", "24\n", "24", "24.20.0", "20.1.0"},
	{toolchain.Dotnet, "global.json", `{"sdk": {"version": "9.0.100"}}`, "9.0.100", "9.0.100", "8.0.100"},
}

// repo is a directory with this pin in it.
func (p pinned) repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, p.file), p.body)
	return dir
}

func has(versions ...string) remote.RuntimeCopy {
	return remote.RuntimeCopy{Present: true, Versions: versions}
}

// verdictOn judges one runtime for the repo at dir on a host with these copies.
func verdictOn(t *testing.T, dir string, rt toolchain.Runtime, host, dross remote.RuntimeCopy) runtimeVerdict {
	t.Helper()
	ready := remote.Readiness{Runtimes: []remote.RuntimeStatus{{Name: string(rt), Host: host, Dross: dross}}}
	got := judgeRuntimes([]string{string(rt)}, dir, "", ready)
	if len(got) != 1 {
		t.Fatalf("%d verdicts on one runtime: %+v", len(got), got)
	}
	return got[0]
}

// stubReleases answers a lookup with a version, or fails.
type stubReleases struct {
	version string
	err     error
	asked   []string
}

func (s *stubReleases) Lookup(_ context.Context, pin toolchain.Pin, on toolchain.Platform) (toolchain.Release, error) {
	s.asked = append(s.asked, fmt.Sprintf("%s %s on %s", pin.Runtime, pin.Text, on))
	return toolchain.Release{Runtime: pin.Runtime, Version: s.version}, s.err
}

func TestRuntimeVerdicts(t *testing.T) {
	for _, p := range pinnedRuntimes {
		none := remote.RuntimeCopy{}
		match, other, unread := has(p.match), has(p.other), has()
		for _, tc := range []struct {
			name        string
			host, dross remote.RuntimeCopy
			want        runtimeAction
			found, in   string
		}{
			{"nothing there", none, none, runtimeInstall, "", ""},
			{"only dross's, right", none, match, runtimeMatch, p.match, drossCopy},
			{"only dross's, wrong", none, other, runtimeReplace, p.other, drossCopy},
			{"only dross's, broken", none, unread, runtimeReplace, unreadable, drossCopy},
			{"host right", match, none, runtimeMatch, p.match, hostsCopy},
			{"both right", match, match, runtimeMatch, p.match, drossCopy},
			{"host right, dross's in front of it wrong", match, other, runtimeRetire, p.other, drossCopy},
			{"host right, dross's in front of it broken", match, unread, runtimeRetire, unreadable, drossCopy},
			{"host wrong", other, none, runtimeInstall, p.other, hostsCopy},
			{"host wrong, dross's right", other, match, runtimeMatch, p.match, drossCopy},
			{"both wrong", other, other, runtimeReplace, p.other, drossCopy},
			{"host unreadable", unread, none, runtimeInstall, unreadable, hostsCopy},
			{"host unreadable, dross's right", unread, match, runtimeMatch, p.match, drossCopy},
			{"host unreadable, dross's wrong", unread, other, runtimeReplace, p.other, drossCopy},
		} {
			t.Run(string(p.rt)+"/"+tc.name, func(t *testing.T) {
				v := verdictOn(t, p.repo(t), p.rt, tc.host, tc.dross)
				if v.Action != tc.want || v.Found != tc.found || v.FoundIn != tc.in || v.OnHost != tc.host.Present {
					t.Errorf("got %+v, want %s with %s %q", v, tc.want, tc.in, tc.found)
				}
				// A version that is there and is not the pinned one is a mismatch, and
				// says so with both versions and the file.
				mismatch := tc.found != "" && tc.want != runtimeMatch
				if v.Mismatch() != mismatch {
					t.Errorf("Mismatch() = %t, want %t", v.Mismatch(), mismatch)
				}
				says := v.String()
				if mismatch && (!strings.Contains(says, "found "+tc.found) || !strings.Contains(says, p.file+" pins "+p.text)) {
					t.Errorf("a mismatch says %q", says)
				}
				if !mismatch && strings.Contains(says, "found") {
					t.Errorf("no mismatch, and it says %q", says)
				}
				if installs := tc.want == runtimeInstall || tc.want == runtimeReplace; v.Installs() != installs {
					t.Errorf("Installs() = %t, want %t", v.Installs(), installs)
				}
			})
		}
	}
}

// TestAnUnfinishedRuntimeIsNeverAMatch, whatever copies there are: the host's own
// one takes over when it meets the pin, and otherwise the install is done again. It
// says so, and never in the words of a mismatch.
func TestAnUnfinishedRuntimeIsNeverAMatch(t *testing.T) {
	for _, p := range pinnedRuntimes {
		none := remote.RuntimeCopy{}
		match, other, unread := has(p.match), has(p.other), has()
		for _, tc := range []struct {
			name        string
			host, dross remote.RuntimeCopy
			want        runtimeAction
			gets        string // what the message says of a version that is not the pinned one
		}{
			{"nothing there", none, none, runtimeInstall, ""},
			{"only dross's, right", none, match, runtimeReplace, ""},
			{"only dross's, wrong", none, other, runtimeReplace, p.other + " (dross's copy)"},
			{"only dross's, broken", none, unread, runtimeReplace, unreadable + " (dross's copy)"},
			{"host right, no current link", match, none, runtimeRetire, ""},
			{"both right", match, match, runtimeRetire, ""},
			{"host right, dross's wrong", match, other, runtimeRetire, p.other + " (dross's copy)"},
			{"host wrong, no current link", other, none, runtimeInstall, p.other + " (the host's own)"},
			{"host wrong, dross's right", other, match, runtimeReplace, ""},
			{"both wrong", other, other, runtimeReplace, p.other + " (dross's copy)"},
		} {
			t.Run(string(p.rt)+"/"+tc.name, func(t *testing.T) {
				ready := remote.Readiness{Runtimes: []remote.RuntimeStatus{{Name: string(p.rt), Host: tc.host, Dross: tc.dross, Unfinished: true}}}
				v := judgeRuntimes([]string{string(p.rt)}, p.repo(t), "", ready)[0]
				if v.Action != tc.want || v.Mismatch() {
					t.Errorf("got %+v, want %s and no mismatch", v, tc.want)
				}
				gets := ""
				if tc.gets != "" {
					gets = ", a run gets " + tc.gets
				}
				if got, want := v.String(), string(p.rt)+": dross's last install of it did not finish"+gets+", "+p.file+" pins "+p.text; got != want {
					t.Errorf("it says %q, want %q", got, want)
				}
			})
		}
		// With no pin there is nothing to finish.
		ready := remote.Readiness{Runtimes: []remote.RuntimeStatus{{Name: string(p.rt), Dross: match, Unfinished: true}}}
		if v := judgeRuntimes([]string{string(p.rt)}, t.TempDir(), "", ready)[0]; v.Action != runtimeRefused || v.String() != v.Refusal.Error() {
			t.Errorf("%s: got %+v, want a refusal", p.rt, v)
		}
	}
}

// TestDotnetWithSeveralSDKs: the pinned one among them is enough.
func TestDotnetWithSeveralSDKs(t *testing.T) {
	dir := pinnedRuntimes[2].repo(t)
	if v := verdictOn(t, dir, toolchain.Dotnet, has("8.0.100", "9.0.100"), remote.RuntimeCopy{}); v.Action != runtimeMatch || v.Found != "9.0.100" {
		t.Errorf("got %+v, want a match on 9.0.100", v)
	}
	if v := verdictOn(t, dir, toolchain.Dotnet, has("7.0.100", "8.0.100"), remote.RuntimeCopy{}); v.Action != runtimeInstall || v.Found != "7.0.100, 8.0.100" {
		t.Errorf("got %+v, want an install that names both", v)
	}
}

func TestAMismatchNamesBothVersionsAndTheFile(t *testing.T) {
	v := verdictOn(t, pinnedRuntimes[0].repo(t), toolchain.Go, has("1.24.1"), remote.RuntimeCopy{})
	if got, want := v.String(), "go: found 1.24.1 (the host's own), go.mod pins 1.27.5"; got != want {
		t.Errorf("it says %q, want %q", got, want)
	}
}

// TestAVerdictNamesEveryFileThatNarrowedThePin, in each message that names the
// pin's file. The version found is one .nvmrc alone allows, so without the other
// file a mismatch would contradict itself.
func TestAVerdictNamesEveryFileThatNarrowedThePin(t *testing.T) {
	none := remote.RuntimeCopy{}
	const root, web = "package.json", "web/package.json"
	engines := func(r string) string { return `{"engines": {"node": "` + r + `"}}` }
	for _, tc := range []struct {
		name       string
		files      map[string]string
		host       remote.RuntimeCopy
		unfinished bool
		want       string
	}{
		{"mismatch", map[string]string{root: engines(">=22.5")}, has("22.1.0"), false,
			"node: found 22.1.0 (the host's own), .nvmrc pins 22, narrowed by package.json"},
		{"match", map[string]string{root: engines(">=22.5")}, has("22.9.0"), false,
			"node: 22.9.0 (the host's own) is what .nvmrc pins, narrowed by package.json"},
		{"missing", map[string]string{root: engines(">=22.5")}, none, false,
			"node: not on the host, .nvmrc pins 22, narrowed by package.json"},
		{"unfinished", map[string]string{root: engines(">=22.5")}, has("22.1.0"), true,
			"node: dross's last install of it did not finish, a run gets 22.1.0 (the host's own), .nvmrc pins 22, narrowed by package.json"},
		{"two files", map[string]string{root: engines("<22.12"), web: engines(">=22.5")}, has("22.1.0"), false,
			"node: found 22.1.0 (the host's own), .nvmrc pins 22, narrowed by package.json and web/package.json"},
		// The file is there and takes nothing away, so nothing is said of it.
		{"mismatch, not narrowed", map[string]string{root: engines(">=20")}, has("20.1.0"), false,
			"node: found 20.1.0 (the host's own), .nvmrc pins 22"},
		{"match, not narrowed", map[string]string{root: engines(">=20")}, has("22.1.0"), false,
			"node: 22.1.0 (the host's own) is what .nvmrc pins"},
		{"missing, not narrowed", map[string]string{root: engines(">=20")}, none, false,
			"node: not on the host, .nvmrc pins 22"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, ".nvmrc"), "22\n")
			for file, body := range tc.files {
				mustWrite(t, filepath.Join(dir, file), body)
			}
			ready := remote.Readiness{Runtimes: []remote.RuntimeStatus{{Name: "node", Host: tc.host, Unfinished: tc.unfinished}}}
			if got := judgeRuntimes([]string{"node"}, dir, "web", ready)[0].String(); got != tc.want {
				t.Errorf("it says %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAMatchAsksNoPublisher, also when a newer release is out that the pin allows.
func TestAMatchAsksNoPublisher(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "package.json"), `{"engines": {"node": ">=24 <25"}}`)
	stub := &stubReleases{version: "24.21.0"}
	withReleases(t, stub)
	for name, v := range map[string]runtimeVerdict{
		"dross's copy":    verdictOn(t, dir, toolchain.Node, remote.RuntimeCopy{}, has("24.20.0")),
		"the host's copy": verdictOn(t, dir, toolchain.Node, has("24.20.0"), remote.RuntimeCopy{}),
		"to retire":       verdictOn(t, dir, toolchain.Node, has("24.20.0"), has("20.1.0")),
		"refused":         verdictOn(t, t.TempDir(), toolchain.Node, has("24.20.0"), remote.RuntimeCopy{}),
	} {
		if got := resolveRuntime(context.Background(), v, remote.Readiness{}); !reflect.DeepEqual(got, v) {
			t.Errorf("%s: resolving changed %+v into %+v", name, v, got)
		}
	}
	if stub.asked != nil {
		t.Errorf("a publisher was asked for %q", stub.asked)
	}
}

func TestResolveRuntimeTakesThePinnedReleaseOrNone(t *testing.T) {
	ready := remote.Readiness{OS: "Linux", Arch: "x86_64"}
	dir := pinnedRuntimes[0].repo(t)
	v := verdictOn(t, dir, toolchain.Go, has("1.24.1"), remote.RuntimeCopy{})

	stub := &stubReleases{version: "1.27.5"}
	withReleases(t, stub)
	if got := resolveRuntime(context.Background(), v, ready); got.Err != nil || got.Release.Version != "1.27.5" || got.Action != runtimeInstall {
		t.Errorf("got %+v, want 1.27.5 to install", got)
	}
	if want := []string{"go 1.27.5 on Linux/x86_64"}; !slices.Equal(stub.asked, want) {
		t.Errorf("asked for %q, want %q", stub.asked, want)
	}

	down := errors.New("the list could not be read")
	for name, s := range map[string]*stubReleases{
		"the list can't be reached": {version: "1.27.4", err: down},
		"another version":           {version: "1.27.4"},
	} {
		withReleases(t, s)
		got := resolveRuntime(context.Background(), v, ready)
		if got.Err == nil || got.Release != (toolchain.Release{}) || s.err != nil && !errors.Is(got.Err, down) {
			t.Errorf("%s: got %+v, want an error with the reason and no release", name, got)
		}
	}
}

// TestAnUnpinnedRuntimeIsRefused by the name of the file to add, whether the host
// has the runtime or not.
func TestAnUnpinnedRuntimeIsRefused(t *testing.T) {
	for rt, file := range map[toolchain.Runtime]string{toolchain.Go: "go.mod", toolchain.Dotnet: "global.json", toolchain.Node: ".nvmrc"} {
		for _, host := range []remote.RuntimeCopy{{}, has("9.9.9")} {
			v := verdictOn(t, t.TempDir(), rt, host, remote.RuntimeCopy{})
			var r *toolchain.Refusal
			if v.Action != runtimeRefused || !errors.As(v.Refusal, &r) || !r.Unpinned || !strings.Contains(v.String(), file) {
				t.Errorf("%s: got %+v (%s), want a refusal naming %s", rt, v, v, file)
			}
			if v.OnHost != host.Present || v.Installs() || v.Mismatch() || v.Pin.Text != "" || strings.Contains(v.String(), "9.9.9") {
				t.Errorf("%s: got %+v (%s), want OnHost %t and no version", rt, v, v, host.Present)
			}
		}
	}
}

func TestARuntimeTheHostWasNotAskedAboutIsRefused(t *testing.T) {
	got := judgeRuntimes([]string{"go"}, pinnedRuntimes[0].repo(t), "", remote.Readiness{})
	if len(got) != 1 || got[0].Action != runtimeRefused || !strings.Contains(got[0].String(), "was not asked") {
		t.Errorf("got %+v, want a refusal", got)
	}
}

func TestNodePinInTheStrykerWorkdirCounts(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "web", ".nvmrc"), "24\n")
	ready := remote.Readiness{Runtimes: []remote.RuntimeStatus{{Name: "node", Host: has("20.1.0")}}}
	if got := judgeRuntimes([]string{"npx"}, dir, "web", ready); len(got) != 1 || !got[0].Mismatch() || got[0].Pin.File != "web/.nvmrc" {
		t.Errorf("got %+v, want a mismatch with web/.nvmrc", got)
	}
}

func TestRuntimesForNamesEachOnce(t *testing.T) {
	got := runtimesFor([]string{"flock", "npx", "gremlins", "npm", "node", "staticcheck", "gofmt", "pnpm", "dotnet", "make", ""})
	if want := []toolchain.Runtime{toolchain.Node, toolchain.Go, toolchain.Dotnet}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// A recipe that needs a runtime needs one that can be judged.
	for tool, r := range laneInstallRecipes {
		if _, ok := runtimeFor(tool); !ok && r.runtime != "" {
			t.Errorf("%s needs %s, which is no runtime dross knows", tool, r.runtime)
		}
	}
	for tool, r := range bootstrapRecipes {
		if _, ok := runtimeFor(tool); !ok && r.runtime != "" {
			t.Errorf("%s needs %s, which is no runtime dross knows", tool, r.runtime)
		}
	}
}
