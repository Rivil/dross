package mutation

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

// The minimatch oracle for escapeGlobMeta.
//
// The unit rows in stryker_test.go pin what the escape EMITS; only Stryker can
// say what that means. So every routeShapes row is handed to node, which loads
// Stryker's own FileMatcher — normalizeFileName(path.resolve(p)), minimatch as
// @stryker-mutator/core resolves it, allowHiddenFiles false — and Stryker's own
// MUTATION_RANGE_REGEX and IGNORE_PATTERN_CHARACTER from the project reader,
// and replays what `stryker run --mutate <glob>` does to it: split on ",",
// check for a leading negation, strip a range, match. No glob semantics are
// restated here from memory; a Stryker or minimatch bump that changes them
// changes this test's answer.
//
// Gated like the Stryker e2e run: skipped with a reason when node or the
// fixture's node_modules are absent, fatal under DROSS_REQUIRE_E2E.

// escapeOracleScript reads [{name, pattern, file, decoy}] on stdin and writes
// one result per row. It runs with the fixture root as its cwd, so both the
// pattern and the files resolve against the same directory, as they do when
// stryker runs in a workdir.
const escapeOracleScript = `
import path from 'node:path';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';

const core = path.resolve('node_modules/@stryker-mutator/core');
const load = (rel) => import(pathToFileURL(path.join(core, rel)).href);
// The package entry FIRST. config/ and fs/ import each other, and
// options-validator.js builds its default options at module top level from
// project-reader.js's MUTATION_RANGE_REGEX. Entered at project-reader.js, the
// cycle evaluates options-validator.js before that const exists and throws a
// TDZ ReferenceError (core 9.6.1). The entry walks the graph in the order the
// real CLI does; the two imports below then hit the module cache.
await load('dist/src/index.js');
const { FileMatcher } = await load('dist/src/config/file-matcher.js');
const { MUTATION_RANGE_REGEX, IGNORE_PATTERN_CHARACTER } = await load('dist/src/fs/project-reader.js');
const req = createRequire(path.join(core, 'package.json'));
const minimatchVersion = req('minimatch/package.json').version;

let input = '';
for await (const chunk of process.stdin) input += chunk;

const results = JSON.parse(input).map((row) => {
  // stryker-cli's createSplitter(','): val.split(sep).filter(Boolean).
  const parts = row.pattern.split(',').filter(Boolean);
  const out = { name: row.name, pattern: row.pattern, parts: parts.length };
  if (parts.length !== 1) return out;
  const p = parts[0];
  out.negated = p.startsWith(IGNORE_PATTERN_CHARACTER);
  const m = MUTATION_RANGE_REGEX.exec(p);
  out.glob = m ? m[1] : p;
  out.range = m ? m[2] : '';
  const matcher = new FileMatcher(out.glob, /* allowHiddenFiles */ false);
  out.matchesFile = matcher.matches(row.file);
  out.matchesDecoy = row.decoy ? matcher.matches(row.decoy) : false;
  return out;
});
process.stdout.write(JSON.stringify({ minimatch: minimatchVersion, results }));
`

type escapeOracleRow struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	File    string `json:"file"`
	Decoy   string `json:"decoy"`
	Ranged  bool   `json:"-"`
}

type escapeOracleResult struct {
	Name         string `json:"name"`
	Pattern      string `json:"pattern"`
	Parts        int    `json:"parts"`
	Negated      bool   `json:"negated"`
	Glob         string `json:"glob"`
	Range        string `json:"range"`
	MatchesFile  bool   `json:"matchesFile"`
	MatchesDecoy bool   `json:"matchesDecoy"`
}

// TestStrykerEscapedGlobsMatchUnderStrykersMinimatch: for every shape, the
// escaped glob — bare and with a range suffix, as runArgs emits both — is one
// --mutate entry, is not a negation, matches the literal file, and does not
// match the decoy a misread metacharacter would select.
func TestStrykerEscapedGlobsMatchUnderStrykersMinimatch(t *testing.T) {
	root := requireE2E(t)
	if _, err := exec.LookPath("node"); err != nil {
		reason := "node is not on PATH — the escape oracle runs Stryker's own matcher under node"
		if os.Getenv("DROSS_REQUIRE_E2E") != "" {
			t.Fatalf("DROSS_REQUIRE_E2E is set but the end-to-end run cannot proceed: %s", reason)
		}
		t.Skip(reason)
	}

	// Each row twice: the bare glob, and the glob as a ranged entry. The
	// ranged form is where a range glued on before the escape would show up
	// as a glob that no longer matches, and where a glob that itself looked
	// like a range would be cut short.
	var rows []escapeOracleRow
	for _, rs := range routeShapes {
		got := escapeGlobMeta(rs.path)
		rows = append(rows,
			escapeOracleRow{rs.name, got, rs.path, rs.decoy, false},
			escapeOracleRow{rs.name + " (ranged)", got + ":1-2", rs.path, rs.decoy, true},
		)
	}
	in, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("node", "--input-type=module", "-e", escapeOracleScript)
	cmd.Dir = root
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("the oracle could not load Stryker's matcher: %v\n%s", err, stderr.String())
	}
	var out struct {
		Minimatch string               `json:"minimatch"`
		Results   []escapeOracleResult `json:"results"`
	}
	if err := json.Unmarshal(stdout, &out); err != nil {
		t.Fatalf("oracle output is unparseable: %v\n%s", err, stdout)
	}
	// A short answer would pass every row it left out.
	if len(out.Results) != len(rows) {
		t.Fatalf("oracle answered %d rows, asked %d", len(out.Results), len(rows))
	}

	for i, r := range out.Results {
		row := rows[i]
		if r.Name != row.Name {
			t.Fatalf("oracle answered row %q in the slot for %q", r.Name, row.Name)
		}
		switch {
		case r.Parts != 1:
			t.Errorf("row %s: stryker splits %q into %d --mutate entries", r.Name, r.Pattern, r.Parts)
		case r.Negated:
			t.Errorf("row %s: stryker reads %q as a negation — the file is excluded, not mutated", r.Name, r.Pattern)
		case !r.MatchesFile:
			t.Errorf("row %s: glob %q does not match %q under stryker's minimatch %s — stryker would drop the file", r.Name, r.Glob, row.File, out.Minimatch)
		case r.MatchesDecoy:
			t.Errorf("row %s: glob %q also matches the decoy %q under stryker's minimatch %s — a file outside the diff would be mutated", r.Name, r.Glob, row.Decoy, out.Minimatch)
		}
		// The ranged entry must lose exactly its suffix and nothing else.
		if row.Ranged && (r.Range != "1-2" || r.Glob+":1-2" != row.Pattern) {
			t.Errorf("row %s: stryker read %q as glob %q range %q, want the glob intact and range 1-2", r.Name, r.Pattern, r.Glob, r.Range)
		}
		if !row.Ranged && r.Range != "" {
			t.Errorf("row %s: stryker read the bare glob %q as ranged (%q)", r.Name, r.Pattern, r.Range)
		}
	}
}
