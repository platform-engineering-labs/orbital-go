//go:build unix

package engine_test

import (
	"bytes"
	"context"
	"errors"
	"io"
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
	ostore "github.com/platform-engineering-labs/ostore-go"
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
	stores map[string]*ostore.MemoryStore
	trusts map[string]*opki.DomainTrust
	keys   map[string]*opki.PrivateKey
	// lookups is the publishers that were looked up, in order.
	lookups []string
	// chains is the publishers a signer's certificates were looked up of, in
	// order.
	chains []string
	// reached is the repositories whose stores were asked for, in order.
	reached []string
	// at is the files there are at URLs.
	at map[string]string
	// records is the records a publisher has of where its repositories are.
	records map[string][]opki.Repo
	// recordsDown is whether the records cannot be looked up.
	recordsDown bool
	// recordLookups is the publishers whose records were looked up, in
	// order.
	recordLookups []string
	// places is the repositories there are at addresses, which come before
	// those there are by name.
	places map[string]*ostore.MemoryStore
	// reachedAt is the addresses whose stores were asked for, in order.
	reachedAt []string
}

// Repositories gives the records a publisher has of where its repositories
// are, as they are in DNS.
func (o *outside) Repositories(publisher opki.Domain) ([]opki.Repo, error) {
	o.recordLookups = append(o.recordLookups, publisher.String())
	if o.recordsDown {
		return nil, errors.New("the name servers cannot be reached")
	}
	return o.records[publisher.String()], nil
}

func (o *outside) Fetch(url string, to io.Writer) error {
	path, there := o.at[url]
	if !there {
		return &orbital.Error{Code: orbital.CodeNoSuchPackage, Message: "package " + url + " not found"}
	}
	bytes, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, err = to.Write(bytes)
	return err
}

func newOutside(t testing.TB) *outside {
	return &outside{t: t, dir: t.TempDir(), stores: map[string]*ostore.MemoryStore{},
		trusts: map[string]*opki.DomainTrust{}, keys: map[string]*opki.PrivateKey{}}
}

func (o *outside) repo(publisher string) *repository.Repository {
	name, _ := orbital.ParseName("main")
	return repository.New(o.stores[publisher+"/main"], repository.RepositoryName{Publisher: opki.MustParseDomain(publisher), Name: name})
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
	o.stores[publisher+"/main"] = ostore.NewMemoryStore()
	if err := o.repo(publisher).Init(); err != nil {
		o.t.Fatal(err)
	}
}

func (o *outside) publish(publisher, short, on string, needs ...string) {
	o.t.Helper()
	path := o.build(publisher, short, on, o.keys[publisher], needs...)
	stable := mustGet[repository.Channel](o.t)(repository.ParseChannel("stable"))
	if _, err := o.repo(publisher).Publish([]string{path}, []repository.Channel{stable}, 0); err != nil {
		o.t.Fatal(err)
	}
}

// build builds the package publisher/short for on, signed with key. It needs
// the packages needs of its publisher, in any version.
func (o *outside) build(publisher, short, on string, key *opki.PrivateKey, needs ...string) string {
	return o.buildWith(publisher, short, on, key, func(*archive.Builder) {}, needs...)
}

// publishWith publishes a package that has more: see [outside.buildWith].
func (o *outside) publishWith(publisher, short, on string, more func(*archive.Builder)) {
	o.t.Helper()
	path := o.buildWith(publisher, short, on, o.keys[publisher], more)
	stable := mustGet[repository.Channel](o.t)(repository.ParseChannel("stable"))
	if _, err := o.repo(publisher).Publish([]string{path}, []repository.Channel{stable}, 0); err != nil {
		o.t.Fatal(err)
	}
}

// buildWith builds a package that has more: what more gives its builder,
// after the program every package of the tests has.
func (o *outside) buildWith(publisher, short, on string, key *opki.PrivateKey, more func(*archive.Builder), needs ...string) string {
	t := o.t
	t.Helper()
	name, version, _ := strings.Cut(short, "@")
	id := mustGet[orbital.ID](t)(orbital.ParseID(publisher + "/" + name + "@" + version + "_20261221T093000Z"))
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform(on))
	header := &orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher,
		OS: platform.OS, Arch: platform.Arch,
	}
	for _, needed := range needs {
		header.Requirements = append(header.Requirements, orbital.Requirement{
			Name:   mustGet[orbital.PackageName](t)(orbital.ParsePackageName(publisher + "/" + needed)),
			Method: orbital.Depends, Operator: orbital.Any,
		})
	}
	builder := archive.NewBuilder(header)
	root := mustGet[orbital.Owner](t)(orbital.ParseOwner("root"))
	mode := mustGet[orbital.Mode](t)(orbital.ParseMode("0755"))
	file := mustGet[orbital.TreePath](t)(orbital.ParseTreePath("bin/" + name))
	if err := builder.FileBytes(file, root, root, mode, []byte(name+" "+version)); err != nil {
		t.Fatal(err)
	}
	more(builder)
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
	address := entry.Address
	if entry.Publish != nil {
		address = *entry.Publish
	}
	if store, ok := o.places[address.URI]; ok {
		return store, nil
	}
	if store, ok := o.stores[entry.Repository().String()]; ok {
		return store, nil
	}
	return nil, &orbital.Error{Code: orbital.CodeNoSuchRepository, Message: "no repository " + entry.Repository().String()}
}

func (o *outside) Source(entry tree.TrustEntry) (ostore.Source, error) {
	o.reached = append(o.reached, entry.Repository().String())
	o.reachedAt = append(o.reachedAt, entry.Address.URI)
	if store, ok := o.places[entry.Address.URI]; ok {
		return store, nil
	}
	if store, ok := o.stores[entry.Repository().String()]; ok {
		return store, nil
	}
	return nil, &orbital.Error{Code: orbital.CodeNoSuchRepository, Message: "no repository " + entry.Repository().String()}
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
	o.publish("a.example", "app@1.0.0", "linux-arm64", "lib")
	opened := refreshTree(t, tree.SecurityDefault, "a.example")
	if _, err := opened.Refresh(o, refreshNow); err != nil {
		t.Fatal(err)
	}
	o.reached = nil
	if security == tree.SecurityOffline {
		// the tree is one that looks nothing up from here on
		config := opened.Config()
		config.Security = security
		if err := opened.SetConfig(config); err != nil {
			t.Fatal(err)
		}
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
	if err := o.stores["a.example/main"].Write(context.Background(), k(key), forged, ostore.Meta{}); err != nil {
		t.Fatal(err)
	}
	// It has the header that was listed, so it is told apart by its size, or
	// where that happens to be the same, by its signature.
	_, err := engine.Obtain(opened, o, []orbital.ID{idOf(t, "lib@1.0.0")}, refreshNow)
	if code := codeOf(err); code != "invalid-archive" && code != "no-valid-signature" {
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
	opened := mustGet[*tree.Tree](t)(tree.Open(root, tree.ReadOnly))
	defer opened.Close()
	if _, err := engine.Obtain(opened, o, []orbital.ID{idOf(t, "lib@1.0.0")}, refreshNow); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	if len(o.reached) != 0 {
		t.Errorf("reached %q", o.reached)
	}
}

func nameOf(t *testing.T, short string) orbital.PackageName {
	t.Helper()
	return mustGet[orbital.PackageName](t)(orbital.ParsePackageName("a.example/" + short))
}

func installJob(t *testing.T, short string) solve.Job {
	return solve.Install(orbital.Requirement{Name: nameOf(t, short), Method: orbital.Depends, Operator: orbital.Any})
}

func short(version orbital.Version) string {
	return strings.TrimSuffix(version.String(), "_"+built)
}

// written is what is proposed, each operation written short: +lib@1.0.0,
// with ! after one that is recorded as asked for, and -lib@1.0.0.
func written(operations []tree.Operation) []string {
	lines := []string{}
	for _, operation := range operations {
		line := "-"
		if operation.Change == tree.ChangeInstall {
			line = "+"
		}
		line += operation.Package.Name.Name.String() + "@" + short(operation.Package.Version)
		if operation.Requested {
			line += "!"
		}
		lines = append(lines, line)
	}
	return lines
}

func sizeOf(t *testing.T, o *outside, pkg, on string) uint64 {
	t.Helper()
	name, version, _ := strings.Cut(pkg, "@")
	size, err := o.stores["a.example/main"].Size(context.Background(), k(on+"/"+name+"@"+version+"_"+built+"-"+on+".opkg"))
	if err != nil || size.State != ostore.SizeKnown {
		t.Fatalf("%+v %v", size, err)
	}
	return size.Bytes
}

func installedOf(t *testing.T, opened *tree.Tree) []string {
	t.Helper()
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	lines := []string{}
	for _, one := range mustGet[[]solve.Installed](t)(state.Installed()) {
		line := one.Header.Name.String() + "@" + short(one.Header.Version)
		if one.Requested {
			line += "!"
		}
		lines = append(lines, line)
	}
	return lines
}

func transactionsOf(t *testing.T, opened *tree.Tree) []tree.TransactionStatus {
	t.Helper()
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	return mustGet[[]tree.TransactionStatus](t)(state.Transactions())
}

func transactionOf(t *testing.T, opened *tree.Tree, id tree.TransactionID) *tree.Transaction {
	t.Helper()
	state := mustGet[*tree.State](t)(opened.State())
	defer state.Close()
	return mustGet[*tree.Transaction](t)(state.Transaction(id))
}

func readIn(opened *tree.Tree, name string) string {
	text, _ := os.ReadFile(filepath.Join(opened.Root(), name))
	return string(text)
}

func expect(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) && len(got)+len(want) > 0 {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestAChangeIsProposedAndThenApplied(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)

	// what a package needs comes before it, and is not asked for
	jobs := []solve.Job{installJob(t, "app")}
	proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, jobs))
	expect(t, "proposed", written(proposal.Operations()), "+lib@1.0.0", "+app@1.0.0!")
	wantFetch := []engine.Fetch{
		{ID: idOf(t, "lib@1.0.0"), Size: sizeOf(t, o, "lib@1.0.0", "linux-arm64")},
		{ID: idOf(t, "app@1.0.0"), Size: sizeOf(t, o, "app@1.0.0", "linux-arm64")},
	}
	if !slices.Equal(proposal.Fetch(), wantFetch) || proposal.Reverses() != nil {
		t.Errorf("fetch %+v, reverses %v", proposal.Fetch(), proposal.Reverses())
	}
	// proposing changes nothing
	expect(t, "installed", installedOf(t, opened))
	if all := transactionsOf(t, opened); len(all) != 0 {
		t.Errorf("%v", all)
	}

	applied := mustGet[*engine.Applied](t)(engine.Apply(opened, o, proposal, refreshNow)).Transaction
	expect(t, "installed", installedOf(t, opened), "app@1.0.0!", "lib@1.0.0")
	if readIn(opened, "bin/app") != "app 1.0.0" || readIn(opened, "bin/lib") != "lib 1.0.0" {
		t.Error("the files are not what the packages have")
	}
	transaction := transactionOf(t, opened, *applied)
	if transaction.Status != tree.StatusDone || len(transaction.Jobs) != 1 {
		t.Errorf("%+v", transaction)
	}

	// asked for again, there is nothing to do, and nothing is recorded
	nothing := mustGet[*engine.Proposal](t)(engine.Propose(opened, jobs))
	if !nothing.IsEmpty() || len(nothing.Fetch()) != 0 {
		t.Errorf("%+v", nothing)
	}
	if applied, err := engine.Apply(opened, o, nothing, refreshNow); err != nil || !applied.IsNoop() {
		t.Errorf("%+v %v", applied, err)
	}
	if all := transactionsOf(t, opened); len(all) != 1 {
		t.Errorf("%v", all)
	}

	// what another needs is not removed alone, and with it goes first
	if _, err := engine.Propose(opened, []solve.Job{solve.Remove(nameOf(t, "lib"), solve.KeepDependents)}); codeOf(err) != "unsolvable" {
		t.Errorf("%v", err)
	}
	both := mustGet[*engine.Proposal](t)(engine.Propose(opened, []solve.Job{solve.Remove(nameOf(t, "lib"), solve.RemoveDependents)}))
	// whether what is removed was asked for is filled in when it begins
	expect(t, "removal", written(both.Operations()), "-app@1.0.0", "-lib@1.0.0")
	if len(both.Fetch()) != 0 {
		t.Errorf("%+v", both.Fetch())
	}
	mustGet[*engine.Applied](t)(engine.Apply(opened, o, both, refreshNow))
	expect(t, "installed", installedOf(t, opened))
	if readIn(opened, "bin/app") != "" {
		t.Error("a file of a package that was removed is there")
	}
}

func TestAPackageIsUpdatedAndTheUpdateReversed(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	first := mustGet[*engine.Proposal](t)(engine.Propose(opened, []solve.Job{installJob(t, "app")}))
	firstID := mustGet[*engine.Applied](t)(engine.Apply(opened, o, first, refreshNow)).Transaction
	everything := []solve.Job{solve.Upgrade()}

	// nothing is newer: updating everything does nothing
	if proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, everything)); !proposal.IsEmpty() {
		t.Errorf("%+v", proposal)
	}
	o.publish("a.example", "lib@2.0.0", "linux-arm64")
	// what the tree has not been told of by a refresh is not there
	if proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, everything)); !proposal.IsEmpty() {
		t.Errorf("%+v", proposal)
	}
	mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow))

	// installing something else leaves what is installed as it is
	other := mustGet[*engine.Proposal](t)(engine.Propose(opened, []solve.Job{installJob(t, "tool")}))
	expect(t, "other", written(other.Operations()), "+tool@1.0.0!")

	// an update puts the newer in the place of the older, as it was
	for _, jobs := range [][]solve.Job{{solve.Update(nameOf(t, "lib"))}, everything} {
		proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, jobs))
		expect(t, "update", written(proposal.Operations()), "+lib@2.0.0", "-lib@1.0.0")
	}
	update := mustGet[*engine.Proposal](t)(engine.Propose(opened, everything))
	updated := mustGet[*engine.Applied](t)(engine.Apply(opened, o, update, refreshNow)).Transaction
	expect(t, "installed", installedOf(t, opened), "app@1.0.0!", "lib@2.0.0")
	if readIn(opened, "bin/lib") != "lib 2.0.0" {
		t.Error("the file is not the newer package's")
	}

	// the one before it changed a package that was changed since, and is
	// not reversed until this one is
	if _, err := engine.ProposeReversal(opened, *firstID); codeOf(err) != "not-reversible" {
		t.Errorf("%v", err)
	}

	// reversing it puts back the build there was, from the cache: the
	// repository is not asked, and need not have it any more
	delete(o.stores, "a.example/main")
	o.reached = nil
	back := mustGet[*engine.Proposal](t)(engine.ProposeReversal(opened, *updated))
	expect(t, "back", written(back.Operations()), "+lib@1.0.0", "-lib@2.0.0")
	if back.Reverses() == nil || *back.Reverses() != *updated || len(back.Fetch()) != 0 {
		t.Errorf("%+v", back)
	}
	reversed := mustGet[*engine.Applied](t)(engine.Apply(opened, o, back, refreshNow)).Transaction
	if len(o.reached) != 0 {
		t.Errorf("reached %q", o.reached)
	}
	expect(t, "installed", installedOf(t, opened), "app@1.0.0!", "lib@1.0.0")
	if readIn(opened, "bin/lib") != "lib 1.0.0" {
		t.Error("the file is not the older package's")
	}
	if reverses := transactionOf(t, opened, *reversed).Reverses; reverses == nil || *reverses != *updated {
		t.Errorf("%v", reverses)
	}

	// and now the one before it can be: it takes out what it installed
	all := mustGet[*engine.Proposal](t)(engine.ProposeReversal(opened, *firstID))
	expect(t, "all", written(all.Operations()), "-app@1.0.0", "-lib@1.0.0")
}

func TestWhatCannotBeGotStopsAChangeBeforeItBegins(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, []solve.Job{installJob(t, "app")}))
	delete(o.stores, "a.example/main")
	if _, err := engine.Apply(opened, o, proposal, refreshNow); codeOf(err) != "no-such-repository" {
		t.Errorf("%v", err)
	}
	if all := transactionsOf(t, opened); len(all) != 0 || readIn(opened, "bin/lib") != "" {
		t.Errorf("%v", all)
	}
}

func TestATransactionThatDidNotFinishIsTakenUpAgain(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, []solve.Job{installJob(t, "app")}))
	// begun, and not done
	ids := []orbital.ID{idOf(t, "lib@1.0.0"), idOf(t, "app@1.0.0")}
	got := mustGet[[]engine.Obtained](t)(engine.Obtain(opened, o, ids, refreshNow))
	transaction := mustGet[tree.TransactionID](t)(tree.ParseTransactionID("3NnzQ7g1lKPBDW6SDpUWZGSOIGd"))
	archives := engine.NewArchives(got)
	err := opened.Begin(transaction, proposal.Jobs(), proposal.Policy(), nil, proposal.Operations(), archives)
	archives.Close()
	if err != nil {
		t.Fatal(err)
	}

	// nothing else is applied meanwhile
	if _, err := engine.Apply(opened, o, proposal, refreshNow); codeOf(err) != "unfinished-transaction" {
		t.Errorf("%v", err)
	}

	// an archive that is gone from the cache is fetched again
	if err := os.Remove(got[0].Path); err != nil {
		t.Fatal(err)
	}
	o.reached = nil
	if err := engine.Retry(opened, o, transaction, refreshNow); err != nil {
		t.Fatal(err)
	}
	expect(t, "reached", o.reached, "a.example/main")
	expect(t, "installed", installedOf(t, opened), "app@1.0.0!", "lib@1.0.0")
	if readIn(opened, "bin/app") != "app 1.0.0" {
		t.Error("the file is not the package's")
	}

	// and one that is done is not taken up
	if err := engine.Retry(opened, o, transaction, refreshNow); codeOf(err) != "invalid-transaction" {
		t.Errorf("%v", err)
	}
	unknown := mustGet[tree.TransactionID](t)(tree.ParseTransactionID("3NnzQ7hukquUC5KuGBoKjcxB2D9"))
	if err := engine.Retry(opened, o, unknown, refreshNow); codeOf(err) != "no-such-transaction" {
		t.Errorf("%v", err)
	}
}

func versionsOf(headers []*orbital.Header) []string {
	versions := []string{}
	for _, header := range headers {
		versions = append(versions, short(header.Version))
	}
	return versions
}

func TestHowANameStandsIsRead(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)

	// nothing is installed: there is what there is to install
	lib := mustGet[*engine.PackageStatus](t)(engine.Status(opened, nameOf(t, "lib")))
	if lib.Installed != nil || lib.Update != nil {
		t.Errorf("%+v", lib)
	}
	expect(t, "candidates", versionsOf(lib.Candidates), "1.0.0")
	var names []string
	for _, one := range mustGet[[]engine.PackageStatus](t)(engine.Available(opened)) {
		names = append(names, one.Name.String())
	}
	expect(t, "names", names, "a.example/app", "a.example/lib", "a.example/tool")
	if id, _ := mustGet[*orbital.Header](t)(engine.Info(opened, nameOf(t, "tool"))).ID(); id != idOf(t, "tool@1.0.0") {
		t.Errorf("%v", id)
	}
	if _, err := engine.Status(opened, nameOf(t, "nothing")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	if _, err := engine.Info(opened, nameOf(t, "nothing")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	if _, err := engine.Contents(opened, nameOf(t, "lib")); codeOf(err) != "not-installed" {
		t.Errorf("%v", err)
	}

	proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, []solve.Job{installJob(t, "app")}))
	mustGet[*engine.Applied](t)(engine.Apply(opened, o, proposal, refreshNow))
	o.publish("a.example", "lib@2.0.0", "linux-arm64")
	mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow))

	// what is installed, the candidates from the newest, and the update
	lib = mustGet[*engine.PackageStatus](t)(engine.Status(opened, nameOf(t, "lib")))
	if id, _ := lib.Installed.Header.ID(); id != idOf(t, "lib@1.0.0") || lib.Installed.Requested || lib.Installed.Frozen {
		t.Errorf("%+v", lib.Installed)
	}
	expect(t, "candidates", versionsOf(lib.Candidates), "2.0.0", "1.0.0")
	if lib.Update == nil || *lib.Update != idOf(t, "lib@2.0.0") {
		t.Errorf("%v", lib.Update)
	}
	app := mustGet[*engine.PackageStatus](t)(engine.Status(opened, nameOf(t, "app")))
	if !app.Installed.Requested || app.Update != nil {
		t.Errorf("%+v", app)
	}
	if id, _ := mustGet[*orbital.Header](t)(engine.Info(opened, nameOf(t, "lib"))).ID(); id != idOf(t, "lib@1.0.0") {
		t.Errorf("%v", id)
	}
	var paths []string
	for _, action := range mustGet[*orbital.Manifest](t)(engine.Contents(opened, nameOf(t, "app"))).Contents() {
		if path, ok := orbital.PathOf(action); ok {
			paths = append(paths, path.String())
		}
	}
	expect(t, "paths", paths, "bin/app")

	// a frozen package stays as it is, and has no update
	state := mustGet[*tree.State](t)(opened.State())
	if _, err := state.SetFrozen(nameOf(t, "lib"), true); err != nil {
		t.Fatal(err)
	}
	state.Close()
	lib = mustGet[*engine.PackageStatus](t)(engine.Status(opened, nameOf(t, "lib")))
	if !lib.Installed.Frozen || lib.Update != nil {
		t.Errorf("%+v", lib)
	}

	// and all of it is read from a tree that was opened to read
	root := opened.Root()
	opened.Close()
	read := mustGet[*tree.Tree](t)(tree.Open(root, tree.ReadOnly))
	defer read.Close()
	if all := mustGet[[]engine.PackageStatus](t)(engine.Available(read)); len(all) != 3 {
		t.Errorf("%d names", len(all))
	}
	if _, err := engine.Propose(read, []solve.Job{installJob(t, "tool")}); err != nil {
		t.Error(err)
	}
}

// picks is somebody who chooses the package of a publisher, or none, and
// remembers what was offered.
type picks struct {
	publisher string
	offered   [][]string
}

func (p *picks) Choose(request orbital.Reference, candidates []orbital.PackageName) (*orbital.PackageName, error) {
	var offered []string
	for _, one := range candidates {
		offered = append(offered, one.String())
	}
	p.offered = append(p.offered, offered)
	if p.publisher == "" {
		return nil, nil
	}
	name, err := orbital.ParsePackageName(p.publisher + "/" + request.Name.String())
	return &name, err
}

// refOf is a package by its name, with or without its publisher.
func refOf(t *testing.T, text string) orbital.Reference {
	t.Helper()
	return mustGet[orbital.Reference](t)(orbital.ParseReference(text))
}

func requestOf(t *testing.T, text string) orbital.Request {
	t.Helper()
	return mustGet[orbital.Request](t)(orbital.ParseRequest(text))
}

func TestANameWithoutItsPublisherIsResolved(t *testing.T) {
	o, opened := world(t, tree.SecurityDefault)
	// another publisher has a package called lib too
	o.publisher("b.example")
	o.publish("b.example", "lib@1.0.0", "linux-arm64")
	state := mustGet[*tree.State](t)(opened.State())
	address := mustGet[repository.Address](t)(repository.ParseAddress("https://r.example/b.example/main"))
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	if err := state.AddRepository(tree.NewTrustEntry(address, stable)); err != nil {
		t.Fatal(err)
	}
	state.Close()
	mustGet[*tree.RefreshReport](t)(opened.Refresh(o, refreshNow))

	// one package has the name: nobody is asked
	nobody := &picks{}
	if tool := mustGet[orbital.PackageName](t)(engine.Resolve(opened, refOf(t, "tool"), nobody)); tool != nameOf(t, "tool") || len(nobody.offered) != 0 {
		t.Errorf("%v, offered %v", tool, nobody.offered)
	}
	// a name with its publisher is that package, whether there is one or not
	if said := mustGet[orbital.PackageName](t)(engine.Resolve(opened, refOf(t, "c.example/whatever"), nil)); said.String() != "c.example/whatever" {
		t.Errorf("%v", said)
	}
	if _, err := engine.Resolve(opened, refOf(t, "nothing"), nil); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}

	// more than one has it: somebody chooses, or it is not known which
	_, err := engine.Resolve(opened, refOf(t, "lib"), nil)
	if codeOf(err) != "ambiguous" || !strings.Contains(err.Error(), "a.example/lib, b.example/lib") {
		t.Errorf("%v", err)
	}
	theirs := &picks{publisher: "b.example"}
	if lib := mustGet[orbital.PackageName](t)(engine.Resolve(opened, refOf(t, "lib"), theirs)); lib.String() != "b.example/lib" {
		t.Errorf("%v", lib)
	}
	if len(theirs.offered) != 1 || !slices.Equal(theirs.offered[0], []string{"a.example/lib", "b.example/lib"}) {
		t.Errorf("offered %v", theirs.offered)
	}
	for _, chooser := range []*picks{{}, {publisher: "c.example"}} {
		if _, err := engine.Resolve(opened, refOf(t, "lib"), chooser); codeOf(err) != "ambiguous" {
			t.Errorf("%v", err)
		}
	}

	// the jobs of what is asked for, with the version that was said
	theirs = &picks{publisher: "b.example"}
	asked := []orbital.Request{requestOf(t, "lib@1.0.0"), requestOf(t, "tool")}
	jobs := mustGet[[]solve.Job](t)(engine.InstallJobs(opened, asked, theirs))
	var texts []string
	for _, job := range jobs {
		text, _ := job.Requirement.JSON()
		texts = append(texts, string(text))
	}
	expect(t, "jobs", texts,
		`{"name":"b.example/lib","method":"depends","operator":"EQ","version":"1.0.0"}`,
		`{"name":"a.example/tool","method":"depends","operator":"ANY"}`)
	if len(theirs.offered) != 1 {
		t.Errorf("offered %v", theirs.offered)
	}
	proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, jobs))
	mustGet[*engine.Applied](t)(engine.Apply(opened, o, proposal, refreshNow))
	if readIn(opened, "bin/lib") != "lib 1.0.0" {
		t.Error("the file is not the package's")
	}

	// what is installed of a name is what is removed or updated, and nobody
	// is asked though two publishers have the name
	installed := mustGet[orbital.PackageName](t)(engine.ResolveInstalled(opened, refOf(t, "lib"), nil))
	if installed.String() != "b.example/lib" {
		t.Errorf("%v", installed)
	}
	lib := []orbital.Reference{refOf(t, "lib")}
	if removal := mustGet[[]solve.Job](t)(engine.RemoveJobs(opened, lib, engine.RemoveDependents, nil)); len(removal) != 1 ||
		removal[0].Kind != solve.JobRemove || removal[0].Name != installed || !removal[0].Dependents {
		t.Errorf("%+v", removal)
	}
	if update := mustGet[[]solve.Job](t)(engine.UpdateJobs(opened, lib, nil)); len(update) != 1 ||
		update[0].Kind != solve.JobUpdate || update[0].Name != installed {
		t.Errorf("%+v", update)
	}
	// to update with no names is to update every installed package
	if all := mustGet[[]solve.Job](t)(engine.UpdateJobs(opened, nil, nil)); len(all) != 1 || all[0].Kind != solve.JobUpgrade {
		t.Errorf("%+v", all)
	}
	if _, err := engine.ResolveInstalled(opened, refOf(t, "app"), nil); codeOf(err) != "not-installed" {
		t.Errorf("%v", err)
	}
	// what is installed of a name is removed or updated whatever version it
	// is: a name has no version to say
	if _, err := orbital.ParseReference("lib@1.0.0"); err == nil {
		t.Errorf("%v", err)
	}
	// and to install the name is still to be asked which
	if _, err := engine.Resolve(opened, refOf(t, "lib"), nil); codeOf(err) != "ambiguous" {
		t.Errorf("%v", err)
	}
}

// zone is DNS answered from memory: the record sets there are, and the names
// that were asked.
type zone struct {
	sets  map[string]opki.TXTRRset
	asked []string
}

func (z *zone) LookupTXT(_ context.Context, name string) (opki.TXTAnswer, error) {
	z.asked = append(z.asked, name)
	if set, ok := z.sets[name]; ok {
		return opki.TXTAnswer{Values: set.Values, TTL: set.TTL}, nil
	}
	return opki.TXTAnswer{Absent: true, TTL: 300}, nil
}

func TestATreeIsRefreshedAndChangedFromDNSAndADirectory(t *testing.T) {
	o := newOutside(t)
	publisher := opki.MustParseDomain("a.example")
	key, trust := signer(t, "a.example")
	// the publisher's records, as opki publishes them
	records := mustGet[[]opki.TXTRRset](t)(opki.DesiredRecords(publisher, trust.Certs, 300, 255))
	dns := &zone{sets: map[string]opki.TXTRRset{}}
	for _, set := range records {
		dns.sets[set.Name] = set
	}
	// and its repository, in a directory
	dir := t.TempDir()
	root := filepath.Join(dir, "repos", "a.example", "main")
	name, _ := orbital.ParseName("main")
	repo := repository.New(ostore.NewFsStore(root), repository.RepositoryName{Publisher: publisher, Name: name})
	if err := repo.Init(); err != nil {
		t.Fatal(err)
	}
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	archive := o.build("a.example", "lib@1.0.0", "linux-arm64", key)
	if _, err := repo.Publish([]string{archive}, []repository.Channel{stable}, 0); err != nil {
		t.Fatal(err)
	}

	opened := refreshTree(t, tree.SecurityDefault)
	state := mustGet[*tree.State](t)(opened.State())
	// the second is of a publisher that has nothing in DNS
	for _, uri := range []string{"file://" + root, "file://" + filepath.Join(dir, "repos", "b.example", "main")} {
		address := mustGet[repository.Address](t)(repository.ParseAddress(uri))
		if err := state.AddRepository(tree.NewTrustEntry(address, stable)); err != nil {
			t.Fatal(err)
		}
	}
	state.Close()

	online := engine.NewOnline(dns)
	now := time.Now()
	refreshed := mustGet[*tree.RefreshReport](t)(opened.Refresh(online, now)).Repositories
	if len(refreshed) != 2 || refreshed[0].Err != nil || codeOf(refreshed[1].Err) != "trust-lookup" {
		t.Fatalf("%+v", refreshed)
	}
	var states []string
	for _, platform := range refreshed[0].Platforms {
		states = append(states, platform.Platform.String()+" "+[]string{"unchanged", "changed", "absent"}[platform.State])
	}
	expect(t, "refreshed", states, "linux-arm64 changed", "linux-all absent", "all-all absent")
	// the roots by the publisher's name, and then the key that signed
	snapshot := mustGet[*tree.Snapshot](t)(opened.Snapshot(publisher, now))
	if snapshot == nil || len(snapshot.Trust.Certs) != 3 || snapshot.Stale {
		t.Fatalf("%+v", snapshot)
	}

	// a second refresh looks nothing up: the snapshot has not run out. But
	// for the publisher that has nothing, which is tried again.
	asked := len(dns.asked)
	mustGet[*tree.RefreshReport](t)(opened.Refresh(online, now))
	for _, name := range dns.asked[asked:] {
		if !strings.Contains(name, "b.example") {
			t.Errorf("looked up %s again", name)
		}
	}

	proposal := mustGet[*engine.Proposal](t)(engine.Propose(opened, []solve.Job{installJob(t, "lib")}))
	mustGet[*engine.Applied](t)(engine.Apply(opened, online, proposal, now))
	if readIn(opened, "bin/lib") != "lib 1.0.0" {
		t.Error("the file is not the package's")
	}

	// the repository was reached two refreshes and a fetch over, with the
	// one client that was made for it
	if made := online.Clients(); made != 1 {
		t.Errorf("%d clients were made", made)
	}

	// a repository in a bucket is not reached without the store for one
	bucket := mustGet[repository.Address](t)(repository.ParseAddress("s3://bucket/repos/a.example/main"))
	if _, err := online.Source(tree.NewTrustEntry(bucket, stable)); codeOf(err) != "invalid-store" {
		t.Errorf("%v", err)
	}
}

func entryOf(t *testing.T, publisher string) tree.TrustEntry {
	t.Helper()
	address := mustGet[repository.Address](t)(repository.ParseAddress("https://r.example/" + publisher + "/main"))
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	return tree.NewTrustEntry(address, stable)
}

// publisherOnly is a publisher with packages, as world has it, and nothing
// more.
func publisherOnly(t *testing.T) *outside {
	o := newOutside(t)
	o.publisher("a.example")
	o.publish("a.example", "lib@1.0.0", "linux-arm64")
	o.publish("a.example", "tool@1.0.0", "all-all")
	o.publish("a.example", "app@1.0.0", "linux-arm64", "lib")
	return o
}

func linuxTree(t *testing.T) tree.Config {
	t.Helper()
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-arm64"))
	return mustGet[tree.Config](t)(tree.NewConfig(platform))
}

func listedIn(t *testing.T, opened *engine.Orbital) []string {
	t.Helper()
	names := []string{}
	for _, entry := range mustGet[[]tree.TrustEntry](t)(opened.Repositories()) {
		names = append(names, entry.Repository().String())
	}
	return names
}

func TestOrbitalIsOpenedOnATreeAndChangesIt(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Remote: publisherOnly(t), Clock: func() time.Time { return refreshNow }}
	}

	// there is no tree yet, and one is made with the repositories given
	if open().Ready() {
		t.Error("there is a tree where none was made")
	}
	if _, err := open().Open(t.Context()); codeOf(err) != "invalid-tree" {
		t.Errorf("%v", err)
	}
	making := open()
	making.ManagedRepositories = []tree.TrustEntry{entryOf(t, "a.example")}
	made := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	if !open().Ready() || made.Path() != root {
		t.Errorf("ready %v, at %s", open().Ready(), made.Path())
	}
	expect(t, "listed", listedIn(t, made), "a.example/main")

	// refreshed, and changed by what is asked for by name
	if refreshed := mustGet[*tree.RefreshReport](t)(made.Refresh()).Repositories; refreshed[0].Err != nil {
		t.Fatal(refreshed[0].Err)
	}
	app, lib, tool := refOf(t, "app"), refOf(t, "lib"), refOf(t, "tool")
	wanted := engine.Package(requestOf(t, "app"))
	proposal := mustGet[*engine.Proposal](t)(made.ProposeInstall(wanted))
	expect(t, "proposed", written(proposal.Operations()), "+lib@1.0.0", "+app@1.0.0!")
	installed := mustGet[*engine.Applied](t)(made.Install(wanted)).Transaction
	if installed == nil || readIn(made.Tree(), "bin/app") != "app 1.0.0" {
		t.Fatal("the package was not installed")
	}
	if again := mustGet[*engine.Applied](t)(made.Install(wanted)).Transaction; again != nil {
		t.Errorf("%v", again)
	}
	if all := mustGet[[]tree.TransactionStatus](t)(made.Transactions()); len(all) != 1 {
		t.Errorf("%v", all)
	}
	if one := mustGet[*tree.Transaction](t)(made.Transaction(*installed)); one.Status != tree.StatusDone {
		t.Errorf("%+v", one)
	}
	if open := mustGet[*tree.TransactionID](t)(made.Unfinished()); open != nil {
		t.Errorf("%v", open)
	}

	// what reads
	if all := mustGet[[]solve.Installed](t)(made.Installed()); len(all) != 2 {
		t.Errorf("%d installed", len(all))
	}
	if all := mustGet[[]engine.PackageStatus](t)(made.Available()); len(all) != 3 {
		t.Errorf("%d names", len(all))
	}
	if status := mustGet[*engine.PackageStatus](t)(made.Status(lib)); status.Installed == nil {
		t.Error("lib is installed, and is not said to be")
	}
	if header := mustGet[*orbital.Header](t)(made.Info(tool)); header.Name.String() != "tool" {
		t.Errorf("%v", header.Name)
	}
	if manifest := mustGet[*orbital.Manifest](t)(made.Contents(app)); len(manifest.Contents()) != 1 {
		t.Errorf("%d actions", len(manifest.Contents()))
	}

	// freezing, and the cache
	for _, want := range []bool{true, false} {
		if changed := mustGet[[]bool](t)(made.Freeze(lib)); !slices.Equal(changed, []bool{want}) {
			t.Errorf("%v", changed)
		}
	}
	if id := mustGet[*engine.Applied](t)(made.Update()).Transaction; id != nil {
		t.Errorf("%v", id)
	}
	if changed := mustGet[[]bool](t)(made.Thaw(lib)); !slices.Equal(changed, []bool{true}) {
		t.Errorf("%v", changed)
	}
	if cleaned := mustGet[tree.Cleaned](t)(made.CacheClean()); len(cleaned.Removed) != 0 {
		t.Errorf("%v", cleaned.Removed)
	}

	// removed with what needs it, and that reversed
	removed := mustGet[*engine.Applied](t)(made.Remove(engine.RemoveDependents, lib)).Transaction
	if all := mustGet[[]solve.Installed](t)(made.Installed()); len(all) != 0 {
		t.Errorf("%d installed", len(all))
	}
	back := mustGet[*engine.Proposal](t)(made.ProposeReversal(*removed))
	mustGet[*engine.Applied](t)(made.Apply(back))
	if all := mustGet[[]solve.Installed](t)(made.Installed()); len(all) != 2 {
		t.Errorf("%d installed", len(all))
	}
	made.Close()

	// opened to read, it is read and not changed
	reader := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	defer reader.Close()
	if all := mustGet[[]solve.Installed](t)(reader.Installed()); len(all) != 2 {
		t.Errorf("%d installed", len(all))
	}
	if _, err := reader.Install(engine.Package(requestOf(t, "tool"))); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	if _, err := reader.Freeze(lib); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	if err := reader.AddRepository(entryOf(t, "b.example")); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
}

func TestTheTrustListIsMadeToBeWhatAProgramSays(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Remote: publisherOnly(t), Clock: func() time.Time { return refreshNow }}
	}
	making := open()
	making.ManagedRepositories = []tree.TrustEntry{entryOf(t, "a.example")}
	made := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	// the user adds one
	if err := made.AddRepository(entryOf(t, "b.example")); err != nil {
		t.Fatal(err)
	}
	expect(t, "listed", listedIn(t, made), "a.example/main", "b.example/main")
	made.Close()

	listed := func(how engine.Open) []string {
		t.Helper()
		opened := mustGet[*engine.Orbital](t)(how.Open(t.Context()))
		defer opened.Close()
		return listedIn(t, opened)
	}
	// a program that says none leaves the list as it is, as ops does
	asOps := open()
	asOps.Writable = true
	expect(t, "none said", listed(asOps), "a.example/main", "b.example/main")

	// one that says its own, and opens to read, leaves it too
	changed := entryOf(t, "a.example")
	changed.Priority = 7
	mine := open()
	mine.ManagedRepositories, mine.Managed = []tree.TrustEntry{entryOf(t, "c.example"), changed}, true
	expect(t, "to read", listed(mine), "a.example/main", "b.example/main")

	// and opened to be changed, the list is made to be what it says: one is
	// added, one is changed, and one is removed
	mine.Writable = true
	opened := mustGet[*engine.Orbital](t)(mine.Open(t.Context()))
	defer opened.Close()
	expect(t, "to change", listedIn(t, opened), "c.example/main", "a.example/main")
	if entries := mustGet[[]tree.TrustEntry](t)(opened.Repositories()); entries[1].Priority != 7 {
		t.Errorf("priority %d", entries[1].Priority)
	}
}

func TestTheProgramIsRunAgainUnderSudoAsItWasRun(t *testing.T) {
	// a sudo that is named is the one, if it is there
	named := filepath.Join(t.TempDir(), "sudo")
	if found := engine.FindSudo(named); found != "" {
		t.Errorf("found %s", found)
	}
	if err := os.WriteFile(named, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if found := engine.FindSudo(named); found != named {
		t.Errorf("found %s", found)
	}
	command := engine.SudoCommand(named, "/opt/pel/bin/ops", []string{"install", "a b"})
	expect(t, "command", command, named, engine.NoBanner+"=true", "/opt/pel/bin/ops", "install", "a b")
}

// k is a key of a store.
func k(text string) ostore.ObjectKey {
	key, err := ostore.NewObjectKey(text)
	if err != nil {
		panic(err)
	}
	return key
}

// under is how keys begin, to list them by.
func under(text string) ostore.Prefix {
	prefix, err := ostore.ParsePrefix(text)
	if err != nil {
		panic(err)
	}
	return prefix
}
