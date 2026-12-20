package mutation

import "testing"

// TestClassifyInput: one path, judged for each tool. A path that forces one
// language's leg must leave the other legs alone.
func TestClassifyInput(t *testing.T) {
	goPkg := func(k InputKind, dir string) Input { return Input{Kind: k, Dir: dir} }
	trigger := Input{Kind: InputFullTrigger}
	var other Input

	for _, tc := range []struct {
		file                    string
		gremlins, stryker, dnet Input
	}{
		{"go.mod", trigger, other, other},
		{"go.sum", trigger, other, other},
		{"go.work", trigger, other, other},
		{"go.work.sum", trigger, other, other},
		{"../go.mod", trigger, other, other},
		{".gremlins.yaml", trigger, other, other},
		{".gremlins.yml", trigger, other, other},
		{".gremlins.toml", trigger, other, other},
		{".gremlins.json", trigger, other, other},
		{".gremlins", trigger, other, other},

		{"package.json", other, trigger, other},
		{"web/app/package.json", other, trigger, other},
		{"web/pnpm-lock.yaml", other, trigger, other},
		{"package-lock.json", other, trigger, other},
		{"npm-shrinkwrap.json", other, trigger, other},
		{"yarn.lock", other, trigger, other},
		{"bun.lock", other, trigger, other},
		{"web/bun.lockb", other, trigger, other},
		{"stryker.config.json", other, trigger, other},
		{"web/stryker.config.mjs", other, trigger, other},
		{"stryker.conf.js", other, trigger, other},
		{".stryker.conf.cjs", other, trigger, other},

		{"src/App.cs", other, other, trigger},
		{"src/AppTests.cs", other, other, trigger},
		{"src/App.test.cs", other, other, trigger},
		{"src/App.csproj", other, other, trigger},
		{"App.sln", other, other, trigger},
		{"Directory.Build.props", other, other, trigger},
		{"src/packages.lock.json", other, other, trigger},
		{"src/stryker-config.json", other, other, trigger},

		{"a.go", goPkg(InputSource, "."), other, other},
		{"internal/a/a.go", goPkg(InputSource, "internal/a"), other, other},
		{"./internal/a/a.go", goPkg(InputSource, "internal/a"), other, other},
		{"internal/a/a_test.go", goPkg(InputTest, "internal/a"), other, other},
		{"a_test.go", goPkg(InputTest, "."), other, other},
		{"vendor/x/a.go", other, other, other},
		{"internal/_old/a_test.go", other, other, other},

		{"internal/a/testdata/deep/in.json", goPkg(InputTestdata, "internal/a"), other, other},
		{"testdata/in.json", goPkg(InputTestdata, "."), other, other},
		{"internal/a/testdata/x/testdata/in.json", goPkg(InputTestdata, "internal/a"), other, other},
		{"internal/a/testdata/mod/go.mod", goPkg(InputTestdata, "internal/a"), other, other},
		{"internal/a/testdata/x_test.go", goPkg(InputTestdata, "internal/a"), other, other},
		{"internal/a/testdata/ts/package.json", goPkg(InputTestdata, "internal/a"), other, other},
		{"internal/a/testdata/ts/pnpm-lock.yaml", goPkg(InputTestdata, "internal/a"), other, other},
		{"internal/a/testdata/ts/stryker.config.json", goPkg(InputTestdata, "internal/a"), other, other},
		{"vendor/x/testdata/in.json", other, other, other},
		{"internal/testdatabase/a.go", goPkg(InputSource, "internal/testdatabase"), other, other},

		{"web/src/a.ts", other, Input{Kind: InputSource}, other},
		{"web/src/A.svelte", other, Input{Kind: InputSource}, other},
		{"web/src/contest.ts", other, Input{Kind: InputSource}, other},
		{"web/src/a.spec.ts", other, Input{Kind: InputTest}, other},
		{"web/src/a.test.svelte.ts", other, Input{Kind: InputTest}, other},
		{"web/src/__tests__/fixture.json", other, Input{Kind: InputTest}, other},
		{"web/src/a.test.ts.snap", other, Input{Kind: InputTest}, other},

		{"docs/a.md", other, other, other},
		{"tsconfig.json", other, other, other},
	} {
		for tool, want := range map[string]Input{"gremlins": tc.gremlins, "stryker": tc.stryker, "stryker-net": tc.dnet} {
			if got := ClassifyInput(tool, tc.file); got != want {
				t.Errorf("%s: %s = %+v, want %+v", tool, tc.file, got, want)
			}
		}
		if got := ClassifyInput("pitest", tc.file); got != other {
			t.Errorf("an unknown tool: %s = %+v, want nothing", tc.file, got)
		}
	}
}

// TestClassifyInputKnowsEveryLockfile: the list is nodeLockfiles itself, so a
// package manager added there is a trigger here without anyone remembering.
func TestClassifyInputKnowsEveryLockfile(t *testing.T) {
	for pm, names := range nodeLockfiles {
		for _, name := range names {
			if got := ClassifyInput("stryker", "web/"+name).Kind; got != InputFullTrigger {
				t.Errorf("%s's %s = %v, want a full trigger", pm, name, got)
			}
		}
	}
}
