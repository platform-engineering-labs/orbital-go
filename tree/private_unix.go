//go:build unix

package tree

import (
	"os"
	"syscall"

	orbital "github.com/platform-engineering-labs/orbital-go"
)

// private checks that the key store and its directory are the user's alone,
// or the keys in it are not used: anybody who can read the file has the keys.
func private(dir, file string) error {
	for _, entry := range []struct {
		path string
		open os.FileMode
	}{{dir, 0o077}, {file, 0o177}} {
		info, err := os.Stat(entry.path)
		if err != nil {
			return ioAt(entry.path, err)
		}
		if mode := info.Mode().Perm(); mode&entry.open != 0 {
			return errorf(orbital.CodeInvalidKey,
				"invalid key: %s has mode %04o, which is too permissive: the key store must be accessible only by its owner", entry.path, mode)
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Geteuid() {
			return errorf(orbital.CodeInvalidKey, "invalid key: %s is owned by another user", entry.path)
		}
	}
	return nil
}
