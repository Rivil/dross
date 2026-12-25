// Package toolchain reads which language runtimes a repo pins, and judges
// whether a version found on a host meets the pin.
//
// Reading is offline and changes nothing. A runtime the repo does not pin is a
// Refusal naming the file to add: dross never picks a version by itself.
package toolchain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	goversion "go/version"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/Rivil/dross/internal/pathfence"
)

// Runtime is a language runtime dross can install for a repo. Its value is the
// name of the runtime's command.
type Runtime string

const (
	Go     Runtime = "go"
	Node   Runtime = "node"
	Dotnet Runtime = "dotnet"
)

// The files a pin is read from. Dross never writes them, so they do not take
// the File suffix that marks an artifact it does.
const (
	goModName      = "go.mod"
	nvmrcName      = ".nvmrc"
	packageName    = "package.json"
	globalJSONName = "global.json"
)

// Pin is the version, or range of versions, a repo asks for.
type Pin struct {
	Runtime Runtime
	// Text is the pin as its file writes it.
	Text string
	// File is the repo-relative file Text was read from.
	File string
	// NarrowedBy lists the other files whose own pin cut down what Text
	// allows, in precedence order. Only a Node pin has any.
	NarrowedBy []string

	exact string    // the one version allowed; "" when there are several
	line  string    // a Go release line (`1.24`); "" when exact
	nodes nodeRange // what a Node pin allows
}

// Exact returns the single version the pin allows. ok is false when it allows
// several and the publisher's release list has to settle which.
func (p Pin) Exact() (version string, ok bool) { return p.exact, p.exact != "" }

// Satisfies reports whether version meets the pin. It is the only place that
// decides it. A version it cannot read never satisfies.
func (p Pin) Satisfies(version string) bool {
	version = strings.TrimSpace(version)
	switch p.Runtime {
	case Go:
		version = strings.TrimPrefix(version, "go")
		if p.exact != "" {
			return version == p.exact
		}
		return p.line != "" && (version == p.line ||
			goPatchRE.MatchString(version) && strings.HasPrefix(version, p.line+"."))
	case Node:
		v, ok := parseRelease(version)
		return ok && p.nodes.contains(v)
	case Dotnet:
		return p.exact != "" && version == p.exact
	}
	return false
}

// Refusal is why a runtime has no usable pin.
type Refusal struct {
	Runtime Runtime
	// Files are the repo-relative files to add or fix.
	Files []string
	// Unpinned is true when no file in the repo pins the runtime at all, and
	// false when one does but cannot be used.
	Unpinned bool
	Reason   string
}

func (r *Refusal) Error() string { return fmt.Sprintf("%s: %s", r.Runtime, r.Reason) }

// Read returns the pin root declares for rt. nodeWorkdir is the project's
// [mutation.stryker].workdir, a second place a Node pin may live; "" when unset.
// Every error is a *Refusal.
func Read(rt Runtime, root, nodeWorkdir string) (Pin, error) {
	switch rt {
	case Go:
		return readGo(root)
	case Node:
		return readNode(root, nodeWorkdir)
	case Dotnet:
		return readDotnet(root)
	}
	return Pin{}, &Refusal{Runtime: rt, Reason: "dross cannot install this runtime"}
}

func unpinned(rt Runtime, add, file string) error {
	return &Refusal{Runtime: rt, Files: []string{file}, Unpinned: true,
		Reason: "the repo needs it but pins no version: " + add}
}

func unusable(rt Runtime, file, format string, args ...any) error {
	return &Refusal{Runtime: rt, Files: []string{file}, Reason: file + ": " + fmt.Sprintf(format, args...)}
}

// readRepoFile reads a repo-relative file. found is false when it is not there.
func readRepoFile(root, rel string) (body []byte, found bool, err error) {
	c, err := pathfence.Contain(root, "the repo", rel)
	if err != nil {
		return nil, false, err
	}
	body, err = pathfence.ReadFile(c)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return bytes.TrimPrefix(body, []byte("\ufeff")), true, nil
}

var (
	goPatchRE = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	goLineRE  = regexp.MustCompile(`^\d+\.\d+$`)
	// goExactRE is a version go.dev publishes under that very name.
	goExactRE = regexp.MustCompile(`^\d+\.\d+(\.\d+|(rc|beta)\d+)$`)
	// sdkRE is a full .NET SDK version, whose last part is a feature band and
	// patch of three digits.
	sdkRE = regexp.MustCompile(`^\d+\.\d+\.\d{3}(-[0-9A-Za-z.-]+)?$`)
)

func readGo(root string) (Pin, error) {
	const add = "add a go.mod with a `go` or `toolchain` line"
	body, found, err := readRepoFile(root, goModName)
	if err != nil {
		return Pin{}, unusable(Go, goModName, "%v", err)
	}
	if !found {
		return Pin{}, unpinned(Go, add, goModName)
	}
	mod, err := modfile.Parse(goModName, body, nil)
	if err != nil {
		return Pin{}, unusable(Go, goModName, "%v", err)
	}
	var text string
	if mod.Go != nil {
		text = mod.Go.Version
	}
	if mod.Toolchain != nil && mod.Toolchain.Name != "default" {
		tc := strings.TrimPrefix(mod.Toolchain.Name, "go")
		// Go itself refuses to build a module with an older toolchain than
		// its go line, so a host given one could run nothing.
		if text != "" && goversion.Compare("go"+tc, "go"+text) < 0 {
			return Pin{}, unusable(Go, goModName, "its toolchain line (%s) is older than its go line (%s)", tc, text)
		}
		text = tc
	}
	pin := Pin{Runtime: Go, Text: text, File: goModName}
	switch {
	case text == "":
		return Pin{}, unpinned(Go, "give go.mod a `go` or `toolchain` line", goModName)
	case goLineRE.MatchString(text):
		pin.line = text
	case goExactRE.MatchString(text):
		pin.exact = text
	default:
		return Pin{}, unusable(Go, goModName, "%q is not a released Go version", text)
	}
	return pin, nil
}

// nodeSource is one file's Node pin.
type nodeSource struct {
	file, text string
	allows     nodeRange
}

// readNode intersects every Node pin the repo holds. The first file in
// precedence order (root before workdir, .nvmrc before package.json) that can
// stand as a pin gives the result its name; the others can only narrow it, and
// two that share no version are refused.
func readNode(root, workdir string) (Pin, error) {
	sources, err := nodeSources(root, workdir)
	if err != nil {
		return Pin{}, err
	}
	if len(sources) == 0 {
		return Pin{}, unpinned(Node, "add an .nvmrc, or engines.node in package.json", nvmrcName)
	}
	lead := slices.IndexFunc(sources, func(s nodeSource) bool { return s.allows.hasFloor() })
	if lead < 0 {
		s := sources[0]
		return Pin{}, unusable(Node, s.file, "%q has no lowest version, so it does not say which Node to install", s.text)
	}
	pin := Pin{Runtime: Node, Text: sources[lead].text, File: sources[lead].file, nodes: sources[lead].allows}
	for i, s := range sources {
		if i == lead {
			continue
		}
		both := pin.nodes.intersect(s.allows)
		if len(both) == 0 {
			return Pin{}, contradiction(sources, i, lead)
		}
		if !slices.Equal(both, pin.nodes) {
			pin.NarrowedBy = append(pin.NarrowedBy, s.file)
		}
		pin.nodes = both
	}
	if v, ok := pin.nodes.single(); ok {
		pin.exact = v.String()
	}
	return pin, nil
}

// contradiction names the files that cannot all hold: the pair that shares no
// version, or every file when only the whole set does not fit.
func contradiction(sources []nodeSource, at, lead int) error {
	clash := sources
	for i, s := range sources {
		if (i < at || i == lead) && len(s.allows.intersect(sources[at].allows)) == 0 {
			clash = []nodeSource{s, sources[at]}
			break
		}
	}
	r := &Refusal{Runtime: Node}
	var said []string
	for _, s := range clash {
		r.Files = append(r.Files, s.file)
		said = append(said, fmt.Sprintf("%s says %q", s.file, s.text))
	}
	r.Reason = "the repo's pins contradict each other: " + strings.Join(said, ", ")
	return r
}

func nodeSources(root, workdir string) ([]nodeSource, error) {
	dirs := []string{"."}
	if strings.TrimSpace(workdir) != "" {
		c, err := pathfence.Contain(root, "[mutation.stryker].workdir", workdir)
		if err != nil {
			return nil, &Refusal{Runtime: Node, Files: []string{".dross/project.toml"}, Reason: err.Error()}
		}
		if c.Rel() != "." {
			dirs = append(dirs, c.Rel())
		}
	}
	var out []nodeSource
	for _, dir := range dirs {
		rc := path.Join(dir, nvmrcName)
		body, found, err := readRepoFile(root, rc)
		if err != nil {
			return nil, unusable(Node, rc, "%v", err)
		}
		if found {
			text, allows, err := parseNvmrc(string(body))
			if err != nil {
				return nil, unusable(Node, rc, "%v", err)
			}
			out = append(out, nodeSource{rc, text, allows})
		}
		file := path.Join(dir, packageName)
		pkg, _, err := ReadPackage(root, file)
		if err != nil {
			return nil, &Refusal{Runtime: Node, Files: []string{file}, Reason: err.Error()}
		}
		if text := strings.TrimSpace(pkg.Engines.Node); text != "" {
			allows, err := parseNodeRange(text)
			if err != nil {
				return nil, unusable(Node, file, "engines.node: %v", err)
			}
			out = append(out, nodeSource{file, text, allows})
		}
	}
	return out, nil
}

// Package is what dross reads from a package.json: the Node range, and where a
// repo pins its own Node tools.
type Package struct {
	Engines         Engines           `json:"engines"`
	PackageManager  string            `json:"packageManager"`
	DevDependencies map[string]string `json:"devDependencies"`
}

// Engines is package.json's engines table.
type Engines struct {
	Node string `json:"node"`
}

// ReadPackage reads the repo-relative package.json at rel. found is false when
// it is not there; one that does not parse is an error naming it.
func ReadPackage(root, rel string) (pkg Package, found bool, err error) {
	body, found, err := readRepoFile(root, rel)
	if err != nil {
		return Package{}, false, fmt.Errorf("%s: %w", rel, err)
	}
	if !found {
		return Package{}, false, nil
	}
	if err := json.Unmarshal(body, &pkg); err != nil {
		return Package{}, true, fmt.Errorf("%s: %w", rel, err)
	}
	return pkg, true, nil
}

type globalJSON struct {
	SDK globalSDK `json:"sdk"`
}

type globalSDK struct {
	Version string `json:"version"`
}

func readDotnet(root string) (Pin, error) {
	body, found, err := readRepoFile(root, globalJSONName)
	if err != nil {
		return Pin{}, unusable(Dotnet, globalJSONName, "%v", err)
	}
	if !found {
		return Pin{}, unpinned(Dotnet, "add a global.json with sdk.version", globalJSONName)
	}
	var g globalJSON
	if err := json.Unmarshal(plainJSON(body), &g); err != nil {
		return Pin{}, unusable(Dotnet, globalJSONName, "%v", err)
	}
	if g.SDK.Version == "" {
		return Pin{}, unpinned(Dotnet, "give global.json an sdk.version", globalJSONName)
	}
	if !sdkRE.MatchString(g.SDK.Version) {
		return Pin{}, unusable(Dotnet, globalJSONName, "sdk.version %q is not a full SDK version, such as 9.0.100", g.SDK.Version)
	}
	return Pin{Runtime: Dotnet, Text: g.SDK.Version, File: globalJSONName, exact: g.SDK.Version}, nil
}

// plainJSON blanks the comments and trailing commas .NET allows in global.json
// and encoding/json does not. Text inside strings is left alone.
func plainJSON(in []byte) []byte {
	out := bytes.Clone(in)
	comma := -1 // a comma with nothing but space and comments after it so far
	for i := 0; i < len(out); {
		end := i + 1
		switch c := out[i]; {
		case c == '"':
			for end < len(out) && out[end] != '"' {
				if out[end] == '\\' {
					end++
				}
				end++
			}
			end++
			comma = -1
		case bytes.HasPrefix(out[i:], []byte("//")):
			end = len(out)
			if n := bytes.IndexByte(out[i:], '\n'); n >= 0 {
				end = i + n
			}
			blank(out[i:end])
		case bytes.HasPrefix(out[i:], []byte("/*")):
			n := bytes.Index(out[i+2:], []byte("*/"))
			if n < 0 {
				return out // unterminated: left for the JSON parser to refuse
			}
			end = i + 2 + n + 2
			blank(out[i:end])
		case c == ',':
			comma = i
		case c == '}' || c == ']':
			if comma >= 0 {
				out[comma] = ' '
			}
			comma = -1
		case c != ' ' && c != '\t' && c != '\r' && c != '\n':
			comma = -1
		}
		i = end
	}
	return out
}

func blank(b []byte) {
	for i := range b {
		b[i] = ' '
	}
}
