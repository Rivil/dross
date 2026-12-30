package toolchain

import (
	"strings"
	"testing"
)

func TestReadTool(t *testing.T) {
	const mod = "module x\n\ngo 1.27.0\n\n"
	goMod := func(body string) map[string]string { return map[string]string{"go.mod": mod + body} }
	pkg := func(body string) map[string]string { return map[string]string{"package.json": body} }
	for _, tc := range []struct {
		name, tool string
		files      map[string]string
		want       ToolPin // zero: no pin
	}{
		{"direct require", "staticcheck", goMod("require honnef.co/go/tools v0.6.1\n"),
			ToolPin{"staticcheck", "v0.6.1", "go.mod", "honnef.co/go/tools/cmd/staticcheck@v0.6.1"}},
		{"indirect with a tool line", "staticcheck",
			goMod("tool honnef.co/go/tools/cmd/staticcheck\n\nrequire honnef.co/go/tools v0.6.1 // indirect\n"),
			ToolPin{"staticcheck", "v0.6.1", "go.mod", "honnef.co/go/tools/cmd/staticcheck@v0.6.1"}},
		{"indirect alone", "staticcheck", goMod("require honnef.co/go/tools v0.6.1 // indirect\n"), ToolPin{}},
		{"tool line for a sibling command", "staticcheck",
			goMod("tool honnef.co/go/tools/cmd/structlayout\n\nrequire honnef.co/go/tools v0.6.1 // indirect\n"), ToolPin{}},
		{"golangci-lint v1", "golangci-lint", goMod("require github.com/golangci/golangci-lint v1.60.0\n"),
			ToolPin{"golangci-lint", "v1.60.0", "go.mod", "github.com/golangci/golangci-lint/cmd/golangci-lint@v1.60.0"}},
		{"golangci-lint v2", "golangci-lint", goMod("require github.com/golangci/golangci-lint/v2 v2.1.0\n"),
			ToolPin{"golangci-lint", "v2.1.0", "go.mod", "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.1.0"}},
		{"golangci-lint v2 behind a tool line", "golangci-lint",
			goMod("tool github.com/golangci/golangci-lint/v2/cmd/golangci-lint\n\nrequire (\n\tgithub.com/golangci/golangci-lint v1.60.0 // indirect\n\tgithub.com/golangci/golangci-lint/v2 v2.1.0 // indirect\n)\n"),
			ToolPin{"golangci-lint", "v2.1.0", "go.mod", "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.1.0"}},
		{"gotestsum", "gotestsum", goMod("require gotest.tools/gotestsum v1.12.0\n"),
			ToolPin{"gotestsum", "v1.12.0", "go.mod", "gotest.tools/gotestsum@v1.12.0"}},
		{"gremlins", "gremlins", goMod("require github.com/go-gremlins/gremlins v0.5.0\n"),
			ToolPin{"gremlins", "v0.5.0", "go.mod", "github.com/go-gremlins/gremlins/cmd/gremlins@v0.5.0"}},
		{"another module", "gotestsum", goMod("require gotest.tools/v3 v3.5.0\n"), ToolPin{}},
		{"no go.mod", "gremlins", nil, ToolPin{}},

		{"pnpm with a hash", "pnpm", pkg(`{"packageManager": "pnpm@9.1.0+sha512.abc"}`),
			ToolPin{"pnpm", "9.1.0", "package.json", "pnpm@9.1.0"}},
		{"pnpm prerelease", "pnpm", pkg(`{"packageManager": "pnpm@10.0.0-rc.1"}`),
			ToolPin{"pnpm", "10.0.0-rc.1", "package.json", "pnpm@10.0.0-rc.1"}},
		{"yarn", "pnpm", pkg(`{"packageManager": "yarn@4.1.0"}`), ToolPin{}},
		{"no packageManager", "pnpm", pkg(`{}`), ToolPin{}},

		{"exact devDependency", "markdownlint", pkg(`{"devDependencies": {"markdownlint-cli": "0.41.0"}}`),
			ToolPin{"markdownlint", "0.41.0", "package.json", "markdownlint-cli@0.41.0"}},
		{"exact with npm's equals sign", "markdownlint", pkg(`{"devDependencies": {"markdownlint-cli": "=0.41.0"}}`),
			ToolPin{"markdownlint", "0.41.0", "package.json", "markdownlint-cli@0.41.0"}},
		{"caret range", "markdownlint", pkg(`{"devDependencies": {"markdownlint-cli": "^0.41.0"}}`), ToolPin{}},
		{"partial version", "markdownlint", pkg(`{"devDependencies": {"markdownlint-cli": "0.41"}}`), ToolPin{}},
		{"tag", "markdownlint", pkg(`{"devDependencies": {"markdownlint-cli": "latest"}}`), ToolPin{}},
		{"not a devDependency", "markdownlint", pkg(`{"devDependencies": {"markdownlint-cli2": "0.13.0"}}`), ToolPin{}},
		{"no package.json", "markdownlint", nil, ToolPin{}},

		{"a tool dross pins nowhere", "shellcheck", goMod(""), ToolPin{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin, found, err := ReadTool(tc.tool, repo(t, tc.files))
			if err != nil {
				t.Fatal(err)
			}
			if pin != tc.want || found != (tc.want != ToolPin{}) {
				t.Errorf("ReadTool = %+v, %v; want %+v", pin, found, tc.want)
			}
		})
	}
}

// TestReadToolErrors: a pin dross cannot use must not read as "no pin", which
// would install the shipped version over the repo's choice.
func TestReadToolErrors(t *testing.T) {
	dev := func(v string) string { return `{"devDependencies": {"markdownlint-cli": "` + v + `"}}` }
	for _, tc := range []struct{ name, tool, file, body string }{
		{"go.mod does not parse", "staticcheck", "go.mod", "module x\nrequire {\n"},
		{"go.mod unreadable", "staticcheck", "go.mod/x", ""},
		{"two majors", "golangci-lint", "go.mod",
			"module x\nrequire (\n\tgithub.com/golangci/golangci-lint v1.60.0\n\tgithub.com/golangci/golangci-lint/v2 v2.1.0\n)\n"},
		{"package.json does not parse, pnpm", "pnpm", "package.json", "{"},
		{"package.json does not parse, markdownlint", "markdownlint", "package.json", "{"},
		{"pnpm range", "pnpm", "package.json", `{"packageManager": "pnpm@^9"}`},
		{"pnpm with shell text", "pnpm", "package.json", `{"packageManager": "pnpm@9.1.0;id"}`},
		{"space", "markdownlint", "package.json", dev("0.41.0 --global")},
		{"single quote", "markdownlint", "package.json", dev("0.41.0'")},
		{"double quote", "markdownlint", "package.json", dev(`0.41.0\"`)},
		{"leading dash", "markdownlint", "package.json", dev("-0.41.0")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin, found, err := ReadTool(tc.tool, repo(t, map[string]string{tc.file: tc.body}))
			name, _, _ := strings.Cut(tc.file, "/")
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("ReadTool = %+v, %v, %v; want an error naming %s", pin, found, err, name)
			}
			if found || pin != (ToolPin{}) {
				t.Errorf("an error came with a pin: %+v", pin)
			}
		})
	}
}
