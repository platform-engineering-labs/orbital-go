//go:build unix

package tree

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// What is written when a tree is configured: the files that a package's
// templates write, which are the package's and are in no archive.

// RenderedFaultCode is how a file is not as it was written.
type RenderedFaultCode string

const (
	// RenderedMissing: nothing is there.
	RenderedMissing RenderedFaultCode = "missing"
	// RenderedNotAFile: something that is no file is there.
	RenderedNotAFile RenderedFaultCode = "not-a-file"
	// RenderedContents: what is there is not what was written.
	RenderedContents RenderedFaultCode = "contents"
)

// RenderedFault is a file that is not as it was written: see
// [Tree.RenderedFaults].
type RenderedFault struct {
	// Rendered is the file, as it was recorded.
	Rendered Rendered
	Fault    RenderedFaultCode
	// Found is what is there, for [RenderedNotAFile].
	Found string
}

// Rendering is what a template came to: the template, and the text that is
// written where it says.
type Rendering struct {
	Template *orbital.Template
	Text     []byte
}

// sameAt reports whether a file is at place and holds text.
func sameAt(place string, text []byte) bool {
	found, err := os.Lstat(place)
	if err != nil || !found.Mode().IsRegular() {
		return false
	}
	there, err := os.ReadFile(place)
	return err == nil && bytes.Equal(there, text)
}

// WriteRendered writes what the templates of an installed package came to,
// each in the place it says, and records what was written. It returns
// whether each was not there as it is now, in the order they were given.
//
//   - Each is put in place whole, in the place of what was there: one that
//     was changed by hand is written over.
//   - It is given the mode its template says, and in a tree that root owns
//     the user and group too. In any other it is whoever runs this, and its
//     mode is without its set-user-id, set-group-id and sticky bits, as a
//     package's file is.
//   - What the package's templates wrote before and write no more is
//     removed.
//
// Before anything is written, it fails with [orbital.CodeReadOnly] if the
// tree was opened to read; with [orbital.CodeNotInstalled] if the package is
// not installed; and with [orbital.CodeInvalidTree] where a path is one
// another package has, or another package's template wrote, or is inside the
// tree's own directory.
func (t *Tree) WriteRendered(name orbital.PackageName, written []Rendering) ([]bool, error) {
	if err := t.writable(); err != nil {
		return nil, err
	}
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
		return nil, notInstalled(name)
	}
	apart := []orbital.PackageName{name}
	before, err := state.Rendered()
	if err != nil {
		return nil, err
	}
	for _, one := range written {
		path := one.Template.Path.String()
		refused := func(why string) error {
			return errorf(orbital.CodeInvalidTree, "invalid tree: %s cannot be written: %s", path, why)
		}
		if path == DataDir || strings.HasPrefix(path, DataDir+"/") {
			return nil, refused("it is in the tree's own directory")
		}
		needed, err := state.Needs(path, apart)
		if err != nil {
			return nil, err
		}
		if needed {
			return nil, refused("another package has it")
		}
		if slices.ContainsFunc(before, func(was Rendered) bool { return was.Path == one.Template.Path && was.Package != name }) {
			return nil, refused("another package's template wrote it")
		}
		// What would stop it being written is looked for before any is
		// written: a directory where it is to be, and something that is no
		// directory above it.
		place := filepath.Join(t.root, path)
		if found, err := os.Lstat(place); err == nil && found.IsDir() {
			return nil, refused("a directory is there")
		}
		for above := filepath.Dir(path); above != "." && above != "/"; above = filepath.Dir(above) {
			at := filepath.Join(t.root, above)
			if found, err := os.Stat(at); err == nil && !found.IsDir() {
				return nil, refused(at + " is above it, and is not a directory")
			}
		}
	}
	owners, err := t.owners()
	if err != nil {
		return nil, err
	}
	changed := make([]bool, 0, len(written))
	recorded := make([]Rendered, 0, len(written))
	for _, one := range written {
		template := one.Template
		place := filepath.Join(t.root, template.Path.String())
		changed = append(changed, !sameAt(place, one.Text))
		if err := os.MkdirAll(filepath.Dir(place), 0o755); err != nil {
			return nil, ioAt(filepath.Dir(place), err)
		}
		staged := beside(place)
		done := func() error {
			// a new file: nothing that is already there is written through
			out, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return ioAt(staged, err)
			}
			if _, err := out.Write(one.Text); err != nil {
				out.Close()
				return ioAt(staged, err)
			}
			if err := out.Close(); err != nil {
				return ioAt(staged, err)
			}
			// the owner first: changing it takes the bits away
			bits := uint32(template.Mode) & 0o777
			if owners != nil {
				uid, gid, err := ids(owners, template.Owner, template.Group)
				if err != nil {
					return err
				}
				if err := os.Lchown(staged, uid, gid); err != nil {
					return ioAt(staged, err)
				}
				bits = uint32(template.Mode) & 0o7777
			}
			return chmod(staged, bits)
		}()
		if done != nil {
			os.Remove(staged)
			return nil, done
		}
		if err := put(staged, place); err != nil {
			return nil, err
		}
		recorded = append(recorded, Rendered{Path: template.Path, Package: name, Name: template.Name, Digest: opki.DigestOf(one.Text)})
	}
	// what it wrote before and writes no more goes
	for _, was := range before {
		if was.Package != name || slices.ContainsFunc(written, func(one Rendering) bool { return one.Template.Path == was.Path }) {
			continue
		}
		if err := removeWritten(filepath.Join(t.root, was.Path.String())); err != nil {
			return nil, err
		}
	}
	if err := state.SetRendered(name, recorded); err != nil {
		return nil, err
	}
	return changed, nil
}

// RenderedFaults returns what is wrong with what was written when the tree
// was configured: each file that is not there, or is not what was written,
// with the package whose template wrote it and the template's name.
func (t *Tree) RenderedFaults() ([]RenderedFault, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	return renderedFaults(t.root, state)
}

func renderedFaults(root string, state *State) ([]RenderedFault, error) {
	rendered, err := state.Rendered()
	if err != nil {
		return nil, err
	}
	var faults []RenderedFault
	for _, was := range rendered {
		place := filepath.Join(root, was.Path.String())
		found, err := os.Lstat(place)
		switch {
		case err != nil:
			faults = append(faults, RenderedFault{Rendered: was, Fault: RenderedMissing})
		case !found.Mode().IsRegular():
			faults = append(faults, RenderedFault{Rendered: was, Fault: RenderedNotAFile, Found: what(found)})
		default:
			if digest, ok := digestAt(place); !ok || digest != was.Digest {
				faults = append(faults, RenderedFault{Rendered: was, Fault: RenderedContents})
			}
		}
	}
	return faults, nil
}

// digestAt returns the digest of the file at place, and whether it could be
// read.
func digestAt(place string) (opki.Digest, bool) {
	file, err := os.Open(place)
	if err != nil {
		return opki.Digest{}, false
	}
	defer file.Close()
	digest, err := opki.DigestReader(file)
	return digest, err == nil
}

// removeWritten removes the file at place, if one is there: a directory is
// left, since it is not what was written.
func removeWritten(place string) error {
	found, err := os.Lstat(place)
	if err != nil || found.IsDir() {
		return nil
	}
	if err := os.Remove(place); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ioAt(place, err)
	}
	return nil
}

// removeRendered removes what the templates of the package name wrote, as
// state has it, apart from the paths of stays.
func removeRendered(root string, state *State, name orbital.PackageName, stays map[orbital.TreePath]bool) error {
	rendered, err := state.Rendered()
	if err != nil {
		return err
	}
	for _, was := range rendered {
		if was.Package == name && !stays[was.Path] {
			if err := removeWritten(filepath.Join(root, was.Path.String())); err != nil {
				return err
			}
		}
	}
	return nil
}
