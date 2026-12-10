package mutation

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// scopeAnswer frames a helper answer the way strykerScopeScript writes it.
func scopeAnswer(t *testing.T, body map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"dross_scope": body})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// TestStrykerScopeParseIntegrity: an answer that does not match its request
// is an error — never a keep-all — and the last framed line is the answer.
func TestStrykerScopeParseIntegrity(t *testing.T) {
	const nfc, nfd = "src/café.ts", "src/café.ts"
	files := []string{"src/a.ts", nfc, "src/$HOME/b.ts"}
	ok := map[string]any{"files": files, "verdicts": []string{"mutate", "config", "default"}}

	bad := map[string]string{
		"NFD echo of an NFC name": scopeAnswer(t, map[string]any{"files": []string{"src/a.ts", nfd, "src/$HOME/b.ts"}, "verdicts": []string{"mutate", "mutate", "mutate"}}),
		"$ expanded in the echo":  scopeAnswer(t, map[string]any{"files": []string{"src/a.ts", nfc, "src//Users/x/b.ts"}, "verdicts": []string{"mutate", "mutate", "mutate"}}),
		"2 verdicts for 3 files":  scopeAnswer(t, map[string]any{"files": files, "verdicts": []string{"mutate", "mutate"}}),
		"verdict maybe":           scopeAnswer(t, map[string]any{"files": files, "verdicts": []string{"mutate", "maybe", "mutate"}}),
		"short echo":              scopeAnswer(t, map[string]any{"files": files[:2], "verdicts": []string{"mutate", "mutate"}}),
		"no verdicts key":         scopeAnswer(t, map[string]any{"files": files}),
		"no framed line":          "Stryker says hello\n{\"other\":1}\n",
		"empty stdout":            "",
		"truncated frame":         `{"dross_scope":{"files":["src/a.ts"`,
	}
	for name, stdout := range bad {
		t.Run(name, func(t *testing.T) {
			kept, excluded, err := parseStrykerScope([]byte(stdout), files)
			if err == nil || !errors.Is(err, ErrStrykerScope) {
				t.Fatalf("err = %v, want a stryker scope error (kept %q, excluded %v)", err, kept, excluded)
			}
			if kept != nil || excluded != nil {
				t.Errorf("an error still returned kept %q / excluded %v", kept, excluded)
			}
		})
	}

	t.Run("noise before the frame", func(t *testing.T) {
		stdout := "No config file specified.\n[stryker info] hi\n" + scopeAnswer(t, ok)
		kept, excluded, err := parseStrykerScope([]byte(stdout), files)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(kept, []string{"src/a.ts"}) || len(excluded) != 2 {
			t.Errorf("kept %q excluded %v", kept, excluded)
		}
	})

	t.Run("the last framed line wins", func(t *testing.T) {
		forged := scopeAnswer(t, map[string]any{"files": files, "verdicts": []string{"mutate", "mutate", "mutate"}})
		real := scopeAnswer(t, map[string]any{"files": files, "verdicts": []string{"config", "config", "mutate"}})
		kept, _, err := parseStrykerScope([]byte(forged+real), files)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(kept, []string{"src/$HOME/b.ts"}) {
			t.Errorf("kept %q — the earlier frame won", kept)
		}
	})
}

// TestStrykerScopeVerdictsMapToFixedLabels: each verdict becomes keep or a
// fixed ExclusionReason, in request order.
func TestStrykerScopeVerdictsMapToFixedLabels(t *testing.T) {
	files := []string{"src/a.ts", "src/gen/x.ts", "scripts/b.ts", "src/c.ts"}
	stdout := scopeAnswer(t, map[string]any{"files": files, "verdicts": []string{"mutate", "config", "default", "mutate"}})
	kept, excluded, err := parseStrykerScope([]byte(stdout), files)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"src/a.ts", "src/c.ts"}; !reflect.DeepEqual(kept, want) {
		t.Errorf("kept %q, want %q", kept, want)
	}
	want := []Exclusion{
		{File: "src/gen/x.ts", Reason: "excluded by stryker config"},
		{File: "scripts/b.ts", Reason: "outside stryker default globs"},
	}
	if !reflect.DeepEqual(excluded, want) {
		t.Errorf("excluded %v, want %v", excluded, want)
	}
	for _, e := range excluded {
		if !e.Reason.Valid() {
			t.Errorf("%s carries a free-text label %q", e.File, e.Reason)
		}
	}
}

// TestStrykerScopeErrorCodesAreDrossAuthored: every failure names "stryker
// scope" and a cause in dross's words; nothing the helper printed survives
// into the error.
func TestStrykerScopeErrorCodesAreDrossAuthored(t *testing.T) {
	const canary = "CANARY-7f3a"
	files := []string{"src/a.ts"}
	responses := map[string]string{}
	for _, code := range []string{"no-core", "no-config-reader", "no-file-matcher", "no-config", "no-config-package-key", "config-load", "bad-mutate", "no-default-mutate"} {
		responses[code] = canary + " noise\n" + scopeAnswer(t, map[string]any{"error": code, "detail": canary})
	}
	responses["unknown code"] = scopeAnswer(t, map[string]any{"error": canary})
	responses["malformed"] = `{"dross_scope":` + canary + "\n"
	responses["wrong echo"] = scopeAnswer(t, map[string]any{"files": []string{canary}, "verdicts": []string{"mutate"}})
	responses["bad verdict"] = scopeAnswer(t, map[string]any{"files": files, "verdicts": []string{canary}})

	causes := map[string]bool{}
	for name, stdout := range responses {
		_, _, err := parseStrykerScope([]byte(stdout), files)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "stryker scope: ") || !errors.Is(err, ErrStrykerScope) {
			t.Errorf("%s: %q does not name stryker scope", name, msg)
		}
		if strings.Contains(msg, canary) {
			t.Errorf("%s: helper text reached the error: %q", name, msg)
		}
		cause := strings.TrimPrefix(msg, "stryker scope: ")
		if cause == "" {
			t.Errorf("%s: no cause in %q", name, msg)
		}
		causes[cause] = true
	}
	// Each of the eight codes has its own cause, so a reader can act on it.
	for code, cause := range strykerScopeErrorCauses {
		if !causes[cause] {
			t.Errorf("code %s never produced its cause %q", code, cause)
		}
	}
	if len(strykerScopeErrorCauses) != 8 {
		t.Errorf("%d error codes are mapped, want the helper's eight", len(strykerScopeErrorCauses))
	}
}

// wantNoConfigMessage holds a no-config refusal to what the reader needs: what
// is missing, how to add it, and — only when package.json carries the key —
// that Stryker never reads that key.
func wantNoConfigMessage(t *testing.T, err error, packageKey bool) {
	t.Helper()
	if err == nil || !errors.Is(err, ErrStrykerScope) {
		t.Fatalf("err = %v, want a stryker scope error", err)
	}
	msg := err.Error()
	for _, want := range []string{"no Stryker config file was found", "`npx stryker init`", "stryker.config.json"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message does not say %q: %s", want, msg)
		}
	}
	if !packageKey {
		if strings.Contains(msg, "package.json") {
			t.Errorf("message blames a package.json key that is not there: %s", msg)
		}
		return
	}
	for _, want := range []string{"Stryker does not read the `stryker` key in package.json", "move it into a stryker.config.json"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message does not say %q: %s", want, msg)
		}
	}
}

// TestStrykerScopeNoConfigCausesSayWhatToDo: both no-config refusals say what
// was missing and how to add it, and they are not the same refusal.
func TestStrykerScopeNoConfigCausesSayWhatToDo(t *testing.T) {
	for code, packageKey := range map[string]bool{"no-config": false, "no-config-package-key": true} {
		t.Run(code, func(t *testing.T) {
			_, _, err := parseStrykerScope([]byte(scopeAnswer(t, map[string]any{"error": code})), []string{"src/a.ts"})
			wantNoConfigMessage(t, err, packageKey)
		})
	}
}
