//go:build !unix

package repository

import (
	"errors"
	"os"
)

func lockFile(*os.File) error {
	return errors.New("writing to a repository in a directory is not supported on this platform")
}
