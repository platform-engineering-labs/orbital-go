//go:build unix

package tree

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Looking at what is in a tree against what the tree says is installed, and
// putting right what differs.
//
// What the tree says is its database: each installed package's manifest,
// with every directory, file and symlink the package has, a file's size and
// the digest of its contents, and who each belongs to. To verify is to read
// the tree and say where it is not that. To repair is to make it that again:
// what is only a mode, an owner or where a symlink leads is put right where
// it is, and a file whose contents are gone or changed is taken from the
// package's archive again.

// FaultCode is a name for a kind of fault, which does not change.
type FaultCode string

const (
	// FaultMissing: nothing is there.
	FaultMissing FaultCode = "missing"
	// FaultWrongKind: something else is there, a directory where a file is
	// to be, and so on. Found is what is.
	FaultWrongKind FaultCode = "wrong-kind"
	// FaultSize: a file is not as long as the package's.
	FaultSize FaultCode = "size"
	// FaultContents: a file is as long as the package's, and its contents
	// are not the package's.
	FaultContents FaultCode = "contents"
	// FaultMode: the permissions differ, as octal numbers are written.
	FaultMode FaultCode = "mode"
	// FaultOwner: the user or the group differs, in a tree that root owns.
	// Expected is names, user:group, and Found is numbers.
	FaultOwner FaultCode = "owner"
	// FaultTarget: a symlink leads somewhere else.
	FaultTarget FaultCode = "target"
	// FaultUnreadable: it could not be read, so what it is is not known.
	// Found is why.
	FaultUnreadable FaultCode = "unreadable"
)

// Fault is how something in a tree differs from what its package has.
type Fault struct {
	Code FaultCode
	// Expected is what the package has, where the fault is that something
	// differs from it, as text. It is empty where the fault has none.
	Expected string
	// Found is what is there, as text, or empty.
	Found string
}

// needsContents reports whether putting it right takes the file's contents,
// from the package's archive.
func (f Fault) needsContents() bool {
	switch f.Code {
	case FaultMissing, FaultWrongKind, FaultSize, FaultContents, FaultUnreadable:
		return true
	}
	return false
}

func (f Fault) String() string {
	switch f.Code {
	case FaultMissing:
		return "missing"
	case FaultWrongKind:
		return "is a " + f.Found
	case FaultSize:
		return fmt.Sprintf("is %s bytes, not %s", f.Found, f.Expected)
	case FaultContents:
		return "contents changed"
	case FaultMode:
		return fmt.Sprintf("mode is %s, not %s", f.Found, f.Expected)
	case FaultOwner:
		return fmt.Sprintf("owner is %s, not %s", f.Found, f.Expected)
	case FaultTarget:
		return fmt.Sprintf("leads to %s, not %s", f.Found, f.Expected)
	}
	return "cannot be read: " + f.Found
}

// Issue is one thing in a tree that is not as its package has it.
type Issue struct {
	// Package is the package that has it.
	Package orbital.PackageName
	// Path is where it is, in the tree.
	Path string
	// Kind is what the package has there. Empty is a directory the package
	// has something in and does not list.
	Kind  Kind
	Fault Fault
}

// faultCodes is the kinds of fault, in their order.
var faultCodes = []FaultCode{FaultMissing, FaultWrongKind, FaultSize, FaultContents, FaultMode, FaultOwner, FaultTarget, FaultUnreadable}

// Compare orders issues by package, then path, then what the package has
// there, then the fault.
func (i Issue) Compare(other Issue) int {
	return cmp.Or(
		i.Package.Compare(other.Package),
		cmp.Compare(i.Path, other.Path),
		cmp.Compare(i.Kind.rank(), other.Kind.rank()),
		cmp.Compare(slices.Index(faultCodes, i.Fault.Code), slices.Index(faultCodes, other.Fault.Code)),
	)
}

func (i Issue) String() string {
	return fmt.Sprintf("%s: %s (%s)", i.Path, i.Fault, i.Package)
}

// Unrepaired is an issue that was not put right, and why.
type Unrepaired struct {
	Issue Issue
	Why   string
}

// Repaired is what a repair did.
type Repaired struct {
	// Repaired is the issues that were put right.
	Repaired []Issue
	// Unrepaired is those that were not.
	Unrepaired []Unrepaired
}

// Directories is what every package says of each directory that any lists:
// a directory that several packages list is as any one of them has it.
type Directories map[string][]*orbital.Dir

// DirectoriesOf returns the directories that manifests list.
func DirectoriesOf(manifests ...*orbital.Manifest) Directories {
	listed := Directories{}
	for _, manifest := range manifests {
		for _, action := range placed(manifest) {
			if dir, is := action.(*orbital.Dir); is {
				listed[dir.Path.String()] = append(listed[dir.Path.String()], dir)
			}
		}
	}
	return listed
}

func what(info fs.FileInfo) string {
	switch mode := info.Mode(); {
	case mode.IsDir():
		return "directory"
	case mode.IsRegular():
		return "file"
	case mode&fs.ModeSymlink != 0:
		return "symlink"
	}
	return "special file"
}

// bitsOf returns the permissions of what is there, as the system has them.
func bitsOf(info fs.FileInfo) uint32 {
	if stat, is := info.Sys().(*syscall.Stat_t); is {
		return uint32(stat.Mode) & 0o7777
	}
	return uint32(info.Mode().Perm())
}

// modeFor returns the permissions that are looked at: all of them in a tree
// that root owns, and without set-user-id, set-group-id and sticky in any
// other, where they are not applied.
func modeFor(mode orbital.Mode, owners Owners) uint32 {
	if owners != nil {
		return uint32(mode) & 0o7777
	}
	return uint32(mode) & 0o777
}

func octal(bits uint32) string { return fmt.Sprintf("%04o", bits) }

// ownerFault returns the fault where what is at a place does not belong to
// who the package says, where that is looked at.
func ownerFault(info fs.FileInfo, action orbital.Action, owners Owners) (Fault, bool) {
	if owners == nil {
		return Fault{}, false
	}
	stat, is := info.Sys().(*syscall.Stat_t)
	if !is {
		return Fault{}, false
	}
	owner, group := ownerAndGroup(action)
	uid, gid, err := ids(owners, owner, group)
	if err == nil && uint32(uid) == stat.Uid && uint32(gid) == stat.Gid {
		return Fault{}, false
	}
	return Fault{
		Code:     FaultOwner,
		Expected: owner.String() + ":" + group.String(),
		Found:    fmt.Sprintf("%d:%d", stat.Uid, stat.Gid),
	}, true
}

// nothingThere reports whether an error says nothing is there: there is nothing, or
// what is above it is no directory.
func nothingThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// VerifyFiles looks at what the package of manifest has in the tree at
// root, and gives every way it is not as the package has it. Nothing is
// changed.
//
// With owners, who each thing belongs to is looked at, and its permissions
// whole: that is for a tree that root owns. listed is what every installed
// package says of the directories any lists.
//
// What cannot be read is an issue, and no error. The issues are in the
// order of their paths.
func VerifyFiles(root string, manifest *orbital.Manifest, owners Owners, listed Directories) []Issue {
	name := manifest.Header().PackageName()
	var issues []Issue
	issue := func(path string, kind Kind, fault Fault) {
		issues = append(issues, Issue{Package: name, Path: path, Kind: kind, Fault: fault})
	}
	for _, above := range unlisted(manifest) {
		// through a symlink: one that leads to a directory is one
		info, err := os.Stat(filepath.Join(root, above))
		switch {
		case err == nil && info.IsDir():
		case err == nil:
			issue(above, "", Fault{Code: FaultWrongKind, Found: what(info)})
		case nothingThere(err):
			issue(above, "", Fault{Code: FaultMissing})
		default:
			issue(above, "", Fault{Code: FaultUnreadable, Found: err.Error()})
		}
	}
	for _, action := range placed(manifest) {
		treePath, kind, ok := kindOf(action)
		if !ok {
			continue
		}
		path := treePath.String()
		place := filepath.Join(root, path)
		info, err := os.Lstat(place)
		if err != nil {
			if nothingThere(err) {
				issue(path, kind, Fault{Code: FaultMissing})
			} else {
				issue(path, kind, Fault{Code: FaultUnreadable, Found: err.Error()})
			}
			continue
		}
		is := bitsOf(info)
		masked := is
		if owners == nil {
			masked = is & 0o777
		}
		switch a := action.(type) {
		case *orbital.Dir:
			if !info.IsDir() {
				issue(path, kind, Fault{Code: FaultWrongKind, Found: what(info)})
				continue
			}
			// as any package that lists it has it
			any := listed[path]
			if len(any) == 0 {
				any = []*orbital.Dir{a}
			}
			if !slices.ContainsFunc(any, func(one *orbital.Dir) bool { return modeFor(one.Mode, owners) == masked }) {
				issue(path, kind, Fault{Code: FaultMode, Expected: octal(modeFor(a.Mode, owners)), Found: octal(masked)})
			}
			belongs := slices.ContainsFunc(any, func(one *orbital.Dir) bool {
				_, differs := ownerFault(info, one, owners)
				return !differs
			})
			if fault, differs := ownerFault(info, action, owners); differs && !belongs {
				issue(path, kind, fault)
			}
		case *orbital.File:
			if !info.Mode().IsRegular() {
				issue(path, kind, Fault{Code: FaultWrongKind, Found: what(info)})
				continue
			}
			if uint64(info.Size()) != a.Size {
				issue(path, kind, Fault{Code: FaultSize, Expected: fmt.Sprint(a.Size), Found: fmt.Sprint(info.Size())})
			} else if digest, err := digestOf(place); err != nil {
				issue(path, kind, Fault{Code: FaultUnreadable, Found: err.Error()})
			} else if digest != a.Digest {
				issue(path, kind, Fault{Code: FaultContents})
			}
			if expected := modeFor(a.Mode, owners); expected != masked {
				issue(path, kind, Fault{Code: FaultMode, Expected: octal(expected), Found: octal(masked)})
			}
			if fault, differs := ownerFault(info, action, owners); differs {
				issue(path, kind, fault)
			}
		case *orbital.SymLink:
			if info.Mode()&fs.ModeSymlink == 0 {
				issue(path, kind, Fault{Code: FaultWrongKind, Found: what(info)})
				continue
			}
			leads, err := os.Readlink(place)
			switch {
			case err != nil:
				issue(path, kind, Fault{Code: FaultUnreadable, Found: err.Error()})
			case leads != a.Target.String():
				issue(path, kind, Fault{Code: FaultTarget, Expected: a.Target.String(), Found: leads})
			}
			if fault, differs := ownerFault(info, action, owners); differs {
				issue(path, kind, fault)
			}
		}
	}
	// in the order of the paths, and the faults of one path in the order
	// they were looked for
	slices.SortStableFunc(issues, func(a, b Issue) int { return cmp.Compare(a.Path, b.Path) })
	return issues
}

func digestOf(place string) (opki.Digest, error) {
	file, err := os.Open(place)
	if err != nil {
		return opki.Digest{}, err
	}
	defer file.Close()
	return opki.DigestReader(file)
}

func ownAs(place string, action orbital.Action, owners Owners) error {
	if owners == nil {
		return nil
	}
	owner, group := ownerAndGroup(action)
	uid, gid, err := ids(owners, owner, group)
	if err != nil {
		return err
	}
	// on the thing itself, and never on what a symlink leads to
	if err := os.Lchown(place, uid, gid); err != nil {
		return ioAt(place, err)
	}
	return nil
}

// above makes the directories above place that are not there, as ones no
// package lists are made.
func above(root, place string) error {
	var missing []string
	for at := filepath.Dir(place); at != root && at != "." && at != "/"; at = filepath.Dir(at) {
		if _, err := os.Stat(at); err == nil {
			break
		}
		missing = append(missing, at)
	}
	for _, dir := range slices.Backward(missing) {
		if err := os.Mkdir(dir, unlistedDir); err != nil {
			return ioAt(dir, err)
		}
		if err := chmod(dir, unlistedDir); err != nil {
			return err
		}
	}
	return nil
}

// clear takes what is at place away where it is not what is to be there, so
// that something can be made: a directory goes only if it is empty.
func clear(place string) error {
	info, err := os.Lstat(place)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		if os.Remove(place) != nil {
			return inTheWay(place, "a directory with something in it is there")
		}
		return nil
	}
	if err := os.Remove(place); err != nil {
		return ioAt(place, err)
	}
	return nil
}

func isDir(place string) bool {
	info, err := os.Lstat(place)
	return err == nil && info.IsDir()
}

func repairDir(root string, dir *orbital.Dir, owners Owners) error {
	place := filepath.Join(root, dir.Path.String())
	if !isDir(place) {
		if err := clear(place); err != nil {
			return err
		}
		if err := above(root, place); err != nil {
			return err
		}
		if err := os.Mkdir(place, 0o700); err != nil {
			return ioAt(place, err)
		}
	}
	if err := ownAs(place, dir, owners); err != nil {
		return err
	}
	return chmod(place, modeFor(dir.Mode, owners))
}

func repairLink(root string, link *orbital.SymLink, owners Owners) error {
	place := filepath.Join(root, link.Path.String())
	if err := above(root, place); err != nil {
		return err
	}
	if isDir(place) {
		if err := clear(place); err != nil {
			return err
		}
	}
	staged := beside(place)
	if err := os.Symlink(link.Target.String(), staged); err != nil {
		return ioAt(staged, err)
	}
	if err := ownAs(staged, link, owners); err != nil {
		os.Remove(staged)
		return err
	}
	return put(staged, place)
}

// repairAbout puts a file's owner and permissions right where it is.
func repairAbout(root string, file *orbital.File, owners Owners) error {
	place := filepath.Join(root, file.Path.String())
	// the owner first: changing it takes the bits away
	if err := ownAs(place, file, owners); err != nil {
		return err
	}
	return chmod(place, modeFor(file.Mode, owners))
}

// repairFile writes a file again, from the package's contents.
func repairFile(root string, file *orbital.File, contents Contents, owners Owners) error {
	place := filepath.Join(root, file.Path.String())
	if err := above(root, place); err != nil {
		return err
	}
	if isDir(place) {
		if err := clear(place); err != nil {
			return err
		}
	}
	staged := beside(place)
	written := func() error {
		out, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return ioAt(staged, err)
		}
		if err := contents.WriteFile(file, out); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return ioAt(staged, err)
		}
		if err := ownAs(staged, file, owners); err != nil {
			return err
		}
		return chmod(staged, modeFor(file.Mode, owners))
	}()
	if written != nil {
		os.Remove(staged)
		return written
	}
	return put(staged, place)
}

// writtenByTemplate is why what a template wrote is not put right by what
// puts a package's own files right.
const writtenByTemplate = "it is written by a template: configure the tree to write it again"

// RepairFiles puts right the issues of the package of manifest in the tree
// at root: each is one [VerifyFiles] gave for it.
//
// A file whose contents are to be written again is taken from contents,
// which is asked for the first time one is needed, and not at all where none
// is: it gives the package's contents, or an error that says why there are
// none. A file that only belongs to the wrong owner, or has the wrong
// permissions, is put right where it is.
//
// One thing that cannot be put right does not stop the rest: it is given
// back with why.
func RepairFiles(root string, manifest *orbital.Manifest, issues []Issue, contents func() (Contents, error), owners Owners) Repaired {
	var done Repaired
	// by path, outermost first: what is above something is there before it
	byPath := map[string][]Issue{}
	var paths []string
	for _, issue := range issues {
		if _, seen := byPath[issue.Path]; !seen {
			paths = append(paths, issue.Path)
		}
		byPath[issue.Path] = append(byPath[issue.Path], issue)
	}
	slices.Sort(paths)
	actions := map[string]orbital.Action{}
	for _, action := range placed(manifest) {
		if path, ok := orbital.PathOf(action); ok {
			actions[path.String()] = action
		}
	}
	// asked for once, and what it gave kept
	var got Contents
	var none error
	asked := false
	for _, path := range paths {
		// What a template wrote is in no archive, and is not put right from
		// one: it is written again by configuring the package. Said here,
		// so that what is at its path is not taken for a directory the
		// package does not list.
		if slices.ContainsFunc(byPath[path], func(issue Issue) bool { return issue.Kind == KindTemplate }) {
			for _, issue := range byPath[path] {
				done.Unrepaired = append(done.Unrepaired, Unrepaired{Issue: issue, Why: writtenByTemplate})
			}
			continue
		}
		var err error
		switch a := actions[path].(type) {
		case *orbital.Dir:
			err = repairDir(root, a, owners)
		case *orbital.SymLink:
			err = repairLink(root, a, owners)
		case *orbital.File:
			if !slices.ContainsFunc(byPath[path], func(issue Issue) bool { return issue.Fault.needsContents() }) {
				err = repairAbout(root, a, owners)
				break
			}
			if !asked {
				got, none = contents()
				asked = true
			}
			if none != nil {
				err = none
			} else {
				err = repairFile(root, a, got, owners)
			}
		default:
			// a directory the package has something in and does not list
			place := filepath.Join(root, path)
			if info, statErr := os.Stat(place); statErr != nil || !info.IsDir() {
				if err = clear(place); err == nil {
					err = above(root, place)
				}
				if err == nil {
					if mkErr := os.Mkdir(place, unlistedDir); mkErr != nil {
						err = ioAt(place, mkErr)
					} else {
						err = chmod(place, unlistedDir)
					}
				}
			}
		}
		for _, issue := range byPath[path] {
			if err == nil {
				done.Repaired = append(done.Repaired, issue)
			} else {
				done.Unrepaired = append(done.Unrepaired, Unrepaired{Issue: issue, Why: err.Error()})
			}
		}
	}
	return done
}

// Verify looks at every installed package, or at those names names, against
// what the tree's database says each has, and gives every way the tree is
// not that. Nothing is changed, and a tree that was opened to read is
// enough.
//
// What a package's templates wrote when the tree was configured is looked at
// too, against what was recorded as written: one that is gone is missing,
// one that is no file is wrong-kind, and one that is not what was written is
// contents, each of the kind [KindTemplate]. The issues are in the order of
// their packages, and then of their paths.
//
// It fails with [orbital.CodeNotInstalled] for a name that names nothing
// installed.
func (t *Tree) Verify(names ...orbital.PackageName) ([]Issue, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	installed, err := state.Installed()
	if err != nil {
		return nil, err
	}
	var manifests []*orbital.Manifest
	for _, one := range installed {
		record, err := state.Get(one.Header.PackageName())
		if err != nil {
			return nil, err
		}
		if record != nil {
			manifests = append(manifests, record.Manifest)
		}
	}
	slices.SortFunc(manifests, func(a, b *orbital.Manifest) int {
		return cmp.Compare(a.Header().PackageName().String(), b.Header().PackageName().String())
	})
	for _, name := range names {
		if !slices.ContainsFunc(manifests, func(m *orbital.Manifest) bool { return m.Header().PackageName() == name }) {
			return nil, errorf(orbital.CodeNotInstalled, "%s is not installed", name)
		}
	}
	owners, err := t.owners()
	if err != nil {
		return nil, err
	}
	listed := DirectoriesOf(manifests...)
	issues := []Issue{}
	for _, manifest := range manifests {
		if len(names) == 0 || slices.Contains(names, manifest.Header().PackageName()) {
			issues = append(issues, VerifyFiles(t.root, manifest, owners, listed)...)
		}
	}
	// and what their templates wrote when the tree was configured, which is
	// held to what was written and not to an archive
	faults, err := renderedFaults(t.root, state)
	if err != nil {
		return nil, err
	}
	for _, one := range faults {
		if len(names) != 0 && !slices.Contains(names, one.Rendered.Package) {
			continue
		}
		fault := Fault{Code: FaultContents}
		switch one.Fault {
		case RenderedMissing:
			fault = Fault{Code: FaultMissing}
		case RenderedNotAFile:
			fault = Fault{Code: FaultWrongKind, Found: one.Found}
		}
		issues = append(issues, Issue{Package: one.Rendered.Package, Path: one.Rendered.Path.String(), Kind: KindTemplate, Fault: fault})
	}
	slices.SortStableFunc(issues, Issue.Compare)
	return issues, nil
}

// Repair puts right the issues, which [Tree.Verify] gave. contents gives the
// contents of a package's files, or an error that says why there are none:
// it is asked only for a package that has a file to write again.
//
// Nothing of what is installed changes, so no transaction records it.
//
// What a template wrote is written again by evaluating the template, which
// is not done here: an issue of the kind [KindTemplate] is given back as not
// put right, with that as why. engine.Orbital.Repair configures its package.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read, and
// with [orbital.CodeUnfinishedTransaction] while a transaction is not
// finished: what it has yet to do would be taken for what is wrong.
func (t *Tree) Repair(issues []Issue, contents func(manifest *orbital.Manifest) (Contents, error)) (Repaired, error) {
	var done Repaired
	if err := t.writable(); err != nil {
		return done, err
	}
	state, err := t.State()
	if err != nil {
		return done, err
	}
	defer state.Close()
	unfinished, err := state.Unfinished()
	if err != nil {
		return done, err
	}
	if unfinished != nil {
		return done, errorf(orbital.CodeUnfinishedTransaction, "transaction %s is unfinished", unfinished)
	}
	owners, err := t.owners()
	if err != nil {
		return done, err
	}
	byPackage := map[orbital.PackageName][]Issue{}
	var names []orbital.PackageName
	for _, issue := range issues {
		if _, seen := byPackage[issue.Package]; !seen {
			names = append(names, issue.Package)
		}
		byPackage[issue.Package] = append(byPackage[issue.Package], issue)
	}
	slices.SortFunc(names, func(a, b orbital.PackageName) int { return cmp.Compare(a.String(), b.String()) })
	for _, name := range names {
		var theirs []Issue
		for _, issue := range byPackage[name] {
			if issue.Kind == KindTemplate {
				done.Unrepaired = append(done.Unrepaired, Unrepaired{Issue: issue, Why: writtenByTemplate})
			} else {
				theirs = append(theirs, issue)
			}
		}
		if len(theirs) == 0 {
			continue
		}
		record, err := state.Get(name)
		if err != nil {
			return done, err
		}
		if record == nil {
			return done, errorf(orbital.CodeNotInstalled, "%s is not installed", name)
		}
		one := RepairFiles(t.root, record.Manifest, theirs, func() (Contents, error) {
			return contents(record.Manifest)
		}, owners)
		done.Repaired = append(done.Repaired, one.Repaired...)
		done.Unrepaired = append(done.Unrepaired, one.Unrepaired...)
	}
	return done, nil
}
