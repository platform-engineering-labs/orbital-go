package tree_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type stateStep struct {
	Op        string   `json:"op"`
	Manifest  *string  `json:"manifest"`
	Requested bool     `json:"requested"`
	By        *string  `json:"by"`
	Package   *string  `json:"package"`
	Path      *string  `json:"path"`
	Manifests []string `json:"manifests"`
	Leaving   []string `json:"leaving"`
}

type stateHeld struct {
	ID        string `json:"id"`
	Requested bool   `json:"requested"`
	Frozen    bool   `json:"frozen"`
	By        string `json:"by"`
}

type stateCase struct {
	Name   string      `json:"name"`
	Steps  []stateStep `json:"steps"`
	Expect struct {
		Steps     []string    `json:"steps"`
		Installed []stateHeld `json:"installed"`
	} `json:"expect"`
}

func (s stateStep) run(t *testing.T, state *tree.State) (string, error) {
	name := func() orbital.PackageName {
		name, err := orbital.ParsePackageName(*s.Package)
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	flag := func(changed bool, err error) (string, error) {
		if changed {
			return "changed", err
		}
		return "same", err
	}
	listed := func(items []string, between string) string {
		if len(items) == 0 {
			return "none"
		}
		return strings.Join(items, between)
	}
	switch s.Op {
	case "record":
		manifest, err := orbital.ParseManifest([]byte(*s.Manifest))
		if err != nil {
			return "", err
		}
		by, err := tree.ParseTransactionID(*s.By)
		if err != nil {
			return "", err
		}
		return "ok", state.Record(manifest, s.Requested, by)
	case "forget":
		_, err := state.Forget(name())
		return "ok", err
	case "freeze":
		return flag(state.SetFrozen(name(), true))
	case "thaw":
		return flag(state.SetFrozen(name(), false))
	case "ask":
		return flag(state.SetRequested(name(), true))
	case "unask":
		return flag(state.SetRequested(name(), false))
	case "owners":
		path, err := orbital.ParseTreePath(*s.Path)
		if err != nil {
			return "", err
		}
		owners, err := state.Owners(path)
		var items []string
		for _, owner := range owners {
			items = append(items, owner.Package.String()+" "+string(owner.Kind))
		}
		return listed(items, ", "), err
	case "clashes":
		var incoming []*orbital.Manifest
		for _, text := range s.Manifests {
			manifest, err := orbital.ParseManifest([]byte(text))
			if err != nil {
				return "", err
			}
			incoming = append(incoming, manifest)
		}
		var leaving []orbital.PackageName
		for _, text := range s.Leaving {
			name, err := orbital.ParsePackageName(text)
			if err != nil {
				t.Fatal(err)
			}
			leaving = append(leaving, name)
		}
		clashes, err := state.Clashes(incoming, leaving)
		var items []string
		for _, clash := range clashes {
			items = append(items, clash.String())
		}
		return listed(items, " | "), err
	}
	t.Fatalf("unknown step %s", s.Op)
	return "", nil
}

func TestStateVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/state.json", 20,
		func(c stateCase) string { return c.Name },
		func(t *testing.T, c stateCase) {
			path := filepath.Join(t.TempDir(), "state.db")
			state, err := tree.OpenState(path, tree.Writable)
			if err != nil {
				t.Fatal(err)
			}
			for index, step := range c.Steps {
				got, err := step.run(t, state)
				if err != nil {
					got = codeOf(err)
				}
				if got != c.Expect.Steps[index] {
					t.Errorf("step %d, %s:\n got %s\nwant %s", index, step.Op, got, c.Expect.Steps[index])
				}
			}
			// what is read is what the file holds once it is closed
			if err := state.Close(); err != nil {
				t.Fatal(err)
			}
			state, err = tree.OpenState(path, tree.ReadOnly)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			installed, err := state.Installed()
			if err != nil {
				t.Fatal(err)
			}
			held := []stateHeld{}
			for _, one := range installed {
				record, err := state.Get(one.Header.PackageName())
				if err != nil || record == nil {
					t.Fatalf("%s: %v %v", one.Header.PackageName(), record, err)
				}
				if record.Requested != one.Requested || record.Frozen != one.Frozen {
					t.Errorf("%s: the record and the list differ", one.Header.PackageName())
				}
				id, err := one.Header.ID()
				if err != nil {
					t.Fatal(err)
				}
				held = append(held, stateHeld{id.String(), one.Requested, one.Frozen, record.InstalledBy.String()})
			}
			if len(held) != len(c.Expect.Installed) {
				t.Fatalf("installed:\n got %v\nwant %v", held, c.Expect.Installed)
			}
			for index := range held {
				if held[index] != c.Expect.Installed[index] {
					t.Errorf("installed %d:\n got %v\nwant %v", index, held[index], c.Expect.Installed[index])
				}
			}
		})
}

func TestADatabaseIsReadByEverybodyAndMadeOnlyToBeChanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	// one that is not there is not made to be read
	if _, err := tree.OpenState(path, tree.ReadOnly); codeOf(err) != "io" {
		t.Fatalf("to read what is not there: %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("it was made")
	}
	state, err := tree.OpenState(path, tree.Writable)
	if err != nil {
		t.Fatal(err)
	}
	state.Close()
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Errorf("mode %o", info.Mode().Perm())
	}
	// and nothing is beside it once it is closed
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("%d files", len(entries))
	}
	// what only reads does not change it
	reader, err := tree.OpenState(path, tree.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	name, _ := orbital.ParsePackageName("a.example/app")
	if _, err := reader.Forget(name); codeOf(err) != "not-installed" {
		t.Errorf("forget: %v", err)
	}
	manifest, err := orbital.ParseManifest([]byte(`{"v":1,"name":"app","version":"1.0.0_20261221T093000Z","publisher":"a.example","arch":"arm64","os":"linux","summary":"","description":"","requirements":[],"metadata":{},"actions":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	by, _ := tree.ParseTransactionID("3NnzQ7g1lKPBDW6SDpUWZGSOIGd")
	if err := reader.Record(manifest, false, by); codeOf(err) != "database" {
		t.Errorf("record, reading: %v", err)
	}
	reader.Close()
	// a file that is not a tree's database is not taken for one
	os.WriteFile(path, []byte("not a database, and long enough to be read as one"), 0o644)
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.OpenState(path, access); codeOf(err) != "invalid-tree" {
			t.Errorf("not a database: %v", err)
		}
	}
}
