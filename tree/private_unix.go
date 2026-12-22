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
				"invalid key: %s can be read or written by others: its mode is %04o", entry.path, mode)
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Geteuid() {
			return errorf(orbital.CodeInvalidKey, "invalid key: %s is another user's", entry.path)
		}
	}
	return nil
}
