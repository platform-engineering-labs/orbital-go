package tree_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/opki-go/ca"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

var refreshNow = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

func mustGet[T any](t testing.TB) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

// outside is what is outside the tree: the repositories, by
// publisher/reponame, and what a lookup of each publisher finds.
type outside struct {
	t      testing.TB
	dir    string
	stores map[string]*ostore.MemoryStore
	trusts map[string]*opki.DomainTrust
	keys   map[string]*opki.PrivateKey
	// lookups is the publishers that were looked up, in order.
	lookups []string
	// chains is the publishers a signer's certificates were looked up of, in
	// order.
	chains []string
}

// Fetch has nothing: no package is given by a URL here.
func (o *outside) Fetch(url string, _ io.Writer) error {
	return &orbital.Error{Code: orbital.CodeNoSuchPackage, Message: "there is no package at " + url}
}

func newOutside(t testing.TB) *outside {
	return &outside{t: t, dir: t.TempDir(), stores: map[string]*ostore.MemoryStore{},
		trusts: map[string]*opki.DomainTrust{}, keys: map[string]*opki.PrivateKey{}}
}

func (o *outside) repo(publisher string) *repository.Repository {
	name, _ := orbital.ParseName("main")
	return repository.New(o.stores[publisher+"/main"], repository.RepositoryName{Publisher: opki.MustParseDomain(publisher), Name: name})
}

// publisher adds a publisher, with a repository main that has nothing in it.
func (o *outside) publisher(publisher string) {
	t := o.t
	t.Helper()
	key := func() *opki.PrivateKey { return mustGet[*opki.PrivateKey](t)(opki.GenerateKey(opki.Ed25519)) }
	rootKey, issuerKey, signerKey := key(), key(), key()
	at := func(name string) ca.Params {
		return ca.Params{Name: name, NotBefore: refreshNow.Add(-72 * time.Hour)}
	}
	domain := opki.MustParseDomain(publisher)
	root := mustGet[*opki.Certificate](t)(ca.Root(domain, rootKey, at("root")))
	issuer := mustGet[*opki.Certificate](t)(ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer")))
	leaf := mustGet[*opki.Certificate](t)(ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release")))
	o.keys[publisher] = signerKey
	o.trusts[publisher] = &opki.DomainTrust{
		Domain: domain, Authority: domain,
		Roots: []opki.KeyID{root.KeyID()}, Certs: []*opki.Certificate{root, issuer, leaf},
		FetchedAt: refreshNow.Add(-time.Hour), ExpiresAt: refreshNow.Add(time.Hour),
	}
	o.stores[publisher+"/main"] = ostore.NewMemoryStore()
	if err := o.repo(publisher).Init(); err != nil {
		t.Fatal(err)
	}
}

func (o *outside) publish(publisher, short, on string) {
	t := o.t
	t.Helper()
	name, version, _ := strings.Cut(short, "@")
	id := mustGet[orbital.ID](t)(orbital.ParseID(publisher + "/" + name + "@" + version + "_20261221T093000Z"))
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform(on))
	header := &orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher,
		OS: platform.OS, Arch: platform.Arch,
	}
	_, path, err := archive.NewBuilder(header).WriteInto(o.dir)
	if err != nil {
		t.Fatal(err)
	}
	file := mustGet[*os.File](t)(os.Open(path))
	defer file.Close()
	info := mustGet[os.FileInfo](t)(file.Stat())
	opened := mustGet[*archive.Archive](t)(archive.Open(file, info.Size()))
	var signed bytes.Buffer
	if _, err := opened.Sign(o.keys[publisher], refreshNow.Add(-14*time.Hour), &signed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, signed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	if _, err := o.repo(publisher).Publish([]string{path}, []repository.Channel{stable}, 0); err != nil {
		t.Fatal(err)
	}
}

// What a publisher has is found as it is in DNS: its roots by its name, and
// the certificates of a key that signs by the key.
func (o *outside) Trust(publisher opki.Domain, held *opki.DomainTrust) (*opki.DomainTrust, error) {
	o.lookups = append(o.lookups, publisher.String())
	all, ok := o.trusts[publisher.String()]
	if !ok {
		return nil, errors.New("the name servers cannot be reached")
	}
	found := all.Clone()
	found.Certs = slices.DeleteFunc(found.Certs, func(certificate *opki.Certificate) bool {
		return !all.HasRoot(certificate.KeyID()) && (held == nil || held.Cert(certificate.KeyID()) == nil)
	})
	return found, nil
}

func (o *outside) Chain(publisher opki.Domain, signer opki.KeyID) (*opki.DomainTrust, error) {
	o.chains = append(o.chains, publisher.String())
	all, ok := o.trusts[publisher.String()]
	if !ok {
		return nil, errors.New("the name servers cannot be reached")
	}
	if all.Cert(signer) == nil {
		return nil, &opki.Error{Code: opki.CodeCertificateNotFound, Message: "no published signer certificate for key " + signer.String()}
	}
	return all.Clone(), nil
}

func (o *outside) Store(entry tree.TrustEntry) (ostore.Store, error) {
	if store, ok := o.stores[entry.Repository().String()]; ok {
		return store, nil
	}
	return nil, &orbital.Error{Code: orbital.CodeNoSuchRepository, Message: "no repository " + entry.Repository().String()}
}

func (o *outside) Source(entry tree.TrustEntry) (ostore.Source, error) {
	if store, ok := o.stores[entry.Repository().String()]; ok {
		return store, nil
	}
	return nil, &orbital.Error{Code: orbital.CodeNoSuchRepository, Message: "no repository " + entry.Repository().String()}
}

// refreshTree makes a tree for linux-arm64 with the repositories main of
// publishers in its trust list.
func refreshTree(t *testing.T, security tree.Security, publishers ...string) *tree.Tree {
	t.Helper()
	config := linuxConfig(t)
	config.Security = security
	opened := mustGet[*tree.Tree](t)(tree.Init(t.TempDir()+"/tree", config))
	t.Cleanup(func() { opened.Close() })
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	for _, publisher := range publishers {
		address := mustGet[repository.Address](t)(repository.ParseAddress("https://r.example/" + publisher + "/main"))
		if err := state.AddRepository(tree.NewTrustEntry(address, stable)); err != nil {
			t.Fatal(err)
		}
	}
	return opened
}

// said is what a refresh gave, a line for a repository: its name, and then
// how each platform's metadata stands, or the code of its error.
func said(t *testing.T, refreshed []tree.RepositoryRefresh) []string {
	t.Helper()
	lines := []string{}
	for _, one := range refreshed {
		gave := codeOf(one.Err)
		if one.Err == nil {
			var platforms []string
			for _, platform := range one.Platforms {
				if len(platform.Unverified) != 0 {
					t.Errorf("unverified: %v", platform.Unverified)
				}
				state := []string{"unchanged", "changed", "absent"}[platform.State]
				platforms = append(platforms, platform.Platform.String()+" "+state)
			}
			gave = strings.Join(platforms, ", ")
		}
		lines = append(lines, one.Repository.String()+": "+gave)
	}
	return lines
}

// keptIn is the packages in the copy of metadata the tree keeps, written
// short.
func keptIn(t *testing.T, opened *tree.Tree, publisher, on string) []string {
	t.Helper()
	name, _ := orbital.ParseName("main")
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform(on))
	metadata := mustGet[*repository.Metadata](t)(repository.OpenMetadataReadOnly(
		opened.MetadataPath(repository.RepositoryName{Publisher: opki.MustParseDomain(publisher), Name: name}, platform)))
	defer metadata.Close()
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	names := []string{}
	for _, entry := range mustGet[[]repository.Entry](t)(metadata.Entries([]repository.Channel{stable})) {
		names = append(names, string(entry.Header.Name)+"@"+entry.Header.Version.Semver())
	}
	return names
}

func expectLines(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if got == nil {
		got = []string{}
	}
	if want == nil {
		want = []string{}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestARefreshBringsTheTrustAndTheMetadata(t *testing.T) {
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	o.publish("a.example", "tool@1.0.0", "all-all")
	opened := refreshTree(t, tree.SecurityDefault, "a.example")
	publisher := opki.MustParseDomain("a.example")
	if snapshot, err := opened.Snapshot(publisher, refreshNow); err != nil || snapshot != nil {
		t.Fatalf("%v %v", snapshot, err)
	}

	refreshed := mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow)).Repositories
	expectLines(t, "first", said(t, refreshed),
		"a.example/main: linux-arm64 changed, linux-all absent, all-all changed")
	expectLines(t, "lookups", o.lookups, "a.example")
	// the certificates of the key that signed them were looked up, once:
	// what was found by the publisher's name had its roots and no more
	expectLines(t, "chains", o.chains, "a.example")
	expectLines(t, "linux", keptIn(t, opened, "a.example", "linux-arm64"), "lib@1.0.0")
	expectLines(t, "all", keptIn(t, opened, "a.example", "all-all"), "tool@1.0.0")
	snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, refreshNow))
	if snapshot == nil || snapshot.Stale || len(snapshot.Trust.Certs) != 3 || !snapshot.Trust.ExpiresAt.Equal(o.trusts["a.example"].ExpiresAt) {
		t.Fatalf("%+v", snapshot)
	}

	// nothing changed, and the snapshot has not run out: nothing is looked up
	refreshed = mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow.Add(30*time.Minute))).Repositories
	expectLines(t, "second", said(t, refreshed),
		"a.example/main: linux-arm64 unchanged, linux-all absent, all-all unchanged")
	expectLines(t, "lookups", o.lookups, "a.example")

	// once it has run out it is looked up again, and what is found is kept
	later := refreshNow.Add(2 * time.Hour)
	if snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, later)); !snapshot.Stale {
		t.Error("the snapshot has run out, and is not said to have")
	}
	found := *o.trusts["a.example"]
	found.FetchedAt, found.ExpiresAt = later, later.Add(time.Hour)
	o.trusts["a.example"] = &found
	o.publish("a.example", "lib@2.0.0", "linux-arm64")
	refreshed = mustGet[*tree.RefreshReport](t)(opened.Refresh(o, later)).Repositories
	expectLines(t, "third", said(t, refreshed),
		"a.example/main: linux-arm64 changed, linux-all absent, all-all unchanged")
	expectLines(t, "lookups", o.lookups, "a.example", "a.example")
	// what the snapshot had was looked up again with it, and no key anew
	expectLines(t, "chains", o.chains, "a.example")
	expectLines(t, "linux", keptIn(t, opened, "a.example", "linux-arm64"), "lib@1.0.0", "lib@2.0.0")
	snapshot = mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, later))
	if snapshot.Stale || len(snapshot.Trust.Certs) != 3 || !snapshot.Trust.ExpiresAt.Equal(found.ExpiresAt) {
		t.Errorf("%+v", snapshot)
	}
}

func TestARepositoryThatCannotBeRefreshedDoesNotStopTheOthers(t *testing.T) {
	o := newOutside(t)
	publishers := []string{"a.example", "b.example", "c.example", "d.example"}
	for _, publisher := range publishers {
		o.publisher(publisher)
		o.publish(publisher, "lib@1.0.0", "linux-arm64")
	}
	// b's trust cannot be looked up, and c's repository is not there
	delete(o.trusts, "b.example")
	delete(o.stores, "c.example/main")
	opened := refreshTree(t, tree.SecurityDefault, publishers...)
	// and one that is not used is not refreshed
	state := mustGet[*tree.State](t)(opened.State())
	name, _ := orbital.ParseName("main")
	unused := mustGet[*tree.TrustEntry](t)(state.Repository(repository.RepositoryName{Publisher: opki.MustParseDomain("d.example"), Name: name}))
	unused.Enabled = false
	if err := state.UpdateRepository(*unused); err != nil {
		t.Fatal(err)
	}
	state.Close()

	refreshed := mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow)).Repositories
	expectLines(t, "said", said(t, refreshed),
		"a.example/main: linux-arm64 changed, linux-all absent, all-all absent",
		"b.example/main: trust-lookup",
		"c.example/main: no-such-repository")
	expectLines(t, "lookups", o.lookups, "a.example", "b.example", "c.example")
	// what to do about it is said apart from what went wrong
	var failed *orbital.Error
	if !errors.As(refreshed[1].Err, &failed) || strings.Contains(failed.Error(), "offline") ||
		!strings.Contains(failed.Hint(), "`offline`") {
		t.Errorf("%v", refreshed[1].Err)
	}
	expectLines(t, "linux", keptIn(t, opened, "a.example", "linux-arm64"), "lib@1.0.0")
	// c's trust was found, and is kept
	if snapshot, err := opened.Snapshot(opki.MustParseDomain("c.example"), refreshNow); err != nil || snapshot == nil {
		t.Errorf("%v %v", snapshot, err)
	}
}

func TestWhatAKeyThePublisherDoesNotHaveSignedIsLeftOut(t *testing.T) {
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	// a package signed with a key that is not the publisher's
	other := newOutside(t)
	other.publisher("a.example")
	theirs := o.keys["a.example"]
	o.keys["a.example"] = other.keys["a.example"]
	o.publish("a.example", "tool@1.0.0", "linux-arm64")
	o.keys["a.example"] = theirs
	opened := refreshTree(t, tree.SecurityDefault, "a.example")

	refreshed := mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow)).Repositories
	if refreshed[0].Err != nil {
		t.Fatal(refreshed[0].Err)
	}
	var leftOut []string
	for _, one := range refreshed[0].Platforms[0].Unverified {
		leftOut = append(leftOut, one.ID.Name.String())
	}
	expectLines(t, "left out", leftOut, "a.example/tool")
	expectLines(t, "linux", keptIn(t, opened, "a.example", "linux-arm64"), "lib@1.0.0")
	// both keys were asked for, and the one there is was found
	expectLines(t, "chains", o.chains, "a.example", "a.example")
	snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(opki.MustParseDomain("a.example"), refreshNow))
	if len(snapshot.Trust.Certs) != 3 {
		t.Errorf("%d certificates", len(snapshot.Trust.Certs))
	}
}

func TestOfflineNothingIsLookedUp(t *testing.T) {
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	opened := refreshTree(t, tree.SecurityOffline, "a.example")

	// without a snapshot there is nothing to verify against
	refreshed := mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow)).Repositories
	expectLines(t, "without", said(t, refreshed), "a.example/main: no-trust")

	// with one, it is used however old it is
	old := *o.trusts["a.example"]
	old.FetchedAt, old.ExpiresAt = refreshNow.Add(-90*24*time.Hour), refreshNow.Add(-89*24*time.Hour)
	state := mustGet[*tree.State](t)(opened.State())
	if err := state.SetTrust(&old); err != nil {
		t.Fatal(err)
	}
	state.Close()
	publisher := opki.MustParseDomain("a.example")
	if snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, refreshNow)); !snapshot.Stale {
		t.Error("the snapshot has run out, and is not said to have")
	}
	refreshed = mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow)).Repositories
	expectLines(t, "with", said(t, refreshed),
		"a.example/main: linux-arm64 changed, linux-all absent, all-all absent")
	expectLines(t, "linux", keptIn(t, opened, "a.example", "linux-arm64"), "lib@1.0.0")
	expectLines(t, "lookups", o.lookups)
	snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, refreshNow))
	if !snapshot.Trust.ExpiresAt.Equal(old.ExpiresAt) {
		t.Errorf("%+v", snapshot)
	}
}

func TestHowKeysAreCheckedIsSaidForWhatIsOpened(t *testing.T) {
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	opened := refreshTree(t, tree.SecurityDefault, "a.example")
	publisher := opki.MustParseDomain("a.example")
	old := *o.trusts["a.example"]
	old.FetchedAt, old.ExpiresAt = refreshNow.Add(-90*24*time.Hour), refreshNow.Add(-89*24*time.Hour)
	state := mustGet[*tree.State](t)(opened.State())
	if err := state.SetTrust(&old); err != nil {
		t.Fatal(err)
	}
	state.Close()

	// offline for a tree that is not: nothing is looked up, the snapshot
	// that has run out is used, and the configuration says what it said
	opened.SetSecurity(tree.SecurityOffline)
	if opened.Security() != tree.SecurityOffline || opened.Config().Security != tree.SecurityDefault {
		t.Errorf("%q %q", opened.Security(), opened.Config().Security)
	}
	refreshed := mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow)).Repositories
	expectLines(t, "offline", said(t, refreshed),
		"a.example/main: linux-arm64 changed, linux-all absent, all-all absent")
	expectLines(t, "lookups", o.lookups)
	if snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, refreshNow)); !snapshot.Trust.ExpiresAt.Equal(old.ExpiresAt) {
		t.Errorf("%+v", snapshot)
	}

	// and as the configuration says again: what has run out is looked up
	opened.SetSecurity("")
	if opened.Security() != tree.SecurityDefault {
		t.Errorf("%q", opened.Security())
	}
	if _, err := opened.Refresh(o, refreshNow); err != nil {
		t.Fatal(err)
	}
	expectLines(t, "lookups", o.lookups, "a.example")
	if snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, refreshNow)); snapshot.Trust.ExpiresAt.Equal(old.ExpiresAt) {
		t.Errorf("%+v", snapshot)
	}
}

func TestATreeThatWasOpenedToReadIsNotRefreshed(t *testing.T) {
	o := newOutside(t)
	o.publisher("a.example")
	made := refreshTree(t, tree.SecurityDefault, "a.example")
	root := made.Root()
	made.Close()
	opened := mustGet[*tree.Tree](t)(tree.Open(root, tree.ReadOnly))
	defer opened.Close()
	if _, err := opened.Refresh(o, refreshNow); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	expectLines(t, "lookups", o.lookups)
}
