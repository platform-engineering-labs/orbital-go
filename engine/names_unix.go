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
	// Choose returns the package that is meant by request, among
	// candidates, which are in order and more than one. Nil chooses none.
	Choose(request orbital.Request, candidates []orbital.PackageName) (*orbital.PackageName, error)
}

func settle(request orbital.Request, found []orbital.PackageName, chooser Chooser, none error) (orbital.PackageName, error) {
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
func Resolve(t *tree.Tree, request orbital.Request, chooser Chooser) (orbital.PackageName, error) {
	if !request.Reference.Publisher.IsZero() {
		return orbital.PackageName{Publisher: request.Reference.Publisher, Name: request.Reference.Name}, nil
	}
	pool, err := Pool(t)
	if err != nil {
		return orbital.PackageName{}, err
	}
	var found []orbital.PackageName
	for _, name := range pool.Names() {
		if name.Name == request.Reference.Name {
			found = append(found, name)
		}
	}
	installed, err := installedIn(t)
	if err != nil {
		return orbital.PackageName{}, err
	}
	for _, one := range installed {
		if one.Header.Name == request.Reference.Name {
			found = append(found, one.Header.PackageName())
		}
	}
	return settle(request, found, chooser, noSuchRequest(request))
}

func noSuchRequest(request orbital.Request) error {
	return errorf(orbital.CodeNoSuchPackage, "the repository has no package %s", request)
}

// ResolveInstalled returns the package a request to remove or to update
// names: as [Resolve], but looked for among what is installed alone, and
// [orbital.CodeNotInstalled] where nothing of the name is.
//
// It fails with [orbital.CodeInvalidRequest] for a request with a version:
// what is installed of a name is removed or updated, whatever version it is.
func ResolveInstalled(t *tree.Tree, request orbital.Request, chooser Chooser) (orbital.PackageName, error) {
	if request.Version != nil {
		return orbital.PackageName{}, errorf(orbital.CodeInvalidRequest,
			"%s: what is installed of a name is removed or updated, and no version is said", request)
	}
	if !request.Reference.Publisher.IsZero() {
		return orbital.PackageName{Publisher: request.Reference.Publisher, Name: request.Reference.Name}, nil
	}
	installed, err := installedIn(t)
	if err != nil {
		return orbital.PackageName{}, err
	}
	var found []orbital.PackageName
	for _, one := range installed {
		if one.Header.Name == request.Reference.Name {
			found = append(found, one.Header.PackageName())
		}
	}
	return settle(request, found, chooser, errorf(orbital.CodeNotInstalled, "%s is not installed", request))
}

// InstallJobs returns the jobs that install what requests ask for, in order.
func InstallJobs(t *tree.Tree, requests []orbital.Request, chooser Chooser) ([]solve.Job, error) {
	var jobs []solve.Job
	for _, request := range requests {
		name, err := Resolve(t, request, chooser)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, solve.Install(request.Requirement(name)))
	}
	return jobs, nil
}

// RemoveJobs returns the jobs that remove what requests name, in order: with
// dependents, what needs each too.
func RemoveJobs(t *tree.Tree, requests []orbital.Request, dependents bool, chooser Chooser) ([]solve.Job, error) {
	var jobs []solve.Job
	for _, request := range requests {
		name, err := ResolveInstalled(t, request, chooser)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, solve.Remove(name, dependents))
	}
	return jobs, nil
}

// UpdateJobs returns the jobs that update what requests name, in order. With
// none, it is the one job that updates every installed package.
func UpdateJobs(t *tree.Tree, requests []orbital.Request, chooser Chooser) ([]solve.Job, error) {
	if len(requests) == 0 {
		return []solve.Job{solve.Upgrade()}, nil
	}
	var jobs []solve.Job
	for _, request := range requests {
		name, err := ResolveInstalled(t, request, chooser)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, solve.Update(name))
	}
	return jobs, nil
}
