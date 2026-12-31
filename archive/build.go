package archive

import (
	"bytes"
	"crypto/sha512"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Spec is what a package is to be, as its author states it: the header, and
// the actions the author wants to say something about. The rest come from the
// directory the package is built from.
type Spec struct {
	Header  *orbital.Header
	Actions []Declared
}

// Kind is which kind of thing an author declares.
type Kind int

const (
	DeclaredDir Kind = iota
	DeclaredFile
	DeclaredSymLink
	DeclaredTemplate
)

// Declared is an action as an author states it. What is left out is filled in
// when the package is built: an owner or a group from the [Defaults], a mode
// from the directory the package is built from. A template's mode, left out,
// is 0644: it has nothing in that directory.
type Declared struct {
	Kind Kind
	Path orbital.TreePath
	// Owner and Group are empty when the author states none.
	Owner, Group orbital.Owner
	// Mode is nil when the author states none. A symlink has none.
	Mode *orbital.Mode
	// Target is where a symlink points. Nothing else has one.
	Target orbital.Target
	// Name is what a template is called, and Source the file of the package
	// that is the template. Nothing else has them.
	Name   string
	Source orbital.TreePath
}

// Defaults is who owns what a package installs, where nothing says otherwise.
//
// A package does not take these from whoever builds it: the builder's own
// user name means nothing where the package is installed.
type Defaults struct {
	Owner, Group orbital.Owner
}

// DefaultOwners returns owner root, group root.
func DefaultOwners() Defaults { return Defaults{Owner: "root", Group: "root"} }

type entry struct {
	kind         Kind
	owner, group orbital.Owner
	mode         orbital.Mode
	target       orbital.Target
	// A file's contents: the regular file at source, read when the archive
	// is written, or bytes when source is empty.
	source string
	bytes  []byte
	// A template's name, and the file of the package that is the template.
	name     string
	template orbital.TreePath
}

// Builder collects what a package contains and writes its archive.
//
// The archive is unsigned. [Archive.Sign] signs it.
type Builder struct {
	header  *orbital.Header
	entries map[orbital.TreePath]entry
	level   int
	jobs    int
	scratch string
}

// NewBuilder returns a builder for a package with the given header and
// nothing in it yet.
func NewBuilder(header *orbital.Header) *Builder {
	return &Builder{
		header:  header,
		entries: map[orbital.TreePath]entry{},
		level:   DefaultLevel,
	}
}

func invalidSource(format string, args ...any) error {
	return fail(orbital.CodeInvalidSource, format, args...)
}

// FromSpec returns a builder for what spec declares and what is found under
// root.
//
// Everything under root goes into the package. What spec declares overrides
// what is found at the same path, and may name a directory or a symlink that
// is not under root at all. A declared file must be there: that is where its
// contents come from. Nothing may be where a declared template is written
// to: that is for configuring a tree to write. Its source is a file of the
// package, declared or found.
//
// With restrict, only what spec declares goes in.
func FromSpec(spec Spec, root string, defaults Defaults, restrict bool) (*Builder, error) {
	builder := NewBuilder(spec.Header)
	or := func(stated, fallback orbital.Owner) orbital.Owner {
		if stated == "" {
			return fallback
		}
		return stated
	}
	for _, declared := range spec.Actions {
		place := filepath.Join(root, filepath.FromSlash(declared.Path.String()))
		found, _ := os.Lstat(place)
		owner, group := or(declared.Owner, defaults.Owner), or(declared.Group, defaults.Group)
		var err error
		switch declared.Kind {
		case DeclaredDir:
			mode := orbital.Mode(0o755)
			if declared.Mode != nil {
				mode = *declared.Mode
			} else if found != nil && found.IsDir() {
				mode = modeOf(found)
			}
			err = builder.Dir(declared.Path, owner, group, mode)
		case DeclaredFile:
			if found == nil || !found.Mode().IsRegular() {
				return nil, invalidSource("the file %s is declared, but %s does not exist or is not a regular file",
					declared.Path, place)
			}
			mode := modeOf(found)
			if declared.Mode != nil {
				mode = *declared.Mode
			}
			err = builder.File(declared.Path, owner, group, mode, place)
		case DeclaredSymLink:
			err = builder.SymLink(declared.Path, owner, group, declared.Target)
		case DeclaredTemplate:
			if found != nil {
				return nil, writtenTo(declared.Name, declared.Path, place)
			}
			mode := orbital.Mode(0o644)
			if declared.Mode != nil {
				mode = *declared.Mode
			}
			err = builder.Template(declared.Path, owner, group, mode, declared.Name, declared.Source)
		default:
			err = fail(orbital.CodeInvalidAction, "invalid action: %s is declared without an action type", declared.Path)
		}
		if err != nil {
			return nil, err
		}
	}
	if !restrict {
		if err := builder.AddTree(root, defaults); err != nil {
			return nil, err
		}
	}
	return builder, nil
}

// Level sets the compression level to write with, from 1 to [MaxLevel],
// which is 19 and what a higher one is taken for. It changes how large the
// archive is and how long building takes, and nothing about who can read it.
func (b *Builder) Level(level int) *Builder {
	b.level = min(max(level, 1), MaxLevel)
	return b
}

// Jobs sets how many files to compress at once. It changes how long building
// takes and how much memory it uses, and nothing about the archive: the same
// files give the same archive, whatever this is.
//
// Each takes the memory of one compressor: at the level archives are written
// with by default, about 270 MB for the first and 190 MB for each more.
// Without this, two at once.
func (b *Builder) Jobs(jobs int) *Builder {
	b.jobs = max(jobs, 1)
	return b
}

// Scratch sets the directory to keep the payload in while the archive is
// written. It is as large as the archive. Without this, the system's
// temporary directory.
func (b *Builder) Scratch(dir string) *Builder {
	b.scratch = dir
	return b
}

// Contains reports whether something is already to go at path.
func (b *Builder) Contains(path orbital.TreePath) bool {
	_, ok := b.entries[path]
	return ok
}

// Dir adds a directory.
//
// It fails with [orbital.CodeInvalidManifest] if something is already to go
// at path. So too for [Builder.File], [Builder.FileBytes],
// [Builder.SymLink] and [Builder.Template].
func (b *Builder) Dir(path orbital.TreePath, owner, group orbital.Owner, mode orbital.Mode) error {
	return b.add(path, entry{kind: DeclaredDir, owner: owner, group: group, mode: mode})
}

// File adds a file whose contents are those of the regular file at source,
// which is read when the archive is written.
func (b *Builder) File(path orbital.TreePath, owner, group orbital.Owner, mode orbital.Mode, source string) error {
	return b.add(path, entry{kind: DeclaredFile, owner: owner, group: group, mode: mode, source: source})
}

// FileBytes adds a file with the given contents.
func (b *Builder) FileBytes(path orbital.TreePath, owner, group orbital.Owner, mode orbital.Mode, contents []byte) error {
	return b.add(path, entry{
		kind: DeclaredFile, owner: owner, group: group, mode: mode,
		bytes: append([]byte{}, contents...),
	})
}

// SymLink adds a symlink.
func (b *Builder) SymLink(path orbital.TreePath, owner, group orbital.Owner, target orbital.Target) error {
	return b.add(path, entry{kind: DeclaredSymLink, owner: owner, group: group, target: target})
}

// Template adds a template: a file written at path when a tree is
// configured, from the file of this package at source. It is called name.
//
// That source is a file of the package is checked when the archive is
// written: the file may be added after.
//
// It fails with [orbital.CodeInvalidAction] if name may not be a template's.
func (b *Builder) Template(path orbital.TreePath, owner, group orbital.Owner, mode orbital.Mode, name string, source orbital.TreePath) error {
	if err := orbital.CheckTemplateName(name); err != nil {
		return err
	}
	return b.add(path, entry{kind: DeclaredTemplate, owner: owner, group: group, mode: mode, name: name, template: source})
}

func (b *Builder) add(path orbital.TreePath, e entry) error {
	if b.Contains(path) {
		return fail(orbital.CodeInvalidManifest, "invalid manifest: the path %s is specified more than once", path)
	}
	b.entries[path] = e
	return nil
}

// AddTree adds every directory, file and symlink under root that nothing has
// been added for yet.
//
// Each gets the permission bits it has under root, without the set-user-id,
// set-group-id and sticky bits: those come only from an action that states
// them. Symlinks are added as symlinks and not followed.
//
// It fails with [orbital.CodeInvalidSource] if root is not a directory, or
// holds something that is none of the three, such as a socket or a device,
// or has something where a template that was added is written to.
func (b *Builder) AddTree(root string, defaults Defaults) error {
	if found, err := os.Stat(root); err != nil || !found.IsDir() {
		return invalidSource("%s is not a directory", root)
	}
	return b.walk(root, "", defaults)
}

func (b *Builder) walk(dir, prefix string, defaults Defaults) error {
	listed, err := os.ReadDir(dir)
	if err != nil {
		return ioError(err)
	}
	names := make([]string, len(listed))
	for i, item := range listed {
		names[i] = item.Name()
		if !utf8.ValidString(names[i]) {
			return invalidSource("the name of %s is not valid UTF-8", filepath.Join(dir, names[i]))
		}
	}
	sort.Strings(names)
	for _, name := range names {
		place := filepath.Join(dir, name)
		path, err := orbital.ParseTreePath(prefix + name)
		if err != nil {
			return err
		}
		found, err := os.Lstat(place)
		if err != nil {
			return ioError(err)
		}
		declared := b.Contains(path)
		if e := b.entries[path]; declared && e.kind == DeclaredTemplate {
			return writtenTo(e.name, path, place)
		}
		kind := found.Mode().Type()
		switch {
		case kind.IsDir():
			if !declared {
				err = b.Dir(path, defaults.Owner, defaults.Group, modeOf(found))
			}
			if err == nil {
				err = b.walk(place, path.String()+"/", defaults)
			}
		case declared:
			// what was added for the path stands
		case kind.IsRegular():
			err = b.File(path, defaults.Owner, defaults.Group, modeOf(found), place)
		case kind == fs.ModeSymlink:
			var text string
			if text, err = os.Readlink(place); err != nil {
				return ioError(err)
			}
			if !utf8.ValidString(text) {
				return invalidSource("the target of the symlink %s is not valid UTF-8", place)
			}
			var target orbital.Target
			if target, err = orbital.ParseTarget(text); err == nil {
				err = b.SymLink(path, defaults.Owner, defaults.Group, target)
			}
		default:
			return invalidSource("%s is not a directory, regular file or symlink", place)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// check reports whether an archive can be made of this, by what is known of
// its templates before any file is read: each is a file of the package and
// has a name no other has. The manifest checks the rest when it is made.
func (b *Builder) check(paths []string) error {
	names := map[string]bool{}
	for _, name := range paths {
		e := b.entries[orbital.TreePath(name)]
		if e.kind != DeclaredTemplate {
			continue
		}
		if source, has := b.entries[e.template]; !has || source.kind != DeclaredFile {
			return fail(orbital.CodeInvalidManifest, "invalid manifest: the template %s has the source %s, which is not a file of the package", e.name, e.template)
		}
		if names[e.name] {
			return fail(orbital.CodeInvalidManifest, "invalid manifest: more than one template with the name %s", e.name)
		}
		names[e.name] = true
	}
	return nil
}

// Write writes the archive to out. It returns the manifest written.
func (b *Builder) Write(out io.Writer) (*orbital.Manifest, error) {
	paths := make([]string, 0, len(b.entries))
	for path := range b.entries {
		paths = append(paths, path.String())
	}
	// in path order, which is the order the payload is in
	sort.Strings(paths)
	if err := b.check(paths); err != nil {
		return nil, err
	}
	var sources []entry
	for _, name := range paths {
		if e := b.entries[orbital.TreePath(name)]; e.kind == DeclaredFile {
			sources = append(sources, e)
		}
	}
	jobs := b.jobs
	if jobs == 0 {
		jobs = defaultJobs()
	}
	scratch, packed, err := packAll(sources, b.level, jobs, b.scratch)
	defer func() {
		for _, file := range scratch {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()
	if err != nil {
		return nil, err
	}

	actions := make([]orbital.Action, 0, len(paths))
	payload := make([]io.Reader, 0, len(packed))
	var offset uint64
	next := 0
	for _, name := range paths {
		path := orbital.TreePath(name)
		e := b.entries[path]
		switch e.kind {
		case DeclaredDir:
			actions = append(actions, &orbital.Dir{Path: path, Owner: e.owner, Group: e.group, Mode: e.mode})
		case DeclaredSymLink:
			actions = append(actions, &orbital.SymLink{Path: path, Owner: e.owner, Group: e.group, Target: e.target})
		case DeclaredTemplate:
			actions = append(actions, &orbital.Template{
				Path: path, Owner: e.owner, Group: e.group, Mode: e.mode, Name: e.name, Source: e.template,
			})
		case DeclaredFile:
			file := packed[next]
			next++
			actions = append(actions, &orbital.File{
				Path: path, Owner: e.owner, Group: e.group, Mode: e.mode,
				Digest: file.digest, Offset: offset, Csize: file.csize, Size: file.size,
			})
			offset += file.csize
			payload = append(payload, io.NewSectionReader(scratch[file.scratch], file.start, int64(file.csize)))
		}
	}
	manifest, err := orbital.NewManifest(b.header, actions)
	if err != nil {
		return nil, err
	}
	if err := write(out, manifest, io.MultiReader(payload...), b.level); err != nil {
		return nil, err
	}
	return manifest, nil
}

// defaultJobs is how many files are compressed at once unless the builder is
// told.
func defaultJobs() int {
	// two, and not more: a compressor here takes twice what one of the Rust
	// implementation's does, and a build should not need a gigabyte unasked
	return min(runtime.GOMAXPROCS(0), 2)
}

// packed is a file's contents once they are compressed: what they were, and
// where they wait to be written to the archive.
type packed struct {
	digest opki.Digest
	// size is how many bytes the file has.
	size uint64
	// scratch is which scratch file holds the compressed contents, start
	// where they are in it, and csize how many bytes they take.
	scratch int
	start   int64
	csize   uint64
}

// packAll compresses the contents of every file, jobs at once. It returns the
// scratch files that hold them, which the caller closes and removes whatever
// else is returned, and where each file's are, in the order given.
//
// Each file is compressed on its own and by one goroutine, exactly as it
// would be alone, so what is written does not depend on jobs or on which
// goroutine took which file. Each goroutine appends to a scratch file of its
// own, and has a compressor of its own that starts no goroutine: nothing is
// shared but the counter that hands the files out.
func packAll(sources []entry, level, jobs int, dir string) ([]*os.File, []packed, error) {
	jobs = max(1, min(jobs, len(sources)))
	scratch := make([]*os.File, 0, jobs)
	for range jobs {
		file, err := os.CreateTemp(dir, "orbital-payload-*")
		if err != nil {
			return scratch, nil, ioError(err)
		}
		scratch = append(scratch, file)
	}

	// Files are taken in order. Once one fails, none after it is started, and
	// every one before it has been: the failure reported is the first in path
	// order, as it would be one file at a time.
	var next, failed atomic.Int64
	failed.Store(math.MaxInt64)
	// each element is written by the one goroutine that took its file
	results := make([]packed, len(sources))
	failures := make([]error, len(sources))
	work := func(worker int) {
		for {
			index := next.Add(1) - 1
			if index >= int64(len(sources)) || index > failed.Load() {
				return
			}
			result, err := packOne(sources[index], scratch[worker], level)
			if err != nil {
				failures[index] = err
				for {
					first := failed.Load()
					if index >= first || failed.CompareAndSwap(first, index) {
						break
					}
				}
				continue
			}
			result.scratch = worker
			results[index] = result
		}
	}
	if jobs == 1 {
		work(0)
	} else {
		var workers sync.WaitGroup
		for worker := range jobs {
			workers.Add(1)
			go func() {
				defer workers.Done()
				work(worker)
			}()
		}
		workers.Wait()
	}
	if first := failed.Load(); first != math.MaxInt64 {
		return scratch, nil, failures[first]
	}
	return scratch, results, nil
}

// packOne compresses the contents of one file onto the end of scratch.
func packOne(e entry, scratch *os.File, level int) (packed, error) {
	var source io.Reader
	if e.source == "" {
		source = bytes.NewReader(e.bytes)
	} else {
		file, err := os.Open(e.source)
		if err != nil {
			return packed{}, ioError(err)
		}
		defer file.Close()
		if found, err := file.Stat(); err != nil {
			return packed{}, ioError(err)
		} else if !found.Mode().IsRegular() {
			return packed{}, invalidSource("%s is not a regular file", e.source)
		}
		source = file
	}
	start, err := scratch.Seek(0, io.SeekEnd)
	if err != nil {
		return packed{}, ioError(err)
	}
	encoder, err := zstd.NewWriter(scratch, encoderOptions(level)...)
	if err != nil {
		return packed{}, ioError(err)
	}
	hash := sha512.New()
	count, err := io.Copy(io.MultiWriter(hash, encoder), source)
	// closed whatever happened: a compressor that is left open is not freed
	if err = errors.Join(err, encoder.Close()); err != nil {
		return packed{}, ioError(err)
	}
	// an empty file takes nothing in the payload
	if count == 0 {
		if err := scratch.Truncate(start); err != nil {
			return packed{}, ioError(err)
		}
	}
	end, err := scratch.Seek(0, io.SeekEnd)
	if err != nil {
		return packed{}, ioError(err)
	}
	return packed{
		digest: opki.Digest(hash.Sum(nil)),
		size:   uint64(count),
		start:  start,
		csize:  uint64(end - start),
	}, nil
}

// WriteInto writes the archive into the directory dir, under the name
// [FileName] gives it. It returns the manifest and the path.
//
// The file appears under its name only once it is whole.
func (b *Builder) WriteInto(dir string) (*orbital.Manifest, string, error) {
	path := filepath.Join(dir, FileName(b.header))
	staged, err := os.CreateTemp(dir, ".opkg-*")
	if err != nil {
		return nil, "", ioError(err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = staged.Close()
			_ = os.Remove(staged.Name())
		}
	}()
	manifest, err := b.Write(staged)
	if err != nil {
		return nil, "", err
	}
	if err := errors.Join(staged.Chmod(0o644), staged.Sync(), staged.Close()); err != nil {
		return nil, "", ioError(err)
	}
	if err := os.Rename(staged.Name(), path); err != nil {
		return nil, "", ioError(err)
	}
	finished = true
	// the name is kept only once the directory is written too
	if err := syncDir(dir); err != nil {
		return nil, "", ioError(err)
	}
	return manifest, path, nil
}

// writtenTo is what is said where something is found at the path a template
// is written to.
func writtenTo(name string, path orbital.TreePath, place string) error {
	return invalidSource("the template %s is written to %s when a tree is configured, but %s exists", name, path, place)
}

// modeOf returns the permission bits of something found on disk, without the
// set-user-id, set-group-id and sticky bits.
func modeOf(found fs.FileInfo) orbital.Mode {
	return orbital.Mode(found.Mode().Perm())
}
