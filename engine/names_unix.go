//go:build unix

package engine

import (
	"slices"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Whose a package is, when it is asked for by its name alone.
//
// A package is named with its publisher. A name without one is resolved
// before anything is solved: the packages of that name are looked for, and
// where there is more than one, somebody chooses.

// Chooser is who chooses when a name without a publisher is the name of more
// than one package. A program asks its user; a library cannot.
type Chooser interface {
	// Choose returns the package that is meant by name, among candidates,
	// which are in order and more than one. Nil chooses none.
	Choose(name orbital.Reference, candidates []orbital.PackageName) (*orbital.PackageName, error)
}

func settle(request orbital.Reference, found []orbital.PackageName, chooser Chooser, none error) (orbital.PackageName, error) {
	slices.SortFunc(found, compareNames)
	found = slices.Compact(found)
	ambiguous := func() error {
		names := make([]string, len(found))
		for index, name := range found {
			names[index] = name.String()
		}
		return errorf(orbital.CodeAmbiguous, "%s is more than one package: %s. Say which, with its publisher",
			request, strings.Join(names, ", "))
	}
	switch {
	case len(found) == 0:
		return orbital.PackageName{}, none
	case len(found) == 1:
		return found[0], nil
	case chooser == nil:
		return orbital.PackageName{}, ambiguous()
	}
	chosen, err := chooser.Choose(request, found)
	if err != nil {
		return orbital.PackageName{}, err
	}
	if chosen == nil || !slices.Contains(found, *chosen) {
		return orbital.PackageName{}, ambiguous()
	}
	return *chosen, nil
}

// Resolve returns the package a request to install names.
//
// One that says its publisher names that package, whether or not there is
// one. One that does not is looked for among what there is to install and
// what is installed:
//
//   - where one package has the name, it is that one, and nobody is asked;
//   - where more than one has it, chooser chooses. Without one, or where it
//     chooses none or one that was not offered, it is
//     [orbital.CodeAmbiguous], which lists them;
//   - where none has it, it is [orbital.CodeNoSuchPackage].
//
// Nothing is refreshed, and what is chosen is not kept: once the package is
// installed, a request to remove or update the name finds it.
func Resolve(t *tree.Tree, request orbital.Reference, chooser Chooser) (orbital.PackageName, error) {
	// one that says its publisher needs nothing read
	if !request.Publisher.IsZero() {
		return orbital.PackageName{Publisher: request.Publisher, Name: request.Name}, nil
	}
	catalog, err := CatalogOf(t)
	if err != nil {
		return orbital.PackageName{}, err
	}
	return ResolveIn(catalog, request, chooser)
}

// ResolveIn is [Resolve], in a catalog that was read already.
func ResolveIn(catalog *Catalog, request orbital.Reference, chooser Chooser) (orbital.PackageName, error) {
	if !request.Publisher.IsZero() {
		return orbital.PackageName{Publisher: request.Publisher, Name: request.Name}, nil
	}
	var found []orbital.PackageName
	for _, name := range catalog.pool.Names() {
		if name.Name == request.Name {
			found = append(found, name)
		}
	}
	for _, one := range catalog.installed {
		if one.Header.Name == request.Name {
			found = append(found, one.Header.PackageName())
		}
	}
	return settle(request, found, chooser, noSuchRequest(request))
}

func noSuchRequest(request orbital.Reference) error {
	return errorf(orbital.CodeNoSuchPackage, "the repository has no package %s", request)
}

// ResolveInstalled returns the package a name to remove or to update names:
// as [Resolve], but looked for among what is installed alone, and
// [orbital.CodeNotInstalled] where nothing of the name is.
func ResolveInstalled(t *tree.Tree, request orbital.Reference, chooser Chooser) (orbital.PackageName, error) {
	return (&held{tree: t}).resolve(request, chooser)
}

// held is what is installed in a tree, read the first time a name has to be
// looked for among it and not again: so that a change that names several
// packages reads the tree once.
type held struct {
	tree      *tree.Tree
	read      bool
	installed []solve.Installed
}

// resolve returns the installed package a name names: see [ResolveInstalled].
func (h *held) resolve(request orbital.Reference, chooser Chooser) (orbital.PackageName, error) {
	// one that says its publisher needs nothing read
	if !request.Publisher.IsZero() {
		return orbital.PackageName{Publisher: request.Publisher, Name: request.Name}, nil
	}
	if !h.read {
		installed, err := installedIn(h.tree)
		if err != nil {
			return orbital.PackageName{}, err
		}
		h.installed, h.read = installed, true
	}
	var found []orbital.PackageName
	for _, one := range h.installed {
		if one.Header.Name == request.Name {
			found = append(found, one.Header.PackageName())
		}
	}
	return settle(request, found, chooser, errorf(orbital.CodeNotInstalled, "%s is not installed", request))
}

// Dependents is whether removing a package takes what needs it too: see
// [solve.Dependents].
type Dependents = solve.Dependents

const (
	// KeepDependents is that what needs it stays, so a package that
	// something needs is not removed: that has no solution.
	KeepDependents = solve.KeepDependents
	// RemoveDependents is that what needs it is removed with it.
	RemoveDependents = solve.RemoveDependents
)

// InstallJobs returns the jobs that install what requests ask for, in order.
func InstallJobs(t *tree.Tree, requests []orbital.Request, chooser Chooser) ([]solve.Job, error) {
	catalog, err := CatalogOf(t)
	if err != nil {
		return nil, err
	}
	return InstallJobsIn(catalog, requests, chooser)
}

// InstallJobsIn is [InstallJobs], in a catalog that was read already: every
// name is resolved in the one.
func InstallJobsIn(catalog *Catalog, requests []orbital.Request, chooser Chooser) ([]solve.Job, error) {
	var jobs []solve.Job
	for _, request := range requests {
		name, err := ResolveIn(catalog, request.Reference, chooser)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, solve.Install(request.Requirement(name)))
	}
	return jobs, nil
}

// RemoveJobs returns the jobs that remove the packages names name, in order.
func RemoveJobs(t *tree.Tree, names []orbital.Reference, dependents Dependents, chooser Chooser) ([]solve.Job, error) {
	var jobs []solve.Job
	installed := &held{tree: t}
	for _, named := range names {
		name, err := installed.resolve(named, chooser)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, solve.Remove(name, dependents))
	}
	return jobs, nil
}

// UpdateJobs returns the jobs that update the packages names name, in order.
// With none, it is the one job that updates every installed package.
func UpdateJobs(t *tree.Tree, names []orbital.Reference, chooser Chooser) ([]solve.Job, error) {
	if len(names) == 0 {
		return []solve.Job{solve.Upgrade()}, nil
	}
	var jobs []solve.Job
	installed := &held{tree: t}
	for _, named := range names {
		name, err := installed.resolve(named, chooser)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, solve.Update(name))
	}
	return jobs, nil
}
