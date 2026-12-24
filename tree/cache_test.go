package tree_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type cacheCase struct {
	Name         string   `json:"name"`
	Reversible   uint16   `json:"reversible"`
	Repositories []string `json:"repositories"`
	Transactions []struct {
		ID         string   `json:"id"`
		Operations []string `json:"operations"`
		Done       int      `json:"done"`
		End        string   `json:"end"`
	} `json:"transactions"`
	Files  []string `json:"files"`
	Op     string   `json:"op"`
	Expect struct {
		Removed []string `json:"removed"`
		Bytes   uint64   `json:"bytes"`
		Left    []string `json:"left"`
	} `json:"expect"`
}

// emptyManifest is the manifest of a package with nothing in it.
func emptyManifest(t *testing.T, id, platform string) *orbital.Manifest {
	t.Helper()
	full, version, _ := strings.Cut(id, "@")
	publisher, name, _ := strings.Cut(full, "/")
	os, arch, _ := strings.Cut(platform, "-")
	manifest, err := orbital.ParseManifest([]byte(`{"v":1,"name":"` + name + `","version":"` + version +
		`","publisher":"` + publisher + `","arch":"` + arch + `","os":"` + os +
		`","summary":"","description":"","requirements":[],"metadata":{},"actions":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func cacheListing(t *testing.T, root, dir string, lines *[]string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		place := filepath.Join(dir, entry.Name())
		path, _ := filepath.Rel(root, place)
		path = filepath.ToSlash(path)
		if entry.IsDir() {
			cacheListing(t, root, place, lines)
			path += "/"
		}
		*lines = append(*lines, path)
	}
}

func (c cacheCase) setUp(t *testing.T, opened *tree.Tree) {
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	state, err := opened.State()
	fatal(err)
	defer state.Close()
	for _, text := range c.Repositories {
		address, err := repository.ParseAddress(text)
		fatal(err)
		channel, err := repository.ParseChannel("stable")
		fatal(err)
		fatal(state.AddRepository(tree.NewTrustEntry(address, channel)))
	}
	for _, changed := range c.Transactions {
		id, err := tree.ParseTransactionID(changed.ID)
		fatal(err)
		var operations []tree.Operation
		var manifests []*orbital.Manifest
		for _, text := range changed.Operations {
			words := strings.Split(text, " ")
			packageID, err := orbital.ParseID(words[1])
			fatal(err)
			if words[0] == "install" {
				operations = append(operations, tree.InstallOf(packageID, true))
				manifests = append(manifests, emptyManifest(t, words[1], words[2]))
			} else {
				operations = append(operations, tree.RemoveOf(packageID))
				manifests = append(manifests, nil)
			}
		}
		fatal(state.Begin(id, nil, solve.Updated, nil, operations))
		for index := 0; index < changed.Done; index++ {
			fatal(state.Complete(id, index, manifests[index]))
		}
		switch changed.End {
		case "done":
			fatal(state.Finish(id))
		case "abandoned":
			fatal(state.Abandon(id))
		}
	}
}

func TestTreeCacheVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/tree_cache.json", 11,
		func(c cacheCase) string { return c.Name },
		func(t *testing.T, c cacheCase) {
			config := linuxConfig(t)
			config.Reversible = c.Reversible
			opened, err := tree.Init(filepath.Join(t.TempDir(), "tree"), config)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Close()
			c.setUp(t, opened)
			cache := opened.CacheDir()
			for _, file := range c.Files {
				place := filepath.Join(cache, filepath.FromSlash(file))
				if err := os.MkdirAll(filepath.Dir(place), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(place, []byte("0123456789"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var cleaned tree.Cleaned
			if c.Op == "clean" {
				cleaned, err = opened.CacheClean()
			} else {
				cleaned, err = opened.CacheClear()
			}
			removed := cleaned.Removed
			if err != nil {
				removed = []string{codeOf(err)}
			}
			sameLines(t, "removed", removed, c.Expect.Removed)
			if cleaned.Bytes != c.Expect.Bytes {
				t.Errorf("bytes: got %d, want %d", cleaned.Bytes, c.Expect.Bytes)
			}
			var left []string
			cacheListing(t, cache, cache, &left)
			slices.Sort(left)
			sameLines(t, "left", left, c.Expect.Left)
		})
}

func sameLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if got == nil {
		got = []string{}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestATreeThatWasOpenedToReadKeepsItsCache(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	made, err := tree.Init(root, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(made.CacheDir(), "stray")
	if err := os.WriteFile(file, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	made.Close()
	opened, err := tree.OpenGiven(root, tree.ReadOnly, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if _, err := opened.CacheClean(); codeOf(err) != "read-only" {
		t.Errorf("clean: %v", err)
	}
	if _, err := opened.CacheClear(); codeOf(err) != "read-only" {
		t.Errorf("clear: %v", err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Error(err)
	}
}

func TestWhereThingsAreInACache(t *testing.T) {
	config := linuxConfig(t)
	opened, err := tree.Init(filepath.Join(t.TempDir(), "tree"), config)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	cache := opened.CacheDir()
	header := emptyManifest(t, "a.example/lib@1.0.0_20261221T093000Z", "all-all").Header()
	want := filepath.Join(cache, "packages", "a.example", "lib@1.0.0_20261221T093000Z-all-all.opkg")
	if got := opened.ArchivePath(header); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	name, _ := orbital.ParseName("main")
	want = filepath.Join(cache, "metadata", "a.example", "main", "linux-arm64.db")
	if got := opened.MetadataPath(repository.RepositoryName{Publisher: header.Publisher, Name: name}, config.Platform); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
