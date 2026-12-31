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
	"strings"

	opki "github.com/platform-engineering-labs/opki-go"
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
	StateVersion = 4
	// stateVersion1, stateVersion2 and stateVersion3 are the versions
	// before, which are read as they are, and made this one when they are
	// opened to be changed: the first has no config table, neither of the
	// first two has the tables of a tree's intent, and none has the table of
	// what was written when the tree was configured.
	stateVersion1 = 1
	stateVersion2 = 2
	stateVersion3 = 3
	// PropertiesNamespace is the namespace of config that holds the values a
	// Treefile was applied with.
	PropertiesNamespace = "properties"
	// TreeNamespace is the namespace of config that holds what the tree
	// itself is: the platform it is for, how it verifies, and how much it
	// keeps to reverse.
	TreeNamespace = "tree"
)

// StateUpgrade1 is the statements that make a database of version 1 one of
// version 2. It is the file the Rust implementation has as
// sql/state-1-to-2.sql.
//
//go:embed state-1-to-2.sql
var StateUpgrade1 string

// StateUpgrade2 is the statements that make a database of version 2 one of
// version 3. It is the file the Rust implementation has as
// sql/state-2-to-3.sql.
//
//go:embed state-2-to-3.sql
var StateUpgrade2 string

// StateUpgrade3 is the statements that make a database of version 3 one of
// version 4. It is the file the Rust implementation has as
// sql/state-3-to-4.sql.
//
//go:embed state-3-to-4.sql
var StateUpgrade3 string

// Setting is something a tree was told, as its config table has it.
type Setting struct {
	Name string
	// Kind is what the value is written as: for a property, String, Int,
	// Float, Boolean or unknown.
	Kind  string
	Value string
}

// Rendered is a file that was written when a tree was configured, as its
// rendered table has it.
type Rendered struct {
	// Path is where it is in the tree.
	Path orbital.TreePath
	// Package is the package whose template wrote it.
	Package orbital.PackageName
	// Name is the name of the template.
	Name string
	// Digest is the digest of what was written.
	Digest opki.Digest
}

// IntentRow is one thing a tree's intent says, as its intent table has it.
type IntentRow struct {
	// Kind is setting, repository, package or property.
	Kind string
	Name string
	// Written is what a property's value is written as, and nothing for the
	// rest.
	Written string
	Value   string
}

// IntentLayer is a Treefile a tree's intent is from, as its intent_layer
// table has it.
type IntentLayer struct {
	// Mode is exact, for one the intent was made anew from, or layer, for
	// one that was laid over it.
	Mode string
	// Origin is where the Treefile was, as it was named.
	Origin string
	// Applied is when it was applied, as RFC 3339 says a time.
	Applied string
	// Source is the Treefile as it was written.
	Source string
	// Replayable is whether it can be evaluated again from Source and Files
	// alone.
	Replayable bool
	// Files is the files it named and did not import, each where it was
	// beside the Treefile and its text, in the order of where they were.
	Files []IntentFile
}

// IntentFile is a file a Treefile of a tree's intent named and did not
// import, as its intent_layer_file table has it: the text of a template it
// gave by where its file is.
type IntentFile struct {
	// Path is where it was, beside the Treefile.
	Path string
	Text string
}

// Equal reports whether this is the Treefile other is, with the same files.
func (l IntentLayer) Equal(other IntentLayer) bool {
	return l.Mode == other.Mode && l.Origin == other.Origin && l.Applied == other.Applied &&
		l.Source == other.Source && l.Replayable == other.Replayable && slices.Equal(l.Files, other.Files)
}

// RecordedIntent is a tree's intent as its database has it: what is said,
// each kind in its order, and the Treefiles it is from, in the order they
// were applied.
type RecordedIntent struct {
	Rows   []IntentRow
	Layers []IntentLayer
}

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
	// KindTemplate is the path a template writes when the tree is
	// configured. It is the package's from when the package is installed,
	// whether or not anything was written there yet.
	KindTemplate Kind = "template"
)

// rank orders what is at a path: a directory that is only implied, which is
// the empty kind, then a directory, a file, a symlink and what a template
// wrote.
func (k Kind) rank() int {
	return slices.Index([]Kind{"", KindDir, KindFile, KindSymLink, KindTemplate}, k)
}

// kindOf returns what a package has at a path. The path a template writes
// is the package's from when it is installed, whether or not anything was
// written there yet.
func kindOf(action orbital.Action) (orbital.TreePath, Kind, bool) {
	switch a := action.(type) {
	case *orbital.Dir:
		return a.Path, KindDir, true
	case *orbital.File:
		return a.Path, KindFile, true
	case *orbital.SymLink:
		return a.Path, KindSymLink, true
	case *orbital.Template:
		return a.Path, KindTemplate, true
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
	// version is the version of the database's tables.
	version int64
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
	return pathsAmong(manifest.Contents())
}

// pathsAmong is [pathsOf] for some of what a package has.
func pathsAmong(actions []orbital.Action) map[string]Kind {
	paths := map[string]Kind{}
	for _, action := range actions {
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
		if err := createState(absolute, nil); err != nil {
			return nil, err
		}
	}
	db, err := openDB(absolute, mode)
	if err != nil {
		return nil, stateError(err)
	}
	// One of the version before is made this one where it may be written.
	// Where it is only read it is read as it is: whoever reads a tree need
	// not be who may change it.
	if access != ReadOnly {
		if err := upgradeState(db); err != nil {
			db.Close()
			return nil, err
		}
	}
	version, err := checkState(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &State{db: db, version: version}, nil
}

// upgradeState makes a database of a version before one of this version.
// One that is no tree's, or of any other version, is left as it is, and is
// said when it is checked.
func upgradeState(db *sql.DB) error {
	var id, version int64
	if err := db.QueryRow("PRAGMA application_id").Scan(&id); err != nil {
		return stateError(err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return stateError(err)
	}
	if id != StateApplicationID || version < stateVersion1 || version > stateVersion3 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return stateError(err)
	}
	defer tx.Rollback()
	// looked at again, now that nobody else is writing: and made each
	// version after its own in turn
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return stateError(err)
	}
	if version == stateVersion1 {
		if _, err := tx.Exec(StateUpgrade1); err != nil {
			return stateError(err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", stateVersion2)); err != nil {
			return stateError(err)
		}
		version = stateVersion2
	}
	if version == stateVersion2 {
		if _, err := tx.Exec(StateUpgrade2); err != nil {
			return stateError(err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", stateVersion3)); err != nil {
			return stateError(err)
		}
		version = stateVersion3
	}
	if version == stateVersion3 {
		if _, err := tx.Exec(StateUpgrade3); err != nil {
			return stateError(err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", StateVersion)); err != nil {
			return stateError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return stateError(err)
	}
	return nil
}

// Config returns what the tree was told in namespace, in the order of the
// names. A database of the first version has none.
func (s *State) Config(namespace string) ([]Setting, error) {
	settings := []Setting{}
	if s.version == stateVersion1 {
		return settings, nil
	}
	rows, err := s.db.Query("SELECT name, type, value FROM config WHERE namespace = ?1 ORDER BY name", namespace)
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var one Setting
		if err := rows.Scan(&one.Name, &one.Kind, &one.Value); err != nil {
			return nil, stateError(err)
		}
		settings = append(settings, one)
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	return settings, nil
}

// NamedSetting is a setting with the namespace it is in.
type NamedSetting struct {
	Namespace string
	Setting
}

// Settings returns everything the tree was told, each with its namespace, in
// the order of the namespaces and then of the names.
func (s *State) Settings() ([]NamedSetting, error) {
	settings := []NamedSetting{}
	if s.version == stateVersion1 {
		return settings, nil
	}
	rows, err := s.db.Query("SELECT namespace, name, type, value FROM config ORDER BY namespace, name")
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var one NamedSetting
		if err := rows.Scan(&one.Namespace, &one.Name, &one.Kind, &one.Value); err != nil {
			return nil, stateError(err)
		}
		settings = append(settings, one)
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	return settings, nil
}

// changeable reports a database of a version before, which has not the
// tables to write to, and is one only where it was opened to be read.
func (s *State) changeable() error {
	if s.version < StateVersion {
		return invalidState("the database is of an older version, and was not opened to be changed")
	}
	return nil
}

// Rendered returns what was written when the tree was configured, in the
// order of the paths. A database of a version before has none.
func (s *State) Rendered() ([]Rendered, error) {
	all := []Rendered{}
	if s.version < StateVersion {
		return all, nil
	}
	rows, err := s.db.Query("SELECT r.path, p.publisher, p.name, r.name, r.digest FROM rendered r " +
		"JOIN package p ON p.id = r.package ORDER BY r.path")
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var path, publisher, name, digest string
		var one Rendered
		if err := rows.Scan(&path, &publisher, &name, &one.Name, &digest); err != nil {
			return nil, stateError(err)
		}
		if one.Package, err = orbital.ParsePackageName(publisher + "/" + name); err == nil {
			if one.Digest, err = opki.ParseDigest(digest); err == nil {
				one.Path, err = orbital.ParseTreePath(path)
			}
		}
		if err != nil {
			return nil, invalidState("what was written at %s: %v", path, err)
		}
		all = append(all, one)
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	return all, nil
}

// SetRendered makes what is recorded as written for a package be written,
// each a path, the name of its template and the digest of what was written:
// what was recorded for it and is not among them is gone. The package of
// each is the one that is given, whatever it says.
//
// It fails with [orbital.CodeNotInstalled] where the package is not
// installed, and with [orbital.CodeInvalidTree] where a path is one another
// package wrote.
func (s *State) SetRendered(name orbital.PackageName, written []Rendered) error {
	if err := s.changeable(); err != nil {
		return err
	}
	return s.within(func(tx *sql.Tx) error {
		row, has, err := rowOf(tx, name)
		if err != nil {
			return err
		}
		if !has {
			return notInstalled(name)
		}
		if _, err := tx.Exec("DELETE FROM rendered WHERE package = ?1", row); err != nil {
			return stateError(err)
		}
		for _, one := range written {
			var taken int64
			err := tx.QueryRow("SELECT package FROM rendered WHERE path = ?1", one.Path.String()).Scan(&taken)
			if err == nil {
				return invalidState("%s was written by another package's template", one.Path)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return stateError(err)
			}
			_, err = tx.Exec("INSERT INTO rendered (path, package, name, digest) VALUES (?1, ?2, ?3, ?4)",
				one.Path.String(), row, one.Name, one.Digest.String())
			if err != nil {
				return stateError(err)
			}
		}
		return nil
	})
}

// Intent returns the tree's intent, or nil if it has none: it has none
// where no Treefile it is from is recorded. A database of a version before
// has none.
func (s *State) Intent() (*RecordedIntent, error) {
	if s.version < stateVersion3 {
		return nil, nil
	}
	intent := &RecordedIntent{Rows: []IntentRow{}}
	layers, err := s.db.Query("SELECT mode, origin, applied, source, replayable FROM intent_layer ORDER BY seq")
	if err != nil {
		return nil, stateError(err)
	}
	defer layers.Close()
	for layers.Next() {
		var one IntentLayer
		var replayable int64
		if err := layers.Scan(&one.Mode, &one.Origin, &one.Applied, &one.Source, &replayable); err != nil {
			return nil, stateError(err)
		}
		one.Replayable = replayable != 0
		intent.Layers = append(intent.Layers, one)
	}
	if err := layers.Err(); err != nil {
		return nil, stateError(err)
	}
	if len(intent.Layers) == 0 {
		return nil, nil
	}
	if s.version >= StateVersion {
		files, err := s.db.Query("SELECT layer, path, text FROM intent_layer_file ORDER BY layer, path")
		if err != nil {
			return nil, stateError(err)
		}
		defer files.Close()
		for files.Next() {
			var layer int64
			var one IntentFile
			if err := files.Scan(&layer, &one.Path, &one.Text); err != nil {
				return nil, stateError(err)
			}
			if layer >= 1 && layer <= int64(len(intent.Layers)) {
				intent.Layers[layer-1].Files = append(intent.Layers[layer-1].Files, one)
			}
		}
		if err := files.Err(); err != nil {
			return nil, stateError(err)
		}
	}
	rows, err := s.db.Query("SELECT kind, name, type, value FROM intent ORDER BY kind, seq")
	if err != nil {
		return nil, stateError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var one IntentRow
		if err := rows.Scan(&one.Kind, &one.Name, &one.Written, &one.Value); err != nil {
			return nil, stateError(err)
		}
		intent.Rows = append(intent.Rows, one)
	}
	if err := rows.Err(); err != nil {
		return nil, stateError(err)
	}
	return intent, nil
}

// SetIntent makes the tree's intent be intent, whole or not at all, in the
// place of the one it had: and with nil, leaves it with none.
func (s *State) SetIntent(intent *RecordedIntent) error {
	if err := s.changeable(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return stateError(err)
	}
	defer tx.Rollback()
	for _, table := range []string{"intent", "intent_layer"} {
		if _, err := tx.Exec("DELETE FROM " + table); err != nil {
			return stateError(err)
		}
	}
	if intent != nil {
		for seq, row := range intent.Rows {
			_, err := tx.Exec("INSERT INTO intent (kind, seq, name, type, value) VALUES (?1, ?2, ?3, ?4, ?5)",
				row.Kind, seq, row.Name, row.Written, row.Value)
			if err != nil {
				return stateError(err)
			}
		}
		for seq, layer := range intent.Layers {
			replayable := 0
			if layer.Replayable {
				replayable = 1
			}
			_, err := tx.Exec("INSERT INTO intent_layer (seq, mode, origin, applied, source, replayable) "+
				"VALUES (?1, ?2, ?3, ?4, ?5, ?6)",
				seq+1, layer.Mode, layer.Origin, layer.Applied, layer.Source, replayable)
			if err != nil {
				return stateError(err)
			}
			for _, file := range layer.Files {
				_, err := tx.Exec("INSERT INTO intent_layer_file (layer, path, text) VALUES (?1, ?2, ?3)",
					seq+1, file.Path, file.Text)
				if err != nil {
					return stateError(err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return stateError(err)
	}
	return nil
}

// Set tells the tree setting in namespace, in place of what it had there of
// that name. The rest of the namespace is as it was.
func (s *State) Set(namespace string, setting Setting) error {
	if err := s.changeable(); err != nil {
		return err
	}
	_, err := s.db.Exec("INSERT INTO config (namespace, name, type, value) VALUES (?1, ?2, ?3, ?4) "+
		"ON CONFLICT (namespace, name) DO UPDATE SET type = excluded.type, value = excluded.value",
		namespace, setting.Name, setting.Kind, setting.Value)
	if err != nil {
		return stateError(err)
	}
	return nil
}

// Unset takes out what the tree was told in namespace by name, and reports
// whether there was anything.
func (s *State) Unset(namespace, name string) (bool, error) {
	if err := s.changeable(); err != nil {
		return false, err
	}
	result, err := s.db.Exec("DELETE FROM config WHERE namespace = ?1 AND name = ?2", namespace, name)
	if err != nil {
		return false, stateError(err)
	}
	gone, err := result.RowsAffected()
	if err != nil {
		return false, stateError(err)
	}
	return gone > 0, nil
}

// SetConfig makes what the tree was told in namespace be settings, and
// nothing else: what it had there and is not among them is gone.
func (s *State) SetConfig(namespace string, settings []Setting) error {
	if err := s.changeable(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return stateError(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM config WHERE namespace = ?1", namespace); err != nil {
		return stateError(err)
	}
	for _, one := range settings {
		_, err := tx.Exec("INSERT INTO config (namespace, name, type, value) VALUES (?1, ?2, ?3, ?4)",
			namespace, one.Name, one.Kind, one.Value)
		if err != nil {
			return stateError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return stateError(err)
	}
	return nil
}

// MakeState makes the database at path, with settings in it from the start:
// it is put in place whole, so that there is never one without them.
func MakeState(path string, settings []NamedSetting) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return ioAt(path, err)
	}
	return createState(absolute, settings)
}

func createState(path string, settings []NamedSetting) error {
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
	for _, one := range settings {
		_, err := db.Exec("INSERT INTO config (namespace, name, type, value) VALUES (?1, ?2, ?3, ?4)",
			one.Namespace, one.Name, one.Kind, one.Value)
		if err != nil {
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

// checkState reports whether the database is a tree's, of a version that is
// read, and gives the version.
func checkState(db *sql.DB) (int64, error) {
	var id, version int64
	err := db.QueryRow("PRAGMA application_id").Scan(&id)
	if err == nil {
		err = db.QueryRow("PRAGMA user_version").Scan(&version)
	}
	switch {
	case err != nil:
		return 0, stateError(err)
	case id != StateApplicationID:
		return 0, invalidState("the file is not a tree database")
	case version < stateVersion1 || version > StateVersion:
		return 0, errorf(orbital.CodeUnsupportedVersion, "unsupported version %d of the tree's database", version)
	}
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		return 0, stateError(err)
	}
	probes := []string{
		"SELECT id, publisher, name, version, header, manifest, requested, frozen, installed_by FROM package LIMIT 0",
		"SELECT path, package, kind FROM object LIMIT 0",
		"SELECT id, policy, reverses, status FROM tx LIMIT 0",
		"SELECT publisher, name, address, shorthand, publish, priority, prune, enabled, fetch_credential, publish_credential FROM repository LIMIT 0",
		"SELECT publisher, name, channel FROM repository_channel LIMIT 0",
		"SELECT publisher, snapshot FROM trust LIMIT 0",
		"SELECT tx, seq, kind, target, dependents FROM tx_job LIMIT 0",
		"SELECT tx, seq, change, package, requested, frozen, done FROM tx_operation LIMIT 0",
	}
	if version >= stateVersion2 {
		probes = append(probes, "SELECT namespace, name, type, value FROM config LIMIT 0")
	}
	if version >= stateVersion3 {
		probes = append(probes,
			"SELECT kind, seq, name, type, value FROM intent LIMIT 0",
			"SELECT seq, mode, origin, applied, source, replayable FROM intent_layer LIMIT 0")
	}
	if version >= StateVersion {
		probes = append(probes,
			"SELECT path, package, name, digest FROM rendered LIMIT 0",
			"SELECT layer, path, text FROM intent_layer_file LIMIT 0")
	}
	for _, probe := range probes {
		rows, err := db.Query(probe)
		if err != nil {
			return 0, invalidState("the tables do not match the expected schema: %v", err)
		}
		rows.Close()
	}
	return version, nil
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
// replaced, and stays frozen if it was. What its templates wrote stays
// recorded of it, for each path the manifest has a template at still, under
// that template's name: what it has none at any more is recorded no longer.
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
	// what its templates wrote, each a path and a digest
	var written [][2]string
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
			// What its templates wrote is recorded of the package, and the
			// record goes with the row: so it is read first, and what the
			// one that is recorded has a template for still is recorded of
			// it again. What was written is there until it is written
			// again, and is known to be the package's meanwhile.
			rows, err := tx.Query("SELECT path, digest FROM rendered WHERE package = ?1", row)
			if err != nil {
				return stateError(err)
			}
			for rows.Next() {
				var one [2]string
				if err := rows.Scan(&one[0], &one[1]); err != nil {
					rows.Close()
					return stateError(err)
				}
				written = append(written, one)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return stateError(err)
			}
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
		for _, one := range written {
			found, _ := manifest.At(orbital.TreePath(one[0]))
			template, is := found.(*orbital.Template)
			if !is {
				continue
			}
			_, err := tx.Exec("INSERT INTO rendered (path, package, name, digest) VALUES (?1, ?2, ?3, ?4)",
				one[0], row, template.Name, one[1])
			if err != nil {
				return stateError(err)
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
	case KindDir, KindFile, KindSymLink, KindTemplate:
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
			if kind != KindFile && kind != KindSymLink && kind != KindTemplate {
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
	// And with what the templates of what is installed wrote. Most of it is
	// at a path its package has, which was looked at: but a tree has
	// templates of its own, and where one of those wrote is in no package.
	// What was written is a file, so nothing is with it at its path, above
	// it or beneath it.
	rendered, err := s.Rendered()
	if err != nil {
		return nil, err
	}
	for _, was := range rendered {
		if gone[was.Package] {
			continue
		}
		written := was.Path.String()
		for _, one := range all {
			for path, kind := range one.paths {
				beneath := strings.HasPrefix(path, written+"/")
				above := strings.HasPrefix(written, path+"/") && (kind == KindFile || kind == KindSymLink || kind == KindTemplate)
				if path == written || beneath || above {
					clash(path, Owner{one.name, kind}, Owner{was.Package, KindTemplate})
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
