//go:build unix

package archive

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Extract writes the package's directories, files and symlinks beneath dest,
// which must not exist yet or be an empty directory. Nothing is written for a
// template: that is written when a tree is configured, and not from an
// archive.
//
// This is for looking at a package, not for installing one. Files and
// directories get the permission bits the manifest gives, without the
// set-user-id, set-group-id and sticky bits, and everything is owned by
// whoever runs this. Every file is checked against its digest as it is
// written. No signature is verified: that is [orbital.Manifest.Verify].
//
// Nothing is written outside dest. A path in a manifest is relative and has
// no "..", nothing in a manifest lies beneath one of its own symlinks, and
// dest starts empty.
//
// On an error, what was written so far is left in dest.
func (a *Archive) Extract(dest string) error {
	switch found, err := os.Lstat(dest); {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return ioError(err)
		}
	case err != nil:
		return ioError(err)
	case !found.IsDir():
		return invalidSource("the destination %s is not a directory", dest)
	default:
		listed, err := os.ReadDir(dest)
		if err != nil {
			return ioError(err)
		}
		if len(listed) != 0 {
			return invalidSource("the destination %s is not empty", dest)
		}
	}

	// A directory's mode is set last, innermost first: one that cannot be
	// written to would keep its own contents out.
	type made struct {
		place string
		mode  orbital.Mode
	}
	var directories []made
	decoder, err := newDecoder()
	if err != nil {
		return err
	}
	defer decoder.Close()
	for _, action := range a.manifest.Contents() {
		// written when a tree is configured, and not from an archive
		if _, isTemplate := action.(*orbital.Template); isTemplate {
			continue
		}
		path, _ := orbital.PathOf(action)
		place := filepath.Join(dest, filepath.FromSlash(path.String()))
		if err := os.MkdirAll(filepath.Dir(place), 0o755); err != nil {
			return ioError(err)
		}
		switch action := action.(type) {
		case *orbital.Dir:
			if err := os.MkdirAll(place, 0o755); err != nil {
				return ioError(err)
			}
			directories = append(directories, made{place, action.Mode})
		case *orbital.File:
			if err := a.extractFile(decoder, action, place); err != nil {
				return err
			}
		case *orbital.SymLink:
			if err := os.Symlink(action.Target.String(), place); err != nil {
				return ioError(err)
			}
		}
	}
	for i := len(directories) - 1; i >= 0; i-- {
		if err := os.Chmod(directories[i].place, fs.FileMode(directories[i].mode)&0o777); err != nil {
			return ioError(err)
		}
	}
	return nil
}

func (a *Archive) extractFile(decoder *zstd.Decoder, file *orbital.File, place string) error {
	// a new file: nothing that is already there is written through
	out, err := os.OpenFile(place, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ioError(err)
	}
	if err := a.readFile(decoder, file, out); err != nil {
		_ = out.Close()
		return err
	}
	return ioError(errors.Join(out.Chmod(fs.FileMode(file.Mode)&0o777), out.Close()))
}
