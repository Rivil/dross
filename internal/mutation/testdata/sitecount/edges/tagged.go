//go:build sitecountfixture

package edges

// Tagged is excluded from the default build by its constraint.
func Tagged(x int) bool {
	return x > 1
}
