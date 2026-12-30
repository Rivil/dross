package toolchain

import (
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// ToolPin is the exact version of a tool the repo declares for itself.
type ToolPin struct {
	Tool    string
	Version string // as the installer takes it: v0.6.1 for Go, 9.1.0 for npm
	File    string // the repo-relative file the version was read from
	Spec    string // the package and version to install, `<package>@<version>`
}

// goTools maps a tool to its module, less any major-version suffix, and to the
// command's directory inside that module.
var goTools = map[string]struct{ module, cmd string }{
	"staticcheck":   {"honnef.co/go/tools", "/cmd/staticcheck"},
	"golangci-lint": {"github.com/golangci/golangci-lint", "/cmd/golangci-lint"},
	"gotestsum":     {"gotest.tools/gotestsum", ""},
	"gremlins":      {"github.com/go-gremlins/gremlins", "/cmd/gremlins"},
}

// ReadTool returns the version of tool the repo at root pins. found is false
// when it pins none, which means the version dross ships applies. A file that
// cannot be read is an error, never "no pin": the shipped version would then
// silently replace the one the repo asked for.
func ReadTool(tool, root string) (pin ToolPin, found bool, err error) {
	switch tool {
	case "pnpm":
		return readPnpm(root)
	case "markdownlint":
		return readMarkdownlint(root)
	}
	if _, ok := goTools[tool]; ok {
		return readGoTool(tool, root)
	}
	return ToolPin{}, false, nil
}

// readGoTool looks for tool's module in go.mod. A direct require is a pin, and
// so is an indirect one that a `tool` line for the command stands behind. A
// plain indirect require is some dependency's choice, not the repo's.
func readGoTool(tool, root string) (ToolPin, bool, error) {
	body, found, err := readRepoFile(root, goModName)
	if err != nil {
		return ToolPin{}, false, fmt.Errorf("%s: %w", goModName, err)
	}
	if !found {
		return ToolPin{}, false, nil
	}
	mod, err := modfile.Parse(goModName, body, nil)
	if err != nil {
		return ToolPin{}, false, err // modfile's own errors start with the file name
	}
	declared := map[string]bool{}
	for _, t := range mod.Tool {
		declared[t.Path] = true
	}
	want := goTools[tool]
	var pin ToolPin
	for _, r := range mod.Require {
		// The major version is part of the path: v2 of a module is another
		// package, and the v1 path does not exist at a v2 version.
		base, _, ok := module.SplitPathVersion(r.Mod.Path)
		pkg := r.Mod.Path + want.cmd
		if !ok || base != want.module || r.Indirect && !declared[pkg] {
			continue
		}
		if pin.Spec != "" {
			return ToolPin{}, false, fmt.Errorf("%s: requires two major versions of %s, so it does not say which %s to install", goModName, base, tool)
		}
		pin = ToolPin{Tool: tool, Version: r.Mod.Version, File: goModName, Spec: pkg + "@" + r.Mod.Version}
	}
	return pin, pin.Spec != "", nil
}

const npmVersionPattern = `(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)`

var (
	// packageManagerRE is Corepack's form: an exact version, then an optional
	// hash of the package, which npm does not take.
	packageManagerRE = regexp.MustCompile(`^pnpm@` + npmVersionPattern + `(?:\+[0-9A-Za-z.]+)?$`)
	exactNPMRE       = regexp.MustCompile(`^=?v?` + npmVersionPattern + `$`)
)

func readPnpm(root string) (ToolPin, bool, error) {
	pkg, _, err := ReadPackage(root, packageName)
	if err != nil || !strings.HasPrefix(pkg.PackageManager, "pnpm@") {
		return ToolPin{}, false, err
	}
	m := packageManagerRE.FindStringSubmatch(pkg.PackageManager)
	if m == nil {
		return ToolPin{}, false, fmt.Errorf("%s: packageManager %q does not name an exact pnpm version", packageName, pkg.PackageManager)
	}
	return npmPin("pnpm", "pnpm", m[1]), true, nil
}

func readMarkdownlint(root string) (ToolPin, bool, error) {
	const name = "markdownlint-cli"
	pkg, _, err := ReadPackage(root, packageName)
	if err != nil {
		return ToolPin{}, false, err
	}
	version := pkg.DevDependencies[name]
	// The value ends up in an install command, so text that no single version
	// or simple range holds is refused rather than passed over.
	if strings.HasPrefix(version, "-") || strings.ContainsAny(version, " \t\r\n'\"`") {
		return ToolPin{}, false, fmt.Errorf("%s: devDependencies has %s at %q, which is not a version dross can read", packageName, name, version)
	}
	m := exactNPMRE.FindStringSubmatch(version)
	if m == nil {
		return ToolPin{}, false, nil // absent, a range or a tag: not an exact pin
	}
	return npmPin("markdownlint", name, m[1]), true, nil
}

func npmPin(tool, pkg, version string) ToolPin {
	return ToolPin{Tool: tool, Version: version, File: packageName, Spec: pkg + "@" + version}
}
