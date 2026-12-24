package tree

import (
	"cmp"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// A tree's database, state.db, has what is installed: a row for each
// installed package, with its whole manifest, and a row for each path a
// package has in the tree. Everybody may read it: it holds no secret.

const (
	// StateApplicationID is what says a SQLite database is a tree's.
	StateApplicationID = 1330795348
	// StateVersion is the version of the database's tables that this
	// implementation reads and writes.
	StateVersion = 1
)

// StateSchema is the statements that make the database's tables. It is the
// file the Rust implementation has as sql/state.sql.
//
//go:embed state.sql
var StateSchema string

// Kind is what a package has at a path.
type Kind string

const (
	KindDir     Kind = "dir"
	KindFile    Kind = "file"
	KindSymLink Kind = "symlink"
)

// rank orders what is at a path: a directory that is only implied, which is
// the empty kind, then a directory, a file and a symlink.
func (k Kind) rank() int {
	return slices.Index([]Kind{"", KindDir, KindFile, KindSymLink}, k)
}

func kindOf(action orbital.Action) (orbital.TreePath, Kind, bool) {
	switch a := action.(type) {
	case *orbital.Dir:
		return a.Path, KindDir, true
	case *orbital.File:
		return a.Path, KindFile, true
	case *orbital.SymLink:
		return a.Path, KindSymLink, true
	}
	return "", "", false
}

// Record is an installed package as the database has it.
type Record struct {
	Manifest *orbital.Manifest
	// Requested is whether it was asked for, as opposed to brought in by
	// something that needs it.
	Requested bool
	// Frozen: a frozen package stays as it is.
	Frozen bool
	// InstalledBy is the transaction that installed it.
	InstalledBy TransactionID
}

// Owner is a package and what it has at a path. A Kind that is empty is a
// directory that the package has only because it has something beneath it.
type Owner struct {
	Package orbital.PackageName
	Kind    Kind
}

func (o Owner) compare(other Owner) int {
	return cmp.Or(o.Package.Compare(other.Package), cmp.Compare(o.Kind.rank(), other.Kind.rank()))
}

func (o Owner) has() string {
	if o.Kind == "" {
		return o.Package.String() + " installs files inside it"
	}
	return fmt.Sprintf("%s installs a %s", o.Package, o.Kind)
}

// Clash is a path that two packages cannot both have.
//
// Two packages may have the same directory. Anything else that two have at
// one path is a clash, and so is a file or a symlink of one where the other
// has something beneath it, which needs a directory there.
type Clash struct {
	Path string
	// First and Second are the two packages and what each has there, in the
	// order of their names.
	First, Second Owner
}

func (c Clash) String() string {
	return fmt.Sprintf("%s: %s, %s", c.Path, c.First.has(), c.Second.has())
}

func (c Clash) compare(other Clash) int {
	return cmp.Or(cmp.Compare(c.Path, other.Path), c.First.compare(other.First), c.Second.compare(other.Second))
}

// State is a tree's database.
type State struct {
	db *sql.DB
}

func stateError(err error) error {
	var failure *sqlite.Error
	if errors.As(err, &failure) {
		switch failure.Code() & 0xff {
		case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
			return errorf(orbital.CodeInvalidTree, "invalid tree: the tree database is corrupt or not a database: %v", err)
		}
	}
	return errorf(orbital.CodeDatabase, "database error: %v", err)
}

func invalidState(format string, args ...any) error {
	return errorf(orbital.CodeInvalidTree, "invalid tree: tree database: "+format, args...)
}

// pathsOf returns the paths a package has, each with what it has there, and
// the paths it has only because it has something beneath them, which are
// directories and have the empty kind.
func pathsOf(manifest *orbital.Manifest) map[string]Kind {
	paths := map[string]Kind{}
	for _, action := range manifest.Contents() {
		path, kind, ok := kindOf(action)
		if !ok {
			continue
		}
		text := path.String()
		for index := range len(text) {
			if text[index] == '/' {
				if _, has := paths[text[:index]]; !has {
					paths[text[:index]] = ""
				}
			}
		}
		paths[text] = kind
	}
	return paths
}

// together reports whether two packages can both have what they have at one
// path: only two directories can.
func together(one, other Kind) bool {
	return (one == "" || one == KindDir) && (other == "" || other == KindDir)
}

// OpenState opens the database at path, to read it or to change it. One that
// is to be changed is made if it is not there.
//
// It fails with [orbital.CodeIO] if it is to be read and is not there, and
// with [orbital.CodeInvalidTree] if the file is not a tree's database.
func OpenState(path string, access Access) (*State, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, ioAt(path, err)
	}
	info, err := os.Stat(absolute)
	there := err == nil && info.Mode().IsRegular()
	mode := "rw"
	switch {
	case access == ReadOnly && err != nil:
		return nil, ioAt(path, err)
	case access == ReadOnly:
		mode = "ro"
	case !there:
		if err := createState(absolute); err != nil {
			return nil, err
		}
	}
	db, err := openDB(absolute, mode)
	if err != nil {
		return nil, stateError(err)
	}
	if err := checkState(db); err != nil {
		db.Close()
		return nil, err
	}
	return &State{db: db}, nil
}

func createState(path string) error {
	dir := filepath.Dir(path)
	// made under another name and put in place whole, and for everybody to
	// read, whatever the mask of the process is
	staged, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return ioAt(dir, err)
	}
	staged.Close()
	defer os.Remove(staged.Name())
	db, err := openDB(staged.Name(), "rw")
	if err != nil {
		return stateError(err)
	}
	for _, statement := range []string{
		fmt.Sprintf("PRAGMA application_id = %d", StateApplicationID),
		fmt.Sprintf("PRAGMA user_version = %d", StateVersion),
		StateSchema,
	} {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			return stateError(err)
		}
	}
	if err := db.Close(); err != nil {
		return stateError(err)
	}
	if err := os.Chmod(staged.Name(), 0o644); err != nil {
		return ioAt(path, err)
	}
	if err := os.Rename(staged.Name(), path); err != nil {
		return ioAt(path, err)
	}
	return nil
}

func checkState(db *sql.DB) error {
	var id, version int64
	err := db.QueryRow("PRAGMA application_id").Scan(&id)
	if err == nil {
		err = db.QueryRow("PRAGMA user_version").Scan(&version)
	}
	switch {
	case err != nil:
		return stateError(err)
	case id != StateApplicationID:
		return invalidState("the file is not a tree database")
	case version != StateVersion:
		return errorf(orbital.CodeUnsupportedVersion, "unsupported version %d of the tree's database", version)
	}
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		return stateError(err)
	}
	for _, probe := range []string{
		"SELECT id, publisher, name, version, header, manifest, requested, frozen, installed_by FROM package LIMIT 0",
		"SELECT path, package, kind FROM object LIMIT 0",
		"SELECT id, policy, reverses, status FROM tx LIMIT 0",
		"SELECT publisher, name, address, shorthand, publish, priority, prune, enabled, fetch_credential, publish_credential FROM repository LIMIT 0",
		"SELECT publisher, name, channel FROM repository_channel LIMIT 0",
		"SELECT publisher, snapshot FROM trust LIMIT 0",
		"SELECT tx, seq, kind, target, dependents FROM tx_job LIMIT 0",
		"SELECT tx, seq, change, package, requested, frozen, done FROM tx_operation LIMIT 0",
	} {
		rows, err := db.Query(probe)
		if err != nil {
			return invalidState("the tables do not match the expected schema: %v", err)
		}
		rows.Close()
	}
	return nil
}

// Close closes the database.
func (s *State) Close() error { return s.db.Close() }

// Installed returns what is installed, as the solver takes it, in the order
// of the names: each package's header, and whether it is frozen and was
// asked for. Only the headers are read.
func (s *State) Installed() ([]solve.Installed, error) {
	rows, err := s.db.Query("SELECT publisher, name, header, requested, frozen FROM package")
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	var installed []solve.Installed
	for rows.Next() {
		var publisher, name, text string
		var requested, frozen bool
		if err := rows.Scan(&publisher, &name, &text, &requested, &frozen); err != nil {
			return nil, stateError(err)
		}
		header, err := orbital.ParseHeader([]byte(text))
		if err != nil {
			return nil, invalidState("%s/%s: %v", publisher, name, err)
		}
		if header.Publisher.String() != publisher || header.Name.String() != name {
			return nil, invalidState("%s/%s: the header belongs to a different package", publisher, name)
		}
		installed = append(installed, solve.Installed{Header: header, Frozen: frozen, Requested: requested})
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	slices.SortFunc(installed, func(a, b solve.Installed) int {
		return a.Header.PackageName().Compare(b.Header.PackageName())
	})
	return installed, nil
}

// Get returns the record of an installed package, or nil if it is not
// installed.
func (s *State) Get(name orbital.PackageName) (*Record, error) {
	var text, by string
	var requested, frozen bool
	err := s.db.QueryRow(
		"SELECT manifest, requested, frozen, installed_by FROM package WHERE publisher = ?1 AND name = ?2",
		name.Publisher.String(), name.Name.String(),
	).Scan(&text, &requested, &frozen, &by)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, stateError(err)
	}
	manifest, err := orbital.ParseManifest([]byte(text))
	if err != nil {
		return nil, invalidState("%s: %v", name, err)
	}
	if manifest.Header().PackageName() != name {
		return nil, invalidState("%s: the manifest belongs to a different package", name)
	}
	id, err := ParseTransactionID(by)
	if err != nil {
		return nil, invalidState("%s: %v", name, err)
	}
	return &Record{Manifest: manifest, Requested: requested, Frozen: frozen, InstalledBy: id}, nil
}

// within does one change, whole or not at all.
func (s *State) within(change func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return stateError(err)
	}
	if err := change(tx); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return stateError(err)
	}
	return nil
}

// rowOf returns the row of a package, or false if it has none.
func rowOf(tx *sql.Tx, name orbital.PackageName) (int64, bool, error) {
	var row int64
	err := tx.QueryRow("SELECT id FROM package WHERE publisher = ?1 AND name = ?2",
		name.Publisher.String(), name.Name.String()).Scan(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, stateError(err)
	}
	return row, true, nil
}

func notInstalled(name orbital.PackageName) error {
	return errorf(orbital.CodeNotInstalled, "%s is not installed", name)
}

// Record records that a package is installed: its manifest, whether it was
// asked for, and the transaction that installed it. It is written whole or
// not at all. A package that is recorded already, of any version, is
// replaced, and stays frozen if it was.
func (s *State) Record(manifest *orbital.Manifest, requested bool, by TransactionID) error {
	return s.within(func(tx *sql.Tx) error { return recordIn(tx, manifest, requested, false, by) })
}

func recordIn(tx *sql.Tx, manifest *orbital.Manifest, requested, frozen bool, by TransactionID) error {
	header := manifest.Header()
	name := header.PackageName()
	headerJSON, err := header.JSON()
	if err != nil {
		return err
	}
	{
		row, has, err := rowOf(tx, name)
		if err != nil {
			return err
		}
		if has {
			var was bool
			if err := tx.QueryRow("SELECT frozen FROM package WHERE id = ?1", row).Scan(&was); err != nil {
				return stateError(err)
			}
			frozen = frozen || was
			if _, err := tx.Exec("DELETE FROM package WHERE id = ?1", row); err != nil {
				return stateError(err)
			}
		}
		result, err := tx.Exec(
			"INSERT INTO package (publisher, name, version, header, manifest, requested, frozen, installed_by) "+
				"VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)",
			name.Publisher.String(), name.Name.String(), header.Version.String(), string(headerJSON),
			string(manifest.JSON()), requested, frozen, by.String(),
		)
		if err != nil {
			return stateError(err)
		}
		row, err = result.LastInsertId()
		if err != nil {
			return stateError(err)
		}
		insert, err := tx.Prepare("INSERT INTO object (path, package, kind) VALUES (?1, ?2, ?3)")
		if err != nil {
			return stateError(err)
		}
		defer insert.Close()
		for _, action := range manifest.Contents() {
			if path, kind, ok := kindOf(action); ok {
				if _, err := insert.Exec(path.String(), row, string(kind)); err != nil {
					return stateError(err)
				}
			}
		}
		return nil
	}
}

// Forget takes a package out of what is installed, with every path it has,
// and returns what was recorded of it. It fails with
// [orbital.CodeNotInstalled] if it is not recorded.
func (s *State) Forget(name orbital.PackageName) (*Record, error) {
	record, err := s.Get(name)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, notInstalled(name)
	}
	if _, err := s.db.Exec("DELETE FROM package WHERE publisher = ?1 AND name = ?2",
		name.Publisher.String(), name.Name.String()); err != nil {
		return nil, stateError(err)
	}
	return record, nil
}

func (s *State) flag(column string, name orbital.PackageName, value bool) (bool, error) {
	if err := s.settled(); err != nil {
		return false, err
	}
	changed := false
	err := s.within(func(tx *sql.Tx) error {
		row, has, err := rowOf(tx, name)
		if err != nil {
			return err
		}
		if !has {
			return notInstalled(name)
		}
		result, err := tx.Exec(
			fmt.Sprintf("UPDATE package SET %[1]s = ?1 WHERE id = ?2 AND %[1]s != ?1", column), value, row)
		if err != nil {
			return stateError(err)
		}
		count, err := result.RowsAffected()
		changed = count == 1
		if err != nil {
			return stateError(err)
		}
		return nil
	})
	return changed, err
}

// SetFrozen freezes an installed package, or thaws it, and reports whether
// that changed anything. It fails with [orbital.CodeNotInstalled] if it is
// not installed: only what is installed is frozen, and with
// [orbital.CodeUnfinishedTransaction] while a transaction is open.
func (s *State) SetFrozen(name orbital.PackageName, frozen bool) (bool, error) {
	return s.flag("frozen", name, frozen)
}

// SetRequested says whether an installed package was asked for, and reports
// whether that changed anything.
func (s *State) SetRequested(name orbital.PackageName, requested bool) (bool, error) {
	return s.flag("requested", name, requested)
}

const ownersAt = "SELECT p.publisher, p.name, o.kind FROM object o JOIN package p ON p.id = o.package WHERE o.path = ?1"

func (s *State) ownersAt(path string) ([]Owner, error) {
	rows, err := s.db.Query(ownersAt, path)
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	var owners []Owner
	for rows.Next() {
		var publisher, name, kind string
		if err := rows.Scan(&publisher, &name, &kind); err != nil {
			return nil, stateError(err)
		}
		owner, err := heldBy(publisher, name, kind)
		if err != nil {
			return nil, err
		}
		owners = append(owners, owner)
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	slices.SortFunc(owners, Owner.compare)
	return owners, nil
}

func heldBy(publisher, name, kind string) (Owner, error) {
	parsed, err := orbital.ParsePackageName(publisher + "/" + name)
	if err != nil {
		return Owner{}, invalidState("%s/%s: %v", publisher, name, err)
	}
	switch Kind(kind) {
	case KindDir, KindFile, KindSymLink:
		return Owner{Package: parsed, Kind: Kind(kind)}, nil
	}
	return Owner{}, invalidState("unknown path kind %q", kind)
}

// Owners returns the packages that have something at a path, each with what
// it has, in the order of the names.
func (s *State) Owners(path orbital.TreePath) ([]Owner, error) {
	return s.ownersAt(path.String())
}

// Needs reports whether a package that is installed, apart from those of
// apart, has something at path or beneath it.
func (s *State) Needs(path string, apart []orbital.PackageName) (bool, error) {
	rows, err := s.db.Query(
		"SELECT p.publisher, p.name FROM object o JOIN package p ON p.id = o.package "+
			"WHERE o.path = ?1 OR (o.path >= ?2 AND o.path < ?3)", path, path+"/", path+"0")
	if err != nil {
		return false, stateError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var publisher, name string
		if err := rows.Scan(&publisher, &name); err != nil {
			return false, stateError(err)
		}
		parsed, err := orbital.ParsePackageName(publisher + "/" + name)
		if err != nil {
			return false, invalidState("%s/%s: %v", publisher, name, err)
		}
		if !slices.Contains(apart, parsed) {
			return true, nil
		}
	}
	return false, wrapState(rows.Err())
}

// Clashes returns the paths that the packages incoming cannot have, were
// they installed and the packages leaving removed: where two of them clash,
// or one clashes with a package that is installed and stays. In order.
//
// A package of incoming takes the place of one that is installed under its
// name, which is not looked at.
func (s *State) Clashes(incoming []*orbital.Manifest, leaving []orbital.PackageName) ([]Clash, error) {
	found := map[Clash]bool{}
	clash := func(path string, one, other Owner) {
		if one.Package.Compare(other.Package) > 0 {
			one, other = other, one
		}
		found[Clash{Path: path, First: one, Second: other}] = true
	}

	type coming struct {
		name  orbital.PackageName
		paths map[string]Kind
	}
	gone := map[orbital.PackageName]bool{}
	for _, name := range leaving {
		gone[name] = true
	}
	var all []coming
	for _, manifest := range incoming {
		name := manifest.Header().PackageName()
		all = append(all, coming{name, pathsOf(manifest)})
		gone[name] = true
	}
	// among those that are coming
	for index, one := range all {
		for _, other := range all[index+1:] {
			for path, kind := range one.paths {
				if their, has := other.paths[path]; has && !together(kind, their) {
					clash(path, Owner{one.name, kind}, Owner{other.name, their})
				}
			}
		}
	}
	// with what is installed and stays
	for _, one := range all {
		for path, kind := range one.paths {
			owners, err := s.ownersAt(path)
			if err != nil {
				return nil, err
			}
			for _, other := range owners {
				if !gone[other.Package] && !together(kind, other.Kind) {
					clash(path, Owner{one.name, kind}, other)
				}
			}
			if kind != KindFile && kind != KindSymLink {
				continue
			}
			// what is installed beneath the path, which needs a directory
			// there: every path that starts with this one and a /
			beneath, err := s.beneath(path)
			if err != nil {
				return nil, err
			}
			for _, other := range beneath {
				if !gone[other] {
					clash(path, Owner{one.name, kind}, Owner{Package: other})
				}
			}
		}
	}
	clashes := make([]Clash, 0, len(found))
	for clash := range found {
		clashes = append(clashes, clash)
	}
	slices.SortFunc(clashes, Clash.compare)
	return clashes, nil
}

func (s *State) beneath(path string) ([]orbital.PackageName, error) {
	rows, err := s.db.Query(
		"SELECT DISTINCT p.publisher, p.name FROM object o JOIN package p ON p.id = o.package "+
			"WHERE o.path >= ?1 AND o.path < ?2", path+"/", path+"0")
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	var names []orbital.PackageName
	for rows.Next() {
		var publisher, name string
		if err := rows.Scan(&publisher, &name); err != nil {
			return nil, stateError(err)
		}
		parsed, err := orbital.ParsePackageName(publisher + "/" + name)
		if err != nil {
			return nil, invalidState("%s/%s: %v", publisher, name, err)
		}
		names = append(names, parsed)
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	return names, nil
}
