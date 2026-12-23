//go:build unix

package engine

import (
	"cmp"
	"slices"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Reading a tree: what is installed, what there is to install, and how the
// two stand to each other.

// PackageStatus is how a name stands in a tree: what is installed of it, and
// what there is to install.
type PackageStatus struct {
	Name orbital.PackageName
	// Installed is the package of the name that is installed, or nil.
	Installed *solve.Installed
	// Candidates is the packages of the name that there are to install, the
	// best first: one of a repository that comes first in the trust list,
	// and of those of one repository a newer version.
	Candidates []*orbital.Header
	// Update is the package an update would try to put in the place of the
	// one that is installed, or nil: the best candidate, where it is another
	// version and the installed one is not frozen. Whether what it needs can
	// be had is what proposing the update says.
	Update *orbital.ID
}

func statusIn(name orbital.PackageName, installed []solve.Installed, pool *solve.Pool) (*PackageStatus, error) {
	status := &PackageStatus{Name: name, Candidates: pool.Candidates(name)}
	for index := range installed {
		if installed[index].Header.PackageName() == name {
			status.Installed = &installed[index]
		}
	}
	if status.Installed == nil && len(status.Candidates) == 0 {
		return nil, nil
	}
	if held := status.Installed; held != nil && len(status.Candidates) > 0 && !held.Frozen {
		if best := status.Candidates[0]; best.Version != held.Header.Version {
			id, err := best.ID()
			if err != nil {
				return nil, err
			}
			status.Update = &id
		}
	}
	return status, nil
}

func noPackageOf(name orbital.PackageName) error {
	return errorf(orbital.CodeNoSuchPackage, "the repository has no package %s", name)
}

// Status returns how the name stands in the tree. Nothing is refreshed: what
// there is to install is what the last refresh brought.
//
// It fails with [orbital.CodeNoSuchPackage] if no package of the name is
// installed and no repository of the trust list has one.
func Status(t *tree.Tree, name orbital.PackageName) (*PackageStatus, error) {
	installed, err := installedIn(t)
	if err != nil {
		return nil, err
	}
	pool, err := Pool(t)
	if err != nil {
		return nil, err
	}
	status, err := statusIn(name, installed, pool)
	if err != nil {
		return nil, err
	}
	if status == nil {
		return nil, noPackageOf(name)
	}
	return status, nil
}

// Available returns how every name stands that is installed or that there is
// a package to install of, in the order of the names.
func Available(t *tree.Tree) ([]PackageStatus, error) {
	installed, err := installedIn(t)
	if err != nil {
		return nil, err
	}
	pool, err := Pool(t)
	if err != nil {
		return nil, err
	}
	names := pool.Names()
	for _, one := range installed {
		names = append(names, one.Header.PackageName())
	}
	slices.SortFunc(names, func(a, b orbital.PackageName) int {
		return cmp.Or(cmp.Compare(a.Publisher.String(), b.Publisher.String()), cmp.Compare(a.Name.String(), b.Name.String()))
	})
	var all []PackageStatus
	for _, name := range slices.Compact(names) {
		status, err := statusIn(name, installed, pool)
		if err != nil {
			return nil, err
		}
		if status != nil {
			all = append(all, *status)
		}
	}
	return all, nil
}

// Info returns the header of the package of a name: the one that is
// installed, or where none is, the best there is to install. It fails with
// [orbital.CodeNoSuchPackage], as [Status] does.
func Info(t *tree.Tree, name orbital.PackageName) (*orbital.Header, error) {
	status, err := Status(t, name)
	if err != nil {
		return nil, err
	}
	if status.Installed != nil {
		return status.Installed.Header, nil
	}
	return status.Candidates[0], nil
}

// Contents returns the manifest of the package of a name that is installed:
// what it has in the tree. It fails with [orbital.CodeNotInstalled] if no
// package of the name is installed.
func Contents(t *tree.Tree, name orbital.PackageName) (*orbital.Manifest, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	record, err := state.Get(name)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, errorf(orbital.CodeNotInstalled, "%s is not installed", name)
	}
	return record.Manifest, nil
}
