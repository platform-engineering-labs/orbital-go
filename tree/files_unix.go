//go:build unix

package tree

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
)

// Putting a package's directories, files and symlinks in a tree, and taking
// them out.
//
// A file is written beside where it goes and put in place whole, so that a
// program that is running is never half written over. Before anything is
// written, what is in the way is found, and so is a user or a group that the
// machine does not have.

// unlistedDir is the mode of a directory that a package has something in and
// no package lists.
const unlistedDir = 0o755

// Contents is where the contents of a package's files come from.
type Contents interface {
	// WriteFile writes the contents of file to out.
	WriteFile(file *orbital.File, out io.Writer) error
}

type archiveContents struct{ archive *archive.Archive }

func (a archiveContents) WriteFile(file *orbital.File, out io.Writer) error {
	return a.archive.ReadFile(file.Path, out)
}

// ContentsOf gives the files of an archive, each checked against its digest
// as it is written.
func ContentsOf(a *archive.Archive) Contents { return archiveContents{a} }

// Owners is which users and groups a machine has.
type Owners interface {
	// User returns the id of the user name, and whether there is one.
	User(name string) (uint32, bool, error)
	// Group returns the id of the group name, and whether there is one.
	Group(name string) (uint32, bool, error)
}

// MachineOwners is the users and groups of the machine this is run on.
type MachineOwners struct{}

func idOf(text string, err error, unknown bool) (uint32, bool, error) {
	if unknown {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, &orbital.Error{Code: orbital.CodeIO, Message: err.Error(), Err: err}
	}
	id, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return 0, false, nil
	}
	return uint32(id), true, nil
}

func (MachineOwners) User(name string) (uint32, bool, error) {
	found, err := user.Lookup(name)
	var unknown user.UnknownUserError
	if errors.As(err, &unknown) {
		return 0, false, nil
	}
	if err != nil {
		return idOf("", err, false)
	}
	return idOf(found.Uid, nil, false)
}

func (MachineOwners) Group(name string) (uint32, bool, error) {
	found, err := user.LookupGroup(name)
	var unknown user.UnknownGroupError
	if errors.As(err, &unknown) {
		return 0, false, nil
	}
	if err != nil {
		return idOf("", err, false)
	}
	return idOf(found.Gid, nil, false)
}

// GroupOn returns the group that a package's group name is on a machine of
// the operating system os: on a Mac, which has no group root, that is admin.
func GroupOn(os orbital.OS, name string) string {
	if os == orbital.Darwin && name == "root" {
		return "admin"
	}
	return name
}

// host is the operating system this is run on, where that changes what a
// group is.
func host() orbital.OS {
	if runtime.GOOS == "darwin" {
		return orbital.Darwin
	}
	return orbital.Linux
}

func inTheWay(place, why string) error {
	return errorf(orbital.CodeInTheWay, "%s: %s", place, why)
}

// ids returns the user and group of something a package has, as ids.
func ids(owners Owners, owner, group orbital.Owner) (int, int, error) {
	uid, has, err := owners.User(owner.String())
	if err != nil {
		return 0, 0, err
	}
	if !has {
		return 0, 0, errorf(orbital.CodeNoSuchOwner, "user %q does not exist on this system", owner)
	}
	named := GroupOn(host(), group.String())
	gid, has, err := owners.Group(named)
	if err != nil {
		return 0, 0, err
	}
	if !has {
		return 0, 0, errorf(orbital.CodeNoSuchOwner, "group %q does not exist on this system", named)
	}
	return int(uid), int(gid), nil
}

func ownerAndGroup(action orbital.Action) (orbital.Owner, orbital.Owner) {
	switch a := action.(type) {
	case *orbital.Dir:
		return a.Owner, a.Group
	case *orbital.File:
		return a.Owner, a.Group
	case *orbital.SymLink:
		return a.Owner, a.Group
	}
	return "", ""
}

// placed returns what a package puts in a tree when it is installed: its
// directories, files and symlinks. A template is written when a tree is
// configured, and is none of these.
func placed(manifest *orbital.Manifest) []orbital.Action {
	var out []orbital.Action
	for _, action := range manifest.Contents() {
		if _, isTemplate := action.(*orbital.Template); !isTemplate {
			out = append(out, action)
		}
	}
	return out
}

// unlisted returns the directories a manifest has something in and does not
// list, outermost first.
func unlisted(manifest *orbital.Manifest) []string {
	paths := pathsAmong(placed(manifest))
	var above []string
	for path, kind := range paths {
		if kind == "" {
			above = append(above, path)
		}
	}
	slices.Sort(above)
	return above
}

// CheckFiles finds what would stop the package of manifest from being put in
// the tree at root, and changes nothing. With owners, the users and groups
// the package names are looked for too: that is for a tree that root owns,
// where they are applied.
//
// It fails with [orbital.CodeInTheWay] where a file or a symlink is to go
// and there is a directory with something in it, and where a directory that
// the package does not list is something else, and with
// [orbital.CodeNoSuchOwner] for a user or a group the machine does not have.
func CheckFiles(root string, manifest *orbital.Manifest, owners Owners) error {
	// A directory the package lists takes the place of a file or a symlink
	// that is there: nothing beneath it is there to be in the way.
	var replaced []string
	for _, action := range placed(manifest) {
		if _, isDir := action.(*orbital.Dir); !isDir {
			continue
		}
		path, _ := orbital.PathOf(action)
		if info, err := os.Lstat(filepath.Join(root, path.String())); err == nil && !info.IsDir() {
			replaced = append(replaced, path.String())
		}
	}
	for _, above := range unlisted(manifest) {
		if slices.ContainsFunc(replaced, func(listed string) bool { return strings.HasPrefix(above, listed+"/") }) {
			continue
		}
		place := filepath.Join(root, above)
		// through a symlink: one that leads to a directory is one
		info, err := os.Stat(place)
		switch {
		case err == nil && !info.IsDir():
			return inTheWay(place, "not a directory, but the package installs files inside it")
		case errors.Is(err, fs.ErrNotExist):
			// a symlink that leads nowhere
			if _, err := os.Lstat(place); err == nil {
				return inTheWay(place, "not a directory, but the package installs files inside it")
			}
		case err != nil:
			return ioAt(place, err)
		}
	}
	for _, action := range placed(manifest) {
		path, _ := orbital.PathOf(action)
		place := filepath.Join(root, path.String())
		if _, dir := action.(*orbital.Dir); !dir {
			if info, err := os.Lstat(place); err == nil && info.IsDir() {
				entries, err := os.ReadDir(place)
				if err != nil {
					return ioAt(place, err)
				}
				if len(entries) > 0 {
					return inTheWay(place, "non-empty directory, but the package installs a file or symlink there")
				}
			}
		}
		if owners != nil {
			owner, group := ownerAndGroup(action)
			if _, _, err := ids(owners, owner, group); err != nil {
				return err
			}
		}
	}
	return nil
}

var staged atomic.Uint64

// beside returns a name beside place that nothing has, for what is put in
// its place once it is whole.
func beside(place string) string {
	name := fmt.Sprintf(".ops-%d-%d-%d", os.Getpid(), staged.Add(1), time.Now().Nanosecond())
	return filepath.Join(filepath.Dir(place), name)
}

// put puts what is at staged at place, in the place of what is there.
func put(staged, place string) error {
	// a directory is not replaced by a rename: it is empty, which was
	// looked at before anything was written
	if info, err := os.Lstat(place); err == nil && info.IsDir() {
		if err := os.Remove(place); err != nil {
			return ioAt(place, err)
		}
	}
	if err := os.Rename(staged, place); err != nil {
		os.Remove(staged)
		return ioAt(place, err)
	}
	return nil
}

func chmod(place string, mode uint32) error {
	// the system's own, which takes the bits as they are
	if err := syscall.Chmod(place, mode); err != nil {
		return ioAt(place, err)
	}
	return nil
}

// InstallFiles puts the directories, files and symlinks of the package of
// manifest in the tree at root, with the files' contents from contents.
//
// With owners, each is given the user and group the package names, and its
// mode whole. That is for a tree that root owns. Without, everything is
// whoever runs this, and a mode is applied without its set-user-id,
// set-group-id and sticky bits.
//
// What a package has takes the place of a file or a symlink that is there. A
// directory that is there stays, and is given the package's mode.
//
// It fails as [CheckFiles] does, before anything is written. After that, on
// an error, what was written so far stays.
func InstallFiles(root string, manifest *orbital.Manifest, contents Contents, owners Owners) error {
	if err := CheckFiles(root, manifest, owners); err != nil {
		return err
	}
	modeOf := func(mode orbital.Mode) uint32 {
		if owners != nil {
			return uint32(mode) & 0o7777
		}
		return uint32(mode) & 0o777
	}
	own := func(place string, action orbital.Action) error {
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

	notListed := unlisted(manifest)
	// A directory's mode is set last, innermost first: one that cannot be
	// written to would keep its own contents out.
	type directory struct {
		place string
		mode  uint32
	}
	var directories []directory
	for _, action := range placed(manifest) {
		path, _ := orbital.PathOf(action)
		// The directories it is in that the package does not list are made
		// as it is come to, outermost first: what is listed above them is
		// there by then, since the contents are in the order of their paths.
		text := path.String()
		for at := strings.Index(text, "/"); at >= 0; {
			above := text[:at]
			if slices.Contains(notListed, above) {
				place := filepath.Join(root, above)
				if _, err := os.Stat(place); err != nil {
					if err := os.Mkdir(place, unlistedDir); err != nil {
						return ioAt(place, err)
					}
					if err := chmod(place, unlistedDir); err != nil {
						return err
					}
				}
			}
			next := strings.Index(text[at+1:], "/")
			if next < 0 {
				break
			}
			at += 1 + next
		}
		place := filepath.Join(root, text)
		switch a := action.(type) {
		case *orbital.Dir:
			info, err := os.Lstat(place)
			if err == nil && !info.IsDir() {
				if err := os.Remove(place); err != nil {
					return ioAt(place, err)
				}
			}
			if err != nil || !info.IsDir() {
				if err := os.Mkdir(place, 0o700); err != nil {
					return ioAt(place, err)
				}
			}
			// so that it can be written in, whatever it was: what it lets
			// others do is left as it is until its own mode is set, since a
			// directory that is there may be in use
			now, err := os.Stat(place)
			if err != nil {
				return ioAt(place, err)
			}
			if err := chmod(place, uint32(now.Mode().Perm())|0o700); err != nil {
				return err
			}
			if err := own(place, action); err != nil {
				return err
			}
			directories = append(directories, directory{place, modeOf(a.Mode)})
		case *orbital.File:
			staged := beside(place)
			written := func() error {
				out, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					return ioAt(staged, err)
				}
				if err := contents.WriteFile(a, out); err != nil {
					out.Close()
					return err
				}
				if err := out.Close(); err != nil {
					return ioAt(staged, err)
				}
				// the owner first: changing it takes the bits away
				if err := own(staged, action); err != nil {
					return err
				}
				return chmod(staged, modeOf(a.Mode))
			}()
			if written != nil {
				os.Remove(staged)
				return written
			}
			if err := put(staged, place); err != nil {
				return err
			}
		case *orbital.SymLink:
			staged := beside(place)
			if err := os.Symlink(a.Target.String(), staged); err != nil {
				return ioAt(staged, err)
			}
			if err := own(staged, action); err != nil {
				os.Remove(staged)
				return err
			}
			if err := put(staged, place); err != nil {
				return err
			}
		}
	}
	for _, directory := range slices.Backward(directories) {
		if err := chmod(directory.place, directory.mode); err != nil {
			return err
		}
	}
	return nil
}

// RemoveFiles takes the directories, files and symlinks of the package of
// manifest out of the tree at root, apart from each path that keep says
// stays: one that another package has, or that a newer version of this one
// has.
//
// A file or a symlink is deleted whatever it now holds. A directory goes
// only if it is empty, and so does a directory the package has something in
// and does not list. What is not there any more is no error.
func RemoveFiles(root string, manifest *orbital.Manifest, keep func(path string) (bool, error)) error {
	var directories []string
	for path, kind := range pathsAmong(placed(manifest)) {
		if kind == "" || kind == KindDir {
			directories = append(directories, path)
			continue
		}
		kept, err := keep(path)
		if err != nil {
			return err
		}
		if kept {
			continue
		}
		place := filepath.Join(root, path)
		// a directory there is not what the package put there
		if info, err := os.Lstat(place); err != nil || info.IsDir() {
			continue
		}
		if err := os.Remove(place); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return ioAt(place, err)
		}
	}
	// innermost first
	slices.Sort(directories)
	for _, path := range slices.Backward(directories) {
		kept, err := keep(path)
		if err != nil {
			return err
		}
		if kept {
			continue
		}
		place := filepath.Join(root, path)
		// a symlink to a directory is not one, and is left
		err = syscall.Rmdir(place)
		switch {
		case err == nil, errors.Is(err, fs.ErrNotExist),
			errors.Is(err, syscall.ENOTEMPTY), errors.Is(err, syscall.EEXIST), errors.Is(err, syscall.ENOTDIR):
		default:
			return ioAt(place, err)
		}
	}
	return nil
}
