package repository_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// Metadata files that each implementation wrote, which both read. The Go one
// is written here, and copied to the Rust repository, whose copy of the
// vectors this one's has to be:
//
//	ORBITAL_REGENERATE=1 go test ./repository/ -run TestMetadataFiles

const filesDir = "../testdata/vectors/metadata-files"

const built = "20261221T093000Z"

func headerText(name, version string) string {
	return fmt.Sprintf(`{"v":1,"name":%q,"version":"%s_%s","publisher":"a.example","arch":"arm64","os":"linux","summary":"","description":"","requirements":[],"metadata":{}}`, name, version, built)
}

// signatureText is a signature action that is well formed and signs nothing.
func signatureText(key string) string {
	part := `{"digest":"sha512:cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e","sig":"AAAA"}`
	return fmt.Sprintf(`{"type":"Signature","v":1,"alg":"ed25519","key_id":%q,"signed_at":"2026-12-21T09:30:00Z","header":%s,"manifest":%s}`,
		strings.Repeat(key, 64), part, part)
}

func idText(name, version string) string {
	return fmt.Sprintf("a.example/%s@%s_%s", name, version, built)
}

func addStep(name, version string, channels ...string) metadataStep {
	return metadataStep{Op: "add", Header: headerText(name, version), Signatures: []string{signatureText("a")}, Size: 100, Channels: channels}
}

func TestMetadataFiles(t *testing.T) {
	if os.Getenv("ORBITAL_REGENERATE") != "" {
		path := filepath.Join(filesDir, "go.db")
		os.Remove(path)
		whose, _ := orbital.ParsePackageName("a.example/main")
		platform, _ := orbital.ParsePlatform("linux-arm64")
		metadata, err := repository.CreateMetadata(path, repository.RepositoryName{Publisher: whose.Publisher, Name: whose.Name}, platform)
		if err != nil {
			t.Fatal(err)
		}
		// what both files hold
		steps := []metadataStep{
			addStep("app", "1.0.0", "stable", "dev"),
			addStep("app", "2.0.0", "dev"),
			addStep("lib", "1.0.0", "stable"),
			addStep("lib", "0.9.0", "stable"),
			{Op: "yank", ID: idText("lib", "0.9.0")},
		}
		for _, step := range steps {
			if _, err := step.run(metadata); err != nil {
				t.Fatal(err)
			}
		}
		if err := metadata.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"rust.db", "go.db"} {
		t.Run(file, func(t *testing.T) {
			metadata, err := repository.OpenMetadataReadOnly(filepath.Join(filesDir, file))
			if err != nil {
				t.Fatal(err)
			}
			defer metadata.Close()
			whose := metadata.Publisher().String() + "/" + metadata.Name().String() + " " + metadata.Platform().String()
			if whose != "a.example/main linux-arm64" {
				t.Errorf("it is of %s", whose)
			}
			if err := metadata.Check(); err != nil {
				t.Fatal(err)
			}
			read := func(channels ...repository.Channel) []string {
				entries, err := metadata.Entries(channels)
				if err != nil {
					t.Fatal(err)
				}
				var listed []string
				for _, entry := range entries {
					id, _ := entry.Header.ID()
					if entry.Size != 100 || len(entry.Signatures) != 1 {
						t.Errorf("%s: size %d, %d signatures", id, entry.Size, len(entry.Signatures))
					}
					listed = append(listed, id.String()+" "+strings.Join(strings_(entry.Channels), ","))
				}
				return listed
			}
			want := []string{idText("app", "1.0.0") + " dev,stable", idText("lib", "1.0.0") + " stable"}
			if got := read("stable"); !slices.Equal(got, want) {
				t.Errorf("stable: got %q, want %q", got, want)
			}
			if got := read("dev", "stable"); len(got) != 3 {
				t.Errorf("dev and stable: %q", got)
			}
			yanked, err := metadata.Yanked()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings_(yanked); !slices.Equal(got, []string{idText("lib", "0.9.0")}) {
				t.Errorf("yanked: %q", got)
			}
		})
	}
	// nothing is written beside a file that is read
	if beside, _ := os.ReadDir(filesDir); len(beside) != 2 {
		t.Errorf("beside the files: %d entries", len(beside))
	}
}
