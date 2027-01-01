//go:build unix

package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// A repository that was added by its short name: where it is is found by
// its publisher's records each time the tree is opened and reaches it.

const (
	placeOne = "https://one.example/repos/a.example/main"
	placeTwo = "https://two.example/a.example/main"
)

func repoName(t testing.TB, text string) repository.RepositoryName {
	t.Helper()
	return mustGet[repository.RepositoryName](t)(repository.ParseRepositoryName(text))
}

func stableChannel(t testing.TB) repository.Channel {
	t.Helper()
	return mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
}

// place puts a repository at an address, with packages of its publisher.
func (o *outside) place(uri string, packages ...string) {
	t := o.t
	t.Helper()
	address := mustGet[repository.Address](t)(repository.ParseAddress(uri))
	publisher := address.Publisher.String()
	if o.keys[publisher] == nil {
		o.keys[publisher], o.trusts[publisher] = signer(t, publisher)
	}
	store := ostore.NewMemoryStore()
	repo := repository.New(store, address.Repository())
	if err := repo.Init(); err != nil {
		t.Fatal(err)
	}
	for _, short := range packages {
		path := o.build(publisher, short, "linux-arm64", o.keys[publisher])
		if _, err := repo.Publish([]string{path}, []repository.Channel{stableChannel(t)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	if o.places == nil {
		o.places = map[string]*ostore.MemoryStore{}
	}
	o.places[uri] = store
}

// says sets the records of a publisher: each a name and where it is.
func (o *outside) says(publisher string, records ...opki.Repo) {
	if o.records == nil {
		o.records = map[string][]opki.Repo{}
	}
	o.records[publisher] = records
}

func record(name, uri string) opki.Repo { return opki.Repo{Name: name, URI: uri} }

// addNamed adds repositories to a tree by their short names: where each is
// is found, and is the last place it was found.
func addNamed(t *testing.T, opened *tree.Tree, o *outside, names ...string) {
	t.Helper()
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	for _, short := range names {
		address := mustGet[repository.Address](t)(opened.Resolve(o, repoName(t, short)))
		if err := state.AddRepository(tree.NamedTrustEntry(address, stableChannel(t))); err != nil {
			t.Fatal(err)
		}
	}
}

// again opens the tree again: another run.
func again(t *testing.T, opened *tree.Tree, access tree.Access) *tree.Tree {
	t.Helper()
	root := opened.Root()
	opened.Close()
	reopened := mustGet[*tree.Tree](t)(tree.Open(root, access))
	t.Cleanup(func() { reopened.Close() })
	return reopened
}

func namedEntry(t *testing.T, opened *tree.Tree, short string) tree.TrustEntry {
	t.Helper()
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	entry := mustGet[*tree.TrustEntry](t)(state.Repository(repoName(t, short)))
	if entry == nil {
		t.Fatalf("no entry of %s", short)
	}
	return *entry
}

// movesHeard is what was said to have moved.
type movesHeard struct{ said []string }

func (h *movesHeard) Event(event tree.Event) {
	if event.Kind == tree.EventMoved {
		h.said = append(h.said, event.Repository.String()+" is now at "+event.To.URI+", it was at "+event.From.URI)
	}
}

// refreshedLines is what a refresh gave, a line for a repository: how the
// metadata of linux-arm64 stands, or the code of its error.
func refreshedLines(t *testing.T, opened *tree.Tree, o *outside) []string {
	t.Helper()
	report := mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow))
	var lines []string
	for _, one := range report.Repositories {
		gave := orbital.CodeOf(one.Err)
		if one.Err == nil {
			gave = []string{"unchanged", "changed", "absent"}[one.Platforms[0].State]
		}
		lines = append(lines, one.Repository.String()+": "+gave)
	}
	return lines
}

func listedNames(t *testing.T, opened *tree.Tree, short string) []string {
	t.Helper()
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-arm64"))
	metadata := mustGet[*repository.Metadata](t)(repository.OpenMetadataReadOnly(
		opened.MetadataPath(repoName(t, short), platform)))
	defer metadata.Close()
	names := []string{}
	for _, entry := range mustGet[[]repository.Entry](t)(metadata.Entries([]repository.Channel{stableChannel(t)})) {
		names = append(names, string(entry.Header.Name))
	}
	return names
}

func expectSaid(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) && (len(got) != 0 || len(want) != 0) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestARepositoryIsAddedByItsShortNameAndRefreshed(t *testing.T) {
	o := newOutside(t)
	o.place(placeOne, "lib@1.0.0")
	o.says("a.example", record("other", placeTwo), record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault)
	addNamed(t, opened, o, "a.example/main")
	added := namedEntry(t, opened, "a.example/main")
	if !added.Shorthand || added.Address.URI != placeOne {
		t.Fatalf("%+v", added)
	}
	expectSaid(t, "first", refreshedLines(t, opened, o), "a.example/main: changed")
	expectSaid(t, "listed", listedNames(t, opened, "a.example/main"), "lib")
	expectSaid(t, "reached", o.reachedAt, placeOne)
	// while the tree is open its publisher's records are looked up once
	refreshedLines(t, opened, o)
	expectSaid(t, "lookups", o.recordLookups, "a.example")
	// and each time it is opened and reaches the repository, again
	opened = again(t, opened, tree.Writable)
	refreshedLines(t, opened, o)
	expectSaid(t, "lookups", o.recordLookups, "a.example", "a.example")
}

func TestANameThatHasNoRecordOrABadOneIsNotAdded(t *testing.T) {
	o := newOutside(t)
	o.says("a.example",
		record("theirs", "https://one.example/b.example/theirs"),
		record("renamed", "https://one.example/a.example/other"),
		record("nowhere", "ftp://one.example/a.example/nowhere"))
	opened := refreshTree(t, tree.SecurityDefault)
	code := func(short string) string {
		_, err := opened.Resolve(o, repoName(t, short))
		return orbital.CodeOf(err)
	}
	for short, want := range map[string]string{
		"a.example/main":    "no-such-repository",
		"a.example/theirs":  "invalid-repository",
		"a.example/renamed": "invalid-repository",
		"a.example/nowhere": "invalid-repository",
		// a publisher with no records at all has no repository of the name
		"b.example/main": "no-such-repository",
	} {
		if got := code(short); got != want {
			t.Errorf("%s: %s, want %s", short, got, want)
		}
	}
	o.recordsDown = true
	if got := code("c.example/main"); got != "trust-lookup" {
		t.Errorf("down: %s", got)
	}
	// what looks up trust and not where repositories are says so
	_, err := opened.Resolve(trustOnly{o}, repoName(t, "d.example/main"))
	if orbital.CodeOf(err) != "invalid-request" {
		t.Errorf("trust only: %v", err)
	}
}

// trustOnly is what reaches outside a tree and does not look up where a
// publisher's repositories are.
type trustOnly struct{ tree.Remote }

func TestARepositoryThatMovesIsFollowedAndReadWhole(t *testing.T) {
	o := newOutside(t)
	o.place(placeOne, "lib@1.0.0")
	// the new place has been written as many times as the old, so that its
	// metadata is the same version to a store that counts writes
	o.place(placeTwo, "tool@1.0.0")
	o.says("a.example", record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault)
	addNamed(t, opened, o, "a.example/main")
	refreshedLines(t, opened, o)
	expectSaid(t, "before", listedNames(t, opened, "a.example/main"), "lib")

	o.says("a.example", record("main", placeTwo))
	opened = again(t, opened, tree.Writable)
	listener := &movesHeard{}
	opened.SetProgress(listener)
	// what the copy was a version of is forgotten: it is read whole
	expectSaid(t, "moved", refreshedLines(t, opened, o), "a.example/main: changed")
	expectSaid(t, "after", listedNames(t, opened, "a.example/main"), "tool")
	if last := o.reachedAt[len(o.reachedAt)-1]; last != placeTwo {
		t.Errorf("reached %s", last)
	}
	once := "a.example/main is now at " + placeTwo + ", it was at " + placeOne
	expectSaid(t, "said", listener.said, once)
	kept := namedEntry(t, opened, "a.example/main")
	if !kept.Shorthand || kept.Address.URI != placeTwo {
		t.Fatalf("%+v", kept)
	}

	// it is said once: not again while the tree is open, nor after
	refreshedLines(t, opened, o)
	opened = again(t, opened, tree.Writable)
	opened.SetProgress(listener)
	expectSaid(t, "settled", refreshedLines(t, opened, o), "a.example/main: unchanged")
	expectSaid(t, "said", listener.said, once)
}

func TestATreeThatIsReadFollowsAMoveAndKeepsNothing(t *testing.T) {
	o := newOutside(t)
	o.place(placeOne, "lib@1.0.0")
	o.place(placeTwo, "tool@1.0.0")
	o.says("a.example", record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault)
	addNamed(t, opened, o, "a.example/main")
	refreshedLines(t, opened, o)

	o.says("a.example", record("main", placeTwo))
	opened = again(t, opened, tree.ReadOnly)
	now := mustGet[tree.TrustEntry](t)(opened.Located(o, namedEntry(t, opened, "a.example/main")))
	if now.Address.URI != placeTwo || namedEntry(t, opened, "a.example/main").Address.URI != placeOne {
		t.Errorf("%s", now.Address)
	}
}

func TestARecordThatIsWithdrawnLeavesTheEntryAndWhatIsCached(t *testing.T) {
	o := newOutside(t)
	o.publisher("b.example")
	o.publish("b.example", "lib@1.0.0", "linux-arm64")
	o.place(placeOne, "lib@1.0.0")
	o.says("a.example", record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault, "b.example")
	addNamed(t, opened, o, "a.example/main")
	refreshedLines(t, opened, o)

	o.says("a.example")
	opened = again(t, opened, tree.Writable)
	o.reachedAt = nil
	// it is not refreshed, and the other is
	expectSaid(t, "withdrawn", refreshedLines(t, opened, o),
		"a.example/main: no-such-repository", "b.example/main: unchanged")
	// nothing was read from where it was
	if slices.Contains(o.reachedAt, placeOne) {
		t.Errorf("reached %q", o.reachedAt)
	}
	// the entry stays, with where it was last found, and so does what the
	// tree has of it
	kept := namedEntry(t, opened, "a.example/main")
	if !kept.Shorthand || kept.Address.URI != placeOne {
		t.Fatalf("%+v", kept)
	}
	expectSaid(t, "cached", listedNames(t, opened, "a.example/main"), "lib")
	// so it can be taken out of the tree
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	removed := mustGet[*tree.TrustEntry](t)(state.RemoveRepository(repoName(t, "a.example/main")))
	if removed.Address.URI != placeOne {
		t.Errorf("%+v", removed)
	}
}

func TestARecordThatComesToPointAtAnotherRepositoryIsNotFollowed(t *testing.T) {
	o := newOutside(t)
	theirs := "https://two.example/b.example/main"
	o.place(placeOne, "lib@1.0.0")
	o.place(theirs, "lib@1.0.0")
	o.says("a.example", record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault)
	addNamed(t, opened, o, "a.example/main")
	refreshedLines(t, opened, o)

	o.says("a.example", record("main", theirs))
	opened = again(t, opened, tree.Writable)
	o.reachedAt = nil
	expectSaid(t, "another", refreshedLines(t, opened, o), "a.example/main: invalid-repository")
	expectSaid(t, "reached", o.reachedAt)
	if at := namedEntry(t, opened, "a.example/main").Address.URI; at != placeOne {
		t.Errorf("%s", at)
	}
}

func TestRecordsThatCannotBeLookedUpStopThatRepositoryAlone(t *testing.T) {
	o := newOutside(t)
	o.publisher("b.example")
	o.publish("b.example", "lib@1.0.0", "linux-arm64")
	o.place(placeOne, "lib@1.0.0")
	o.says("a.example", record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault, "b.example")
	addNamed(t, opened, o, "a.example/main")
	refreshedLines(t, opened, o)

	o.recordsDown = true
	opened = again(t, opened, tree.Writable)
	o.reachedAt = nil
	expectSaid(t, "down", refreshedLines(t, opened, o),
		"a.example/main: trust-lookup", "b.example/main: unchanged")
	// it is not read from where it was last found
	if slices.Contains(o.reachedAt, placeOne) {
		t.Errorf("reached %q", o.reachedAt)
	}
	if at := namedEntry(t, opened, "a.example/main").Address.URI; at != placeOne {
		t.Errorf("%s", at)
	}
	expectSaid(t, "cached", listedNames(t, opened, "a.example/main"), "lib")
}

func TestOfflineNothingIsLookedUpAndItIsWhereItWasLastFound(t *testing.T) {
	o := newOutside(t)
	o.place(placeOne, "lib@1.0.0")
	o.place(placeTwo, "tool@1.0.0")
	o.says("a.example", record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault)
	addNamed(t, opened, o, "a.example/main")
	refreshedLines(t, opened, o)

	// it has moved, and the records cannot be looked up either
	o.says("a.example", record("main", placeTwo))
	o.recordsDown = true
	o.recordLookups, o.reachedAt = nil, nil
	opened = again(t, opened, tree.Writable)
	opened.SetSecurity(tree.SecurityOffline)
	expectSaid(t, "offline", refreshedLines(t, opened, o), "a.example/main: unchanged")
	expectSaid(t, "lookups", o.recordLookups)
	expectSaid(t, "reached", o.reachedAt, placeOne)
	if at := namedEntry(t, opened, "a.example/main").Address.URI; at != placeOne {
		t.Errorf("%s", at)
	}
}

func TestARepositoryThatWasAddedByItsAddressIsNeverLookedUp(t *testing.T) {
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	// its publisher has a record of it, which says another place
	o.place(placeTwo, "tool@1.0.0")
	o.says("a.example", record("main", placeTwo))
	opened := refreshTree(t, tree.SecurityDefault, "a.example")
	held := namedEntry(t, opened, "a.example/main")
	if held.Shorthand {
		t.Fatalf("%+v", held)
	}
	refreshedLines(t, opened, o)
	now := mustGet[tree.TrustEntry](t)(opened.Located(o, held))
	if now.Address != held.Address {
		t.Errorf("%s", now.Address)
	}
	expectSaid(t, "lookups", o.recordLookups)
	expectSaid(t, "listed", listedNames(t, opened, "a.example/main"), "lib")
	if at := namedEntry(t, opened, "a.example/main").Address; at != held.Address {
		t.Errorf("%s", at)
	}
}

func TestTwoRepositoriesOfAPublisherAreOneLookup(t *testing.T) {
	o := newOutside(t)
	dev := "https://one.example/repos/a.example/dev"
	o.place(placeOne, "lib@1.0.0")
	o.place(dev, "tool@1.0.0")
	o.says("a.example", record("main", placeOne), record("dev", dev))
	opened := refreshTree(t, tree.SecurityDefault)
	// adding both is one lookup too
	addNamed(t, opened, o, "a.example/main", "a.example/dev")
	expectSaid(t, "adding", o.recordLookups, "a.example")

	opened = again(t, opened, tree.Writable)
	expectSaid(t, "both", refreshedLines(t, opened, o), "a.example/dev: changed", "a.example/main: changed")
	expectSaid(t, "refreshing", o.recordLookups, "a.example", "a.example")
}

// shortNameWorld is a repository that was added by its short name and
// refreshed, and has since been carried to another place.
func shortNameWorld(t *testing.T) (*outside, *tree.Tree) {
	t.Helper()
	o := newOutside(t)
	o.place(placeOne, "lib@1.0.0")
	o.says("a.example", record("main", placeOne))
	opened := refreshTree(t, tree.SecurityDefault)
	addNamed(t, opened, o, "a.example/main")
	refreshedLines(t, opened, o)
	o.places[placeTwo] = o.places[placeOne]
	delete(o.places, placeOne)
	o.says("a.example", record("main", placeTwo))
	o.reachedAt = nil
	return o, opened
}

func TestAnArchiveIsFetchedFromWhereTheRepositoryIsNow(t *testing.T) {
	o, opened := shortNameWorld(t)
	opened = again(t, opened, tree.Writable)
	ids := []orbital.ID{idOf(t, "lib@1.0.0")}
	got := mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, ids, refreshNow))
	if !got[0].Fetched {
		t.Errorf("%+v", got)
	}
	expectSaid(t, "reached", o.reachedAt, placeTwo)
	// and the tree keeps where it is
	if at := namedEntry(t, opened, "a.example/main").Address.URI; at != placeTwo {
		t.Errorf("%s", at)
	}
	// what is in the cache is had with nothing looked up
	opened = again(t, opened, tree.Writable)
	o.recordLookups = nil
	got = mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, ids, refreshNow))
	if got[0].Fetched {
		t.Errorf("%+v", got)
	}
	expectSaid(t, "lookups", o.recordLookups)
}

func TestWhatARepositoryHasIsReadAndPublishedWhereItIsNow(t *testing.T) {
	o, opened := shortNameWorld(t)
	root := opened.Root()
	opened.Close()
	archive := o.build("a.example", "tool@1.0.0", "linux-arm64", o.keys["a.example"])
	open := engine.Open{Which: engine.At(root), Remote: o, Clock: func() time.Time { return refreshNow }}
	orb := mustGet[*engine.Orbital](t)(open.Open(context.Background()))
	repo := mustGet[*engine.TrustedRepository](t)(orb.Repository(repoName(t, "a.example/main")))
	if all := mustGet[[]engine.Listed](t)(repo.Contents(engine.All)); len(all) != 1 {
		t.Errorf("%+v", all)
	}
	if last := o.reachedAt[len(o.reachedAt)-1]; last != placeTwo {
		t.Errorf("reached %s", last)
	}
	if _, err := repo.Publish([]string{archive}, stableChannel(t)); err != nil {
		t.Fatal(err)
	}
	if all := mustGet[[]engine.Listed](t)(repo.Contents(engine.All)); len(all) != 2 {
		t.Errorf("%+v", all)
	}
	// the tree was opened to read, and keeps nothing
	if at := mustGet[[]tree.TrustEntry](t)(orb.Repositories())[0].Address.URI; at != placeOne {
		t.Errorf("a tree that is read is not changed: %s", at)
	}
	// by its short name it is found, and not with offline
	found := mustGet[repository.Address](t)(orb.ResolveRepository(repoName(t, "a.example/main")))
	if found.URI != placeTwo {
		t.Errorf("%s", found)
	}
	orb.Close()
	open.Security = tree.SecurityOffline
	offline := mustGet[*engine.Orbital](t)(open.Open(context.Background()))
	defer offline.Close()
	if _, err := offline.ResolveRepository(repoName(t, "a.example/main")); orbital.CodeOf(err) != "invalid-request" {
		t.Errorf("offline: %v", err)
	}
}
