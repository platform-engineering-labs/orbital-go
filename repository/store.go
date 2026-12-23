package repository

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// A store holds objects under keys: paths from the repository's root, with /
// between their parts.
//
// Most objects are written once and never again: an archive has its version
// and build time in its name, and the marker is empty. Those are read and
// written plainly. Metadata is the one object that changes, and for it a
// store says which version it has, as a Tag, so that metadata that has not
// changed is not fetched again, and so that it is written only if it is as it
// was read. That is what lets two publishers change a repository without a
// lock that both must hold.

// Tag is which version of an object a store has. Two tags of one object are
// equal only if its contents are the same.
type Tag string

// Got is what getting an object gave.
type Got int

const (
	// Missing: there is no object under the key.
	Missing Got = iota
	// Unchanged: the object is the version that is known, and was not read.
	Unchanged
	// Found: the object was read.
	Found
)

// When is the condition an object that changes is written on: Absent, or
// Is(tag).
type When struct {
	absent bool
	is     Tag
}

// Absent is only if there is no object under the key.
var Absent = When{absent: true}

// Is is only if the object under the key is this version.
func Is(tag Tag) When { return When{is: tag} }

// TagOf returns the version a condition names, or "" for [Absent]. It is for
// what implements a [Store].
func TagOf(when When) Tag { return when.is }

// Said reports whether the tag says a version. A store that does not say
// which version an object is gives "".
func (t Tag) Said() bool { return t != "" }

// Wrote is what writing an object on a condition did.
type Wrote int

const (
	// Conflict is that the condition did not hold, and nothing was written.
	Conflict Wrote = iota
	// Written is that the condition held, and the object was written.
	Written
)

// SizeState is whether an object is there, and whether its size is known.
type SizeState int

const (
	// SizeMissing is that there is no object under the key.
	SizeMissing SizeState = iota
	// SizeKnown is that the object is there, and Bytes is its size, which
	// may be none.
	SizeKnown
	// SizeUnknown is that the object is there, and the store does not say
	// how big it is.
	SizeUnknown
)

// Size is the size of an object.
type Size struct {
	State SizeState
	// Bytes is the size, where State is SizeKnown.
	Bytes uint64
}

// Object is an object as a listing has it.
type Object struct {
	Key  ObjectKey
	Size uint64
	// Modified is when it was last written.
	Modified time.Time
}

// Source is a store that is read.
type Source interface {
	// Read writes the object under key to to, and reports whether there is
	// one.
	Read(key ObjectKey, to io.Writer) (bool, error)
	// ReadVersioned writes the object under key to to, and says which
	// version it is. With known, an object that is that version is not
	// read. This is for an object that changes: metadata. An archive is
	// read with Read, which does no more than stream it.
	//
	// The tag of what was found is "" where the store does not say which
	// version it is: see [Tag.Said]. Such an object is read each time, and
	// is not written on a condition.
	ReadVersioned(key ObjectKey, known *Tag, to io.Writer) (Got, Tag, error)
	// Size says whether there is an object under key, and its size.
	Size(key ObjectKey) (Size, error)
}

// Store is a store that is read and written.
type Store interface {
	Source
	// Write writes the file at from under key, whatever is there.
	Write(key ObjectKey, from string) error
	// WriteIf writes the file at from under key if when holds, and says
	// whether it did. This is for an object that changes: metadata. The
	// version it then is is not said: whoever wants it reads it.
	WriteIf(key ObjectKey, from string, when When) (Wrote, error)
	// Delete deletes the object under key. One that is not there is no
	// error.
	Delete(key ObjectKey) error
	// List returns the objects whose keys start with prefix, in the order
	// of their keys.
	List(prefix Prefix) ([]Object, error)
}

// lockName is the name of the file a directory's writers lock. It is never
// an object.
const lockName = ".lock"

// FsStore is a repository in a directory.
//
// The version of an object that changes is the digest of its contents, and
// it is written while a lock on its directory is held, so that the condition
// it is written on holds when it is written. Reading takes no lock: an object
// is put in place whole, by renaming it.
type FsStore struct {
	root string
}

// NewFsStore returns a store in the directory root, which need not be there
// yet.
func NewFsStore(root string) *FsStore { return &FsStore{root: root} }

// Root returns the directory.
func (s *FsStore) Root() string { return s.root }

func (s *FsStore) path(key string) (string, error) {
	return filepath.Join(s.root, filepath.FromSlash(key)), nil
}

func tagOf(file io.Reader) (Tag, error) {
	digest, err := opki.DigestReader(file)
	return Tag(digest.String()), err
}

func (s *FsStore) Read(named ObjectKey, to io.Writer) (bool, error) {
	key := named.String()
	path, err := s.path(key)
	if err != nil {
		return false, err
	}
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, ioAt(path, err)
	}
	defer file.Close()
	if _, err := io.Copy(to, file); err != nil {
		return false, ioAt(path, err)
	}
	return true, nil
}

func (s *FsStore) ReadVersioned(named ObjectKey, known *Tag, to io.Writer) (Got, Tag, error) {
	key := named.String()
	path, err := s.path(key)
	if err != nil {
		return Missing, "", err
	}
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Missing, "", nil
	}
	if err != nil {
		return Missing, "", ioAt(path, err)
	}
	defer file.Close()
	// The file that was opened is read twice, whatever is put under its
	// name meanwhile.
	tag, err := tagOf(file)
	if err != nil {
		return Missing, "", ioAt(path, err)
	}
	if known != nil && *known == tag {
		return Unchanged, tag, nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Missing, "", ioAt(path, err)
	}
	if _, err := io.Copy(to, file); err != nil {
		return Missing, "", ioAt(path, err)
	}
	return Found, tag, nil
}

func (s *FsStore) Size(named ObjectKey) (Size, error) {
	key := named.String()
	path, err := s.path(key)
	if err != nil {
		return Size{}, err
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Size{}, nil
	case err != nil:
		return Size{}, ioAt(path, err)
	case !info.Mode().IsRegular():
		return Size{}, nil
	}
	return Size{State: SizeKnown, Bytes: uint64(info.Size())}, nil
}

// place puts a copy of the file at from at path, whole or not at all.
func place(from, path string) error {
	source, err := os.Open(from)
	if err != nil {
		return ioAt(from, err)
	}
	defer source.Close()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ioAt(dir, err)
	}
	staged, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return ioAt(dir, err)
	}
	defer os.Remove(staged.Name())
	if _, err = io.Copy(staged, source); err == nil {
		err = staged.Chmod(0o644)
	}
	if err == nil {
		err = staged.Sync()
	}
	if closing := staged.Close(); err == nil {
		err = closing
	}
	if err == nil {
		err = os.Rename(staged.Name(), path)
	}
	if err != nil {
		return ioAt(path, err)
	}
	return nil
}

func (s *FsStore) Write(named ObjectKey, from string) error {
	key := named.String()
	path, err := s.path(key)
	if err != nil {
		return err
	}
	return place(from, path)
}

func (s *FsStore) WriteIf(named ObjectKey, from string, when When) (Wrote, error) {
	key := named.String()
	path, err := s.path(key)
	if err != nil {
		return Conflict, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Conflict, ioAt(dir, err)
	}
	// Held until this returns: the lock is what makes the check and the
	// write one step.
	at := filepath.Join(dir, lockName)
	lock, err := os.OpenFile(at, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return Conflict, ioAt(at, err)
	}
	defer lock.Close()
	if err := lockFile(lock); err != nil {
		return Conflict, ioAt(at, err)
	}

	held, err := os.Open(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !when.absent {
			return Conflict, nil
		}
	case err != nil:
		return Conflict, ioAt(path, err)
	default:
		tag, err := tagOf(held)
		held.Close()
		if err != nil {
			return Conflict, ioAt(path, err)
		}
		if when.absent || tag != when.is {
			return Conflict, nil
		}
	}
	if err := place(from, path); err != nil {
		return Conflict, err
	}
	return Written, nil
}

func (s *FsStore) Delete(named ObjectKey) error {
	key := named.String()
	path, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ioAt(path, err)
	}
	return nil
}

func (s *FsStore) List(under Prefix) ([]Object, error) {
	prefix := under.String()
	objects := []Object{}
	// only the directory the prefix is in is walked, and not the whole of
	// the store
	within := ""
	if cut := strings.LastIndex(prefix, "/"); cut >= 0 {
		within = prefix[:cut]
	}
	err := filepath.WalkDir(filepath.Join(s.root, filepath.FromSlash(within)), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return ioAt(path, err)
		}
		if !entry.Type().IsRegular() || entry.Name() == lockName || strings.HasPrefix(entry.Name(), ".tmp-") {
			return nil
		}
		relative, err := filepath.Rel(s.root, path)
		if err != nil {
			return ioAt(path, err)
		}
		key := filepath.ToSlash(relative)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return ioAt(path, err)
		}
		// what is in the directory under a name that is no key is no object
		// of the store
		if object, err := ParseObjectKey(key); err == nil {
			objects = append(objects, Object{Key: object, Size: uint64(info.Size()), Modified: info.ModTime()})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(objects, func(a, b Object) int { return strings.Compare(a.Key.String(), b.Key.String()) })
	return objects, nil
}

// MemoryStore is a repository in memory, for tests and for trying things
// out. An object's version is a count of the writes the store has had.
type MemoryStore struct {
	mu     sync.Mutex
	writes uint64
	held   map[string]memoryObject
}

type memoryObject struct {
	bytes    []byte
	version  uint64
	modified time.Time
}

// NewMemoryStore returns a store with nothing in it.
func NewMemoryStore() *MemoryStore { return &MemoryStore{held: map[string]memoryObject{}} }

// SetModified sets when the object under key was last written, if there is
// one.
func (s *MemoryStore) SetModified(named ObjectKey, modified time.Time) {
	key := named.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	if object, ok := s.held[key]; ok {
		object.modified = modified
		s.held[key] = object
	}
}

func memoryTag(version uint64) Tag { return Tag(strconv.FormatUint(version, 10)) }

func (s *MemoryStore) Read(named ObjectKey, to io.Writer) (bool, error) {
	key := named.String()
	s.mu.Lock()
	object, ok := s.held[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	if _, err := to.Write(object.bytes); err != nil {
		return false, ioAt(key, err)
	}
	return true, nil
}

func (s *MemoryStore) ReadVersioned(named ObjectKey, known *Tag, to io.Writer) (Got, Tag, error) {
	key := named.String()
	s.mu.Lock()
	object, ok := s.held[key]
	s.mu.Unlock()
	if !ok {
		return Missing, "", nil
	}
	tag := memoryTag(object.version)
	if known != nil && *known == tag {
		return Unchanged, tag, nil
	}
	if _, err := to.Write(object.bytes); err != nil {
		return Missing, "", ioAt(key, err)
	}
	return Found, tag, nil
}

func (s *MemoryStore) Size(named ObjectKey) (Size, error) {
	key := named.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	object, ok := s.held[key]
	if !ok {
		return Size{}, nil
	}
	return Size{State: SizeKnown, Bytes: uint64(len(object.bytes))}, nil
}

// store writes an object. The lock is held.
func (s *MemoryStore) store(key string, bytes []byte) Tag {
	s.writes++
	s.held[key] = memoryObject{bytes: bytes, version: s.writes, modified: time.Now()}
	return memoryTag(s.writes)
}

func (s *MemoryStore) Write(named ObjectKey, from string) error {
	key := named.String()
	bytes, err := os.ReadFile(from)
	if err != nil {
		return ioAt(from, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store(key, bytes)
	return nil
}

func (s *MemoryStore) WriteIf(named ObjectKey, from string, when When) (Wrote, error) {
	key := named.String()
	bytes, err := os.ReadFile(from)
	if err != nil {
		return Conflict, ioAt(from, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	object, ok := s.held[key]
	if ok == when.absent || (ok && memoryTag(object.version) != when.is) {
		return Conflict, nil
	}
	s.store(key, bytes)
	return Written, nil
}

func (s *MemoryStore) Delete(named ObjectKey) error {
	key := named.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.held, key)
	return nil
}

func (s *MemoryStore) List(under Prefix) ([]Object, error) {
	prefix := under.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	objects := []Object{}
	for key, object := range s.held {
		if strings.HasPrefix(key, prefix) {
			objects = append(objects, Object{Key: ObjectKey{key}, Size: uint64(len(object.bytes)), Modified: object.modified})
		}
	}
	slices.SortFunc(objects, func(a, b Object) int { return strings.Compare(a.Key.String(), b.Key.String()) })
	return objects, nil
}

var (
	_ Store = (*FsStore)(nil)
	_ Store = (*MemoryStore)(nil)
	_       = orbital.CodeIO
)
