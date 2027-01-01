//go:build unix

package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// A Treefile gives a repository by its short name.

const (
	byNameSaid    = `"repositories": [{"name": "a.example/main", "channels": ["stable"]}]`
	byAddressSaid = mainRepository
	byAddressAt   = "https://r.example/a.example/main"
)

// namedWorld is a publisher whose repository main is found at placeOne.
func namedWorld(t *testing.T) *outside {
	t.Helper()
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	o.says("a.example", record("main", placeOne))
	return o
}

func linuxSaid(t *testing.T, dir, name, rest string) string {
	t.Helper()
	return saidIn(t, dir, name, `{"os": "linux", "arch": "arm64", `+rest+`}`)
}

func openAt(o *outside, root string) engine.Open {
	return engine.Open{Which: engine.At(root), Remote: o, Clock: func() time.Time { return refreshNow }}
}

// entriesSaid is the tree's trust list, a line for a repository.
func entriesSaid(t *testing.T, opened *engine.Orbital) []string {
	t.Helper()
	var lines []string
	for _, entry := range mustGet[[]tree.TrustEntry](t)(opened.Repositories()) {
		by := "address"
		if entry.Shorthand {
			by = "name"
		}
		lines = append(lines, fmt.Sprintf("%s %s by %s", entry.Repository(), entry.Address, by))
	}
	return lines
}

func TestATreeIsMadeWithARepositoryGivenByItsShortName(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	o := namedWorld(t)
	file := linuxSaid(t, dir, "Treefile", byNameSaid+`, "packages": ["a.example/lib"]`)
	opened, outcome, err := openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(false, false, nil, file))
	if err != nil {
		t.Fatal(err)
	}
	// the entry is as one that was added by its short name is
	expectSaid(t, "entries", entriesSaid(t, opened), "a.example/main "+placeOne+" by name")
	// the intent has it by its name, and is written back so
	said := mustGet[*engine.Intent](t)(opened.Intent()).Said
	if len(said.Repositories) != 0 || len(said.Named) != 1 || said.Named[0].Name != repoName(t, "a.example/main") {
		t.Fatalf("%+v", said)
	}
	written := said.Pkl(nil)
	if !contains(written, `name = "a.example/main"`) || contains(written, placeOne) {
		t.Errorf("%s", written)
	}
	// and its packages are installed from where it was found
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeOutcome(outcome))
	if _, err := opened.Apply(proposal); err != nil {
		t.Fatal(err)
	}
	if installed, err := opened.Installed(); err != nil || len(installed) != 1 {
		t.Errorf("%+v %v", installed, err)
	}
	if last := o.reachedAt[len(o.reachedAt)-1]; last != placeOne {
		t.Errorf("reached %s", last)
	}
	// its publisher's records were looked up once for all of that
	expectSaid(t, "lookups", o.recordLookups, "a.example")
	// what it evaluates to is read back as what it was
	again := mustGet[*engine.Treefile](t)(engine.TreefileOf(said.Value()))
	if !again.Equal(said) {
		t.Errorf("%+v", again)
	}
	opened.Close()
}

func contains(text, part string) bool {
	for at := 0; at+len(part) <= len(text); at++ {
		if text[at:at+len(part)] == part {
			return true
		}
	}
	return false
}

func TestARepositoryThatMovesIsFollowedAndTheTreefileSaysWhatItSaid(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	o := namedWorld(t)
	file := linuxSaid(t, dir, "Treefile", byNameSaid+`, "packages": []`)
	opened, outcome, err := openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(false, false, nil, file))
	if err != nil {
		t.Fatal(err)
	}
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	before := outcome.Intent.Said
	opened.Close()

	o.says("a.example", record("main", placeTwo))
	o.recordLookups = nil
	listener := &movesHeard{}
	// applied again with no Treefile, the intent is as it was, and nothing
	// is looked up to make the tree be it
	open := openAt(o, root)
	open.Progress = listener
	opened, outcome, err = open.WithIntent(t.Context(), bySaid{}, engine.Asked{})
	if err != nil {
		t.Fatal(err)
	}
	if !outcome.AsRecorded || !outcome.Intent.Said.Equal(before) {
		t.Errorf("%+v", outcome)
	}
	expectSaid(t, "lookups", o.recordLookups)
	expectSaid(t, "held", entriesSaid(t, opened), "a.example/main "+placeOne+" by name")
	// and the tree follows when it reaches the repository
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	expectSaid(t, "followed", entriesSaid(t, opened), "a.example/main "+placeTwo+" by name")
	expectSaid(t, "said", listener.said, "a.example/main is now at "+placeTwo+", it was at "+placeOne)
	opened.Close()

	// the same Treefile, given again, says what it said
	opened, outcome, err = openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(false, false, nil, file))
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if !outcome.Intent.Said.Equal(before) || !mustGet[*engine.Intent](t)(opened.Intent()).Said.Equal(before) {
		t.Errorf("%+v", outcome.Intent.Said)
	}
	expectSaid(t, "still", entriesSaid(t, opened), "a.example/main "+placeTwo+" by name")
}

func TestATreefileChangesHowARepositoryIsGiven(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	o := namedWorld(t)
	byAddress := linuxSaid(t, dir, "ByAddress", byAddressSaid+`, "packages": []`)
	byName := linuxSaid(t, dir, "ByName", byNameSaid+`, "packages": []`)
	apply := func(layer bool, file string) ([]string, int, int) {
		t.Helper()
		opened, _, err := openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(layer, false, nil, file))
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		said := mustGet[*engine.Intent](t)(opened.Intent()).Said
		return entriesSaid(t, opened), len(said.Repositories), len(said.Named)
	}
	address, name := "a.example/main "+byAddressAt+" by address", "a.example/main "+placeOne+" by name"
	for _, layer := range []bool{false, true} {
		got, _, _ := apply(layer, byAddress)
		expectSaid(t, "by address", got, address)
		got, repositories, named := apply(layer, byName)
		expectSaid(t, "by name", got, name)
		if repositories != 0 || named != 1 {
			t.Errorf("layer %t: %d %d", layer, repositories, named)
		}
		got, repositories, named = apply(layer, byAddress)
		expectSaid(t, "back", got, address)
		if repositories != 1 || named != 0 {
			t.Errorf("layer %t: %d %d", layer, repositories, named)
		}
	}
}

func TestARepositoryThatIsNotFoundLeavesEverythingAsItWas(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	byName := linuxSaid(t, dir, "ByName", `"history": 9, `+byNameSaid+`, "packages": []`)
	byAddress := linuxSaid(t, dir, "ByAddress", byAddressSaid+`, "packages": []`)
	refused := func(o *outside, code string) {
		t.Helper()
		// no tree is made
		fresh := filepath.Join(dir, "fresh-"+code)
		if _, _, err := openAt(o, fresh).WithIntent(t.Context(), bySaid{}, asking(false, false, nil, byName)); orbital.CodeOf(err) != code {
			t.Fatalf("%s: %v", code, err)
		}
		if _, err := os.Stat(fresh); err == nil {
			t.Errorf("%s: a tree was made", code)
		}
		// and a tree that is there is as it was: its trust list, what it
		// is, and its intent
		stands := func() string {
			opened := mustGet[*engine.Orbital](t)(openAt(o, root).Open(t.Context()))
			defer opened.Close()
			intent := mustGet[*engine.Intent](t)(opened.Intent())
			return fmt.Sprintf("%q %s %+v", entriesSaid(t, opened), intent.Said.Pkl(nil), opened.Tree().Config())
		}
		opened, _, err := openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(false, false, nil, byAddress))
		if err != nil {
			t.Fatal(err)
		}
		opened.Close()
		before := stands()
		for _, layer := range []bool{false, true} {
			if _, _, err := openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(layer, false, nil, byName)); orbital.CodeOf(err) != code {
				t.Fatalf("%s: %v", code, err)
			}
		}
		if after := stands(); after != before {
			t.Errorf("%s:\n got %s\nwant %s", code, after, before)
		}
	}
	o := namedWorld(t)
	o.says("a.example")
	refused(o, "no-such-repository")
	o = namedWorld(t)
	o.says("a.example", record("main", "https://one.example/b.example/main"))
	refused(o, "invalid-repository")
	o = namedWorld(t)
	o.recordsDown = true
	refused(o, "trust-lookup")
}

func TestOfflineARepositoryTheTreeHasByItsNameIsNotLookedUp(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	o := namedWorld(t)
	byName := linuxSaid(t, dir, "ByName", byNameSaid+`, "packages": []`)
	offline := linuxSaid(t, dir, "Offline", `"security": "offline", `+byNameSaid+`, "packages": []`)
	// one the tree does not have by its name is not found offline, said of
	// the tree or in the Treefile: and no tree is made
	fresh := filepath.Join(dir, "fresh")
	for file, said := range map[string]tree.Security{byName: tree.SecurityOffline, offline: ""} {
		open := openAt(o, fresh)
		open.Security = said
		if _, _, err := open.WithIntent(t.Context(), bySaid{}, asking(false, false, nil, file)); orbital.CodeOf(err) != "invalid-request" {
			t.Fatalf("%v", err)
		}
		if _, err := os.Stat(fresh); err == nil {
			t.Error("a tree was made")
		}
	}
	expectSaid(t, "lookups", o.recordLookups)

	// one the tree has by its name already is as it was last found
	opened, _, err := openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(false, false, nil, byName))
	if err != nil {
		t.Fatal(err)
	}
	opened.Close()
	o.recordLookups, o.recordsDown = nil, true
	opened, _, err = openAt(o, root).WithIntent(t.Context(), bySaid{}, asking(false, false, nil, offline))
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	expectSaid(t, "held", entriesSaid(t, opened), "a.example/main "+placeOne+" by name")
	if opened.Tree().Config().Security != tree.SecurityOffline {
		t.Errorf("%+v", opened.Tree().Config())
	}
	expectSaid(t, "lookups", o.recordLookups)
}

// What is given when a tree is configured is held to the intent, which has
// the repository by its name: where the repository is is nothing to it.
func TestWhatIsGivenWhenATreeIsConfiguredIsAsItWas(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	o := namedWorld(t)
	file := linuxSaid(t, dir, "Treefile", byNameSaid+
		`, "takes": {"port": {"kind": "Int", "default": "8080", "runtime": true, "tells": "app.port"}}, "packages": ["a.example/lib"]`)
	open := openAt(o, root)
	open.Renderer = byName{}
	opened, outcome, err := open.WithIntent(t.Context(), bySaid{}, asking(false, false, nil, file))
	if err != nil {
		t.Fatal(err)
	}
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeOutcome(outcome))
	if _, err := opened.Apply(proposal); err != nil {
		t.Fatal(err)
	}
	opened.Close()

	// the repository has moved, and cannot be looked up either
	o.says("a.example", record("main", placeTwo))
	o.recordsDown, o.recordLookups = true, nil
	open.Writable = true
	opened = mustGet[*engine.Orbital](t)(open.Open(t.Context()))
	defer opened.Close()
	if _, err := opened.ConfigureGiven(bySaid{}, map[string]string{"port": "9000"}); err != nil {
		t.Fatal(err)
	}
	expectSaid(t, "lookups", o.recordLookups)
	expectSaid(t, "held", entriesSaid(t, opened), "a.example/main "+placeOne+" by name")
}
