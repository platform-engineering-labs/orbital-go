package repository_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	opki "github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// A repository in a directory that the Rust implementation reads, and one it
// wrote that is read here. Run by hand, and by the Interop workflow, with a
// directory the two share, after the Rust side has written its own:
//
//	ORBITAL_INTEROP=/tmp/x go test ./repository/ -run Interop

func TestInterop(t *testing.T) {
	shared := os.Getenv("ORBITAL_INTEROP")
	if shared == "" {
		t.Skip("ORBITAL_INTEROP names no directory")
	}
	// read reads the repository a side wrote: what stable of linux-arm64
	// has, having fetched and checked every package.
	read := func(side string) []string {
		dir := filepath.Join(shared, side)
		trust := must[*opki.DomainTrust](t)(opki.ParseDomainTrust(must[[]byte](t)(os.ReadFile(filepath.Join(dir, "trust.json")))))
		repo := repositoryIn(ostore.NewFsStore(filepath.Join(dir, "repo", "a.example", "main")))
		kept := filepath.Join(t.TempDir(), "linux-arm64.db")
		refreshed := must[*repository.PlatformRefresh](t)(repo.Refresh(platformOf("linux-arm64"), kept, trust, policy()))
		if len(refreshed.Unverified) != 0 {
			t.Errorf("%s: unverified: %+v", side, refreshed.Unverified)
		}
		metadata := must[*repository.Metadata](t)(repository.OpenMetadataReadOnly(kept))
		defer metadata.Close()
		var listed []string
		for _, entry := range must[[]repository.Entry](t)(metadata.Entries(stable)) {
			fetched := must[string](t)(repo.Fetch(entry, t.TempDir()))
			file := must[*os.File](t)(os.Open(fetched))
			info := must[os.FileInfo](t)(file.Stat())
			opened := must[*archive.Archive](t)(archive.Open(file, info.Size()))
			if _, err := opened.Manifest().Verify(trust, policy()); err != nil {
				t.Errorf("%s: %v", side, err)
			}
			if err := opened.CheckContents(); err != nil {
				t.Errorf("%s: %v", side, err)
			}
			file.Close()
			id, _ := entry.Header.ID()
			listed = append(listed, id.String()+" "+strings.Join(strings_(entry.Channels), ","))
		}
		yanked := must[[]string](t)(func() ([]string, error) {
			ids, err := metadata.Yanked()
			return strings_(ids), err
		}())
		equal(t, side+" yanked", yanked, []string{idText("app", "1.0.0")})
		return listed
	}

	// what Rust wrote
	equal(t, "rust", read("rust"), []string{idText("app", "2.0.0") + " dev,stable"})

	// the same, written here
	dir := filepath.Join(shared, "go")
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	key, trust := signer(t)
	if err := os.WriteFile(filepath.Join(dir, "trust.json"), trust.JSON(), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := repositoryIn(ostore.NewFsStore(filepath.Join(dir, "repo", "a.example", "main")))
	if err := repo.Init(); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	archives := []string{
		build(t, work, "app@1.0.0", "linux-arm64", key, ""),
		build(t, work, "app@2.0.0", "linux-arm64", key, ""),
		build(t, work, "lib@1.0.0", "all-all", key, ""),
	}
	must[[]repository.Published](t)(repo.Publish(archives, stable, 0))
	must[[]repository.Changed](t)(repo.AddToChannel(idOf("app@2.0.0"), "dev", nil))
	must[[]repository.Changed](t)(repo.Yank(idOf("app@1.0.0"), nil))
	equal(t, "go", read("go"), []string{idText("app", "2.0.0") + " dev,stable"})

	// and a package of this side's, published to the repository Rust wrote,
	// by a key Rust's trust does not have
	theirs := repositoryIn(ostore.NewFsStore(filepath.Join(shared, "rust", "repo", "a.example", "main")))
	must[[]repository.Published](t)(theirs.Publish([]string{build(t, work, "tool@1.0.0", "linux-arm64", key, "")}, stable, 0))
}
