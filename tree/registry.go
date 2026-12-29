package tree

import (
	"database/sql"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// The registry is the user's: a database of names and paths in the user's
// directory for orbital, with a symlink beside it, current, that points at
// the tree that commands act on. The symlink is the one record of which tree
// is current.

const (
	// RegistryApplicationID is what says a SQLite database is a registry of
	// trees.
	RegistryApplicationID = 1330795602
	// RegistryVersion is the version of the registry's table that this
	// implementation reads and writes.
	RegistryVersion = 1
	// RegistryFile is the name of the registry, in the user's directory.
	RegistryFile = "trees.db"
	// Current is the name of the symlink to the current tree, in the user's
	// directory.
	Current = "current"
	// DataDir is the directory in a tree that is the tree's own.
	DataDir = ".ops"
)

// RegistrySchema is the statements that make the registry's table. It is the
// file the Rust implementation has as sql/trees.sql.
//
//go:embed trees.sql
var RegistrySchema string

func errorf(code orbital.Code, format string, args ...any) *orbital.Error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func ioAt(path string, err error) error {
	return &orbital.Error{Code: orbital.CodeIO, Message: path + ": " + err.Error(), Err: err}
}

func dbError(err error) error {
	var failure *sqlite.Error
	if errors.As(err, &failure) {
		switch failure.Code() & 0xff {
		case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
			return errorf(orbital.CodeInvalidTree, "invalid tree: the tree registry is corrupt or not a database: %v", err)
		}
	}
	return errorf(orbital.CodeDatabase, "database error: %v", err)
}

// UserDir returns the user's directory for orbital: orbital under
// XDG_CONFIG_HOME, or under .config in the user's home where that is not set.
// It fails with [orbital.CodeNoTree] if neither says where.
func UserDir() (string, error) {
	if config := os.Getenv("XDG_CONFIG_HOME"); config != "" {
		return filepath.Join(config, "orbital"), nil
	}
	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".config", "orbital"), nil
	}
	return "", errorf(orbital.CodeNoTree, "no tree: cannot locate the tree registry: neither XDG_CONFIG_HOME nor HOME is set")
}

// IsTree reports whether a directory is a tree: it has a tree's database,
// .ops/state.db. That is a SQLite file that says it is one, in its first
// bytes, which are all that is read.
func IsTree(path string) bool {
	file, err := os.Open(filepath.Join(path, DataDir, StateFile))
	if err != nil {
		return false
	}
	defer file.Close()
	var start [72]byte
	if _, err := io.ReadFull(file, start[:]); err != nil {
		return false
	}
	// SQLite's own header, with the application's id in it
	return string(start[:16]) == "SQLite format 3\x00" && binary.BigEndian.Uint32(start[68:72]) == StateApplicationID
}

// TreeOf returns the tree a program is run from, if it is in one: its file,
// with symlinks followed, is <root>/bin/<name>, and <root> is a tree.
func TreeOf(executable string) (string, bool) {
	absolute, err := filepath.Abs(executable)
	if err != nil {
		return "", false
	}
	real, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false
	}
	bin := filepath.Dir(real)
	root := filepath.Dir(bin)
	if filepath.Base(bin) != "bin" || !IsTree(root) {
		return "", false
	}
	return root, true
}

// Registered is a tree that the registry has.
type Registered struct {
	Name orbital.Name
	Path string
}

// Listed is a tree as the registry lists it.
type Listed struct {
	Registered
	// Current is whether it is the current tree.
	Current bool
	// Missing is whether there is no tree at its path any more.
	Missing bool
}

// Registry is the registry of a user's trees.
type Registry struct {
	dir string
	db  *sql.DB
}

// kept returns a path as the registry keeps it: the one path of the
// directory, from the root and with symlinks followed, so that a tree is
// registered once however its path is written. A path where nothing is, is
// kept from the root as it is written.
func kept(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", ioAt(path, err)
	}
	if real, err := filepath.EvalSymlinks(absolute); err == nil {
		return real, nil
	}
	return absolute, nil
}

func openDB(file, mode string) (*sql.DB, error) {
	address := url.URL{Scheme: "file", Path: filepath.ToSlash(file)}
	query := url.Values{"mode": {mode}}
	query.Add("_pragma", "journal_mode(DELETE)")
	query.Add("_pragma", "busy_timeout(10000)")
	address.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", address.String())
	if err != nil {
		return nil, dbError(err)
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// OpenRegistry opens the registry in the user's directory dir. It returns
// nil if there is none.
func OpenRegistry(dir string) (*Registry, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, ioAt(dir, err)
	}
	file := filepath.Join(absolute, RegistryFile)
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	db, err := openDB(file, "rw")
	if err != nil {
		return nil, err
	}
	var id, version int64
	err = db.QueryRow("PRAGMA application_id").Scan(&id)
	if err == nil {
		err = db.QueryRow("PRAGMA user_version").Scan(&version)
	}
	switch {
	case err != nil:
		db.Close()
		return nil, dbError(err)
	case id != RegistryApplicationID:
		db.Close()
		return nil, errorf(orbital.CodeInvalidTree, "invalid tree: %s is not a tree registry", file)
	case version != RegistryVersion:
		db.Close()
		return nil, errorf(orbital.CodeUnsupportedVersion, "unsupported version %d of the registry", version)
	}
	rows, err := db.Query("SELECT name, path FROM tree LIMIT 0")
	if err != nil {
		db.Close()
		return nil, errorf(orbital.CodeInvalidTree, "invalid tree: the tree registry does not have the expected schema: %v", err)
	}
	rows.Close()
	return &Registry{dir: absolute, db: db}, nil
}

// OpenOrCreateRegistry opens the registry in dir, making an empty one if
// there is none. The directory is made too, for its user alone: it also
// holds the user's keys.
func OpenOrCreateRegistry(dir string) (*Registry, error) {
	if registry, err := OpenRegistry(dir); registry != nil || err != nil {
		return registry, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, ioAt(dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, ioAt(dir, err)
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, ioAt(dir, err)
	}
	// made under another name and put in place whole, so that a registry is
	// never found half made
	staged, err := os.CreateTemp(absolute, ".tmp-*")
	if err != nil {
		return nil, ioAt(dir, err)
	}
	staged.Close()
	defer os.Remove(staged.Name())
	db, err := openDB(staged.Name(), "rw")
	if err != nil {
		return nil, err
	}
	for _, statement := range []string{
		fmt.Sprintf("PRAGMA application_id = %d", RegistryApplicationID),
		fmt.Sprintf("PRAGMA user_version = %d", RegistryVersion),
		RegistrySchema,
	} {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			return nil, dbError(err)
		}
	}
	if err := db.Close(); err != nil {
		return nil, dbError(err)
	}
	file := filepath.Join(absolute, RegistryFile)
	// another run may have made it meanwhile, and that one is used
	if err := os.Link(staged.Name(), file); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, ioAt(file, err)
	}
	registry, err := OpenRegistry(dir)
	if registry == nil && err == nil {
		err = ioAt(file, fs.ErrNotExist)
	}
	return registry, err
}

// OpenOrAdoptRegistry opens the registry for a program that is run. Where
// there is none and the program is run from a tree, one is made with that
// tree in it, named default, as the current tree: executable is the
// program's own file, or "", and is looked at for this and for nothing else.
//
// It fails with [orbital.CodeNoTree] if there is no registry and the program
// is not run from a tree: no tree is made without being asked.
func OpenOrAdoptRegistry(dir, executable string) (*Registry, error) {
	if registry, err := OpenRegistry(dir); registry != nil || err != nil {
		return registry, err
	}
	root, found := "", false
	if executable != "" {
		root, found = TreeOf(executable)
	}
	if !found {
		return nil, errorf(orbital.CodeNoTree,
			"no tree: no trees are registered")
	}
	registry, err := OpenOrCreateRegistry(dir)
	if err != nil {
		return nil, err
	}
	name := orbital.Name("default")
	// another run may have adopted it meanwhile
	if err := registry.Add(name, root); err != nil && !errors.Is(err, orbital.CodeTreeExists) {
		registry.Close()
		return nil, err
	}
	current, err := registry.Current()
	if err == nil && current == nil {
		err = registry.Switch(name)
	}
	if err != nil {
		registry.Close()
		return nil, err
	}
	return registry, nil
}

// Close closes the registry.
func (r *Registry) Close() error {
	if err := r.db.Close(); err != nil {
		return dbError(err)
	}
	return nil
}

// Dir returns the user's directory that the registry is in.
func (r *Registry) Dir() string { return r.dir }

func noSuchTree(format string, args ...any) error {
	return errorf(orbital.CodeNoSuchTree, "tree %s is not registered", fmt.Sprintf(format, args...))
}

func gone(tree Registered) error {
	return errorf(orbital.CodeInvalidTree,
		"invalid tree: %s is registered at %s, but no tree exists there: remove it with `tree forget` or register its new location with `tree add`",
		tree.Name, tree.Path)
}

// Add registers the tree at path under name. It is not made current.
//
// It fails with [orbital.CodeInvalidTree] if there is no tree at the path,
// and with [orbital.CodeTreeExists] if the name is taken, or the path is
// registered already.
func (r *Registry) Add(name orbital.Name, path string) error {
	if _, err := orbital.ParseName(name.String()); err != nil {
		return err
	}
	path, err := kept(path)
	if err != nil {
		return err
	}
	if !IsTree(path) {
		return errorf(orbital.CodeInvalidTree, "invalid tree: no tree found at %s", path)
	}
	tx, err := r.db.Begin()
	if err != nil {
		return dbError(err)
	}
	defer tx.Rollback()
	var taken string
	err = tx.QueryRow("SELECT name FROM tree WHERE name = ? OR path = ?", name.String(), path).Scan(&taken)
	switch {
	case err == nil && taken == name.String():
		return errorf(orbital.CodeTreeExists, "a tree named %s is already registered", name)
	case err == nil:
		return errorf(orbital.CodeTreeExists, "%s is already registered as %s", path, taken)
	case !errors.Is(err, sql.ErrNoRows):
		return dbError(err)
	}
	if _, err := tx.Exec("INSERT INTO tree (name, path) VALUES (?, ?)", name.String(), path); err != nil {
		return dbError(err)
	}
	if err := tx.Commit(); err != nil {
		return dbError(err)
	}
	return nil
}

// MayForget reports whether the tree of a name may be forgotten: the
// current tree may not while it is the only one the registry has, so that
// there is a current tree for as long as there was one.
//
// It fails with [orbital.CodeNoSuchTree] if the registry has no tree of the
// name, and with [orbital.CodeInvalidRequest] for the current tree where
// there is no other.
func (r *Registry) MayForget(name orbital.Name) error {
	tree, err := r.Get(name)
	if err != nil {
		return err
	}
	current, err := r.Current()
	if err != nil {
		return err
	}
	if current == nil || *current != tree {
		return nil
	}
	var trees int
	if err := r.db.QueryRow("SELECT count(*) FROM tree").Scan(&trees); err != nil {
		return dbError(err)
	}
	if trees == 1 {
		return errorf(orbital.CodeInvalidRequest,
			"%s: it is the current tree and the only one registered, so no other tree can become current", name)
	}
	return nil
}

// Forget takes a tree out of the registry, and leaves its files. Where it is
// the current tree, the first of the rest, in the order of their names, that
// is at its path is made current, and where none is, no tree is current
// afterwards.
//
// It fails as [Registry.MayForget] does: the current tree is not forgotten
// while it is the only one.
func (r *Registry) Forget(name orbital.Name) (Registered, error) {
	if err := r.MayForget(name); err != nil {
		return Registered{}, err
	}
	tree, err := r.Get(name)
	if err != nil {
		return Registered{}, err
	}
	current, err := r.Current()
	if err != nil {
		return Registered{}, err
	}
	wasCurrent := current != nil && *current == tree
	if _, err := r.db.Exec("DELETE FROM tree WHERE name = ?", name.String()); err != nil {
		return Registered{}, dbError(err)
	}
	if !wasCurrent {
		return tree, nil
	}
	rest, err := r.List()
	if err != nil {
		return Registered{}, err
	}
	for _, next := range rest {
		if !next.Missing {
			return tree, r.Switch(next.Name)
		}
	}
	link := filepath.Join(r.dir, Current)
	if err := os.Remove(link); err != nil {
		return Registered{}, ioAt(link, err)
	}
	return tree, nil
}

// Get returns the tree of a name. It fails with [orbital.CodeNoSuchTree] if
// the registry has none.
func (r *Registry) Get(name orbital.Name) (Registered, error) {
	var path string
	err := r.db.QueryRow("SELECT path FROM tree WHERE name = ?", name.String()).Scan(&path)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Registered{}, noSuchTree("%s", name)
	case err != nil:
		return Registered{}, dbError(err)
	}
	return Registered{Name: name, Path: path}, nil
}

// Find returns the tree at a path, or nil if the registry does not have it.
func (r *Registry) Find(path string) (*Registered, error) {
	path, err := kept(path)
	if err != nil {
		return nil, err
	}
	var text string
	err = r.db.QueryRow("SELECT name FROM tree WHERE path = ?", path).Scan(&text)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, dbError(err)
	}
	name, err := registeredName(text)
	if err != nil {
		return nil, err
	}
	return &Registered{Name: name, Path: path}, nil
}

func registeredName(text string) (orbital.Name, error) {
	name, err := orbital.ParseName(text)
	if err != nil {
		return "", errorf(orbital.CodeInvalidTree, "invalid tree: the tree registry has an invalid tree name %q: %v", text, err)
	}
	return name, nil
}

// Current returns the current tree: the one the current symlink points at.
// It is nil if there is no symlink.
//
// It fails with [orbital.CodeNoSuchTree] if the symlink points where the
// registry has no tree: there are no trees that are in no registry.
func (r *Registry) Current() (*Registered, error) {
	link := filepath.Join(r.dir, Current)
	target, err := os.Readlink(link)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, ioAt(link, err)
	}
	tree, err := r.Find(target)
	if err != nil {
		return nil, err
	}
	if tree == nil {
		return nil, noSuchTree("at %s (the target of %s)", target, link)
	}
	return tree, nil
}

// Switch makes the tree of a name the current one. The symlink is put in
// place whole.
//
// It fails with [orbital.CodeNoSuchTree] if the registry has no tree of the
// name, and with [orbital.CodeInvalidTree] if the tree is gone from its path.
func (r *Registry) Switch(name orbital.Name) error {
	tree, err := r.Get(name)
	if err != nil {
		return err
	}
	if !IsTree(tree.Path) {
		return gone(tree)
	}
	link := filepath.Join(r.dir, Current)
	staged := filepath.Join(r.dir, fmt.Sprintf(".%s.%d", Current, os.Getpid()))
	os.Remove(staged)
	if err := os.Symlink(tree.Path, staged); err != nil {
		return ioAt(staged, err)
	}
	if err := os.Rename(staged, link); err != nil {
		os.Remove(staged)
		return ioAt(link, err)
	}
	return nil
}

// List returns every tree, in the order of the names.
func (r *Registry) List() ([]Listed, error) {
	// a symlink that points at no registered tree marks none as current
	current, _ := r.Current()
	rows, err := r.db.Query("SELECT name, path FROM tree ORDER BY name")
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	listed := []Listed{}
	for rows.Next() {
		var text, path string
		if err := rows.Scan(&text, &path); err != nil {
			return nil, dbError(err)
		}
		name, err := registeredName(text)
		if err != nil {
			return nil, err
		}
		tree := Registered{Name: name, Path: path}
		listed = append(listed, Listed{
			Registered: tree,
			Current:    current != nil && *current == tree,
			Missing:    !IsTree(path),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}
	return listed, nil
}

// Resolve returns the tree a command acts on: the one that is named, by its
// name or by its path, or the current tree when named is "".
//
// It fails with [orbital.CodeNoTree] if none is named and none is current;
// with [orbital.CodeNoSuchTree] if the one that is named is not in the
// registry, since a tree is not acted on because it is there; and with
// [orbital.CodeInvalidTree] if the tree is gone from its path.
func (r *Registry) Resolve(named string) (Registered, error) {
	var tree Registered
	switch {
	case named == "":
		current, err := r.Current()
		if err != nil {
			return Registered{}, err
		}
		if current == nil {
			return Registered{}, errorf(orbital.CodeNoTree, "no tree: no current tree is set")
		}
		tree = *current
	// what has a / in it is a path, and anything else a name
	case strings.Contains(named, "/"):
		found, err := r.Find(named)
		if err != nil {
			return Registered{}, err
		}
		if found == nil {
			return Registered{}, noSuchTree("at %s (register it with `tree add`)", named)
		}
		tree = *found
	default:
		name, err := orbital.ParseName(named)
		if err != nil {
			return Registered{}, noSuchTree("%s", named)
		}
		if tree, err = r.Get(name); err != nil {
			return Registered{}, err
		}
	}
	if !IsTree(tree.Path) {
		return Registered{}, gone(tree)
	}
	return tree, nil
}
