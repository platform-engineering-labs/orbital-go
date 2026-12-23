//go:build unix

package tree

import (
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
)

// Changing a tree's packages: a transaction is begun, and then done one
// operation at a time, each written to the tree and then recorded.

// Packages is where the packages a transaction installs come from.
type Packages interface {
	// Package returns the manifest of the package id, and the contents of
	// its files.
	//
	// What is given is taken as it is: whether a package is the publisher's
	// is looked at where it is fetched, before it is here.
	Package(id orbital.ID) (*orbital.Manifest, Contents, error)
}

func checkPackage(manifest *orbital.Manifest, transaction TransactionID, id orbital.ID) error {
	if held, err := manifest.Header().ID(); err != nil || held != id {
		return invalidTransaction(transaction, "what was given for %s is another package", id)
	}
	return nil
}

// State opens the tree's database, as the tree is opened. Whoever opens it
// closes it.
func (t *Tree) State() (*State, error) { return OpenState(t.StatePath(), t.access) }

func (t *Tree) writable() error {
	if t.access != Writable {
		return errorf(orbital.CodeReadOnly, "%s was opened to read, and not to change", t.root)
	}
	return nil
}

// owners returns who the users and groups a package names are: the
// machine's, in a tree that root owns, and nil in any other, where they are
// not applied.
func (t *Tree) owners() (Owners, error) {
	privileged, err := t.IsPrivileged()
	if err != nil || !privileged {
		return nil, err
	}
	return MachineOwners{}, nil
}

// Begin begins a transaction on the tree: it looks for what would stop it,
// and if nothing would, records it with every operation not done. Nothing is
// written to the tree but that record. [Tree.Resume] does the operations.
//
// Before anything is recorded, it fails with [orbital.CodeReadOnly] if the
// tree was opened to read; as [State.Begin] does; with what packages gives
// for a package it does not have, and [orbital.CodeInvalidTransaction] if it
// gives another package; with [orbital.CodeClash] where two packages would
// have one path; and with [orbital.CodeInTheWay] and
// [orbital.CodeNoSuchOwner], as [CheckFiles] does. A path in the tree's own
// directory, .ops, is in the way too.
func (t *Tree) Begin(id TransactionID, jobs []solve.Job, policy solve.Policy, reverses *TransactionID, operations []Operation, packages Packages) error {
	if err := t.writable(); err != nil {
		return err
	}
	state, err := t.State()
	if err != nil {
		return err
	}
	defer state.Close()
	if err := state.settled(); err != nil {
		return err
	}
	var incoming []*orbital.Manifest
	var leaving []orbital.PackageName
	for _, operation := range operations {
		if operation.Change == ChangeRemove {
			leaving = append(leaving, operation.Package.Name)
			continue
		}
		manifest, _, err := packages.Package(operation.Package)
		if err != nil {
			return err
		}
		if err := checkPackage(manifest, id, operation.Package); err != nil {
			return err
		}
		incoming = append(incoming, manifest)
	}
	clashes, err := state.Clashes(incoming, leaving)
	if err != nil {
		return err
	}
	if len(clashes) > 0 {
		listed := make([]string, len(clashes))
		for index, clash := range clashes {
			listed[index] = clash.String()
		}
		return errorf(orbital.CodeClash, "two packages cannot both have a path: %s", strings.Join(listed, "; "))
	}
	owners, err := t.owners()
	if err != nil {
		return err
	}
	for _, manifest := range incoming {
		for _, action := range manifest.Contents() {
			path, _ := orbital.PathOf(action)
			if top, _, _ := strings.Cut(path.String(), "/"); top == DataDir {
				return errorf(orbital.CodeInTheWay, "%s: %s is the tree's own, and no package's", path, DataDir)
			}
		}
		if err := CheckFiles(t.root, manifest, owners); err != nil {
			return err
		}
	}
	return state.Begin(id, jobs, policy, reverses, operations)
}

// Resume does the operations of the open transaction id that are not done,
// in order, and closes it. This is how a transaction is done, and how one
// that did not finish is taken up again.
//
// An operation that installs puts the package's files in the tree and then
// records it. Where another version of the package is installed, what only
// that one had is taken out once the new one's files are in. An operation
// that removes takes the package's files out, apart from what a package that
// stays has, and then takes it out of what is installed.
//
// It fails with [orbital.CodeReadOnly], [orbital.CodeNoSuchTransaction], and
// [orbital.CodeInvalidTransaction] if it is not open. After that, it fails
// with the error of the operation that failed: what was done before it is
// done and recorded, what that operation wrote stays, and the transaction
// stays open.
func (t *Tree) Resume(id TransactionID, packages Packages) error {
	if err := t.writable(); err != nil {
		return err
	}
	state, err := t.State()
	if err != nil {
		return err
	}
	defer state.Close()
	// said before anything is written
	transaction, err := state.openOne(id)
	if err != nil {
		return err
	}
	owners, err := t.owners()
	if err != nil {
		return err
	}
	for index, operation := range transaction.Operations {
		if operation.Done {
			continue
		}
		name := operation.Package.Name
		apart := []orbital.PackageName{name}
		installed, err := state.Get(name)
		if err != nil {
			return err
		}
		if operation.Change == ChangeRemove {
			if installed != nil && installed.Manifest.Header().Version.String() == operation.Package.Version.String() {
				err := RemoveFiles(t.root, installed.Manifest, func(path string) (bool, error) {
					return state.Needs(path, apart)
				})
				if err != nil {
					return err
				}
			}
			if err := state.Complete(id, index, nil); err != nil {
				return err
			}
			continue
		}
		manifest, contents, err := packages.Package(operation.Package)
		if err != nil {
			return err
		}
		if err := checkPackage(manifest, id, operation.Package); err != nil {
			return err
		}
		if err := InstallFiles(t.root, manifest, contents, owners); err != nil {
			return err
		}
		if installed != nil && string(installed.Manifest.JSON()) != string(manifest.JSON()) {
			stays := pathsOf(manifest)
			err := RemoveFiles(t.root, installed.Manifest, func(path string) (bool, error) {
				if _, has := stays[path]; has {
					return true, nil
				}
				return state.Needs(path, apart)
			})
			if err != nil {
				return err
			}
		}
		if err := state.Complete(id, index, manifest); err != nil {
			return err
		}
	}
	return state.Finish(id)
}

// Abandon closes the open transaction id as it stands. The tree is left as
// it is: what was done stays done, and what an operation that failed wrote
// stays where it is. It fails with [orbital.CodeReadOnly], and as
// [State.Abandon] does.
func (t *Tree) Abandon(id TransactionID) error {
	if err := t.writable(); err != nil {
		return err
	}
	state, err := t.State()
	if err != nil {
		return err
	}
	defer state.Close()
	return state.Abandon(id)
}
