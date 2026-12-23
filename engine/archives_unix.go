//go:build unix

package engine

import (
	"os"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Archives is the packages that were got, as what a transaction installs
// from. Whoever makes one closes it.
type Archives struct {
	paths map[orbital.ID]string
	open  []*os.File
}

// NewArchives returns what a transaction installs from, for what was got.
func NewArchives(obtained []Obtained) *Archives {
	archives := &Archives{paths: map[orbital.ID]string{}}
	for _, one := range obtained {
		archives.paths[one.ID] = one.Path
	}
	return archives
}

// Package returns the manifest of the package id and the contents of its
// files, from its archive. It fails with [orbital.CodeNoSuchPackage] for a
// package that was not got.
func (a *Archives) Package(id orbital.ID) (*orbital.Manifest, tree.Contents, error) {
	path, ok := a.paths[id]
	if !ok {
		return nil, nil, noSuchPackage(id)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, ioAt(path, err)
	}
	a.open = append(a.open, file)
	info, err := file.Stat()
	if err != nil {
		return nil, nil, ioAt(path, err)
	}
	opened, err := archive.Open(file, info.Size())
	if err != nil {
		return nil, nil, err
	}
	return opened.Manifest(), tree.ContentsOf(opened), nil
}

// Close closes the archives that were opened.
func (a *Archives) Close() error {
	var first error
	for _, file := range a.open {
		if err := file.Close(); err != nil && first == nil {
			first = err
		}
	}
	a.open = nil
	return first
}
