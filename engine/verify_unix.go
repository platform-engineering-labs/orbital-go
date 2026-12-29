//go:build unix

package engine

import (
	"errors"
	"fmt"
	"io"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Verify looks at the installed packages names name, or at every one where
// none is named, against what the tree's database says each has: see
// [tree.Tree.Verify]. Nothing is changed.
func (o *Orbital) Verify(names ...orbital.Reference) ([]tree.Issue, error) {
	installed := &held{tree: o.tree}
	var resolved []orbital.PackageName
	for _, request := range names {
		name, err := installed.resolve(request, o.chooser)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, name)
	}
	return o.tree.Verify(resolved...)
}

// asInstalled gives the contents of an archive only where a file is the one
// that was installed: a package that was taken into a tree from an older one
// has the digests of what was in the tree, which an archive of its name may
// not have.
type asInstalled struct {
	manifest *orbital.Manifest
	contents tree.Contents
}

func (a asInstalled) WriteFile(file *orbital.File, out io.Writer) error {
	has, _ := a.manifest.At(file.Path)
	if in, is := has.(*orbital.File); !is || in.Digest != file.Digest {
		return fmt.Errorf("%s: the package's archive does not have the file that was installed", file.Path)
	}
	return a.contents.WriteFile(file, out)
}

// Repair puts right what [Orbital.Verify] finds for names: see
// [tree.Tree.Repair].
//
// A package with a file to write again has its archive taken from the cache,
// or fetched from a repository and verified as one that is installed is: see
// [Obtain]. Where that archive cannot be got, or its file is not the one
// that was installed, the file is not written, and is given back with why.
// The rest is put right all the same.
//
// It fails as [tree.Tree.Repair] does, before anything is changed.
func (o *Orbital) Repair(names ...orbital.Reference) (tree.Repaired, error) {
	if err := writable(o.tree); err != nil {
		return tree.Repaired{}, err
	}
	issues, err := o.Verify(names...)
	if err != nil {
		return tree.Repaired{}, err
	}
	now := o.clock()
	var opened []*Archives
	defer func() {
		for _, archives := range opened {
			archives.Close()
		}
	}()
	return o.tree.Repair(issues, func(manifest *orbital.Manifest) (tree.Contents, error) {
		id := manifest.ID()
		obtained, err := Obtain(o.tree, o.remote, []orbital.ID{id}, now)
		if err != nil {
			// neither in the cache nor in the copies of metadata the tree
			// has, which may be old or cleared
			if orbital.CodeOf(err) == string(orbital.CodeNoSuchPackage) {
				return nil, errors.New("its package is not in the cache or in the tree's copy of any repository's metadata: refresh the tree and repair again")
			}
			return nil, fmt.Errorf("its package could not be fetched: %w", err)
		}
		archives := NewArchives(obtained)
		opened = append(opened, archives)
		has, contents, err := archives.Package(id)
		if err != nil {
			return nil, fmt.Errorf("its package could not be fetched: %w", err)
		}
		return asInstalled{manifest: has, contents: contents}, nil
	})
}
