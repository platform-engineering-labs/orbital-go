//go:build unix

package engine_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/opki-go/ca"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

const built = "20261221T093000Z"

func codeOf(err error) string {
	if err == nil {
		return ""
	}
	return string(orbital.CodeOf(err))
}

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
	stores map[string]*repository.MemoryStore
	trusts map[string]*opki.DomainTrust
	keys   map[string]*opki.PrivateKey
	// lookups is the publishers that were looked up, in order.
	lookups []string
	// reached is the repositories whose stores were asked for, in order.
	reached []string
}

func newOutside(t testing.TB) *outside {
	return &outside{t: t, dir: t.TempDir(), stores: map[string]*repository.MemoryStore{},
		trusts: map[string]*opki.DomainTrust{}, keys: map[string]*opki.PrivateKey{}}
}

func (o *outside) repo(publisher string) *repository.Repository {
	name, _ := orbital.ParseName("main")
	return repository.New(o.stores[publisher+"/main"], opki.MustParseDomain(publisher), name)
}

// signer returns a key that signs for publisher, and the trust that says so.
func signer(t testing.TB, publisher string) (*opki.PrivateKey, *opki.DomainTrust) {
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
	return signerKey, &opki.DomainTrust{
		Domain: domain, Authority: domain,
		Roots: []opki.KeyID{root.KeyID()}, Certs: []*opki.Certificate{root, issuer, leaf},
		FetchedAt: refreshNow.Add(-time.Hour), ExpiresAt: refreshNow.Add(time.Hour),
	}
}

// publisher adds a publisher, with a repository main that has nothing in it.
func (o *outside) publisher(publisher string) {
	o.t.Helper()
	o.keys[publisher], o.trusts[publisher] = signer(o.t, publisher)
	o.stores[publisher+"/main"] = repository.NewMemoryStore()
	if err := o.repo(publisher).Init(); err != nil {
		o.t.Fatal(err)
	}
}

func (o *outside) publish(publisher, short, on string) {
	o.t.Helper()
	path := o.build(publisher, short, on, o.keys[publisher])
	stable := mustGet[repository.Channel](o.t)(repository.ParseChannel("stable"))
	if _, err := o.repo(publisher).Publish([]string{path}, []repository.Channel{stable}, 0); err != nil {
		o.t.Fatal(err)
	}
}

// build builds the package publisher/short for on, signed with key.
func (o *outside) build(publisher, short, on string, key *opki.PrivateKey) string {
	t := o.t
	t.Helper()
	name, version, _ := strings.Cut(short, "@")
	id := mustGet[orbital.ID](t)(orbital.ParseID(publisher + "/" + name + "@" + version + "_20261221T093000Z"))
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform(on))
	header := &orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher,
		OS: platform.OS, Arch: platform.Arch,
	}
	builder := archive.NewBuilder(header)
	root := mustGet[orbital.Owner](t)(orbital.ParseOwner("root"))
	mode := mustGet[orbital.Mode](t)(orbital.ParseMode("0755"))
	file := mustGet[orbital.TreePath](t)(orbital.ParseTreePath("bin/" + name))
	if err := builder.FileBytes(file, root, root, mode, []byte(name+" "+version)); err != nil {
		t.Fatal(err)
	}
	_, path, err := builder.WriteInto(o.dir)
	if err != nil {
		t.Fatal(err)
	}
	built := mustGet[*os.File](t)(os.Open(path))
	defer built.Close()
	info := mustGet[os.FileInfo](t)(built.Stat())
	opened := mustGet[*archive.Archive](t)(archive.Open(built, info.Size()))
	var signed bytes.Buffer
	if _, err := opened.Sign(key, refreshNow.Add(-14*time.Hour), &signed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, signed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func (o *outside) Trust(publisher opki.Domain) (*opki.DomainTrust, error) {
	o.lookups = append(o.lookups, publisher.String())
	if trust, ok := o.trusts[publisher.String()]; ok {
		return trust, nil
	}
	return nil, errors.New("the name servers cannot be reached")
}

func (o *outside) Source(entry tree.TrustEntry) (repository.Source, error) {
	o.reached = append(o.reached, entry.Repository())
	if store, ok := o.stores[entry.Repository()]; ok {
		return store, nil
	}
	return nil, &orbital.Error{Code: orbital.CodeNoSuchRepository, Message: "no repository " + entry.Repository()}
}

// refreshTree makes a tree for linux-arm64 with the repositories main of
// publishers in its trust list.
func refreshTree(t *testing.T, security tree.Security, publishers ...string) *tree.Tree {
	t.Helper()
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-arm64"))
	config := mustGet[tree.Config](t)(tree.NewConfig(platform))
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

func idOf(t *testing.T, short string) orbital.ID {
	t.Helper()
	name, version, _ := strings.Cut(short, "@")
	return mustGet[orbital.ID](t)(orbital.ParseID("a.example/" + name + "@" + version + "_" + built))
}

// world is a publisher with two packages, and a tree that was refreshed.
func world(t *testing.T, security tree.Security) (*outside, *tree.Tree) {
	t.Helper()
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	o.publish("a.example", "tool@1.0.0", "all-all")
	opened := refreshTree(t, tree.SecurityDefault, "a.example")
	if _, err := opened.Refresh(o, refreshNow); err != nil {
		t.Fatal(err)
	}
	o.reached = nil
	if security == tree.SecurityOffline {
		// the tree is one that looks nothing up from here on
		root := opened.Root()
		opened.Close()
		config := opened.Config()
		config.Security = security
		if err := os.WriteFile(filepath.Join(root, ".ops", "tree.pkl"), []byte(config.PKL()), 0o644); err != nil {
			t.Fatal(err)
		}
		opened = mustGet[*tree.Tree](t)(tree.Open(t.Context(), root, tree.Writable))
		t.Cleanup(func() { opened.Close() })
	}
	return o, opened
}

func TestPackagesAreFetchedVerifiedAndKept(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	ids := []orbital.ID{idOf(t, "tool@1.0.0"), idOf(t, "lib@1.0.0")}

	got := mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, ids, refreshNow))
	cache := filepath.Join(opened.CacheDir(), "packages", "a.example")
	want := []engine.Obtained{
		{ID: ids[0], Path: filepath.Join(cache, "tool@1.0.0_"+built+"-all-all.opkg"), Fetched: true},
		{ID: ids[1], Path: filepath.Join(cache, "lib@1.0.0_"+built+"-linux-arm64.opkg"), Fetched: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if !slices.Equal(o.reached, []string{"a.example/main", "a.example/main"}) {
		t.Errorf("reached %q", o.reached)
	}

	// what is in the cache is not fetched again
	again := mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, ids, refreshNow))
	if again[0].Fetched || again[1].Fetched || len(o.reached) != 2 {
		t.Errorf("%+v, reached %q", again, o.reached)
	}

	// nor is what the repository no longer has, if the cache has it
	delete(o.stores, "a.example/main")
	if _, err := engine.Obtain(opened, o, ids, refreshNow); err != nil {
		t.Error(err)
	}
}

func TestWhatIsGotIsInstalled(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	ids := []orbital.ID{idOf(t, "lib@1.0.0"), idOf(t, "tool@1.0.0")}
	got := mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, ids, refreshNow))
	archives := engine.NewArchives(got)
	defer archives.Close()
	transaction := mustGet[tree.TransactionID](t)(tree.ParseTransactionID("3NnzQ7g1lKPBDW6SDpUWZGSOIGd"))
	var operations []tree.Operation
	for _, id := range ids {
		operations = append(operations, tree.InstallOf(id, true))
	}
	if err := opened.Begin(transaction, nil, solve.Updated, nil, operations, archives); err != nil {
		t.Fatal(err)
	}
	if err := opened.Resume(transaction, archives); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"bin/lib": "lib 1.0.0", "bin/tool": "tool 1.0.0"} {
		text := mustGet[[]byte](t)(os.ReadFile(filepath.Join(opened.Root(), name)))
		if string(text) != want {
			t.Errorf("%s: %q", name, text)
		}
	}
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	if installed := mustGet[[]solve.Installed](t)(state.Installed()); len(installed) != 2 {
		t.Errorf("%d installed", len(installed))
	}
}

func TestWhatDoesNotVerifyIsNotKept(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	lib := []orbital.ID{idOf(t, "lib@1.0.0")}
	got := mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, lib, refreshNow))
	path := got[0].Path

	// an archive in the cache that was changed is fetched again
	bytes := mustGet[[]byte](t)(os.ReadFile(path))
	bytes[len(bytes)-1] ^= 0xff
	if err := os.WriteFile(path, bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	got = mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, lib, refreshNow))
	if !got[0].Fetched {
		t.Error("an archive that was changed was used")
	}

	// one that another key signed, under the same name, is not used: with
	// the repository gone there is nothing to take its place
	other, _ := signer(t, "a.example")
	forged := mustGet[[]byte](t)(os.ReadFile(o.build("a.example", "lib@1.0.0", "linux-arm64", other)))
	if err := os.WriteFile(path, forged, 0o644); err != nil {
		t.Fatal(err)
	}
	delete(o.stores, "a.example/main")
	if _, err := engine.Obtain(opened, o, lib, refreshNow); codeOf(err) != "no-such-repository" {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("an archive that does not verify is kept")
	}

	// and what no repository lists is not to be had
	if _, err := engine.Obtain(opened, o, []orbital.ID{idOf(t, "lib@9.0.0")}, refreshNow); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
}

func TestWhatARepositorySwappedIsRefused(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	// the archive is put in the repository again, built anew: it is not the
	// one the metadata listed when the tree was refreshed
	other, _ := signer(t, "a.example")
	forged := o.build("a.example", "lib@1.0.0", "linux-arm64", other)
	key := "linux-arm64/lib@1.0.0_" + built + "-linux-arm64.opkg"
	if err := o.stores["a.example/main"].Write(key, forged); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Obtain(opened, o, []orbital.ID{idOf(t, "lib@1.0.0")}, refreshNow); codeOf(err) != "invalid-archive" {
		t.Errorf("%v", err)
	}
	left, _ := os.ReadDir(filepath.Join(opened.CacheDir(), "packages", "a.example"))
	if len(left) != 0 {
		t.Errorf("left in the cache: %v", left)
	}
}

func TestTheTrustIsLookedUpAgainWhenItHasRunOut(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	later := refreshNow.Add(2 * time.Hour)
	found := *o.trusts["a.example"]
	found.FetchedAt, found.ExpiresAt = later, later.Add(time.Hour)
	o.trusts["a.example"] = &found
	lib := []orbital.ID{idOf(t, "lib@1.0.0")}
	if _, err := engine.Obtain(opened, o, lib, later); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.lookups, []string{"a.example", "a.example"}) {
		t.Errorf("lookups %q", o.lookups)
	}

	// and where nothing is looked up, the snapshot the tree has is used
	o, opened = world(t, tree.SecurityOffline)
	if _, err := engine.Obtain(opened, o, lib, later); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.lookups, []string{"a.example"}) {
		t.Errorf("lookups %q", o.lookups)
	}
}

func TestATreeThatWasOpenedToReadGetsNothing(t *testing.T) {
	o, made := world(t, tree.SecurityDefault)
	root := made.Root()
	made.Close()
	opened := mustGet[*tree.Tree](t)(tree.Open(t.Context(), root, tree.ReadOnly))
	defer opened.Close()
	if _, err := engine.Obtain(opened, o, []orbital.ID{idOf(t, "lib@1.0.0")}, refreshNow); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	if len(o.reached) != 0 {
		t.Errorf("reached %q", o.reached)
	}
}
