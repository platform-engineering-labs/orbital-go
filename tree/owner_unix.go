//go:build unix

package tree

import (
	"fmt"
	"os"
	"syscall"
)

// ownerOf returns the user who owns what is at path, by number.
func ownerOf(path string) (uint32, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, ioAt(path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, ioAt(path, os.ErrInvalid)
	}
	return stat.Uid, nil
}

// lockFile takes a lock on a file, and waits for it. Closing the file gives
// it up.
func lockFile(file *os.File) error {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			return err
		}
	}
}

// BecomeOwner makes the process the owner of the tree at root, for good, if
// it is run as root and the tree is another user's: the user and the group
// that own the tree's root. It reports whether it did.
//
// A tree is changed by its owner. Run as root on a user's tree, a program
// does that by being the owner from here on, so that everything it writes is
// the owner's as if the owner had run it: there is no file that is left as
// root's, and what is fetched is not fetched as root.
//
// This changes who the whole process is, and cannot be undone. It is for a
// program to call, before it opens the tree, and is not done for it.
func BecomeOwner(root string) (bool, error) {
	info, err := os.Stat(root)
	if err != nil {
		return false, ioAt(root, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false, ioAt(root, os.ErrInvalid)
	}
	if os.Geteuid() != 0 || stat.Uid == 0 {
		return false, nil
	}
	failed := func(what string, err error) (bool, error) {
		return false, ioAt(root, fmt.Errorf("failed to %s while switching to the tree's owner: %w", what, err))
	}
	// The groups first and the user last: once the user is not root, the
	// rest could not be done.
	if err := syscall.Setgroups([]int{int(stat.Gid)}); err != nil {
		return failed("drop root's supplementary groups", err)
	}
	if err := syscall.Setgid(int(stat.Gid)); err != nil {
		return failed("set the group to the tree's group", err)
	}
	if err := syscall.Setuid(int(stat.Uid)); err != nil {
		return failed("set the user to the tree's owner", err)
	}
	// it is not root any more, and cannot be again
	if os.Geteuid() != int(stat.Uid) || syscall.Setuid(0) == nil {
		return failed("drop root privileges permanently", os.ErrPermission)
	}
	return true, nil
}
