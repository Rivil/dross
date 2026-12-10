package ship

import (
	"bytes"
)

// ghError is a failed gh invocation run through ghOutput. Its message is
// ghFailed's — the subcommand and gh's exit status, never gh's own words — and
// it keeps both streams apart so a caller can classify the refusal (t-6 reads
// "not mergeable" from either) without parsing a merged blob. The streams are
// never part of Error(): gh's output can carry an API response body, and an
// error can reach telemetry or a persisted record.
type ghError struct {
	err    error
	Stdout []byte
	Stderr []byte
}

func (e *ghError) Error() string { return e.err.Error() }

func (e *ghError) Unwrap() error { return e.err }

// ghOutput runs gh with args through screenedGH and returns its stdout alone.
//
// Every gh call whose output dross parses as JSON goes through here, because
// gh writes notices beside its answer: gh 2.105 prints "Event subscriptions
// are in preview…" on stderr after a perfectly good JSON document, and a
// reader that merged the streams with CombinedOutput failed the parse on a
// call that succeeded. stdout is the answer; stderr is gh talking.
//
// On failure gh's own words go to ghStderr through ghFailed — stderr first,
// then stdout, since gh puts its refusal on stderr — and the returned *ghError
// holds both streams untouched.
func ghOutput(what string, args ...string) ([]byte, error) {
	cmd, err := screenedGH(args...)
	if err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		said := append([]byte(nil), bytes.TrimRight(stderr.Bytes(), "\n")...)
		if len(said) > 0 && stdout.Len() > 0 {
			said = append(said, '\n')
		}
		said = append(said, stdout.Bytes()...)
		return nil, &ghError{err: ghFailed(what, err, said), Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	}
	return stdout.Bytes(), nil
}
