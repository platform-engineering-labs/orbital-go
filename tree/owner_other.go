//go:build !unix

package tree

import (
	"errors"
	"os"
)

func ownerOf(path string) (uint32, error) {
	return 0, ioAt(path, errors.New("who owns a tree is not known on this system"))
}

func lockFile(*os.File) error {
	return errors.New("a tree is not changed on this system")
}

// BecomeOwner is not done on this system.
func BecomeOwner(root string) (bool, error) { return false, nil }
