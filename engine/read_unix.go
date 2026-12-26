//go:build unix

package engine

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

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
	// the best of the first repository that has the name, where it is newer
	// than what is installed: an update does not move a package back, and a
	// later repository does not pass the first
	if held := status.Installed; held != nil && !held.Frozen && len(status.Candidates) > 0 {
		if best := status.Candidates[0]; best.Version.Compare(held.Header.Version) > 0 {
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
	return errorf(orbital.CodeNoSuchPackage, "package %s not found", name)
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

// releasesIn returns the releases of a name, among what is installed and
// what a pool has.
func releasesIn(name orbital.PackageName, installed []solve.Installed, pool *solve.Pool) (*Releases, error) {
	var held *solve.Installed
	for index := range installed {
		if installed[index].Header.PackageName() == name {
			held = &installed[index]
			break
		}
	}
	return ReleasesOf(name, held, pool.Candidates(name))
}

// ReleasesIn returns the releases of the name in the tree: see [ReleasesOf],
// which this gives what is installed of the name and what there is to
// install of it. Nothing is refreshed.
//
// It fails with [orbital.CodeNoSuchPackage], as [Status] does.
func ReleasesIn(t *tree.Tree, name orbital.PackageName) (*Releases, error) {
	installed, err := installedIn(t)
	if err != nil {
		return nil, err
	}
	pool, err := Pool(t)
	if err != nil {
		return nil, err
	}
	found, err := releasesIn(name, installed, pool)
	if err != nil {
		return nil, err
	}
	if found.IsEmpty() {
		return nil, noPackageOf(name)
	}
	return found, nil
}

// InstalledMatching returns the installed packages whose headers are what
// query asks for, in the order of the names.
func InstalledMatching(t *tree.Tree, query Query) ([]solve.Installed, error) {
	installed, err := installedIn(t)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(installed, func(one solve.Installed) bool { return !query.Matches(one.Header) }), nil
}

// Search returns the releases of every name that is installed or that there
// is a package to install of, and is what query asks for, in the order of
// the names.
//
// A name is what the header that describes it says: that of the preferred
// build of its newest release. So a name is found by what it is now, and not
// by what an older release of it was.
func Search(t *tree.Tree, query Query) ([]Releases, error) {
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
	slices.SortFunc(names, orbital.PackageName.Compare)
	var all []Releases
	for _, name := range slices.Compact(names) {
		found, err := releasesIn(name, installed, pool)
		if err != nil {
			return nil, err
		}
		if newest := found.Newest(); newest != nil && query.Matches(newest.Preferred()) {
			all = append(all, *found)
		}
	}
	return all, nil
}

// canonical returns the path with its symlinks followed, from the root of
// the file system.
func canonical(path string) (string, error) {
	whole, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(whole)
}

// within returns the path within the tree of what is at path, where that is
// in the tree and is a path a package may have something at.
func within(root, path string) (orbital.TreePath, bool) {
	inside, found := strings.CutPrefix(path, strings.TrimSuffix(root, "/")+"/")
	if !found {
		return "", false
	}
	at, err := orbital.ParseTreePath(inside)
	return at, err == nil
}

// asGiven returns the path as it was given, in the directory it is really
// in: the symlinks of its directory followed, and not its own. It is "" for
// a path that names nothing in a directory, as / and one that ends in .. do.
func asGiven(path string) string {
	// what it ends in says nothing of where it is
	for {
		trimmed := strings.TrimSuffix(strings.TrimRight(path, "/"), "/.")
		if trimmed == path {
			break
		}
		path = trimmed
	}
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	if dir == "" {
		dir = "."
	}
	real, err := canonical(dir)
	if err != nil {
		return ""
	}
	return filepath.Join(real, name)
}

// OwnerOf returns the installed package that has the file at path, or nil
// where the path is not in the tree or no package has a file there.
//
// The path is looked for with its symlinks followed, so that a program that
// is run by a symlink to it is found as the file it is. Where no package has
// that, it is looked for as it was given, with the symlinks of the directory
// it is in followed and not its own: a symlink that a package installed is
// that package's. A directory is not a file, and is no package's here.
//
// It fails with [orbital.CodeIO] where the path cannot be followed: nothing
// is there.
func OwnerOf(t *tree.Tree, path string) (*orbital.PackageName, error) {
	root, err := canonical(t.Root())
	if err != nil {
		return nil, ioAt(t.Root(), err)
	}
	real, err := canonical(path)
	if err != nil {
		return nil, ioAt(path, err)
	}
	places := []string{real}
	if given := asGiven(path); given != "" {
		places = append(places, given)
	}
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	for _, place := range places {
		at, inside := within(root, place)
		if !inside {
			continue
		}
		owners, err := state.Owners(at)
		if err != nil {
			return nil, err
		}
		for _, owner := range owners {
			if owner.Kind != tree.KindDir && owner.Kind != "" {
				return &owner.Package, nil
			}
		}
	}
	return nil, nil
}
