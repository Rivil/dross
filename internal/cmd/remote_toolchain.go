package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/toolchain"
)

// runtimeReleases finds the release a pin asks for at its publisher. Tests put a
// stub here: TestMain fails the binary when one reaches the network. Production
// never reassigns it.
var runtimeReleases toolchain.Releases = toolchain.NewPublishers(toolchain.DefaultEndpoints(), 30*time.Second)

// toolRuntimes maps the programs a runtime brings with it to that runtime.
var toolRuntimes = map[string]toolchain.Runtime{
	"go":     toolchain.Go,
	"gofmt":  toolchain.Go,
	"node":   toolchain.Node,
	"npm":    toolchain.Node,
	"npx":    toolchain.Node,
	"dotnet": toolchain.Dotnet,
}

// runtimeFor is the runtime a needed tool comes with, or is built and run by. ok
// is false for a tool that needs none dross knows.
func runtimeFor(tool string) (rt toolchain.Runtime, ok bool) {
	if rt, ok = toolRuntimes[tool]; ok {
		return rt, true
	}
	if rt, ok = toolRuntimes[bootstrapRecipes[tool].runtime]; ok {
		return rt, true
	}
	rt, ok = toolRuntimes[laneInstallRecipes[tool].runtime]
	return rt, ok
}

// runtimesFor is the runtimes behind tools, each once, in the order they are
// first needed.
func runtimesFor(tools []string) []toolchain.Runtime {
	var out []toolchain.Runtime
	for _, tool := range tools {
		if rt, ok := runtimeFor(tool); ok && !slices.Contains(out, rt) {
			out = append(out, rt)
		}
	}
	return out
}

// runtimeAction is what has to happen on a host for its runs to get the version
// the repo pins.
type runtimeAction string

const (
	// runtimeMatch: they get it already.
	runtimeMatch runtimeAction = "match"
	// runtimeInstall: dross has no copy there. The host may have one of its own,
	// at another version.
	runtimeInstall runtimeAction = "install"
	// runtimeReplace: dross's copy is not the pinned version, and neither is the
	// host's.
	runtimeReplace runtimeAction = "replace"
	// runtimeRetire: the host's own copy is the pinned version, and dross's is not,
	// or is unfinished. Taking that away is all there is to do.
	runtimeRetire runtimeAction = "retire"
	// runtimeRefused: the repo does not say which version, or the host was not
	// asked.
	runtimeRefused runtimeAction = "refused"
)

// runtimeVerdict is one runtime a repo needs, judged on one host.
type runtimeVerdict struct {
	Runtime toolchain.Runtime
	Action  runtimeAction
	// Pin is what the repo asks for. It is empty when refused.
	Pin toolchain.Pin
	// Unfinished reports that dross's last change of its copy was cut off or failed
	// half-way. Whatever version there is, it is then never a match.
	Unfinished bool
	// Refusal is why there is no pin to go by.
	Refusal error
	// OnHost reports whether the host has a copy of its own, at any version.
	OnHost bool
	// Found is the version a run gets as things are, and FoundIn whose copy that
	// is. Both are empty when there is none.
	Found, FoundIn string
	// Release is what to install. Only resolveRuntime sets it.
	Release toolchain.Release
	// Err is why no release could be found. Nothing else is installed instead.
	Err error
}

const (
	hostsCopy  = "the host's own"
	drossCopy  = "dross's copy"
	unreadable = "an unreadable version"
)

// Installs reports whether a release has to be downloaded.
func (v runtimeVerdict) Installs() bool {
	return v.Action == runtimeInstall || v.Action == runtimeReplace
}

// Mismatch reports whether a run gets a version now, and not the pinned one. An
// unfinished copy is no mismatch: a bootstrap has begun to put that right.
func (v runtimeVerdict) Mismatch() bool {
	return !v.Unfinished && v.Found != "" && (v.Installs() || v.Action == runtimeRetire)
}

// String says how things stand, for doctor and for bootstrap's report. It names
// both versions and every file behind the pin, and what to do is the caller's to
// add.
func (v runtimeVerdict) String() string {
	switch {
	case v.Action == runtimeRefused:
		return v.Refusal.Error()
	case v.Unfinished:
		// What a run gets until then is only said when it is not the pinned version.
		gets := ""
		if v.Found != "" && !v.Pin.Satisfies(v.Found) {
			gets = fmt.Sprintf(", a run gets %s (%s)", v.Found, v.FoundIn)
		}
		return fmt.Sprintf("%s: dross's last install of it did not finish%s, %s", v.Runtime, gets, v.pins())
	case v.Found == "":
		return fmt.Sprintf("%s: not on the host, %s", v.Runtime, v.pins())
	case v.Mismatch():
		return fmt.Sprintf("%s: found %s (%s), %s", v.Runtime, v.Found, v.FoundIn, v.pins())
	}
	return fmt.Sprintf("%s: %s (%s) is what %s pins%s", v.Runtime, v.Found, v.FoundIn, v.Pin.File, v.narrowed())
}

// pins is the pin with the files it comes from.
func (v runtimeVerdict) pins() string {
	return fmt.Sprintf("%s pins %s%s", v.Pin.File, v.Pin.Text, v.narrowed())
}

// narrowed names the files that cut down what the pin's own file allows, or is
// empty. Without them a version that file allows would read as a contradiction.
func (v runtimeVerdict) narrowed() string {
	if len(v.Pin.NarrowedBy) == 0 {
		return ""
	}
	return ", narrowed by " + strings.Join(v.Pin.NarrowedBy, " and ")
}

// judgeRuntime judges one runtime. It looks at nothing but its arguments: pin and
// pinErr are what toolchain.Read returned, on is what a probe found.
func judgeRuntime(rt toolchain.Runtime, pin toolchain.Pin, pinErr error, on remote.RuntimeStatus) runtimeVerdict {
	v := runtimeVerdict{Runtime: rt, OnHost: on.Host.Present, Unfinished: on.Unfinished}
	// As on PATH: dross's copy stands in front of the host's.
	switch {
	case on.Dross.Present:
		v.Found, v.FoundIn = foundVersion(pin, on.Dross), drossCopy
	case on.Host.Present:
		v.Found, v.FoundIn = foundVersion(pin, on.Host), hostsCopy
	}
	if pinErr != nil {
		v.Action, v.Refusal = runtimeRefused, pinErr
		return v
	}
	v.Pin = pin
	meets := func(c remote.RuntimeCopy) bool { return c.Present && slices.ContainsFunc(c.Versions, pin.Satisfies) }
	switch {
	case !on.Unfinished && (meets(on.Dross) || !on.Dross.Present && meets(on.Host)):
		v.Action = runtimeMatch
	case meets(on.Host):
		v.Action = runtimeRetire
	case on.Dross.Present:
		v.Action = runtimeReplace
	default:
		v.Action = runtimeInstall
	}
	return v
}

// foundVersion is how a copy's version is reported. dotnet may have several, and
// then the pinned one is the one that counts.
func foundVersion(pin toolchain.Pin, c remote.RuntimeCopy) string {
	if i := slices.IndexFunc(c.Versions, pin.Satisfies); i >= 0 {
		return c.Versions[i]
	}
	if len(c.Versions) == 0 {
		return unreadable
	}
	return strings.Join(c.Versions, ", ")
}

// judgeRuntimes judges every runtime behind tools against the pins of the repo at
// repoDir. nodeWorkdir is [mutation.stryker].workdir. It asks nobody but the
// repo's files: ready has to come from a probe of the runtimes too.
func judgeRuntimes(tools []string, repoDir, nodeWorkdir string, ready remote.Readiness) []runtimeVerdict {
	var out []runtimeVerdict
	for _, rt := range runtimesFor(tools) {
		i := slices.IndexFunc(ready.Runtimes, func(s remote.RuntimeStatus) bool { return s.Name == string(rt) })
		if i < 0 {
			out = append(out, runtimeVerdict{Runtime: rt, Action: runtimeRefused,
				Refusal: fmt.Errorf("%s: the host was not asked which version it has", rt)})
			continue
		}
		pin, err := toolchain.Read(rt, repoDir, nodeWorkdir)
		out = append(out, judgeRuntime(rt, pin, err, ready.Runtimes[i]))
	}
	return out
}

// resolveRuntime finds the release to install for a verdict that needs one, and
// asks nobody for any other. A lookup that fails sets Err, and there is then no
// release: another version would not be the one the repo pins.
func resolveRuntime(ctx context.Context, v runtimeVerdict, ready remote.Readiness) runtimeVerdict {
	if !v.Installs() {
		return v
	}
	r, err := runtimeReleases.Lookup(ctx, v.Pin, toolchain.Platform{OS: ready.OS, Arch: ready.Arch})
	if err == nil && (r.Runtime != v.Runtime || !v.Pin.Satisfies(r.Version)) {
		err = errors.New("the release that was found is not the pinned version")
	}
	if err != nil {
		v.Err = fmt.Errorf("no release to install: %w", err)
		return v
	}
	v.Release = r
	return v
}
