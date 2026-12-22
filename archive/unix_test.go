//go:build unix

package archive_test

import "syscall"

// mkfifo makes something that is not a file, a directory or a symlink.
func mkfifo(path string) error { return syscall.Mkfifo(path, 0o644) }
