package repository_test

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
	ostore "github.com/platform-engineering-labs/ostore-go"
	"github.com/platform-engineering-labs/ostore-go/azstore"
	"github.com/platform-engineering-labs/ostore-go/gcsstore"
	"github.com/platform-engineering-labs/ostore-go/s3store"
)

// Tests against real buckets and containers. Each skips unless its
// environment variable is set, uses a path of its own under it, and deletes
// what it wrote:
//
//	ORBITAL_S3_TEST=s3://orbital-repo-test go test ./repository/ -run S3
//	ORBITAL_GCS_TEST=gs://ops-test.platform.engineering go test ./repository/ -run GCS
//	ORBITAL_AZURE_TEST=az://account/container go test ./repository/ -run Azure

func liveURL(t *testing.T, variable, test string) string {
	t.Helper()
	root := os.Getenv(variable)
	if root == "" {
		t.Skipf("%s names no bucket or container", variable)
	}
	return fmt.Sprintf("%s/tests/go-%s-%d/a.example/main", strings.TrimRight(root, "/"), test, time.Now().UnixNano())
}

func emptyStore(t *testing.T, store ostore.Store) {
	t.Helper()
	ctx := context.Background()
	objects, err := store.List(ctx, ostore.AllKeys())
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range objects {
		if err := store.Delete(ctx, object.Key); err != nil {
			t.Fatal(err)
		}
	}
	if left, _ := store.List(ctx, ostore.AllKeys()); len(left) != 0 {
		t.Errorf("left in the store: %v", left)
	}
}

func livePackage(t *testing.T, dir, name string) (string, *opki.DomainTrust, opki.VerifyPolicy) {
	t.Helper()
	current := time.Now().UTC()
	domain := opki.MustParseDomain("a.example")
	key := func() *opki.PrivateKey { return must[*opki.PrivateKey](t)(opki.GenerateKey(opki.Ed25519)) }
	rootKey, issuerKey, signerKey := key(), key(), key()
	at := func(label string) ca.Params { return ca.Params{Name: label, NotBefore: current.Add(-72 * time.Hour)} }
	root := must[*opki.Certificate](t)(ca.Root(domain, rootKey, at("root")))
	issuer := must[*opki.Certificate](t)(ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer")))
	leaf := must[*opki.Certificate](t)(ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release")))
	trust := &opki.DomainTrust{
		Domain: domain, Authority: domain,
		Roots: []opki.KeyID{root.KeyID()}, Certs: []*opki.Certificate{root, issuer, leaf},
		FetchedAt: current.Add(-time.Hour), ExpiresAt: current.Add(time.Hour),
	}
	id := must[orbital.ID](t)(orbital.ParseID(fmt.Sprintf("a.example/%s@1.0.0_%s", name, built)))
	platform := platformOf("linux-arm64")
	header := &orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher,
		OS: platform.OS, Arch: platform.Arch,
	}
	_, path, err := archive.NewBuilder(header).WriteInto(dir)
	if err != nil {
		t.Fatal(err)
	}
	file := must[*os.File](t)(os.Open(path))
	defer file.Close()
	info := must[os.FileInfo](t)(file.Stat())
	opened := must[*archive.Archive](t)(archive.Open(file, info.Size()))
	var signed bytes.Buffer
	if _, err := opened.Sign(signerKey, current.Add(-12*time.Hour), &signed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, signed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, trust, opki.PolicyAt(current)
}

func testRepositoryInCloud(t *testing.T, store ostore.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	builtArchive, trust, verifyPolicy := livePackage(t, dir, "app")
	repo := repositoryIn(store)
	linux := platformOf("linux-arm64")

	if found, err := repo.Exists(); found || err != nil {
		t.Fatalf("exists: %v %v", found, err)
	}
	if _, err := repo.Publish([]string{builtArchive}, stable, 0); code(err) != "no-such-repository" {
		t.Fatalf("publish before init: %v", err)
	}
	if err := repo.Init(); err != nil {
		t.Fatal(err)
	}
	if found, err := repo.Exists(); !found || err != nil {
		t.Fatalf("exists after init: %v %v", found, err)
	}

	published := must[[]repository.Published](t)(repo.Publish([]string{builtArchive}, stable, 0))
	if len(published[0].Added) != 1 {
		t.Fatalf("added: %+v", published)
	}
	again := must[[]repository.Published](t)(repo.Publish([]string{builtArchive}, stable, 0))
	if len(again[0].Had) != 1 {
		t.Fatalf("had: %+v", again)
	}
	check := must[*repository.Check](t)(repo.Check(linux))
	if len(check.Unlisted) != 0 || len(check.Missing) != 0 {
		t.Fatalf("check: %+v", check)
	}

	kept := filepath.Join(dir, "cache", "linux-arm64.db")
	refreshed := must[*repository.PlatformRefresh](t)(repo.Refresh(linux, kept, trust, verifyPolicy))
	if refreshed.State != repository.RefreshChanged || len(refreshed.Unverified) != 0 {
		t.Fatalf("refreshed: %+v", refreshed)
	}
	if same := must[*repository.PlatformRefresh](t)(repo.Refresh(linux, kept, trust, verifyPolicy)); same.State != repository.RefreshUnchanged {
		t.Fatalf("refreshed again: %+v", same)
	}
	absent := must[*repository.PlatformRefresh](t)(repo.Refresh(platformOf("all-all"), filepath.Join(dir, "cache", "all.db"), trust, verifyPolicy))
	if absent.State != repository.RefreshAbsent {
		t.Fatalf("absent: %+v", absent)
	}

	metadata := must[*repository.Metadata](t)(repository.OpenMetadataReadOnly(kept))
	defer metadata.Close()
	entries := must[[]repository.Entry](t)(metadata.Entries(stable))
	fetched := must[string](t)(repo.Fetch(entries[0], filepath.Join(dir, "packages")))
	if !bytes.Equal(must[[]byte](t)(os.ReadFile(fetched)), must[[]byte](t)(os.ReadFile(builtArchive))) {
		t.Fatal("fetched archive differs from published archive")
	}

	id := must[orbital.ID](t)(entries[0].Header.ID())
	yanked := must[[]repository.Changed](t)(repo.Yank(id, nil))
	if len(yanked[0].Removed) != 1 || yanked[0].Removed[0] != id {
		t.Fatalf("yanked: %+v", yanked)
	}
	if changed := must[*repository.PlatformRefresh](t)(repo.Refresh(linux, kept, trust, verifyPolicy)); changed.State != repository.RefreshChanged {
		t.Fatalf("after yank: %+v", changed)
	}
	if objects, _ := store.List(ctx, repository.PlatformPrefix(linux)); len(objects) != 1 {
		t.Fatalf("after yank: %v", objects)
	}

	if err := repo.Init(); code(err) != "repository-exists" {
		t.Fatalf("init again: %v", err)
	}
	if err := repo.Reset(); err != nil {
		t.Fatal(err)
	}
	if objects, _ := store.List(ctx, ostore.AllKeys()); len(objects) != 1 {
		t.Fatalf("after reset: %v", objects)
	}
	emptyStore(t, store)
}

func testPublishersAtOnceInCloud(t *testing.T, open func() ostore.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	if err := repositoryIn(open()).Init(); err != nil {
		t.Fatal(err)
	}
	archives := make([]string, 4)
	for n := range 4 {
		archives[n], _, _ = livePackage(t, dir, fmt.Sprintf("p%d", n))
	}

	var wait sync.WaitGroup
	for _, builtArchive := range archives {
		wait.Go(func() {
			repo := repositoryIn(open())
			for {
				_, err := repo.Publish([]string{builtArchive}, stable, 0)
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

	store := open()
	linux := platformOf("linux-arm64")
	check := must[*repository.Check](t)(repositoryIn(store).Check(linux))
	if len(check.Unlisted) != 0 || len(check.Missing) != 0 {
		t.Fatalf("check: %+v", check)
	}
	var kept []string
	for _, object := range must[[]ostore.Object](t)(store.List(ctx, repository.PlatformPrefix(linux))) {
		if repository.IsArchive(object.Key) {
			kept = append(kept, object.Key.String())
		}
	}
	if len(kept) != 4 {
		t.Fatalf("kept: %v", kept)
	}
	for n := range 4 {
		want := fmt.Sprintf("p%d@", n)
		found := false
		for _, key := range kept {
			if strings.Contains(key, want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing %s in %v", want, kept)
		}
	}
	emptyStore(t, store)
}

func TestARepositoryInAnS3Bucket(t *testing.T) {
	url := liveURL(t, "ORBITAL_S3_TEST", "repository")
	store := must[*s3store.Store](t)(s3store.New(context.Background(), url, s3store.Credentials{}))
	testRepositoryInCloud(t, store)
}

func TestPublishersInAnS3BucketAtOnceLoseNothing(t *testing.T) {
	url := liveURL(t, "ORBITAL_S3_TEST", "publishers")
	testPublishersAtOnceInCloud(t, func() ostore.Store {
		return must[*s3store.Store](t)(s3store.New(context.Background(), url, s3store.Credentials{}))
	})
}

func TestARepositoryInAGCSBucket(t *testing.T) {
	url := liveURL(t, "ORBITAL_GCS_TEST", "repository")
	store := must[*gcsstore.Store](t)(gcsstore.New(context.Background(), url, gcsstore.Credentials{}))
	testRepositoryInCloud(t, store)
}

func TestPublishersInAGCSBucketAtOnceLoseNothing(t *testing.T) {
	url := liveURL(t, "ORBITAL_GCS_TEST", "publishers")
	testPublishersAtOnceInCloud(t, func() ostore.Store {
		return must[*gcsstore.Store](t)(gcsstore.New(context.Background(), url, gcsstore.Credentials{}))
	})
}

func TestARepositoryInAnAzureContainer(t *testing.T) {
	url := liveURL(t, "ORBITAL_AZURE_TEST", "repository")
	store := must[*azstore.Store](t)(azstore.New(context.Background(), url, azstore.Credentials{}))
	testRepositoryInCloud(t, store)
}

func TestPublishersInAnAzureContainerAtOnceLoseNothing(t *testing.T) {
	url := liveURL(t, "ORBITAL_AZURE_TEST", "publishers")
	testPublishersAtOnceInCloud(t, func() ostore.Store {
		return must[*azstore.Store](t)(azstore.New(context.Background(), url, azstore.Credentials{}))
	})
}
