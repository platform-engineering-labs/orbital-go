//go:build unix

package tree

import (
	"os"
	"path/filepath"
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
		return invalidTransaction(transaction, "the archive provided for %s is a different package", id)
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
		return errorf(orbital.CodeClash, "file conflict between packages: %s", strings.Join(listed, "; "))
	}
	owners, err := t.owners()
	if err != nil {
		return err
	}
	for _, manifest := range incoming {
		for _, action := range placed(manifest) {
			path, _ := orbital.PathOf(action)
			if top, _, _ := strings.Cut(path.String(), "/"); top == DataDir {
				return errorf(orbital.CodeInTheWay, "%s: %s is reserved for the tree's own data and cannot hold package files", path, DataDir)
			}
		}
		if err := CheckFiles(t.root, manifest, owners); err != nil {
			return err
		}
	}
	if err := state.Begin(id, jobs, policy, reverses, operations); err != nil {
		return err
	}
	t.Logger().Info("started transaction", "transaction", id.String(), "operations", len(operations))
	return nil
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
// What a package's templates wrote when the tree was configured goes when
// the package does. Where a package is replaced, it goes where the one that
// is installed has nothing at its path: where that one has a template that
// writes there it stays, and is recorded of that one, and where that one
// has a file there the file is its own.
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
	of := len(transaction.Operations)
	for index := range transaction.Operations {
		operation := &transaction.Operations[index]
		if operation.Done {
			continue
		}
		t.Report(Event{Kind: EventDoing, Operation: operation, Place: index + 1, Of: of})
		name := operation.Package.Name
		apart := []orbital.PackageName{name}
		installed, err := state.Get(name)
		if err != nil {
			return err
		}
		if operation.Change == ChangeRemove {
			if installed != nil && installed.Manifest.Header().Version.String() == operation.Package.Version.String() {
				// what its templates wrote goes with it
				if err := removeRendered(t.root, state, name, nil); err != nil {
					return err
				}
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
			t.Logger().Debug("completed operation", "transaction", id.String(),
				"change", string(operation.Change), "package", operation.Package.String())
			t.Report(Event{Kind: EventDone, Operation: operation, Place: index + 1, Of: of})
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
		// What the templates of the one that is replaced wrote goes with
		// it, where the one that is installed has nothing there. Where it
		// has a template that writes there, what was written stays until
		// it is written again: and where it has a file there, that file is
		// the one that was just put there, and is not touched.
		has := map[orbital.TreePath]bool{}
		for _, action := range manifest.Contents() {
			if path, ok := orbital.PathOf(action); ok {
				has[path] = true
			}
		}
		if err := removeRendered(t.root, state, name, has); err != nil {
			return err
		}
		if installed != nil && string(installed.Manifest.JSON()) != string(manifest.JSON()) {
			stays := pathsAmong(placed(manifest))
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
		t.Logger().Debug("completed operation", "transaction", id.String(),
			"change", string(operation.Change), "package", operation.Package.String())
		t.Report(Event{Kind: EventDone, Operation: operation, Place: index + 1, Of: of})
	}
	if err := state.Finish(id); err != nil {
		return err
	}
	t.Logger().Info("finished transaction", "transaction", id.String())
	return nil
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

// Reverse begins the transaction id, which reverses the transaction
// reversed: it puts back the packages that one changed, as they were before
// it, and changes no other. [Tree.Resume] does it.
//
// The packages it installs are had from packages, as for any transaction.
//
// Before anything is recorded, it fails with [orbital.CodeReadOnly] and
// [orbital.CodeUnfinishedTransaction]; as [State.Reversal] does; with
// [orbital.CodeFrozen] if a package it would take out is frozen, and
// [orbital.CodeUnsolvable] with why, if the packages that stay would not
// have what they need or could not be beside what is put back; with
// [orbital.CodeNotReversible] if doing it would change a package the
// reversed transaction did not; and as [Tree.Begin] does.
func (t *Tree) Reverse(id, reversed TransactionID, packages Packages) error {
	if err := t.writable(); err != nil {
		return err
	}
	reversal, err := t.reversal(id, reversed, packages)
	if err != nil {
		return err
	}
	return t.Begin(id, reversal.Jobs, solve.KeepInstalled, &reversed, reversal.Operations, packages)
}

func (t *Tree) reversal(id, reversed TransactionID, packages Packages) (*Reversal, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	if err := state.settled(); err != nil {
		return nil, err
	}
	reversal, err := state.Reversal(reversed)
	if err != nil {
		return nil, err
	}
	var headers []*orbital.Header
	for _, operation := range reversal.Operations {
		if operation.Change != ChangeInstall {
			continue
		}
		manifest, _, err := packages.Package(operation.Package)
		if err != nil {
			return nil, err
		}
		if err := checkPackage(manifest, id, operation.Package); err != nil {
			return nil, err
		}
		headers = append(headers, manifest.Header())
	}
	if err := t.allows(state, reversed, reversal, headers); err != nil {
		return nil, err
	}
	return reversal, nil
}

// AllowsReversal reports whether the packages that are installed allow
// reversal, which reverses reversed, and nothing more than it. headers are
// those of the packages it puts back. It fails as [Tree.Reverse] does where
// they do not.
func (t *Tree) AllowsReversal(reversed TransactionID, reversal *Reversal, headers []*orbital.Header) error {
	state, err := t.State()
	if err != nil {
		return err
	}
	defer state.Close()
	return t.allows(state, reversed, reversal, headers)
}

// allows asks the solver with nothing to choose from but what is put back,
// so that it says whether the rest allow it, and why not.
func (t *Tree) allows(state *State, reversed TransactionID, reversal *Reversal, headers []*orbital.Header) error {
	pool, err := solve.NewPool(t.config.Platform)
	if err != nil {
		return err
	}
	for _, header := range headers {
		if _, err := pool.Add(header, 0); err != nil {
			return err
		}
	}
	wanted := map[Change]map[orbital.ID]bool{ChangeInstall: {}, ChangeRemove: {}}
	for _, operation := range reversal.Operations {
		wanted[operation.Change][operation.Package] = true
	}
	installed, err := state.Installed()
	if err != nil {
		return err
	}
	options := solve.DefaultOptions()
	options.Policy = solve.KeepInstalled
	solution, err := solve.Solve(pool, installed, reversal.Jobs, options)
	if err != nil {
		return err
	}
	same := func(ids []orbital.ID, want map[orbital.ID]bool) bool {
		got := map[orbital.ID]bool{}
		for _, one := range ids {
			got[one] = true
		}
		if len(got) != len(want) {
			return false
		}
		for one := range got {
			if !want[one] {
				return false
			}
		}
		return true
	}
	if !same(solution.Install, wanted[ChangeInstall]) || !same(solution.Remove, wanted[ChangeRemove]) {
		return notReversible(reversed, "the packages installed now do not allow it without other changes")
	}
	return nil
}

// Destroy destroys the tree: it takes out the files of every package that is
// installed, and then the tree's own directory, with its database and its
// cache. What is in the tree's directory that no package put there is left,
// and the directory itself goes only if it is empty. The tree is closed. The
// registry is not touched: a tree that is in it is forgotten there by
// whoever keeps it.
//
// It fails with [orbital.CodeReadOnly] on a tree that was opened to read,
// and as taking files out does. What was taken out before an error stays
// out.
func (t *Tree) Destroy() error {
	if err := t.writable(); err != nil {
		return err
	}
	state, err := t.State()
	if err != nil {
		return err
	}
	installed, err := state.Installed()
	for index := 0; err == nil && index < len(installed); index++ {
		var record *Record
		if record, err = state.Get(installed[index].Header.PackageName()); err == nil && record != nil {
			err = RemoveFiles(t.root, record.Manifest, func(string) (bool, error) { return false, nil })
		}
	}
	state.Close()
	if err != nil {
		return err
	}
	data := t.DataDir()
	if err := os.RemoveAll(data); err != nil {
		return ioAt(data, err)
	}
	// the directory goes if nothing else is in it
	os.Remove(t.root)
	t.Logger().Info("destroyed tree", "tree", t.root)
	return t.Close()
}

// Purge destroys the tree and everything in its directory, whoever put it
// there: the directory is deleted whole. [Tree.Destroy] is the one that
// leaves what no package put there. The tree is closed.
//
// It fails with [orbital.CodeReadOnly] on a tree that was opened to read,
// and with [orbital.CodeInvalidRequest] for a tree whose directory is /,
// which is never deleted: with nothing deleted.
func (t *Tree) Purge() error {
	real, err := t.purgeable()
	if err != nil {
		return err
	}
	if err := os.RemoveAll(real); err != nil {
		return ioAt(real, err)
	}
	t.Logger().Info("destroyed tree and everything in it", "tree", t.root)
	return t.Close()
}

// MayDestroy reports whether the tree may be destroyed: it was opened to be
// changed.
func (t *Tree) MayDestroy() error { return t.writable() }

// MayPurge reports whether the tree may be destroyed with everything in it:
// it was opened to be changed, and its directory is not /.
func (t *Tree) MayPurge() error {
	_, err := t.purgeable()
	return err
}

// purgeable returns the directory that destroying the tree with everything in
// it would delete, where that may be done.
func (t *Tree) purgeable() (string, error) {
	if err := t.writable(); err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(t.root)
	if err == nil {
		real, err = filepath.Abs(real)
	}
	if err != nil {
		return "", ioAt(t.root, err)
	}
	if filepath.Dir(real) == real {
		return "", errorf(orbital.CodeInvalidRequest,
			"%s: refusing to delete the file system root: destroy the tree without that option", t.root)
	}
	return real, nil
}
