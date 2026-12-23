//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Packages that are given as files: an archive at a path, or at a URL.
//
// A file that is given takes part in a change as a package of a repository
// does. Its header joins what there is to install, ahead of every
// repository, the change asks for that very build, and what it needs is
// found as for any package. It is verified against its publisher's trust
// like any other, when the change is applied.

// Brought is a package that was given as a file.
type Brought struct {
	ID     orbital.ID
	Header *orbital.Header
	// Path is where its archive is.
	Path string
}

// IsFile reports whether what was asked for is a file and not a name: it has
// :// in it, or ends in .opkg.
func IsFile(given string) bool {
	return strings.Contains(given, "://") || strings.HasSuffix(given, ".opkg")
}

// Bring brings the package that given is: the archive at a path, at a
// file:// URL, or at another URL, which is fetched into dir with remote. Its
// header is read. Nothing is verified: that is done when a change that
// installs it is applied.
//
// It fails with [orbital.CodeIO] for a file that cannot be read, as
// [tree.Remote] does to fetch, and with [orbital.CodeInvalidArchive] for
// what is not a package.
func Bring(remote tree.Remote, given, dir string) (*Brought, error) {
	path := given
	if scheme, rest, isURL := strings.Cut(given, "://"); isURL {
		if scheme == "file" {
			path = strings.TrimPrefix(rest, "localhost")
			if !strings.HasPrefix(path, "/") {
				return nil, errorf(orbital.CodeInvalidRequest,
					"%s: a file URL names a path on this machine: file:///path", given)
			}
		} else {
			fetched, err := os.CreateTemp(dir, "*.opkg")
			if err != nil {
				return nil, ioAt(dir, err)
			}
			path = fetched.Name()
			err = remote.Fetch(given, fetched)
			if err == nil {
				err = fetched.Sync()
			}
			if closing := fetched.Close(); err == nil {
				err = closing
			}
			if err != nil {
				os.Remove(path)
				if orbital.CodeOf(err) != "" {
					return nil, err
				}
				return nil, ioAt(path, err)
			}
		}
	}
	header, err := headerIn(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	id, err := header.ID()
	if err != nil {
		return nil, err
	}
	return &Brought{ID: id, Header: header, Path: path}, nil
}
