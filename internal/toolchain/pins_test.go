package toolchain

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repo writes files under a fresh root and returns it.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func mustRead(t *testing.T, rt Runtime, workdir string, files map[string]string) Pin {
	t.Helper()
	pin, err := Read(rt, repo(t, files), workdir)
	if err != nil {
		t.Fatalf("Read(%s): %v", rt, err)
	}
	return pin
}

// mustRefuse returns the refusal, having checked that it and its message name
// exactly the wanted files.
func mustRefuse(t *testing.T, rt Runtime, workdir string, files map[string]string, names ...string) *Refusal {
	t.Helper()
	pin, err := Read(rt, repo(t, files), workdir)
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("Read(%s) = %+v, %v; want a *Refusal", rt, pin, err)
	}
	if r.Runtime != rt || !slices.Equal(r.Files, names) {
		t.Errorf("refusal is for %s naming %v, want %s naming %v", r.Runtime, r.Files, rt, names)
	}
	for _, n := range names {
		if !strings.Contains(err.Error(), n) {
			t.Errorf("message %q does not name %s", err, n)
		}
	}
	return r
}

func wantExact(t *testing.T, pin Pin, want string) {
	t.Helper()
	if got, ok := pin.Exact(); got != want || ok != (want != "") {
		t.Errorf("Exact() = %q, %v; want %q", got, ok, want)
	}
}

func wantAllows(t *testing.T, pin Pin, in, out []string) {
	t.Helper()
	for _, v := range in {
		if !pin.Satisfies(v) {
			t.Errorf("pin %q refuses %s", pin.Text, v)
		}
	}
	for _, v := range out {
		if pin.Satisfies(v) {
			t.Errorf("pin %q allows %s", pin.Text, v)
		}
	}
}

func TestGoPin(t *testing.T) {
	const mod = "module x\n\n"
	for _, tc := range []struct {
		name, body, text, exact string
		in, out                 []string
	}{
		{"toolchain beats go", mod + "go 1.27.0\ntoolchain go1.27.5\n", "1.27.5", "1.27.5",
			[]string{"1.27.5", "go1.27.5"}, []string{"1.27.0", "1.27.50", "1.27"}},
		{"no toolchain line", mod + "go 1.27.0\n", "1.27.0", "1.27.0", []string{"1.27.0"}, []string{"1.27.5"}},
		{"toolchain default", mod + "go 1.27.0\ntoolchain default\n", "1.27.0", "1.27.0", []string{"1.27.0"}, []string{"1.27.5"}},
		{"release line", mod + "go 1.24\n", "1.24", "",
			[]string{"1.24", "1.24.0", "1.24.13"}, []string{"1.25.0", "1.23.9", "1.24rc1", "1.240.1", "1.24.1-x", ""}},
		{"release candidate", mod + "go 1.27rc1\n", "1.27rc1", "1.27rc1", []string{"1.27rc1"}, []string{"1.27.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin := mustRead(t, Go, "", map[string]string{"go.mod": tc.body})
			if pin.Text != tc.text || pin.File != "go.mod" || pin.Runtime != Go {
				t.Errorf("pin = %+v, want %s from go.mod", pin, tc.text)
			}
			wantExact(t, pin, tc.exact)
			wantAllows(t, pin, tc.in, tc.out)
		})
	}
}

func TestGoPinRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		body     string
		unpinned bool
	}{
		"no go line":              {"module x\n", true},
		"does not parse":          {"module x\ngo one\n", false},
		"vendor toolchain":        {"module x\ngo 1.27.0\ntoolchain go1.27.5-corp\n", false},
		"toolchain older than go": {"module x\ngo 1.27.5\ntoolchain go1.27.0\n", false},
		"toolchain is no version": {"module x\ngo 1.27.0\ntoolchain local\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := mustRefuse(t, Go, "", map[string]string{"go.mod": tc.body}, "go.mod")
			if r.Unpinned != tc.unpinned {
				t.Errorf("Unpinned = %v, want %v", r.Unpinned, tc.unpinned)
			}
		})
	}
}

// TestNothingPinned: each runtime names the file to add.
func TestNothingPinned(t *testing.T) {
	for rt, file := range map[Runtime]string{Go: "go.mod", Node: ".nvmrc", Dotnet: "global.json"} {
		// A package.json with no engines pins nothing.
		if r := mustRefuse(t, rt, "web", map[string]string{"package.json": `{"name": "x"}`}, file); !r.Unpinned {
			t.Errorf("%s: a repo with no pin is not reported as unpinned", rt)
		}
	}
	if _, err := Read("ruby", t.TempDir(), ""); err == nil {
		t.Error("an unknown runtime was read without error")
	}
}

func engines(r string) string { return `{"engines": {"node": "` + r + `"}}` }

func TestNodePin(t *testing.T) {
	for _, tc := range []struct {
		name, workdir string
		files         map[string]string
		text, file    string
		narrowed      []string
		exact         string
		in, out       []string
	}{
		{"nvmrc beats engines", "", map[string]string{".nvmrc": "v24.21.0\n", "package.json": engines(">=24 <25")},
			"v24.21.0", ".nvmrc", nil, "24.21.0", []string{"24.21.0"}, []string{"24.21.1", "24.20.0"}},
		{"engines narrow nvmrc", "", map[string]string{".nvmrc": "24", "package.json": engines(">=24.5")},
			"24", ".nvmrc", []string{"package.json"}, "", []string{"24.6.0", "24.5.0"}, []string{"24.4.0", "25.0.0"}},
		{"ceiling only narrows", "", map[string]string{".nvmrc": "24", "package.json": engines("<24.10")},
			"24", ".nvmrc", []string{"package.json"}, "", []string{"24.9.9"}, []string{"24.10.0", "23.0.0"}},
		{"star narrows nothing", "", map[string]string{".nvmrc": "24", "package.json": engines("*")},
			"24", ".nvmrc", nil, "", []string{"24.9.9"}, []string{"25.0.0"}},
		{"engines alone", "", map[string]string{"package.json": engines(">=24 <25")},
			">=24 <25", "package.json", nil, "", []string{"24.0.0"}, []string{"25.0.0"}},
		{"comment, BOM and CRLF", "", map[string]string{".nvmrc": "\ufeff# why\r\n\r\n24.21.0 # exact\r\n"},
			"24.21.0", ".nvmrc", nil, "24.21.0", []string{"24.21.0"}, []string{"24.21.1"}},
		{"workdir only", "web", map[string]string{"web/.nvmrc": "24"},
			"24", "web/.nvmrc", nil, "", []string{"24.1.0"}, []string{"25.0.0"}},
		{"root and workdir agree", "web", map[string]string{".nvmrc": "24.21.0", "web/.nvmrc": "24"},
			"24.21.0", ".nvmrc", nil, "24.21.0", []string{"24.21.0"}, []string{"24.1.0"}},
		{"workdir narrows root", "./web/", map[string]string{"package.json": engines(">=22"), "web/package.json": engines("24.21.0")},
			">=22", "package.json", []string{"web/package.json"}, "24.21.0", []string{"24.21.0"}, []string{"22.0.0"}},
		{"root ceiling, workdir pin", "web", map[string]string{"package.json": engines("<25"), "web/.nvmrc": "24"},
			"24", "web/.nvmrc", nil, "", []string{"24.1.0"}, []string{"25.0.0", "23.0.0"}},
		{"workdir is the root", ".", map[string]string{".nvmrc": "24"},
			"24", ".nvmrc", nil, "", []string{"24.1.0"}, []string{"25.0.0"}},
		{"workdir file unread when unset", "", map[string]string{".nvmrc": "24", "web/.nvmrc": "22"},
			"24", ".nvmrc", nil, "", []string{"24.1.0"}, []string{"22.0.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin := mustRead(t, Node, tc.workdir, tc.files)
			if pin.Text != tc.text || pin.File != tc.file || !slices.Equal(pin.NarrowedBy, tc.narrowed) {
				t.Errorf("pin = %q from %s narrowed by %v, want %q from %s narrowed by %v",
					pin.Text, pin.File, pin.NarrowedBy, tc.text, tc.file, tc.narrowed)
			}
			wantExact(t, pin, tc.exact)
			wantAllows(t, pin, tc.in, tc.out)
		})
	}
}

func TestNodePinRefused(t *testing.T) {
	for _, tc := range []struct {
		name, workdir string
		files         map[string]string
		names         []string
	}{
		{"nvmrc outside engines", "", map[string]string{".nvmrc": "22", "package.json": engines(">=24 <25")}, []string{".nvmrc", "package.json"}},
		{"root against workdir", "web", map[string]string{".nvmrc": "24.21.0", "web/.nvmrc": "22"}, []string{".nvmrc", "web/.nvmrc"}},
		{"a range in nvmrc", "web", map[string]string{".nvmrc": ">=1", "web/.nvmrc": "22"}, []string{".nvmrc"}},
		{"only the clashing pair is named", "web", map[string]string{
			"package.json": engines(">=20"), "web/.nvmrc": "22", "web/package.json": engines("24")},
			[]string{"web/.nvmrc", "web/package.json"}},
		{"lts alias", "", map[string]string{".nvmrc": "lts/*"}, []string{".nvmrc"}},
		{"lts codename", "", map[string]string{".nvmrc": "lts/jod"}, []string{".nvmrc"}},
		{"node alias", "", map[string]string{".nvmrc": "node"}, []string{".nvmrc"}},
		{"latest", "", map[string]string{".nvmrc": "latest"}, []string{".nvmrc"}},
		{"star", "", map[string]string{".nvmrc": "*"}, []string{".nvmrc"}},
		{"empty nvmrc", "", map[string]string{".nvmrc": "\n"}, []string{".nvmrc"}},
		{"two versions", "", map[string]string{".nvmrc": "22\n24\n"}, []string{".nvmrc"}},
		{"engines latest", "", map[string]string{"package.json": engines("latest")}, []string{"package.json"}},
		{"engines star", "", map[string]string{"package.json": engines("*")}, []string{"package.json"}},
		{"engines ceiling only", "", map[string]string{"package.json": engines("<25")}, []string{"package.json"}},
		{"engines half open", "", map[string]string{"package.json": engines("24 || <20")}, []string{"package.json"}},
		{"engines unreadable beside an nvmrc", "", map[string]string{".nvmrc": "24", "package.json": engines("lts/*")}, []string{"package.json"}},
		{"package.json does not parse", "web", map[string]string{".nvmrc": "24", "web/package.json": "{"}, []string{"web/package.json"}},
		{"workdir leaves the repo", "../web", map[string]string{".nvmrc": "24"}, []string{".dross/project.toml"}},
		{"nvmrc is a directory", "", map[string]string{".nvmrc/x": ""}, []string{".nvmrc"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.names[0] == ".dross/project.toml" {
				_, err := Read(Node, repo(t, tc.files), tc.workdir)
				if err == nil || !strings.Contains(err.Error(), "[mutation.stryker].workdir") {
					t.Errorf("err = %v, want a refusal naming the setting", err)
				}
				return
			}
			if r := mustRefuse(t, Node, tc.workdir, tc.files, tc.names...); r.Unpinned {
				t.Error("a pin that cannot be used is reported as no pin")
			}
		})
	}
}

// TestNodeThreeWayClashNamesEveryFile: no two of these exclude each other, but
// no release meets all three.
func TestNodeThreeWayClashNamesEveryFile(t *testing.T) {
	mustRefuse(t, Node, "web", map[string]string{
		".nvmrc":           "24",
		"package.json":     engines("24.1.0 || 24.2.0 || 26"),
		"web/package.json": engines("24.3.0 || 26"),
	}, ".nvmrc", "package.json", "web/package.json")
}

func TestDotnetPin(t *testing.T) {
	pin := mustRead(t, Dotnet, "", map[string]string{"global.json": `{
  // the SDK, "quoted, }" in a comment
  "sdk": {
    "version": "9.0.100", /* exact, */
    "rollForward": "latestFeature", // ignored
  },
  "msbuild-sdks": { "A//B,}": "1.0.0", "C\"/*": "2", },
}`})
	if pin.Text != "9.0.100" || pin.File != "global.json" || pin.Runtime != Dotnet {
		t.Errorf("pin = %+v", pin)
	}
	wantExact(t, pin, "9.0.100")
	wantAllows(t, pin, []string{"9.0.100"}, []string{"9.0.105", "9.0.101", "9.0", ""})

	preview := mustRead(t, Dotnet, "", map[string]string{"global.json": `{"sdk":{"version":"10.0.100-rc.1.25451.107"}}`})
	wantExact(t, preview, "10.0.100-rc.1.25451.107")
}

// TestDotnetPinCommas: a comma goes only when nothing but space stands between it
// and a closing bracket.
func TestDotnetPinCommas(t *testing.T) {
	for name, body := range map[string]string{
		"trailing, then nothing":           `{"sdk": {"version": "9.0.100",}}`,
		"trailing, then a space":           `{"sdk": {"version": "9.0.100", }}`,
		"trailing, then a tab":             "{\"sdk\": {\"version\": \"9.0.100\",\t}}",
		"trailing, then a carriage return": "{\"sdk\": {\"version\": \"9.0.100\",\r}}",
		"trailing, then a newline":         "{\"sdk\": {\"version\": \"9.0.100\",\n}}",
		"trailing in an array":             "{\"x\": [1,\t\r\n], \"sdk\": {\"version\": \"9.0.100\"}}",
		"before a number":                  `{"x": [1, 2], "sdk": {"version": "9.0.100"}}`,
		"before a number, no space":        `{"x": [1,2], "sdk": {"version": "9.0.100"}}`,
		"before a word":                    `{"x": [true, null], "sdk": {"version": "9.0.100"}}`,
		"before an object":                 `{"x": [{}, {}], "sdk": {"version": "9.0.100"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			wantExact(t, mustRead(t, Dotnet, "", map[string]string{"global.json": body}), "9.0.100")
		})
	}
}

func TestDotnetPinRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		body     string
		unpinned bool
	}{
		"no sdk.version":       {`{"sdk": {"rollForward": "major"}}`, true},
		"msbuild-sdks only":    {`{"msbuild-sdks": {"A": "1.0.0"}}`, true},
		"two parts":            {`{"sdk": {"version": "9.0"}}`, false},
		"wildcard":             {`{"sdk": {"version": "9.0.x"}}`, false},
		"a runtime version":    {`{"sdk": {"version": "9.0.1"}}`, false},
		"unterminated comment": {`{"sdk": {"version": "9.0.100"}} /* `, false},
		"unterminated string":  {`{"sdk": {"version": "9.0.100\`, false},
		"doubled comma":        {`{"sdk": {"version": "9.0.100",,}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			if r := mustRefuse(t, Dotnet, "", map[string]string{"global.json": tc.body}, "global.json"); r.Unpinned != tc.unpinned {
				t.Errorf("Unpinned = %v, want %v", r.Unpinned, tc.unpinned)
			}
		})
	}
}

func TestReadPackage(t *testing.T) {
	root := repo(t, map[string]string{
		"package.json": `{"packageManager": "pnpm@9.1.0", "devDependencies": {"markdownlint-cli": "0.41.0"}, "engines": {"node": "24"}}`,
		"bad.json":     `{"devDependencies": []}`,
	})
	pkg, found, err := ReadPackage(root, "package.json")
	if err != nil || !found || pkg.PackageManager != "pnpm@9.1.0" || pkg.DevDependencies["markdownlint-cli"] != "0.41.0" || pkg.Engines.Node != "24" {
		t.Errorf("ReadPackage = %+v, %v, %v", pkg, found, err)
	}
	if _, found, err := ReadPackage(root, "web/package.json"); found || err != nil {
		t.Errorf("a missing package.json: found %v, err %v", found, err)
	}
	for _, rel := range []string{"bad.json", "../package.json"} {
		if _, _, err := ReadPackage(root, rel); err == nil || !strings.Contains(err.Error(), rel) {
			t.Errorf("ReadPackage(%s) err = %v, want one naming the file", rel, err)
		}
	}
}
