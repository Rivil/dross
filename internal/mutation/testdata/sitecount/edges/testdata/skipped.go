// Package skipped sits in a testdata dir, which the go tool never builds.
package skipped

// Twice carries one arithmetic site.
func Twice(x int) int {
	return x * 2
}
