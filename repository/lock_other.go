//go:build !unix

package repository

import (
	"errors"
	"os"
)

func lockFile(*os.File) error {
	return errors.New("a repository in a directory is not written on this system")
}
