// Package evalsguard holds the tests for the dross prompt-eval tooling: the
// fixture repo the eval cases run in and the scripts that stage and run them.
// It is its own package so these script-driving tests stay off internal/cmd's
// timeout and mutation budget. It has no runtime code; this file exists so the
// repo's package-walking guards see a package with a non-test Go file.
package evalsguard
