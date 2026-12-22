package repository_test

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// Metadata that was not written by the rules is refused. The files are made
// here with SQLite itself, since nothing in the package writes one.

// changedFile is a sound file with one package in stable, and then change
// run on it.
func changedFile(t *testing.T, change string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metadata.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	statements := []string{
		fmt.Sprintf("PRAGMA application_id = %d", repository.ApplicationID),
		fmt.Sprintf("PRAGMA user_version = %d", repository.MetadataVersion),
		repository.Schema,
		"INSERT INTO repository VALUES ('a.example', 'main', 'linux', 'arm64')",
		fmt.Sprintf("INSERT INTO package VALUES (1, 'app', '1.0.0_%s', '%s', '[%s]', 100)", built, headerText("app", "1.0.0"), signatureText("a")),
		"INSERT INTO channel VALUES ('stable', 1)",
	}
	if change != "" {
		statements = append(statements, change)
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return path
}

// readChanged is what reading stable, and what was yanked, from a file that
// was changed gives: ok, or an error's code.
func readChanged(t *testing.T, change string) string {
	t.Helper()
	metadata, err := repository.OpenMetadataReadOnly(changedFile(t, change))
	if err != nil {
		return orbital.CodeOf(err)
	}
	defer metadata.Close()
	if _, err := metadata.Entries([]repository.Channel{"stable"}); err != nil {
		return orbital.CodeOf(err)
	}
	if _, err := metadata.Yanked(); err != nil {
		return orbital.CodeOf(err)
	}
	return "ok"
}

func TestMetadataThatBreaksARuleIsRefused(t *testing.T) {
	cases := map[string]string{
		"": "ok",
		"INSERT INTO yanked VALUES ('lib', '1.0.0_20261221T093000Z')": "ok",
		// a file that is not metadata
		"PRAGMA application_id = 7":            "invalid-metadata",
		"PRAGMA user_version = 2":              "unsupported-version",
		"DROP TABLE channel":                   "invalid-metadata",
		"ALTER TABLE package DROP COLUMN size": "invalid-metadata",
		"DELETE FROM repository":               "invalid-metadata",
		"INSERT INTO repository VALUES ('b.example', 'other', 'linux', 'arm64')": "invalid-metadata",
		"UPDATE repository SET publisher = 'Not A Domain'":                       "invalid-metadata",
		"UPDATE repository SET name = 'Main'":                                    "invalid-metadata",
		"UPDATE repository SET arch = 'x8664', os = 'darwin'":                    "invalid-metadata",
		// a header that is not one, or is not this row's
		"UPDATE package SET header = '{}'":                                                "invalid-metadata",
		"UPDATE package SET name = 'lib'":                                                 "invalid-metadata",
		"UPDATE package SET version = '2.0.0_20261221T093000Z'":                           "invalid-metadata",
		"UPDATE package SET version = '1.0.0'":                                            "invalid-metadata",
		"UPDATE package SET header = replace(header, 'a.example', 'b.example')":           "invalid-metadata",
		`UPDATE package SET header = replace(header, '"arch":"arm64"', '"arch":"x8664"')`: "invalid-metadata",
		// signatures that are not one or more
		"UPDATE package SET signatures = '[]'": "invalid-metadata",
		"UPDATE package SET signatures = '{}'": "invalid-metadata",
		`UPDATE package SET signatures = '[{"type":"Dir","path":"a","owner":"root","group":"root","mode":"0755"}]'`: "invalid-metadata",
		"UPDATE package SET size = -1": "invalid-metadata",
		// channels
		"DELETE FROM channel":                   "invalid-metadata",
		"UPDATE channel SET channel = 'Stable'": "invalid-metadata",
		"INSERT INTO channel VALUES ('', 1)":    "invalid-metadata",
		// what was yanked
		"INSERT INTO yanked VALUES ('app', '1.0.0_20261221T093000Z')": "invalid-metadata",
		"INSERT INTO yanked VALUES ('Lib', '1.0.0_20261221T093000Z')": "invalid-metadata",
		"INSERT INTO yanked VALUES ('lib', '1.0.0')":                  "invalid-metadata",
		"INSERT INTO yanked VALUES ('lib', 'one')":                    "invalid-metadata",
	}
	for change, want := range cases {
		if got := readChanged(t, change); got != want {
			t.Errorf("%q: got %s, want %s", change, got, want)
		}
	}
}

func TestAFileThatIsNotADatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metadata.db")
	if err := os.WriteFile(path, []byte("not a database, and long enough to be read as one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.OpenMetadataReadOnly(path); orbital.CodeOf(err) != "invalid-metadata" {
		t.Errorf("got %v", err)
	}
}

func TestReadOnlyMetadataIsNotWritten(t *testing.T) {
	metadata, err := repository.OpenMetadataReadOnly(changedFile(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer metadata.Close()
	id, _ := orbital.ParseID(idText("app", "1.0.0"))
	if _, err := metadata.Yank(id); orbital.CodeOf(err) != "database" {
		t.Errorf("got %v", err)
	}
	if count, _ := metadata.Len(); count != 1 {
		t.Errorf("it has %d packages", count)
	}
}
