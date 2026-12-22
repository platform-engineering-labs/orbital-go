//go:build unix

package archive

import (
	"errors"
	"os"
)

// syncDir has the directory dir written, so that a name that was just given
// in it is kept.
func syncDir(dir string) error {
	opened, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(opened.Sync(), opened.Close())
}
