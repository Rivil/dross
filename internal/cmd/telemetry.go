package cmd

import (
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/defaults"
	"github.com/Rivil/dross/internal/telemetry"
)

// RecordCLIEvent writes a "cli" telemetry event for one dross
// invocation. Called from main() after root.Execute. Errors are
// swallowed: telemetry must never break the user's workflow.
//
// Honors:
//   - DROSS_NO_TELEMETRY env var (handled inside telemetry.Append)
//   - defaults.toml [telemetry] enabled = false
//
// Recording is best-effort. If defaults can't be read, we still try to
// record (env var is the authoritative kill-switch).
func RecordCLIEvent(c *cobra.Command, dur time.Duration, runErr error) {
	cmdPath := ""
	if c != nil {
		cmdPath = c.CommandPath()
	}
	// The gate hook verbs, and the retired nudge verb a not-yet-pruned
	// settings.json still runs, fire on every tool call, and a refusal's text
	// can name a secret path — neither belongs in a usage log.
	// Checked before the enabled lookup, which reads a file: these run around
	// every tool call. The watcher is run by launchd every two minutes, which is
	// nobody using dross.
	if cmdPath == GateCheckHook || cmdPath == GateRecordHook || cmdPath == NudgeHook || cmdPath == NotifyWatch {
		return
	}
	if !telemetryEnabled() {
		return
	}
	repoHash := ""
	// LocateRoot, not FindRoot: an incomplete `.dross/` is still this repo, and
	// dropping its hash would blind telemetry to exactly the failures this
	// phase is about.
	if root, _, err := LocateRoot(); err == nil {
		// LocateRoot returns the .dross dir; hash its parent (repo root).
		repoHash = telemetry.HashRepo(filepath.Dir(root))
	}

	exit := 0
	errClass := ""
	errDetail := ""
	if runErr != nil {
		exit = 1
		errClass = telemetry.ClassifyError(runErr)
		// Most known buckets describe themselves, so attaching their text
		// would leak for no gain. The CarriesDetail allowlist is the
		// exception: "other" (the opaque tail) plus unknown_subcommand /
		// unknown_field, where the message is the rejected CLI identifier.
		if telemetry.CarriesDetail(errClass) {
			errDetail = telemetry.Detail(runErr)
		}
	}

	_ = telemetry.Append(telemetryPath(), telemetry.Event{
		Kind:        "cli",
		Command:     cmdPath,
		DurationMS:  dur.Milliseconds(),
		ExitCode:    exit,
		ErrorClass:  errClass,
		ErrorDetail: errDetail,
		RepoHash:    repoHash,
	})
}

// ResolveCmdForTelemetry returns the cobra command to record on the
// "cli" event. Used as a fallback for main(): when PersistentPreRun
// never fires (unknown subcommand, --help, --version, flag parse
// error before resolution), this still walks args via cobra.Find to
// produce the deepest match. Returns root when args can't be resolved
// at all so the event always carries a cmd path.
func ResolveCmdForTelemetry(root *cobra.Command, args []string) *cobra.Command {
	if root == nil {
		return nil
	}
	if len(args) == 0 {
		return root
	}
	found, _, err := root.Find(args)
	if err != nil || found == nil {
		return root
	}
	return found
}

// RecordOutcomeEvent writes a "outcome" event from an in-flight command
// (verify, ship, phase create, etc). Use Counts/Numbers/Tags to capture
// shape without leaking content. Same swallow-on-error guarantee.
func RecordOutcomeEvent(name string, counts map[string]int, numbers map[string]float64, tags map[string]string) {
	if !telemetryEnabled() {
		return
	}
	repoHash := ""
	if root, _, err := LocateRoot(); err == nil {
		repoHash = telemetry.HashRepo(filepath.Dir(root))
	}
	_ = telemetry.Append(telemetryPath(), telemetry.Event{
		Kind:     "outcome",
		Command:  name,
		Counts:   counts,
		Numbers:  numbers,
		Tags:     tags,
		RepoHash: repoHash,
	})
}

// telemetryPath returns ~/.claude/dross/telemetry.jsonl. Returns the
// empty string if the home dir can't be resolved — Append handles
// empty paths defensively.
func telemetryPath() string {
	dir, err := GlobalDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, telemetry.File)
}

// telemetryEnabled reads ~/.claude/dross/defaults.toml's [telemetry]
// block. Defaults to true (per the default-ON policy). Read errors are
// treated as "enabled" so a corrupt config doesn't silently kill
// telemetry.
func telemetryEnabled() bool {
	dir, err := GlobalDir()
	if err != nil {
		return true
	}
	d, err := defaults.LoadFile(filepath.Join(dir, defaults.File))
	if err != nil {
		return true
	}
	return d.Telemetry.TelemetryEnabled()
}
