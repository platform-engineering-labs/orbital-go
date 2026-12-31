package tree_test

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// A database of a version before has every table but those that were added
// since: config in the second, those of a tree's intent in the third, and
// what was written when it was configured in the fourth. It is read as it
// is, and made this version when it is opened to be changed.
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
	raw(old, "DROP TABLE config", "DROP TABLE intent_layer_file", "DROP TABLE intent", "DROP TABLE intent_layer", "DROP TABLE rendered", "PRAGMA user_version = 1")
	// and one as it was made after that: with config, and no intent
	second := filepath.Join(dir, "second.db")
	open(second, tree.Writable).Close()
	raw(second, "INSERT INTO config VALUES ('properties', 'channel', 'String', 'beta')",
		"DROP TABLE intent_layer_file", "DROP TABLE intent", "DROP TABLE intent_layer", "DROP TABLE rendered", "PRAGMA user_version = 2")
	reader := open(second, tree.ReadOnly)
	if kept, err := reader.Config(tree.PropertiesNamespace); err != nil || len(kept) != 1 {
		t.Errorf("%v %v", kept, err)
	}
	if intent, err := reader.Intent(); err != nil || intent != nil {
		t.Errorf("%v %v", intent, err)
	}
	// what has not the tables is not written to
	if err := reader.SetIntent(nil); codeOf(err) != "invalid-tree" {
		t.Errorf("%v", err)
	}
	reader.Close()
	if version(second) != 2 {
		t.Errorf("reading made it version %d", version(second))
	}
	state := open(second, tree.Writable)
	if version(second) != tree.StateVersion {
		t.Errorf("version %d", version(second))
	}
	if !slices.Equal(schema(second), schema(made)) {
		t.Errorf("the tables differ:\n%q\n%q", schema(second), schema(made))
	}
	// what it kept is kept, and it has no intent until it is given one
	if kept, err := state.Config(tree.PropertiesNamespace); err != nil || len(kept) != 1 {
		t.Errorf("%v %v", kept, err)
	}
	recorded := func() *tree.RecordedIntent {
		t.Helper()
		intent, err := state.Intent()
		if err != nil {
			t.Fatal(err)
		}
		return intent
	}
	if intent := recorded(); intent != nil {
		t.Errorf("%v", intent)
	}
	intent := &tree.RecordedIntent{
		// each kind in its order, and the kinds in the order of their names
		Rows: []tree.IntentRow{
			{Kind: "package", Name: "a.example/zeta", Value: "a.example/zeta"},
			{Kind: "package", Name: "a.example/app", Value: "a.example/app@1.0.0"},
			{Kind: "property", Name: "channel", Written: "String", Value: "beta"},
			{Kind: "setting", Name: "history", Value: "7"},
		},
		Layers: []tree.IntentLayer{
			// the files it named, in the order of where they were
			{Mode: "exact", Origin: "Treefile", Applied: "2026-12-30T00:00:00Z", Source: "amends \"orbital:/treefile.pkl\"\n", Replayable: true,
				Files: []tree.IntentFile{{Path: "a/x.otpl", Text: "one\n"}, {Path: "b.otpl", Text: "<%= two %>"}}},
			{Mode: "layer", Origin: "More", Applied: "2026-12-30T00:00:01Z", Source: "import \"other.pkl\"\n"},
		},
	}
	set := func(intent *tree.RecordedIntent) {
		t.Helper()
		if err := state.SetIntent(intent); err != nil {
			t.Fatal(err)
		}
	}
	set(intent)
	if got := recorded(); got == nil || !slices.Equal(got.Rows, intent.Rows) || !slices.EqualFunc(got.Layers, intent.Layers, tree.IntentLayer.Equal) {
		t.Errorf("%+v", got)
	}
	// one with no Treefile it is from is none
	set(&tree.RecordedIntent{Rows: intent.Rows})
	if got := recorded(); got != nil {
		t.Errorf("%+v", got)
	}
	set(intent)
	set(nil)
	if got := recorded(); got != nil {
		t.Errorf("%+v", got)
	}
	state.Close()

	// and one as it was made after that: with an intent, and nothing of
	// what was written when it was configured
	third := filepath.Join(dir, "third.db")
	state = open(third, tree.Writable)
	set(intent)
	state.Close()
	raw(third, "DROP TABLE rendered", "DROP TABLE intent_layer_file", "PRAGMA user_version = 3")
	// it has the intent, and none of the files its Treefiles named, which
	// that version did not keep
	intent = &tree.RecordedIntent{Rows: intent.Rows, Layers: slices.Clone(intent.Layers)}
	for at := range intent.Layers {
		intent.Layers[at].Files = nil
	}
	rendered := func(state *tree.State) []tree.Rendered {
		t.Helper()
		all, err := state.Rendered()
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	reader = open(third, tree.ReadOnly)
	if got, err := reader.Intent(); err != nil || got == nil || !slices.Equal(got.Rows, intent.Rows) || !slices.EqualFunc(got.Layers, intent.Layers, tree.IntentLayer.Equal) {
		t.Errorf("%+v %v", got, err)
	}
	if got := rendered(reader); len(got) != 0 {
		t.Errorf("%v", got)
	}
	// what has not the table is not written to
	if err := reader.SetRendered(orbital.PackageName{}, nil); codeOf(err) != "invalid-tree" {
		t.Errorf("%v", err)
	}
	reader.Close()
	if version(third) != 3 {
		t.Errorf("reading made it version %d", version(third))
	}
	state = open(third, tree.Writable)
	if version(third) != tree.StateVersion {
		t.Errorf("version %d", version(third))
	}
	if !slices.Equal(schema(third), schema(made)) {
		t.Errorf("the tables differ:\n%q\n%q", schema(third), schema(made))
	}
	if got := recorded(); got == nil || !slices.Equal(got.Rows, intent.Rows) || !slices.EqualFunc(got.Layers, intent.Layers, tree.IntentLayer.Equal) {
		t.Errorf("%+v", got)
	}
	if got := rendered(state); len(got) != 0 {
		t.Errorf("%v", got)
	}
	state.Close()

	// read as it is: it keeps nothing, and is not changed by being read
	reader = open(old, tree.ReadOnly)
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
	state = open(old, tree.Writable)
	defer state.Close()
	if version(old) != tree.StateVersion {
		t.Errorf("version %d", version(old))
	}
	if !slices.Equal(schema(old), schema(made)) {
		t.Errorf("the tables differ:\n%q\n%q", schema(old), schema(made))
	}
	settings := []tree.Setting{
		{Name: "channel", Kind: "String", Value: "beta"},
		{Name: "history", Kind: "Int", Value: "9"},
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
		if gone, err := state.Unset(tree.PropertiesNamespace, "history"); err != nil || gone != want {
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
	raw(old, "PRAGMA user_version = 5")
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.OpenState(old, access); codeOf(err) != "unsupported-version" {
			t.Errorf("%v", err)
		}
	}
}
