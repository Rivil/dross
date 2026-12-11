package mutation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Parsing the Stryker scope helper's answer (strykerScopeScript).
//
// It lives apart from stryker.go on purpose: this is a pure function over the
// helper's stdout bytes and spawns nothing, so the exec-taint companion that
// watches stryker.go's spawns has nothing to say about it.
//
// The helper's stdout is untrusted in one specific way: it runs the project's
// Stryker config, which is arbitrary JavaScript. So the answer is held to the
// request it claims to answer, and nothing the helper printed ever reaches an
// error message or a skipped reason — every string out of here is dross's own.

// strykerScopeFramePrefix opens the one line the helper's answer is framed in.
var strykerScopeFramePrefix = []byte(`{"dross_scope":`)

// strykerScopeVerdicts maps each verdict the helper may give to what dross
// does with the file: keep it for --mutate, or exclude it with a fixed label.
var strykerScopeVerdicts = map[string]struct {
	keep   bool
	reason ExclusionReason
}{
	"mutate":  {keep: true},
	"config":  {reason: ExcludedByStrykerConfig},
	"default": {reason: ExcludedOutsideStrykerDefaults},
}

// strykerDefaultConfigName is the name Stryker gives a JSON config file by
// default. It is written here, not taken from the helper, because it is what
// the no-config refusals tell the user to create.
const strykerDefaultConfigName = "stryker.config.json"

// strykerScopeErrorCauses names, in dross's words, each failure the helper can
// report. The helper's code selects a cause; its text is never used.
var strykerScopeErrorCauses = map[string]string{
	"no-core":          "@stryker-mutator/core is not installed where stryker runs",
	"no-config-reader": "the installed stryker has no config reader dross can load",
	"no-file-matcher":  "the installed stryker has no file matcher dross can load",
	"no-config": "no Stryker config file was found in the directory stryker runs in — run `npx stryker init` there, or add a " +
		strykerDefaultConfigName,
	"no-config-package-key": "no Stryker config file was found in the directory stryker runs in, and Stryker does not read the `stryker` key in package.json — move it into a " +
		strykerDefaultConfigName + " there, or run `npx stryker init`",
	"config-load":       "the project's stryker config could not be loaded",
	"bad-mutate":        "the stryker config's mutate option is not a list of glob strings",
	"no-default-mutate": "the installed stryker reports no default mutate globs",
}

// ErrStrykerScope marks every failure to learn the leg's scope. A leg that
// cannot learn its scope fails: mutating everything instead would mutate what
// the config excludes, which is the bug the scope exists to prevent.
var ErrStrykerScope = errors.New("stryker scope")

func strykerScopeError(cause string) error {
	return fmt.Errorf("%w: %s", ErrStrykerScope, cause)
}

// parseStrykerScope reads the helper's stdout for a request over files and
// splits them into the ones to mutate and the ones to exclude, both in request
// order.
//
// Only the LAST framed line counts: a config can print a frame-shaped line of
// its own before the helper answers (the helper rebinds stdout, but this does
// not lean on that alone), and the helper's answer is always written last.
// The answer must echo the request byte for byte and carry one verdict per
// file. Anything else is an error, never a keep-all.
func parseStrykerScope(stdout []byte, files []string) (kept []string, excluded []Exclusion, err error) {
	var frame []byte
	for _, line := range bytes.Split(stdout, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if bytes.HasPrefix(line, strykerScopeFramePrefix) {
			frame = line
		}
	}
	if frame == nil {
		return nil, nil, strykerScopeError("the helper gave no answer")
	}

	var answer struct {
		Scope *struct {
			Files    *[]string `json:"files"`
			Verdicts *[]string `json:"verdicts"`
			Error    *string   `json:"error"`
		} `json:"dross_scope"`
	}
	if err := json.Unmarshal(frame, &answer); err != nil || answer.Scope == nil {
		return nil, nil, strykerScopeError("the helper's answer is malformed")
	}
	scope := answer.Scope

	if scope.Error != nil {
		//dross:taint-cleared the helper's error code only selects one of dross's fixed, dross-authored causes in strykerScopeErrorCauses; the code itself is never kept, and an unknown one falls to fixed prose below
		if cause, ok := strykerScopeErrorCauses[*scope.Error]; ok {
			return nil, nil, strykerScopeError(cause)
		}
		return nil, nil, strykerScopeError("the helper reported a failure dross does not recognise")
	}
	if scope.Files == nil || scope.Verdicts == nil {
		return nil, nil, strykerScopeError("the helper's answer is malformed")
	}

	echo, verdicts := *scope.Files, *scope.Verdicts
	if len(echo) != len(files) {
		return nil, nil, strykerScopeError(fmt.Sprintf("the helper answered for %d files, %d were asked", len(echo), len(files)))
	}
	for i := range files {
		// Byte for byte: an echo that normalised a name (NFC vs NFD) or had a
		// shell expand it answered about a different file.
		if echo[i] != files[i] {
			return nil, nil, strykerScopeError(fmt.Sprintf("the helper's answer does not echo file %d of the request as asked", i+1))
		}
	}
	if len(verdicts) != len(files) {
		return nil, nil, strykerScopeError(fmt.Sprintf("the helper gave %d verdicts for %d files", len(verdicts), len(files)))
	}

	for i, f := range files {
		//dross:taint-cleared the helper's verdict only selects one of dross's fixed, dross-authored entries in strykerScopeVerdicts (keep, or a fixed ExclusionReason label); the verdict text itself is never kept
		v, ok := strykerScopeVerdicts[verdicts[i]]
		switch {
		case !ok:
			return nil, nil, strykerScopeError(fmt.Sprintf("the helper gave an unknown verdict for file %d of the request", i+1))
		case v.keep:
			kept = append(kept, f)
		default:
			excluded = append(excluded, Exclusion{File: f, Reason: v.reason})
		}
	}
	return kept, excluded, nil
}
