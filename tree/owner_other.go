//go:build !unix

package tree

import (
	"errors"
	"os"
)

func ownerOf(path string) (uint32, error) {
	return 0, ioAt(path, errors.New("tree ownership cannot be determined on this system"))
}

func lockFile(*os.File) error {
	return errors.New("changing a tree is not supported on this system")
}

// BecomeOwner is not done on this system.
func BecomeOwner(root string) (bool, error) { return false, nil }
