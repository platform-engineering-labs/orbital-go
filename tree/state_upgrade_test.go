package tree_test

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"github.com/platform-engineering-labs/orbital-go/tree"
)

// A database of the version before has every table but config. It is read
// as it is, and made this version when it is opened to be changed.
func TestADatabaseOfTheVersionBeforeIsReadAndThenUpgraded(t *testing.T) {
	dir := t.TempDir()
	raw := func(path string, statements ...string) {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, statement := range statements {
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	schema := func(path string) []string {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, err := db.Query("SELECT sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var all []string
		for rows.Next() {
			var one string
			rows.Scan(&one)
			all = append(all, one)
		}
		return all
	}
	version := func(path string) int {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var is int
		if err := db.QueryRow("PRAGMA user_version").Scan(&is); err != nil {
			t.Fatal(err)
		}
		return is
	}
	open := func(path string, access tree.Access) *tree.State {
		t.Helper()
		state, err := tree.OpenState(path, access)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}

	// one as it is made now
	made := filepath.Join(dir, "new.db")
	open(made, tree.Writable).Close()
	if version(made) != tree.StateVersion {
		t.Fatalf("made with version %d", version(made))
	}
	// and one as it was made before: without the table, and saying so
	old := filepath.Join(dir, "old.db")
	open(old, tree.Writable).Close()
	raw(old, "DROP TABLE config", "PRAGMA user_version = 1")

	// read as it is: it keeps nothing, and is not changed by being read
	reader := open(old, tree.ReadOnly)
	if kept, err := reader.Config(tree.PropertiesNamespace); err != nil || len(kept) != 0 {
		t.Errorf("%v %v", kept, err)
	}
	if installed, err := reader.Installed(); err != nil || len(installed) != 0 {
		t.Errorf("%v %v", installed, err)
	}
	reader.Close()
	if version(old) != 1 {
		t.Errorf("reading made it version %d", version(old))
	}

	// opened to be changed, it is this version, with the same tables as one
	// that was made so
	state := open(old, tree.Writable)
	defer state.Close()
	if version(old) != tree.StateVersion {
		t.Errorf("version %d", version(old))
	}
	if !slices.Equal(schema(old), schema(made)) {
		t.Errorf("the tables differ:\n%q\n%q", schema(old), schema(made))
	}
	settings := []tree.Setting{
		{Name: "channel", Kind: "String", Value: "beta"},
		{Name: "reversible", Kind: "Int", Value: "9"},
	}
	kept := func(namespace string) []tree.Setting {
		t.Helper()
		got, err := state.Config(namespace)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if err := state.SetConfig(tree.PropertiesNamespace, settings); err != nil {
		t.Fatal(err)
	}
	// each namespace is its own
	if err := state.SetConfig("other", settings[:1]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept(tree.PropertiesNamespace), settings) {
		t.Errorf("%v", kept(tree.PropertiesNamespace))
	}
	// what a namespace is set to is all it has
	if err := state.SetConfig(tree.PropertiesNamespace, settings[1:]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept(tree.PropertiesNamespace), settings[1:]) || !slices.Equal(kept("other"), settings[:1]) || len(kept("none")) != 0 {
		t.Errorf("%v %v %v", kept(tree.PropertiesNamespace), kept("other"), kept("none"))
	}
	// one is set and unset alone, and the rest are as they were
	channel := tree.Setting{Name: "channel", Kind: "String", Value: "dev"}
	if err := state.Set(tree.PropertiesNamespace, channel); err != nil {
		t.Fatal(err)
	}
	if err := state.Set("other", channel); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept(tree.PropertiesNamespace), []tree.Setting{channel, settings[1]}) || !slices.Equal(kept("other"), []tree.Setting{channel}) {
		t.Errorf("%v %v", kept(tree.PropertiesNamespace), kept("other"))
	}
	for index, want := range []bool{true, false} {
		if gone, err := state.Unset(tree.PropertiesNamespace, "reversible"); err != nil || gone != want {
			t.Errorf("unset %d: %v %v", index, gone, err)
		}
	}
	if gone, _ := state.Unset("none", "channel"); gone {
		t.Error("something of a namespace that has nothing was unset")
	}
	// all of it, by namespace and then by name
	all, err := state.Settings()
	if err != nil {
		t.Fatal(err)
	}
	want := []tree.NamedSetting{{Namespace: "other", Setting: channel}, {Namespace: tree.PropertiesNamespace, Setting: channel}}
	if !slices.Equal(all, want) {
		t.Errorf("%v", all)
	}
	state.Close()

	// a version that is neither is refused, to read and to change
	raw(old, "PRAGMA user_version = 3")
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.OpenState(old, access); codeOf(err) != "unsupported-version" {
			t.Errorf("%v", err)
		}
	}
}
