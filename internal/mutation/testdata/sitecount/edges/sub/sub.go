// Package sub is a subpackage of edges: a run over ./edges is not a run over
// it, so its site must not count toward edges.
package sub

// Half carries one arithmetic site.
func Half(x int) int {
	return x / 2
}
