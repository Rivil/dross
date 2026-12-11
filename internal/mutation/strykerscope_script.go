package mutation

// strykerScopeScript is the node helper that asks the INSTALLED Stryker which
// changed files it would mutate (locked glob_source): it loads the project's
// Stryker config with Stryker's own ConfigReader and matches every file with
// Stryker's own FileMatcher (minimatch, hidden files off), applying the
// `mutate` patterns in order exactly as ProjectReader.resolveFileDescriptions
// does — a positive pattern selects, a leading `!` unselects, a range suffix
// is stripped before matching. With a config that has no `mutate` key, it
// applies Stryker's own default `mutate` globs, read from the installed
// package rather than restated here (locked no_mutate_default).
//
// With no config file at all it refuses. Stryker would run anyway, on its
// command runner — `npm test` once per mutant — which is a choice only a
// config can make. What counts as a config is the installed Stryker's own list
// of names, looked for where Stryker looks: its cwd and nowhere else. A
// `stryker` key in package.json is not one, because Stryker never reads it.
//
// It lives in a Go string, never a .js file: a .js file in this repo would
// make language detection see a JavaScript project (TestDetectLanguages-
// DrossRootIsGoOnly).
//
// Contract with the caller:
//
//   - Input: the caller prepends one prelude line, `const __dross = {"files":
//     [...]};`, and runs the whole as `node -` with the script on stdin and
//     the leg's workdir as cwd. Files are relative to that workdir.
//   - Output: stdout carries exactly ONE framed line, either
//     {"dross_scope":{"files":[<echo>],"verdicts":["mutate"|"config"|"default",...]}}
//     with exit 0, or {"dross_scope":{"error":"<code>"}} with exit 2. Codes:
//     no-core, no-config-reader, no-file-matcher, no-config,
//     no-config-package-key, config-load, bad-mutate, no-default-mutate.
//     Everything else — Stryker's own logging, a config that prints — goes to
//     stderr: console.* and process.stdout.write are rebound before anything
//     is imported.
//   - Verdicts: "mutate" — Stryker would mutate the file; "config" — the
//     config's `mutate` patterns leave it out; "default" — Stryker's default
//     globs leave it out.
//
// CommonJS with dynamic import(), not ESM: `node -` reads stdin as CommonJS,
// and import() is the one way to load Stryker's ESM modules from there
// whatever node's module detection decides.
const strykerScopeScript = `
;(function () {
  'use strict';
  const realWrite = process.stdout.write.bind(process.stdout);
  const toStderr = (...args) => { process.stderr.write(args.map(String).join(' ') + '\n'); };
  for (const k of ['log', 'info', 'warn', 'error', 'debug', 'trace', 'dir', 'table']) console[k] = toStderr;
  process.stdout.write = (chunk, ...rest) => process.stderr.write(chunk, ...rest);

  // Exit only once the frame is flushed: stdout to a pipe is asynchronous on
  // macOS, and process.exit straight after the write can truncate it.
  const frameAndExit = (body, code) => realWrite(JSON.stringify({ dross_scope: body }) + '\n', () => process.exit(code));
  class ScopeError extends Error {
    constructor(code, cause) { super(code); this.code = code; this.scopeCause = cause; }
  }
  const fail = (code, cause) => { throw new ScopeError(code, cause); };

  const fs = require('node:fs');
  const path = require('node:path');
  const { createRequire } = require('node:module');
  const { pathToFileURL } = require('node:url');

  // A logger shaped like Stryker's: every level goes to stderr, nothing is
  // "enabled", so ConfigReader never builds its debug dump.
  const logger = new Proxy({}, {
    get: (_t, name) => (typeof name === 'string' && /^is.*Enabled$/.test(name))
      ? () => false
      : (...args) => toStderr('[stryker ' + String(name) + ']', ...args),
  });

  // The names Stryker accepts for its config file (core 9.6.1), for an
  // installed core that does not export its own list.
  const knownConfigNames = ['', '.'].flatMap((prefix) => ['.conf', '.config'].flatMap((suffix) =>
    ['json', 'js', 'mjs', 'cjs'].map((ext) => prefix + 'stryker' + suffix + '.' + ext)));

  // Only ENOENT is absence, as in Stryker's own lookup: a config that is there
  // but out of reach is left for ConfigReader to fail on.
  const isAbsent = (name) => {
    try { fs.accessSync(name); return false; } catch (err) { return err.code === 'ENOENT'; }
  };

  // Advisory only: it picks which refusal the user reads, so a package.json
  // that is missing or cannot be read simply has no key.
  const packageHasStrykerKey = () => {
    try {
      return Object.prototype.hasOwnProperty.call(JSON.parse(fs.readFileSync('package.json', 'utf8')), 'stryker');
    } catch { return false; }
  };

  async function main() {
    const files = __dross.files;

    let core;
    try {
      const req = createRequire(path.resolve('__dross_scope__.js'));
      core = path.dirname(req.resolve('@stryker-mutator/core/package.json'));
    } catch (err) {
      fail('no-core', err);
    }
    const load = (rel) => import(pathToFileURL(path.join(core, rel)).href);

    // The package entry FIRST: config/ and fs/ import each other, and entering
    // that cycle at a leaf throws a TDZ ReferenceError (core 9.6.1). The entry
    // walks it in the CLI's order; the loads below then hit the module cache.
    try { await load('dist/src/index.js'); } catch (err) { fail('no-core', err); }

    let ConfigReader;
    try { ({ ConfigReader } = await load('dist/src/config/config-reader.js')); } catch (err) { fail('no-config-reader', err); }
    if (typeof ConfigReader !== 'function') fail('no-config-reader');

    let FileMatcher;
    try { ({ FileMatcher } = await load('dist/src/config/file-matcher.js')); } catch (err) { fail('no-file-matcher', err); }
    if (typeof FileMatcher !== 'function') fail('no-file-matcher');

    let rangeRegex, ignoreChar;
    try {
      ({ MUTATION_RANGE_REGEX: rangeRegex, IGNORE_PATTERN_CHARACTER: ignoreChar } = await load('dist/src/fs/project-reader.js'));
    } catch (err) { fail('no-file-matcher', err); }
    if (!(rangeRegex instanceof RegExp) || typeof ignoreChar !== 'string') fail('no-file-matcher');

    let configNames;
    try { ({ SUPPORTED_CONFIG_FILE_NAMES: configNames } = await load('dist/src/config/config-file-formats.js')); } catch { /* the known names stand in */ }
    if (!Array.isArray(configNames) || configNames.length === 0 || !configNames.every((n) => typeof n === 'string')) configNames = knownConfigNames;
    if (configNames.every(isAbsent)) fail(packageHasStrykerKey() ? 'no-config-package-key' : 'no-config');

    // The config file exactly as stryker run would find and load it. The
    // validator is not consulted: it would fill and police every OTHER option,
    // and only mutate matters here.
    let options;
    try {
      options = await new ConfigReader(logger, { validate() {} }).loadOptionsFromConfigFile({});
    } catch (err) { fail('config-load', err); }
    if (options === null || typeof options !== 'object') fail('config-load');

    let patterns, outside;
    if (Object.prototype.hasOwnProperty.call(options, 'mutate') && options.mutate !== undefined) {
      if (!Array.isArray(options.mutate) || !options.mutate.every((p) => typeof p === 'string')) fail('bad-mutate');
      patterns = options.mutate;
      outside = 'config';
    } else {
      let defaults;
      try { ({ defaultOptions: defaults } = await load('dist/src/config/options-validator.js')); } catch (err) { fail('no-default-mutate', err); }
      const mutate = defaults && defaults.mutate;
      if (!Array.isArray(mutate) || mutate.length === 0 || !mutate.every((p) => typeof p === 'string')) fail('no-default-mutate');
      patterns = mutate;
      outside = 'default';
    }

    // ProjectReader.resolveFileDescriptions, minus the ranges: every file
    // starts unselected and each pattern, in order, selects or unselects.
    const selected = files.map(() => false);
    for (const raw of patterns) {
      const negated = raw.startsWith(ignoreChar);
      // The range comes off negations too: ProjectReader hands
      // pattern.substring(1) to filterMutatePattern, which strips it there.
      let glob = negated ? raw.substring(1) : raw;
      const m = rangeRegex.exec(glob);
      if (m) glob = m[1];
      try {
        const matcher = new FileMatcher(glob, /* allowHiddenFiles */ false);
        files.forEach((f, i) => { if (matcher.matches(f)) selected[i] = !negated; });
      } catch (err) {
        // minimatch refuses some patterns outright (e.g. over its length cap).
        fail('bad-mutate', err);
      }
    }

    return { files, verdicts: selected.map((s) => (s ? 'mutate' : outside)) };
  }

  main().then(
    (body) => frameAndExit(body, 0),
    (err) => {
      let code = 'config-load';
      if (err instanceof ScopeError) {
        code = err.code;
        if (err.scopeCause !== undefined) toStderr('stryker scope:', code + ':', (err.scopeCause && err.scopeCause.stack) || String(err.scopeCause));
      } else {
        // Anything else surfaced while the config was in play (a config's own
        // side effects included); named as the load failure it most likely is.
        toStderr('stryker scope: unexpected failure:', (err && err.stack) || String(err));
      }
      frameAndExit({ error: code }, 2);
    },
  );
})();
`
