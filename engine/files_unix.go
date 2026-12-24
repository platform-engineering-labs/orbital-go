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

// InstallTarget is what is asked to be installed: a package by its name, or a
// package that is given, as a file or by a URL. [Package], [File] and [URL]
// make one, and [ParseInstallTarget] reads one.
type InstallTarget struct {
	// Request is the package, by its name, and a version of it where one is
	// said: for a target that is neither a file nor at a URL.
	Request orbital.Request
	// File is the path of the archive, or "".
	File string
	// URL is where the archive is, or "".
	URL string
}

// Package is a package that is asked to be installed by its name.
func Package(request orbital.Request) InstallTarget { return InstallTarget{Request: request} }

// File is the archive at a path, to be installed.
func File(path string) InstallTarget { return InstallTarget{File: path} }

// URL is the archive at a URL, to be installed.
func URL(url string) InstallTarget { return InstallTarget{URL: url} }

// ParseInstallTarget reads what is asked to be installed. What has :// in it
// is a URL, but a file:// one, which is the file. What ends in .opkg is a
// file. Anything else is a package's name, with a version where one is said.
func ParseInstallTarget(text string) (InstallTarget, error) {
	scheme, _, isURL := strings.Cut(text, "://")
	switch {
	case isURL && scheme == "file":
		path, err := localPath(text)
		return File(path), err
	case isURL:
		return URL(text), nil
	case strings.HasSuffix(text, ".opkg"):
		return File(text), nil
	}
	request, err := orbital.ParseRequest(text)
	return Package(request), err
}

// localPath returns the path a file:// URL names.
func localPath(url string) (string, error) {
	path := strings.TrimPrefix(strings.TrimPrefix(url, "file://"), "localhost")
	if !strings.HasPrefix(path, "/") {
		return "", errorf(orbital.CodeInvalidRequest,
			"%s: a file URL must contain an absolute local path, like file:///path", url)
	}
	return path, nil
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
	if scheme, _, isURL := strings.Cut(given, "://"); isURL {
		if scheme == "file" {
			var err error
			if path, err = localPath(given); err != nil {
				return nil, err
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
