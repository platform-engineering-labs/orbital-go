package tree

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// A key is the user's and not a tree's: it is kept in the user's directory
// for orbital, beside the registry of trees, so that signing needs no tree
// and nothing a publisher does needs to write to one.
//
// Keys are not encrypted. What protects them is that the file and its
// directory are the user's alone, which is checked each time.

const (
	// KeysApplicationID is what says a SQLite database is a store of signing
	// keys.
	KeysApplicationID = 1330795339
	// KeysVersion is the version of the store's table that this
	// implementation reads and writes.
	KeysVersion = 1
	// KeysFile is the name of the store, in the user's directory.
	KeysFile = "signing.db"
)

// KeysSchema is the statements that make the store's table. It is the file
// the Rust implementation has as sql/signing.sql.
//
//go:embed signing.sql
var KeysSchema string

// KeyInfo is what is said of a key without the key itself.
type KeyInfo struct {
	// Publisher is the publisher the key signs for, which its certificate
	// says.
	Publisher opki.Domain
	KeyID     opki.KeyID
	Algorithm opki.Algorithm
	// Name is the name the certificate has.
	Name      string
	NotBefore time.Time
	NotAfter  time.Time
}

func infoOf(certificate *opki.Certificate) KeyInfo {
	return KeyInfo{
		Publisher: certificate.Domain(), KeyID: certificate.KeyID(), Algorithm: certificate.Algorithm(),
		Name: certificate.Name(), NotBefore: certificate.NotBefore().UTC(), NotAfter: certificate.NotAfter().UTC(),
	}
}

// StoredKey is a key and its certificate.
type StoredKey struct {
	Certificate *opki.Certificate
	Key         *opki.PrivateKey
}

// String does not write a key out, whoever asks.
func (k StoredKey) String() string {
	return fmt.Sprintf("StoredKey(%s %s, key redacted)", k.Certificate.Domain(), k.Certificate.KeyID())
}

// GoString is what %#v writes, which is no more than String does.
func (k StoredKey) GoString() string { return k.String() }

// KeyStore is the user's signing keys: one for a publisher.
type KeyStore struct {
	db *sql.DB
}

func invalidKey(format string, args ...any) error {
	return errorf(orbital.CodeInvalidKey, "invalid key: "+format, args...)
}

// checkKey checks that a key and a certificate go in the store together: the
// certificate is a signer's and the key is the certificate's.
func checkKey(certificate *opki.Certificate, key *opki.PrivateKey) error {
	if certificate.Role() != opki.RoleSigner {
		return invalidKey("certificate %s has role %s: a signer certificate is required", certificate.Name(), certificate.Role())
	}
	if !certificate.MatchesKey(key) {
		return invalidKey("the key does not match certificate %s", certificate.Name())
	}
	return nil
}

// OpenKeyStore opens the store in the user's directory dir. It returns nil if
// there is none.
//
// It fails with [orbital.CodeInvalidKey] if the file is not a key store, or
// it or its directory can be read by others or is another user's.
func OpenKeyStore(dir string) (*KeyStore, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, ioAt(dir, err)
	}
	file := filepath.Join(absolute, KeysFile)
	if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	if err := private(absolute, file); err != nil {
		return nil, err
	}
	db, err := openDB(file, "rw")
	if err != nil {
		return nil, err
	}
	notOne := func(err error) (*KeyStore, error) {
		db.Close()
		var known *orbital.Error
		if errors.As(dbError(err), &known) && known.Code == orbital.CodeInvalidTree {
			return nil, invalidKey("the key store is corrupt or not a database: %v", err)
		}
		return nil, dbError(err)
	}
	var id, version int64
	if err := db.QueryRow("PRAGMA application_id").Scan(&id); err != nil {
		return notOne(err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return notOne(err)
	}
	switch {
	case id != KeysApplicationID:
		db.Close()
		return nil, invalidKey("%s is not a key store", file)
	case version != KeysVersion:
		db.Close()
		return nil, errorf(orbital.CodeUnsupportedVersion, "unsupported version %d of the key store", version)
	}
	rows, err := db.Query("SELECT publisher, certificate, key FROM key LIMIT 0")
	if err != nil {
		db.Close()
		return nil, invalidKey("the key store does not have the expected schema: %v", err)
	}
	rows.Close()
	return &KeyStore{db: db}, nil
}

// OpenOrCreateKeyStore opens the store in dir, making an empty one if there
// is none, with its directory, both for the user alone.
func OpenOrCreateKeyStore(dir string) (*KeyStore, error) {
	if store, err := OpenKeyStore(dir); store != nil || err != nil {
		return store, err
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
	// A temporary file is made for its user alone. It is put in place whole,
	// so that a store is never found half made.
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
		fmt.Sprintf("PRAGMA application_id = %d", KeysApplicationID),
		fmt.Sprintf("PRAGMA user_version = %d", KeysVersion),
		KeysSchema,
	} {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			return nil, dbError(err)
		}
	}
	if err := db.Close(); err != nil {
		return nil, dbError(err)
	}
	file := filepath.Join(absolute, KeysFile)
	if err := os.Link(staged.Name(), file); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, ioAt(file, err)
	}
	store, err := OpenKeyStore(dir)
	if store == nil && err == nil {
		err = ioAt(file, fs.ErrNotExist)
	}
	return store, err
}

// Close closes the store.
func (s *KeyStore) Close() error {
	if err := s.db.Close(); err != nil {
		return dbError(err)
	}
	return nil
}

// Existing is what becomes of a key a publisher has already, when another is
// kept for it.
type Existing bool

const (
	// KeepExisting is that it stays, and the other is refused.
	KeepExisting Existing = false
	// ReplaceExisting is that it is replaced.
	ReplaceExisting Existing = true
)

// Import keeps a key and its certificate, for the publisher the certificate
// names. With [ReplaceExisting], a key the publisher has is replaced.
//
// It fails with [orbital.CodeInvalidKey] if the certificate is not a
// signer's, or the key is not the certificate's, and with
// [orbital.CodeKeyExists] if the publisher has a key, and it is not to be
// replaced: a publisher has one key in the store.
func (s *KeyStore) Import(certificate *opki.Certificate, key *opki.PrivateKey, existing Existing) (KeyInfo, error) {
	if err := checkKey(certificate, key); err != nil {
		return KeyInfo{}, err
	}
	pem, err := key.MarshalPEM()
	if err != nil {
		return KeyInfo{}, invalidKey("%v", err)
	}
	publisher := certificate.Domain().String()
	tx, err := s.db.Begin()
	if err != nil {
		return KeyInfo{}, dbError(err)
	}
	defer tx.Rollback()
	var held bool
	if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM key WHERE publisher = ?)", publisher).Scan(&held); err != nil {
		return KeyInfo{}, dbError(err)
	}
	if held && existing == KeepExisting {
		return KeyInfo{}, errorf(orbital.CodeKeyExists, "a key for %s already exists", publisher)
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO key (publisher, certificate, key) VALUES (?, ?, ?)",
		publisher, string(certificate.PEM()), string(pem))
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return KeyInfo{}, dbError(err)
	}
	return infoOf(certificate), nil
}

func readKey(publisher, certificateText, keyText string) (*StoredKey, error) {
	bad := func(format string, args ...any) (*StoredKey, error) {
		return nil, invalidKey("key for %s: %s", publisher, fmt.Sprintf(format, args...))
	}
	certificate, err := opki.ParseCertificatePEM([]byte(certificateText))
	if err != nil {
		return bad("%v", err)
	}
	key, err := opki.ParsePrivateKeyPEM([]byte(keyText))
	if err != nil {
		return bad("%v", err)
	}
	if err := checkKey(certificate, key); err != nil {
		return bad("%v", err)
	}
	if certificate.Domain().String() != publisher {
		return bad("its certificate belongs to %s", certificate.Domain())
	}
	return &StoredKey{Certificate: certificate, Key: key}, nil
}

// Get returns the key a publisher has, or nil if it has none.
//
// It fails with [orbital.CodeInvalidKey] if what the store has for the
// publisher is not a key and the certificate for it.
func (s *KeyStore) Get(publisher opki.Domain) (*StoredKey, error) {
	var certificate, key string
	err := s.db.QueryRow("SELECT certificate, key FROM key WHERE publisher = ?", publisher.String()).Scan(&certificate, &key)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, dbError(err)
	}
	return readKey(publisher.String(), certificate, key)
}

// Remove takes a publisher's key out of the store. It fails with
// [orbital.CodeNoSuchKey] if the publisher has none.
func (s *KeyStore) Remove(publisher opki.Domain) error {
	result, err := s.db.Exec("DELETE FROM key WHERE publisher = ?", publisher.String())
	if err != nil {
		return dbError(err)
	}
	if removed, _ := result.RowsAffected(); removed == 0 {
		return errorf(orbital.CodeNoSuchKey, "no key found for %s", publisher)
	}
	return nil
}

// List returns what the store has, in the order of the publishers, without
// the keys.
func (s *KeyStore) List() ([]KeyInfo, error) {
	rows, err := s.db.Query("SELECT publisher, certificate, key FROM key ORDER BY publisher")
	if err != nil {
		return nil, dbError(err)
	}
	defer rows.Close()
	listed := []KeyInfo{}
	for rows.Next() {
		var publisher, certificate, key string
		if err := rows.Scan(&publisher, &certificate, &key); err != nil {
			return nil, dbError(err)
		}
		stored, err := readKey(publisher, certificate, key)
		if err != nil {
			return nil, err
		}
		listed = append(listed, infoOf(stored.Certificate))
	}
	if err := rows.Err(); err != nil {
		return nil, dbError(err)
	}
	return listed, nil
}
