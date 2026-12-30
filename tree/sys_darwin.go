package tree

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// machine returns the machine's processors, its memory and its system's
// version: 0 and nothing for what cannot be found.
func machine(func(path string) (string, bool)) (cores, memory uint64, version string) {
	// what the system says under a name, as the number it is
	number := func(name string) uint64 {
		said, err := unix.SysctlRaw(name)
		if err != nil {
			return 0
		}
		switch len(said) {
		case 4:
			return uint64(binary.NativeEndian.Uint32(said))
		case 8:
			return binary.NativeEndian.Uint64(said)
		}
		return 0
	}
	version, _ = unix.Sysctl("kern.osproductversion")
	return number("hw.logicalcpu"), number("hw.memsize"), version
}
