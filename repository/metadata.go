package repository

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	// ApplicationID is what says a SQLite database is a repository's
	// metadata.
	ApplicationID = 1330790989
	// MetadataVersion is the version of the metadata's tables that this
	// implementation reads and writes.
	MetadataVersion = 1
)

// Schema is the statements that make the metadata's tables. It is the file
// the Rust implementation has as sql/metadata.sql.
//
//go:embed metadata.sql
var Schema string

func errorf(code orbital.Code, format string, args ...any) *orbital.Error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error {
	return errorf(orbital.CodeInvalidMetadata, "invalid metadata: "+format, args...)
}

// dbError is an error of the database: a file that is not one is not
// metadata, and anything else is the database's.
func dbError(err error) error {
	var failure *sqlite.Error
	if errors.As(err, &failure) {
		switch failure.Code() & 0xff {
		case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
			return invalid("%v", err)
		}
	}
	return errorf(orbital.CodeDatabase, "database error: %v", err)
}

// Channel is a name for some of the packages of a repository: stable, dev.
type Channel string

// ParseChannel reads a channel's name, which follows the rules of a
// package's name.
func ParseChannel(text string) (Channel, error) {
	if _, err := orbital.ParseName(text); err != nil {
		return "", errorf(orbital.CodeInvalidChannel, "invalid channel: %v", err)
	}
	return Channel(text), nil
}

func (c Channel) String() string { return string(c) }

// Entry is a package as a repository's metadata has it.
type Entry struct {
	Header *orbital.Header
	// Signatures is the package's Signature actions, in the order of its
	// manifest. There is at least one.
	Signatures []*orbital.Signature
	// Size is the size of the package's archive, in bytes.
	Size uint64
	// Channels is the channels the package is in, in order. There is at
	// least one.
	Channels []Channel
}

// Metadata is the metadata of one platform of a repository.
//
// It is a SQLite database. It is not signed and is not trusted: every row is
// checked as it is read, and a header from it is to be verified with the
// signatures beside it before anything acts on it.
type Metadata struct {
	db        *sql.DB
	publisher opki.Domain
	name      orbital.Name
	platform  orbital.Platform
}

func open(path, mode string) (*sql.DB, error) {
	// a path that is not from the root would be read as a host
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, ioAt(path, err)
	}
	address := url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}
	query := url.Values{"mode": {mode}}
	// one file, with nothing beside it once it is closed
	query.Add("_pragma", "journal_mode(DELETE)")
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "busy_timeout(10000)")
	address.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", address.String())
	if err != nil {
		return nil, dbError(err)
	}
	// what one statement does, the next one sees
	db.SetMaxOpenConns(1)
	return db, nil
}

func ioAt(path string, err error) error {
	return &orbital.Error{Code: orbital.CodeIO, Message: path + ": " + err.Error(), Err: err}
}

// CreateMetadata makes the metadata of platform for the repository
// publisher/name, with no packages, in a new file at path. It fails with
// [orbital.CodeIO] if there is a file at path already.
func CreateMetadata(path string, named RepositoryName, platform orbital.Platform) (*Metadata, error) {
	publisher, name := named.Publisher, named.Name
	if _, err := os.Lstat(path); err == nil {
		return nil, ioAt(path, os.ErrExist)
	}
	db, err := open(path, "rwc")
	if err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, dbError(err)
	}
	statements := []string{
		fmt.Sprintf("PRAGMA application_id = %d", ApplicationID),
		fmt.Sprintf("PRAGMA user_version = %d", MetadataVersion),
		Schema,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(statement); err != nil {
			tx.Rollback()
			db.Close()
			return nil, dbError(err)
		}
	}
	_, err = tx.Exec("INSERT INTO repository (publisher, name, os, arch) VALUES (?, ?, ?, ?)",
		publisher.String(), name.String(), platform.OS.String(), platform.Arch.String())
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		tx.Rollback()
		db.Close()
		return nil, dbError(err)
	}
	return checked(db)
}

// OpenMetadata opens the metadata at path, to change it.
func OpenMetadata(path string) (*Metadata, error) { return openWith(path, "rw") }

// OpenMetadataReadOnly opens the metadata at path, to read it and nothing
// else. This is how metadata that was fetched is opened.
func OpenMetadataReadOnly(path string) (*Metadata, error) { return openWith(path, "ro") }

func openWith(path, mode string) (*Metadata, error) {
	// SQLite would say only that it cannot open the file
	if _, err := os.Stat(path); err != nil {
		return nil, ioAt(path, err)
	}
	db, err := open(path, mode)
	if err != nil {
		return nil, err
	}
	return checked(db)
}

// checked checks that a database is metadata, of a version that is read
// here, and reads whose it is.
func checked(db *sql.DB) (m *Metadata, err error) {
	defer func() {
		if err != nil {
			db.Close()
		}
	}()
	pragma := func(name string) (int64, error) {
		var value int64
		if err := db.QueryRow("PRAGMA " + name).Scan(&value); err != nil {
			return 0, dbError(err)
		}
		return value, nil
	}
	id, err := pragma("application_id")
	if err != nil {
		return nil, err
	}
	if id != ApplicationID {
		return nil, invalid("the file is not repository metadata")
	}
	version, err := pragma("user_version")
	if err != nil {
		return nil, err
	}
	if version != MetadataVersion {
		return nil, errorf(orbital.CodeUnsupportedVersion, "unsupported format version %d: this implementation reads version 1", version)
	}
	// The tables are what the rules say, or a statement on them fails.
	for _, probe := range []string{
		"SELECT publisher, name, os, arch FROM repository LIMIT 0",
		"SELECT id, name, version, header, signatures, size FROM package LIMIT 0",
		"SELECT channel, package FROM channel LIMIT 0",
		"SELECT name, version FROM yanked LIMIT 0",
	} {
		rows, err := db.Query(probe)
		if err != nil {
			var failure *sqlite.Error
			if errors.As(err, &failure) && failure.Code()&0xff == sqlite3.SQLITE_ERROR {
				return nil, invalid("unexpected database schema: %v", err)
			}
			return nil, dbError(err)
		}
		rows.Close()
	}
	rows, err := db.Query("SELECT publisher, name, os, arch FROM repository")
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	var found [][4]string
	for rows.Next() {
		var row [4]string
		if err := rows.Scan(&row[0], &row[1], &row[2], &row[3]); err != nil {
			return nil, dbError(err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}
	if len(found) != 1 {
		return nil, invalid("the repository table must have exactly one row")
	}
	row := found[0]
	publisher, err := opki.ParseDomain(row[0])
	if err != nil {
		return nil, invalid("the repository table: %v", err)
	}
	// what is written is the one way a domain is written
	if publisher.String() != row[0] {
		return nil, invalid("the repository table: %q is not a domain in canonical form", row[0])
	}
	name, err := orbital.ParseName(row[1])
	if err != nil {
		return nil, invalid("the repository table: %v", err)
	}
	platform, err := orbital.ParsePlatform(row[2] + "-" + row[3])
	if err != nil {
		return nil, invalid("the repository table: %v", err)
	}
	return &Metadata{db: db, publisher: publisher, name: name, platform: platform}, nil
}

// Close closes the database.
func (m *Metadata) Close() error {
	if err := m.db.Close(); err != nil {
		return dbError(err)
	}
	return nil
}

// Publisher returns the publisher whose repository this is.
func (m *Metadata) Publisher() opki.Domain { return m.publisher }

// Name returns the repository's name, without its publisher.
func (m *Metadata) Name() orbital.Name { return m.name }

// Platform returns the platform this file is the metadata of.
func (m *Metadata) Platform() orbital.Platform { return m.platform }

func (m *Metadata) id(name, version string) (orbital.ID, error) {
	bad := func(err error) (orbital.ID, error) {
		return orbital.ID{}, invalid("%s@%s: %v", name, version, err)
	}
	parsedName, err := orbital.ParseName(name)
	if err != nil {
		return bad(err)
	}
	parsedVersion, err := orbital.ParseVersion(version)
	if err != nil {
		return bad(err)
	}
	if parsedVersion.String() != version {
		return bad(errors.New("the version is not in canonical form"))
	}
	return orbital.ID{
		Name:    orbital.PackageName{Publisher: m.publisher, Name: parsedName},
		Version: parsedVersion,
	}, nil
}

// inOrder sorts ids by name, as text, and then from the oldest version to
// the newest.
func inOrder(ids []orbital.ID) {
	slices.SortFunc(ids, func(a, b orbital.ID) int {
		if order := strings.Compare(a.Name.Name.String(), b.Name.Name.String()); order != 0 {
			return order
		}
		return a.Version.Compare(b.Version)
	})
}

// change runs a change to the metadata whole or not at all.
func (m *Metadata) change(do func(tx *sql.Tx) error) error {
	tx, err := m.db.Begin()
	if err != nil {
		return dbError(err)
	}
	if err := do(tx); err != nil {
		tx.Rollback()
		var known *orbital.Error
		if errors.As(err, &known) {
			return err
		}
		return dbError(err)
	}
	if err := tx.Commit(); err != nil {
		return dbError(err)
	}
	return nil
}

func noSuchPackage(id orbital.ID) error {
	return errorf(orbital.CodeNoSuchPackage, "package %s not found", id)
}

// rowOf returns the row of a package, if the file has it.
func (m *Metadata) rowOf(tx *sql.Tx, id orbital.ID) (int64, error) {
	if id.Name.Publisher != m.publisher {
		return 0, noSuchPackage(id)
	}
	var row int64
	err := tx.QueryRow("SELECT id FROM package WHERE name = ? AND version = ?",
		id.Name.Name.String(), id.Version.String()).Scan(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, noSuchPackage(id)
	}
	return row, err
}

// removeUnlisted removes the packages that are in no channel, and says which
// they were, in order.
func (m *Metadata) removeUnlisted(tx *sql.Tx) ([]orbital.ID, error) {
	rows, err := tx.Query("DELETE FROM package WHERE id NOT IN (SELECT package FROM channel) RETURNING name, version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	removed := []orbital.ID{}
	for rows.Next() {
		var name, version string
		if err := rows.Scan(&name, &version); err != nil {
			return nil, err
		}
		id, err := m.id(name, version)
		if err != nil {
			return nil, err
		}
		removed = append(removed, id)
	}
	inOrder(removed)
	return removed, rows.Err()
}

// Add adds a package, in one or more channels, and reports whether the file
// did not have it.
//
// A package the file has, with the same header, is put in the channels it is
// not in yet, and nothing else of it changes.
//
// It fails with [orbital.CodeNotOfRepository] for a package of another
// publisher or for another platform, [orbital.CodeNoSignature] without
// signatures, [orbital.CodeInvalidChannel] without channels,
// [orbital.CodeConflict] if the file has another package under the name and
// version, and [orbital.CodeYanked] if a package of the name and version was
// yanked.
func (m *Metadata) Add(header *orbital.Header, signatures []*orbital.Signature, size uint64, channels []Channel) (bool, error) {
	if err := header.Validate(); err != nil {
		return false, err
	}
	id, err := header.ID()
	if err != nil {
		return false, err
	}
	if header.Publisher != m.publisher {
		return false, errorf(orbital.CodeNotOfRepository,
			"%s is not published by %s, the publisher of this repository", id, m.publisher)
	}
	if header.Platform() != m.platform {
		return false, errorf(orbital.CodeNotOfRepository,
			"%s is for platform %s, but this metadata is for platform %s", id, header.Platform(), m.platform)
	}
	if len(signatures) == 0 {
		return false, errorf(orbital.CodeNoSignature, "the archive is not signed")
	}
	if len(channels) == 0 {
		return false, errorf(orbital.CodeInvalidChannel, "invalid channel: a package must be published to at least one channel")
	}
	if size > 1<<63-1 {
		return false, errorf(orbital.CodeInvalidManifest, "the archive is too large")
	}
	text, err := header.JSON()
	if err != nil {
		return false, err
	}
	name, version := header.Name.String(), header.Version.String()

	added := false
	err = m.change(func(tx *sql.Tx) error {
		var yanked bool
		err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM yanked WHERE name = ? AND version = ?)", name, version).Scan(&yanked)
		if err != nil {
			return err
		}
		if yanked {
			return errorf(orbital.CodeYanked, "%s was yanked and cannot be published again", id)
		}
		var row int64
		var held string
		err = tx.QueryRow("SELECT id, header FROM package WHERE name = ? AND version = ?", name, version).Scan(&row, &held)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			actions := make([]string, len(signatures))
			for index, signature := range signatures {
				actions[index] = string(signature.JSON())
			}
			result, err := tx.Exec("INSERT INTO package (name, version, header, signatures, size) VALUES (?, ?, ?, ?, ?)",
				name, version, string(text), "["+strings.Join(actions, ",")+"]", int64(size))
			if err != nil {
				return err
			}
			if row, err = result.LastInsertId(); err != nil {
				return err
			}
			added = true
		case err != nil:
			return err
		case held != string(text):
			return errorf(orbital.CodeConflict, "%s is already published with different contents", id)
		}
		for _, channel := range channels {
			if _, err := tx.Exec("INSERT OR IGNORE INTO channel (channel, package) VALUES (?, ?)", string(channel), row); err != nil {
				return err
			}
		}
		return nil
	})
	return added && err == nil, err
}

// AddToChannel puts a package in a channel, and reports whether it was not
// in it. It fails with [orbital.CodeNoSuchPackage] if the file does not have
// the package.
func (m *Metadata) AddToChannel(id orbital.ID, channel Channel) (bool, error) {
	added := false
	err := m.change(func(tx *sql.Tx) error {
		row, err := m.rowOf(tx, id)
		if err != nil {
			return err
		}
		result, err := tx.Exec("INSERT OR IGNORE INTO channel (channel, package) VALUES (?, ?)", string(channel), row)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		added = count == 1
		return err
	})
	return added && err == nil, err
}

// RemoveFromChannel takes a package from a channel. One taken from its last
// channel is removed. It returns whether it was in the channel, as how many
// places were taken away, and the packages that were removed: this one, or
// none. It fails with [orbital.CodeNoSuchPackage] if the file does not
// have the package.
func (m *Metadata) RemoveFromChannel(id orbital.ID, channel Channel) (Pruned, error) {
	var pruned Pruned
	err := m.change(func(tx *sql.Tx) error {
		row, err := m.rowOf(tx, id)
		if err != nil {
			return err
		}
		done, err := tx.Exec("DELETE FROM channel WHERE channel = ? AND package = ?", string(channel), row)
		if err != nil {
			return err
		}
		taken, err := done.RowsAffected()
		if err != nil {
			return err
		}
		pruned.Taken = int(taken)
		pruned.Removed, err = m.removeUnlisted(tx)
		return err
	})
	return pruned, err
}

// Yank takes a package from every channel, which removes it, and records
// that it was yanked: its name and version are not published again. It
// returns the packages that were removed: this one. It fails with
// [orbital.CodeNoSuchPackage] if the file does not have the package.
func (m *Metadata) Yank(id orbital.ID) ([]orbital.ID, error) {
	var removed []orbital.ID
	err := m.change(func(tx *sql.Tx) error {
		row, err := m.rowOf(tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM channel WHERE package = ?", row); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO yanked (name, version) VALUES (?, ?)", id.Name.Name.String(), id.Version.String()); err != nil {
			return err
		}
		removed, err = m.removeUnlisted(tx)
		return err
	})
	return removed, err
}

// Prune keeps, in each channel, the newest count versions of each name, and
// takes the rest from it. It returns the packages that are then in no
// channel, which are removed. A count of 0 keeps everything.
func (m *Metadata) Prune(count uint32) (Pruned, error) {
	pruned := Pruned{Removed: []orbital.ID{}}
	if count == 0 {
		return pruned, nil
	}
	err := m.change(func(tx *sql.Tx) error {
		rows, err := tx.Query("SELECT c.channel, p.name, p.version, p.id FROM channel c JOIN package p ON p.id = c.package")
		if err != nil {
			return err
		}
		type member struct {
			version orbital.Version
			row     int64
		}
		type group struct{ channel, name string }
		members := map[group][]member{}
		for rows.Next() {
			var channel, name, version string
			var row int64
			if err := rows.Scan(&channel, &name, &version, &row); err != nil {
				rows.Close()
				return err
			}
			id, err := m.id(name, version)
			if err != nil {
				rows.Close()
				return err
			}
			key := group{channel, name}
			members[key] = append(members[key], member{id.Version, row})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for key, versions := range members {
			slices.SortFunc(versions, func(a, b member) int { return b.version.Compare(a.version) })
			if len(versions) <= int(count) {
				continue
			}
			for _, old := range versions[count:] {
				done, err := tx.Exec("DELETE FROM channel WHERE channel = ? AND package = ?", key.channel, old.row)
				if err != nil {
					return err
				}
				if taken, err := done.RowsAffected(); err == nil {
					pruned.Taken += int(taken)
				}
			}
		}
		pruned.Removed, err = m.removeUnlisted(tx)
		return err
	})
	return pruned, err
}

// Pruned is what pruning did to a platform's metadata.
type Pruned struct {
	// Taken is how many places in channels were taken away. A package that
	// is taken from one channel and is still in another is not removed, and
	// the metadata is changed all the same.
	Taken int
	// Removed is the packages that are then in no channel, which were
	// removed, in order.
	Removed []orbital.ID
}

// forget takes a package out with no record that it was there: out of a copy
// that a reader keeps, when its header does not verify, and out of a
// repository's metadata, when its archive is gone.
func (m *Metadata) forget(id orbital.ID) error {
	return m.change(func(tx *sql.Tx) error {
		row, err := m.rowOf(tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM channel WHERE package = ?", row); err != nil {
			return err
		}
		_, err = tx.Exec("DELETE FROM package WHERE id = ?", row)
		return err
	})
}

// all returns every package, checked, in order: by name, as text, and then
// from the oldest version to the newest.
func (m *Metadata) all() ([]Entry, error) { return m.read(nil) }

// read returns the packages the file has, in order, or with only, the one of
// that name and version: read by the index there is of them, and no other
// row looked at.
func (m *Metadata) read(only *orbital.ID) ([]Entry, error) {
	which, ofWhich, wanted := "", "", []any{}
	if only != nil {
		which = " WHERE name = ?1 AND version = ?2"
		ofWhich = " WHERE package IN (SELECT id FROM package WHERE name = ?1 AND version = ?2)"
		wanted = []any{only.Name.Name.String(), only.Version.String()}
	}
	channels := map[int64][]Channel{}
	rows, err := m.db.Query("SELECT package, channel FROM channel"+ofWhich, wanted...)
	if err != nil {
		return nil, dbError(err)
	}
	for rows.Next() {
		var row int64
		var text string
		if err := rows.Scan(&row, &text); err != nil {
			rows.Close()
			return nil, dbError(err)
		}
		channel, err := ParseChannel(text)
		if err != nil {
			rows.Close()
			return nil, invalid("%v", err)
		}
		channels[row] = append(channels[row], channel)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}

	rows, err = m.db.Query("SELECT id, name, version, header, signatures, size FROM package"+which, wanted...)
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	entries := []Entry{}
	for rows.Next() {
		var row, size int64
		var name, version, headerText, signaturesText string
		if err := rows.Scan(&row, &name, &version, &headerText, &signaturesText, &size); err != nil {
			return nil, dbError(err)
		}
		bad := func(format string, args ...any) error {
			return invalid("%s@%s: %s", name, version, fmt.Sprintf(format, args...))
		}
		id, err := m.id(name, version)
		if err != nil {
			return nil, err
		}
		header, err := orbital.ParseHeader([]byte(headerText))
		if err != nil {
			return nil, bad("%v", err)
		}
		if header.Publisher != m.publisher || header.Platform() != m.platform {
			return nil, bad("the header is for a different publisher or platform")
		}
		if header.Name != id.Name.Name || header.Version.Compare(id.Version) != 0 {
			return nil, bad("the header is for a different package")
		}
		var actions []json.RawMessage
		if !strings.HasPrefix(strings.TrimSpace(signaturesText), "[") {
			return nil, bad("the signatures must be a non-empty list")
		}
		if err := json.Unmarshal([]byte(signaturesText), &actions); err != nil {
			return nil, bad("%v", err)
		}
		if len(actions) == 0 {
			return nil, bad("the signatures must be a non-empty list")
		}
		signatures := make([]*orbital.Signature, len(actions))
		for index, action := range actions {
			if signatures[index], err = orbital.ParseSignature(action); err != nil {
				return nil, bad("%v", err)
			}
		}
		if size < 0 {
			return nil, bad("the size is negative")
		}
		held, ok := channels[row]
		if !ok {
			return nil, bad("the package is not in any channel")
		}
		slices.Sort(held)
		entries = append(entries, Entry{Header: header, Signatures: signatures, Size: uint64(size), Channels: held})
	}
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		if order := strings.Compare(a.Header.Name.String(), b.Header.Name.String()); order != 0 {
			return order
		}
		return a.Header.Version.Compare(b.Header.Version)
	})
	return entries, nil
}

// Entries returns the packages that are in any of channels, each with every
// channel it is in, in order: by name, as text, and then from the oldest
// version to the newest.
//
// It fails with [orbital.CodeInvalidChannel] without channels, and with
// [orbital.CodeInvalidMetadata] if a row of the file breaks a rule.
func (m *Metadata) Entries(channels []Channel) ([]Entry, error) {
	if len(channels) == 0 {
		return nil, errorf(orbital.CodeInvalidChannel, "invalid channel: at least one channel is required to read a repository")
	}
	all, err := m.all()
	if err != nil {
		return nil, err
	}
	entries := []Entry{}
	for _, entry := range all {
		if slices.ContainsFunc(entry.Channels, func(held Channel) bool { return slices.Contains(channels, held) }) {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// Get returns the package id, or nil if the file does not have it.
func (m *Metadata) Get(id orbital.ID) (*Entry, error) {
	if id.Name.Publisher != m.publisher {
		return nil, nil
	}
	found, err := m.read(&id)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}

// Yanked returns the packages that were yanked, in order: by name, as text,
// and then from the oldest version to the newest.
//
// It fails with [orbital.CodeInvalidMetadata] if a row breaks a rule, or the
// file has a package that it says was yanked.
func (m *Metadata) Yanked() ([]orbital.ID, error) {
	rows, err := m.db.Query("SELECT y.name, y.version, EXISTS (SELECT 1 FROM package p WHERE p.name = y.name AND p.version = y.version) FROM yanked y")
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	yanked := []orbital.ID{}
	for rows.Next() {
		var name, version string
		var held bool
		if err := rows.Scan(&name, &version, &held); err != nil {
			return nil, dbError(err)
		}
		id, err := m.id(name, version)
		if err != nil {
			return nil, err
		}
		if held || id.Version.BuildTime.IsZero() {
			return nil, invalid("%s@%s: a yanked package must be a single build that the metadata no longer lists", name, version)
		}
		yanked = append(yanked, id)
	}
	inOrder(yanked)
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}
	return yanked, nil
}

// IDs returns the id of every package, in order, without a look at the rest
// of its row.
func (m *Metadata) IDs() ([]orbital.ID, error) {
	rows, err := m.db.Query("SELECT name, version FROM package")
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	ids := []orbital.ID{}
	for rows.Next() {
		var name, version string
		if err := rows.Scan(&name, &version); err != nil {
			return nil, dbError(err)
		}
		id, err := m.id(name, version)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	inOrder(ids)
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}
	return ids, nil
}

// Check checks every row, as reading does. It fails with
// [orbital.CodeInvalidMetadata] if a row breaks a rule.
func (m *Metadata) Check() error {
	if _, err := m.all(); err != nil {
		return err
	}
	_, err := m.Yanked()
	return err
}

// Channels returns the channels that have a package, in order.
func (m *Metadata) Channels() ([]Channel, error) {
	rows, err := m.db.Query("SELECT DISTINCT channel FROM channel")
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	channels := []Channel{}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, dbError(err)
		}
		channel, err := ParseChannel(text)
		if err != nil {
			return nil, invalid("%v", err)
		}
		channels = append(channels, channel)
	}
	slices.Sort(channels)
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}
	return channels, nil
}

// Len returns how many packages the file has.
func (m *Metadata) Len() (uint64, error) {
	var count int64
	if err := m.db.QueryRow("SELECT count(*) FROM package").Scan(&count); err != nil {
		return 0, dbError(err)
	}
	return uint64(count), nil
}
