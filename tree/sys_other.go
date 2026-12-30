//go:build !linux && !darwin

package tree

// machine returns the machine's processors, its memory and its system's
// version, none of which is found here.
func machine(func(path string) (string, bool)) (cores, memory uint64, version string) {
	return 0, 0, ""
}
