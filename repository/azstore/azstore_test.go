package azstore_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/opki-go/ca"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/repository/azstore"
)

// The tests that reach Blob Storage are run with a container to use, and credentials that
// may read, write, delete and list in it:
//
//	ORBITAL_AZURE_TEST=az://account/container go test ./repository/azstore/
//
// Each uses a path of its own in the container, and deletes what it wrote.

func code(err error) string {
	if err == nil {
		return "ok"
	}
	return orbital.CodeOf(err)
}

func TestAURLNamesAnAccountAContainerAndNothingMore(t *testing.T) {
	for _, url := range []string{
		"https://account/container/repo", "account/container/repo", "az://", "az:///container/repo",
		// an account with no container
		"az://account", "az://account/",
		// what could not be the name of an account, and would be a host
		"az://evil.example/container/repo", "az://Account/container/repo",
		"az://KEY:SECRET@account/container/repo", "az://account/container/repo?sv=1",
		"az://account/container/repo#stable", "az://account/container/a b",
		"az://account/Re_pos/repo", "az://account/-repos/repo",
		// other schemes for the same store are not taken
		"azure://account/container/repo", "abfss://container@account.dfs.core.windows.net/repo", "s3://bucket/repo",
	} {
		_, err := azstore.New(context.Background(), url, azstore.Credentials{})
		if code(err) != "invalid-repository" || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v", url, err)
		}
	}
	// what is said of a URL of another kind is said of that URL, without its
	// user
	_, other := azstore.New(context.Background(), "https://KEY:SECRET@host/a/b", azstore.Credentials{})
	if other == nil || !strings.Contains(other.Error(), "https://host/a/b") || strings.Contains(other.Error(), "SECRET") {
		t.Errorf("%v", other)
	}
	// a secret is not written out, whoever asks
	secret := azstore.ClientSecret("not a tenant", "client", "hunter2")
	shown := fmt.Sprintf("%v %+v %#v", secret, secret, secret)
	if strings.Contains(shown, "hunter2") {
		t.Error(shown)
	}
	// and one that cannot be used is refused, and not said back
	_, refused := azstore.New(context.Background(), "az://account/container/repo", secret)
	if code(refused) != "access-denied" || strings.Contains(refused.Error(), "hunter2") {
		t.Errorf("%v", refused)
	}
}

// store returns a store at a path of this test's own in the container that was
// given, or skips the test if none was.
func store(t *testing.T, test string) *azstore.Store {
	container := os.Getenv("ORBITAL_AZURE_TEST")
	if container == "" {
		t.Skip("ORBITAL_AZURE_TEST names no container")
	}
	url := fmt.Sprintf("%s/tests/go-%s-%d/a.example/main", strings.TrimRight(container, "/"), test, time.Now().UnixNano())
	made, err := azstore.New(context.Background(), url, azstore.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func empty(t *testing.T, store *azstore.Store) {
	objects, err := store.List(under(""))
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range objects {
		if err := store.Delete(object.Key); err != nil {
			t.Fatal(err)
		}
	}
	if left, _ := store.List(under("")); len(left) != 0 {
		t.Errorf("left in the container: %v", left)
	}
}

func TestAStoreInAContainer(t *testing.T) {
	store := store(t, "store")
	if os.Getenv("ORBITAL_AZURE_ANONYMOUS") != "" {
		t.Skip("there are no credentials to write with")
	}
	defer empty(t, store)
	dir := t.TempDir()
	file := func(contents []byte) string {
		path := filepath.Join(dir, "file")
		os.WriteFile(path, contents, 0o644)
		return path
	}
	get := func(key string, known *repository.Tag) (repository.Got, repository.Tag, []byte) {
		var out bytes.Buffer
		got, tag, err := store.ReadVersioned(k(key), known, &out)
		if err != nil {
			t.Fatal(err)
		}
		return got, tag, out.Bytes()
	}
	put := func(key, contents string, when repository.When) (repository.Tag, bool) {
		wrote, err := store.WriteIf(k(key), file([]byte(contents)), when)
		if err != nil {
			t.Fatal(err)
		}
		if wrote != repository.Written {
			return "", false
		}
		// which version it then is is read, and not said by the write
		_, tag, _ := get(key, nil)
		return tag, true
	}

	if got, _, _ := get("a/one", nil); got != repository.Missing {
		t.Error("an object that is not there")
	}
	if size, _ := store.Size(k("a/one")); size.State != repository.SizeMissing {
		t.Error("the size of an object that is not there")
	}
	if err := store.Delete(k("a/one")); err != nil {
		t.Error(err)
	}
	if err := store.Write(k("a/one"), file([]byte("first"))); err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	if found, _ := store.Read(k("a/one"), &plain); !found || plain.String() != "first" {
		t.Errorf("read: %q", plain.String())
	}
	if size, _ := store.Size(k("a/one")); size != (repository.Size{State: repository.SizeKnown, Bytes: 5}) {
		t.Errorf("size: %d", size)
	}
	got, first, contents := get("a/one", nil)
	if got != repository.Found || string(contents) != "first" {
		t.Errorf("get: %v %q", got, contents)
	}
	if got, _, contents := get("a/one", &first); got != repository.Unchanged || len(contents) != 0 {
		t.Errorf("get what is known: %v", got)
	}

	// written only if it is absent, or as it was read
	// a tag the object never had
	stale := repository.Tag("1")
	if _, written := put("a/one", "second", repository.Absent); written {
		t.Error("written over")
	}
	if _, written := put("a/one", "second", repository.Is(stale)); written {
		t.Error("written on a stale version")
	}
	second, written := put("a/one", "second", repository.Is(first))
	if !written || second == first {
		t.Errorf("not written: %v", second)
	}
	if got, _, contents := get("a/one", &first); got != repository.Found || string(contents) != "second" {
		t.Errorf("get what has changed: %v %q", got, contents)
	}
	if _, written := put("a/one", "third", repository.Is(first)); written {
		t.Error("written on the version before")
	}
	if _, written := put("b/two", "third", repository.Absent); !written {
		t.Error("not written where there was none")
	}
	if _, written := put("b/two", "third", repository.Absent); written {
		t.Error("written twice")
	}
	if _, written := put("b/gone", "third", repository.Is(stale)); written {
		t.Error("written where the object is gone")
	}

	// an object that is too large to be sent in one request
	big := bytes.Repeat([]byte{9}, 70<<20+17)
	if err := store.Write(k("a/big"), file(big)); err != nil {
		t.Fatal(err)
	}
	var back bytes.Buffer
	if found, err := store.Read(k("a/big"), &back); !found || err != nil || !bytes.Equal(back.Bytes(), big) {
		t.Errorf("a large object: %v %v", found, err)
	}
	var listed []string
	objects, _ := store.List(under(""))
	for _, object := range objects {
		listed = append(listed, fmt.Sprintf("%s %d", object.Key, object.Size))
	}
	want := fmt.Sprintf("a/big %d,a/one 6,b/two 5", len(big))
	if strings.Join(listed, ",") != want {
		t.Errorf("listed: %q", listed)
	}
	if time.Since(objects[0].Modified) > time.Hour {
		t.Errorf("when it was written: %v", objects[0].Modified)
	}
}

func TestARepositoryInAContainer(t *testing.T) {
	store := store(t, "repository")
	if os.Getenv("ORBITAL_AZURE_ANONYMOUS") != "" {
		t.Skip("there are no credentials to write with")
	}
	defer empty(t, store)
	dir := t.TempDir()
	now := time.Now().UTC()

	// a publisher, its trust, and a package it signed
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	newKey := func() *opki.PrivateKey {
		key, err := opki.GenerateKey(opki.Ed25519)
		fatal(err)
		return key
	}
	rootKey, issuerKey, signerKey := newKey(), newKey(), newKey()
	at := func(name string) ca.Params { return ca.Params{Name: name, NotBefore: now.Add(-72 * time.Hour)} }
	domain := opki.MustParseDomain("a.example")
	root, err := ca.Root(domain, rootKey, at("root"))
	fatal(err)
	issuer, err := ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer"))
	fatal(err)
	leaf, err := ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release"))
	fatal(err)
	trust := &opki.DomainTrust{
		Domain: domain, Authority: domain, Roots: []opki.KeyID{root.KeyID()},
		Certs: []*opki.Certificate{root, issuer, leaf}, FetchedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
	}
	id, err := orbital.ParseID("a.example/app@1.0.0_20261221T093000Z")
	fatal(err)
	linux, _ := orbital.ParsePlatform("linux-arm64")
	header := &orbital.Header{Name: id.Name.Name, Version: id.Version, Publisher: domain, OS: linux.OS, Arch: linux.Arch}
	_, built, err := archive.NewBuilder(header).WriteInto(dir)
	fatal(err)
	file, err := os.Open(built)
	fatal(err)
	info, _ := file.Stat()
	opened, err := archive.Open(file, info.Size())
	fatal(err)
	var signed bytes.Buffer
	_, err = opened.Sign(signerKey, now.Add(-12*time.Hour), &signed)
	fatal(err)
	file.Close()
	fatal(os.WriteFile(built, signed.Bytes(), 0o644))

	name, _ := orbital.ParseName("main")
	repo := repository.New(store, repository.RepositoryName{Publisher: domain, Name: name})
	stable := []repository.Channel{"stable"}
	if found, _ := repo.Exists(); found {
		t.Fatal("a repository where none was made")
	}
	if _, err := repo.Publish([]string{built}, stable, 0); code(err) != "no-such-repository" {
		t.Errorf("publishing where there is none: %v", err)
	}
	fatal(repo.Init())
	published, err := repo.Publish([]string{built}, stable, 0)
	fatal(err)
	if len(published[0].Added) != 1 {
		t.Errorf("published: %+v", published)
	}
	again, err := repo.Publish([]string{built}, stable, 0)
	fatal(err)
	if len(again[0].Had) != 1 {
		t.Errorf("published again: %+v", again)
	}
	check, err := repo.Check(linux)
	fatal(err)
	if len(check.Missing)+len(check.Unlisted) != 0 {
		t.Errorf("check: %+v", check)
	}

	kept := filepath.Join(dir, "cache", "linux-arm64.db")
	policy := opki.PolicyAt(now)
	refreshed, err := repo.Refresh(linux, kept, trust, policy)
	fatal(err)
	if refreshed.State != repository.RefreshChanged || len(refreshed.Unverified) != 0 {
		t.Errorf("refreshed: %+v", refreshed)
	}
	if unchanged, _ := repo.Refresh(linux, kept, trust, policy); unchanged == nil || unchanged.State != repository.RefreshUnchanged {
		t.Errorf("refreshed again: %+v", unchanged)
	}
	all, _ := orbital.ParsePlatform("all-all")
	if absent, _ := repo.Refresh(all, kept+".all", trust, policy); absent == nil || absent.State != repository.RefreshAbsent {
		t.Errorf("a platform with nothing: %+v", absent)
	}
	metadata, err := repository.OpenMetadataReadOnly(kept)
	fatal(err)
	entries, err := metadata.Entries(stable)
	metadata.Close()
	fatal(err)
	fetched, err := repo.Fetch(entries[0], filepath.Join(dir, "packages"))
	fatal(err)
	if got, _ := os.ReadFile(fetched); !bytes.Equal(got, signed.Bytes()) {
		t.Error("what was fetched is not what was published")
	}
	yanked, err := repo.Yank(id, nil)
	fatal(err)
	if len(yanked) != 1 || len(yanked[0].Removed) != 1 {
		t.Errorf("yanked: %+v", yanked)
	}
	if left, _ := store.List(under("linux-arm64/")); len(left) != 1 {
		t.Errorf("after the yank: %v", left)
	}
	// a repository that is there is not made again, and nothing of it is
	// deleted to make one: emptying it is asked for by its name
	if err := repo.Init(); code(err) != "repository-exists" {
		t.Errorf("initialising one that is there: %v", err)
	}
	if left, _ := store.List(under("")); len(left) <= 1 {
		t.Errorf("after initialising: %v", left)
	}
	fatal(repo.Reset())
	if left, _ := store.List(under("")); len(left) != 1 {
		t.Errorf("after emptying: %v", left)
	}
}

// signedPackage builds a package of a name for linux-arm64 and signs it
// with a key of its own.
func signedPackage(t *testing.T, dir, name string) string {
	t.Helper()
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	newKey := func() *opki.PrivateKey {
		key, err := opki.GenerateKey(opki.Ed25519)
		fatal(err)
		return key
	}
	rootKey, issuerKey, signerKey := newKey(), newKey(), newKey()
	at := func(name string) ca.Params { return ca.Params{Name: name, NotBefore: now.Add(-72 * time.Hour)} }
	domain := opki.MustParseDomain("a.example")
	root, err := ca.Root(domain, rootKey, at("root"))
	fatal(err)
	issuer, err := ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer"))
	fatal(err)
	_, err = ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release"))
	fatal(err)
	id, err := orbital.ParseID("a.example/" + name + "@1.0.0_20261221T093000Z")
	fatal(err)
	linux, _ := orbital.ParsePlatform("linux-arm64")
	header := &orbital.Header{Name: id.Name.Name, Version: id.Version, Publisher: domain, OS: linux.OS, Arch: linux.Arch}
	_, built, err := archive.NewBuilder(header).WriteInto(dir)
	fatal(err)
	file, err := os.Open(built)
	fatal(err)
	info, _ := file.Stat()
	opened, err := archive.Open(file, info.Size())
	fatal(err)
	var signed bytes.Buffer
	_, err = opened.Sign(signerKey, now.Add(-12*time.Hour), &signed)
	fatal(err)
	file.Close()
	fatal(os.WriteFile(built, signed.Bytes(), 0o644))
	return built
}

// Publishers that change one platform of a repository at the same moment, as
// the jobs of a release do: each with a store of its own, as each job has.
// The container refuses the write of one that read the metadata before another
// wrote it, and that one does its work over.
func TestPublishersInAContainerAtOnceLoseNothing(t *testing.T) {
	container := os.Getenv("ORBITAL_AZURE_TEST")
	if container == "" {
		t.Skip("ORBITAL_AZURE_TEST names no container")
	}
	if os.Getenv("ORBITAL_AZURE_ANONYMOUS") != "" {
		t.Skip("there are no credentials to write with")
	}
	url := fmt.Sprintf("%s/tests/go-publishers-%d/a.example/main", strings.TrimRight(container, "/"), time.Now().UnixNano())
	open := func() *azstore.Store {
		made, err := azstore.New(context.Background(), url, azstore.Credentials{})
		if err != nil {
			t.Fatal(err)
		}
		return made
	}
	name, _ := orbital.ParseName("main")
	of := repository.RepositoryName{Publisher: opki.MustParseDomain("a.example"), Name: name}
	first := open()
	defer empty(t, first)
	if err := repository.New(first, of).Init(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stable := []repository.Channel{"stable"}
	var wait sync.WaitGroup
	for n := range 4 {
		built := signedPackage(t, dir, fmt.Sprintf("p%d", n))
		store := open()
		wait.Go(func() {
			// each may lose a few times, and four cannot all lose five
			for {
				_, err := repository.New(store, of).Publish([]string{built}, stable, 0)
				if err == nil {
					return
				}
				if code(err) != "busy" {
					t.Error(err)
					return
				}
			}
		})
	}
	wait.Wait()

	// every one of them is listed, and has its archive: nothing of any was
	// written over by another
	linux, _ := orbital.ParsePlatform("linux-arm64")
	checked, err := repository.New(first, of).Check(linux)
	if err != nil || len(checked.Unlisted) != 0 || len(checked.Missing) != 0 {
		t.Errorf("checked: %+v %v", checked, err)
	}
	listed, err := first.List(under("linux-arm64/"))
	if err != nil {
		t.Fatal(err)
	}
	archives := 0
	for _, object := range listed {
		if strings.HasSuffix(object.Key.String(), ".opkg") {
			archives++
		}
	}
	if archives != 4 {
		t.Errorf("%d archives: %v", archives, listed)
	}
}

// Run on a machine with no credentials at all, which a test cannot make of
// one that has them: with nothing that says who is asking, and not at Azure.
//
//	cache=$(go env GOCACHE); mods=$(go env GOMODCACHE); path=$(go env GOPATH)
//	HOME=/nonexistent GOCACHE=$cache GOMODCACHE=$mods GOPATH=$path ORBITAL_AZURE_ANONYMOUS=1 \
//	ORBITAL_AZURE_TEST=az://account/container go test ./repository/azstore/ -run Anybody
func TestWithoutCredentialsAContainerIsReadAsAnybodyMayAndNotWritten(t *testing.T) {
	if os.Getenv("ORBITAL_AZURE_ANONYMOUS") == "" {
		t.Skip("ORBITAL_AZURE_ANONYMOUS is not set")
	}
	store := store(t, "anybody")
	path := filepath.Join(t.TempDir(), "file")
	os.WriteFile(path, []byte("contents"), 0o644)
	// what the container does not let anybody read is, to anybody, not there
	if size, err := store.Size(k(".ops")); size.State != repository.SizeMissing || err != nil {
		t.Errorf("size: %+v %v", size, err)
	}
	if found, err := store.Read(k("a/one"), &bytes.Buffer{}); found || err != nil {
		t.Errorf("read: %v %v", found, err)
	}
	// and nothing is written
	if err := store.Write(k("a/one"), path); code(err) != "access-denied" {
		t.Errorf("write: %v", err)
	}
	if _, err := store.WriteIf(k("a/one"), path, repository.Absent); code(err) != "access-denied" {
		t.Errorf("put: %v", err)
	}
	if err := store.Delete(k("a/one")); code(err) != "access-denied" {
		t.Errorf("delete: %v", err)
	}
}

// k is a key of a store.
func k(text string) repository.ObjectKey {
	key, err := repository.ParseObjectKey(text)
	if err != nil {
		panic(err)
	}
	return key
}

// under is how keys begin, to list them by.
func under(text string) repository.Prefix {
	prefix, err := repository.ParsePrefix(text)
	if err != nil {
		panic(err)
	}
	return prefix
}
