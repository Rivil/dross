package verify

import (
	"strings"
	"testing"
)

const goTestBase = `//go:build linux

// Package a is tested here.
package a

import (
	"testing"
)

// limit bounds the table.
const limit = 3

var table = []int{1, 2}

type fake struct{}

// --- helpers ---

func helper(n int) int { return n + limit }

// TestOld is the one that exists.
func TestOld(t *testing.T) {
	if helper(1) != 4 { // sum
		t.Fatal(table)
	}
}
`

const goTestNewFunc = `
// TestNew is new.
func TestNew(t *testing.T) { t.Log(helper(2)) } 
`

// edit replaces old with new exactly once, so a case cannot silently test the
// unchanged file.
func edit(t *testing.T, src, old, new string) string {
	t.Helper()
	if strings.Count(src, old) != 1 {
		t.Fatalf("%q occurs %d times in the fixture", old, strings.Count(src, old))
	}
	return strings.Replace(src, old, new, 1)
}

func TestGoTestChangeAddedOnly(t *testing.T) {
	appended := goTestBase + goTestNewFunc
	for name, after := range map[string]string{
		"appended":                 appended,
		"inserted":                 edit(t, goTestBase, "// TestOld is", strings.TrimSpace(goTestNewFunc)+"\n\n// TestOld is"),
		"inserted first":           edit(t, goTestBase, "// limit bounds", strings.TrimSpace(goTestNewFunc)+"\n\n// limit bounds"),
		"two functions":            appended + "\nfunc newHelper[T any](v T) T { return v }\n",
		"with a new import":        edit(t, appended, "\t\"testing\"", "\t\"strings\"\n\t\"testing\""),
		"with a renamed import":    edit(t, appended, "\t\"testing\"", "\tstr \"strings\"\n\t\"testing\""),
		"in a second import block": edit(t, appended, "// limit bounds", "import \"strings\"\n\n// limit bounds"),
		"blank lines between":      appended + "\n\n",
	} {
		if got := GoTestChange([]byte(goTestBase), []byte(after)); got != AddedOnly {
			t.Errorf("%s = %v, want added only", name, got)
		}
	}
	single := "package a\n\nimport \"testing\"\n\nfunc TestOld(t *testing.T) {}\n"
	grouped := "package a\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestOld(t *testing.T) {}\n\nfunc TestNew(t *testing.T) { t.Log(os.Args) }\n"
	if got := GoTestChange([]byte(single), []byte(grouped)); got != AddedOnly {
		t.Errorf("a lone import grown into a block = %v, want added only", got)
	}
}

// TestGoTestChangeEditedExisting: one character of anything that was there.
func TestGoTestChangeEditedExisting(t *testing.T) {
	appended := goTestBase + goTestNewFunc
	for name, after := range map[string]string{
		"test body":          edit(t, appended, "!= 4", "!= 5"),
		"comment in a test":  edit(t, appended, "// sum", "// Sum"),
		"test doc":           edit(t, appended, "one that exists", "one that Exists"),
		"helper":             edit(t, appended, "n + limit", "n - limit"),
		"table":              edit(t, appended, "{1, 2}", "{1, 3}"),
		"const":              edit(t, appended, "limit = 3", "limit = 4"),
		"type":               edit(t, appended, "fake struct{}", "fake struct{ n int }"),
		"build constraint":   edit(t, appended, "build linux", "build !linux"),
		"constraint removed": edit(t, appended, "//go:build linux\n\n", ""),
		"constraint added":   "//go:build cgo\n\n" + edit(t, appended, "//go:build linux\n\n", ""),
		"package name":       edit(t, appended, "package a\n", "package a_test\n"),
		"standalone comment": edit(t, appended, "--- helpers ---", "--- Helpers ---"),
		"import removed":     edit(t, appended, "\t\"testing\"\n", ""),
		"import swapped":     edit(t, appended, "\t\"testing\"", "\t\"testing/quick\""),
		"renamed test":       edit(t, goTestBase, "func TestOld", "func TestRenamed"),
		"removed test":       goTestBase[:strings.Index(goTestBase, "// TestOld is")],
		"removed const":      edit(t, goTestBase, "// limit bounds the table.\nconst limit = 3\n", ""),
		"reordered": edit(t, edit(t, goTestBase, "type fake struct{}\n\n", ""),
			"var table", "type fake struct{}\n\nvar table"),
		"import with no function": edit(t, goTestBase, "\t\"testing\"", "\t\"strings\"\n\t\"testing\""),
	} {
		t.Run(name, func(t *testing.T) {
			if got := GoTestChange([]byte(goTestBase), []byte(after)); got != Edited {
				t.Errorf("= %v, want edited", got)
			}
		})
	}
	if got := GoTestChange([]byte(goTestBase), nil); got != Edited {
		t.Errorf("a deleted file = %v, want edited", got)
	}
}

// TestGoTestChangeAddedButNotPlain: new code that can act without a new test
// calling it, in an existing file and in a new one.
func TestGoTestChangeAddedButNotPlain(t *testing.T) {
	fresh := "package a\n\nimport \"testing\"\n" + strings.ReplaceAll(goTestNewFunc, "helper(2)", "2")
	for name, code := range map[string]string{
		"init":         "func init() {}",
		"TestMain":     "func TestMain(m *testing.M) { m.Run() }",
		"method":       "func (fake) String() string { return \"\" }",
		"package var":  "var extra = 1",
		"type":         "type extra int",
		"const":        "const extra = 1",
		"blank import": "import _ \"embed\"",
		"dot import":   "import . \"strings\"",
		"cgo":          "import \"C\"",
		"builtin name": "func min(a, b int) int { return a }",
		"no body":      "func asm()",
		"linkname":     "func linked() {\n\t//go:linkname linked time.Now\n}",
	} {
		t.Run(name, func(t *testing.T) {
			for base, old := range map[string][]byte{goTestBase + goTestNewFunc: []byte(goTestBase), fresh: nil} {
				after := base + "\n" + code + "\n"
				if strings.HasPrefix(code, "import") {
					after = edit(t, base, "package a\n", "package a\n\n"+code+"\n")
				}
				if _, ok := parseGoTest([]byte(after)); !ok {
					t.Fatalf("the fixture does not parse:\n%s", after)
				}
				if got := GoTestChange(old, []byte(after)); got != Edited {
					t.Errorf("new file %v: = %v, want edited", old == nil, got)
				}
			}
		})
	}
	if got := GoTestChange(nil, []byte("//go:debug panicnil=1\n\n"+fresh)); got != Edited {
		t.Errorf("a new file that sets a go:debug knob = %v, want edited", got)
	}
	if got := GoTestChange(nil, []byte("//go:build linux\n\n"+fresh)); got != AddedOnly {
		t.Errorf("a new file with a build constraint = %v, want added only", got)
	}
	if got := GoTestChange(nil, []byte(fresh)); got != AddedOnly {
		t.Errorf("a new file of plain functions = %v, want added only", got)
	}
}

func TestGoTestChangeUnparsable(t *testing.T) {
	good, broken := []byte(goTestBase), []byte(goTestBase+"\nfunc TestBroken( {\n")
	for name, c := range map[string][2][]byte{
		"old side": {broken, good}, "new side": {good, broken}, "new file": {nil, broken},
		"both the same": {broken, broken}, "emptied": {good, []byte{}}, "both absent": {nil, nil},
	} {
		if got := GoTestChange(c[0], c[1]); got != Edited {
			t.Errorf("%s = %v, want edited", name, got)
		}
	}
}

func TestTestChangeString(t *testing.T) {
	for c, want := range map[TestChange]string{Edited: "edited", AddedOnly: "added only"} {
		if got := c.String(); got != want {
			t.Errorf("TestChange(%d) = %q, want %q", int(c), got, want)
		}
	}
}
