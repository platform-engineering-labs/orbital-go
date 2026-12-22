//go:build unix

package repository

import (
	"os"
	"syscall"
)

// lockFile takes a lock on a file that every writer of its directory takes,
// and waits for it. Closing the file gives it up.
func lockFile(file *os.File) error {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			return err
		}
	}
}
