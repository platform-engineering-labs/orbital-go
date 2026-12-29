//go:build unix

package treefile_test

import (
	"os"
	"path/filepath"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/orbital-go/treefile"
)

// treefileSaying is the Treefile of a file that says text, evaluated.
func treefileSaying(t *testing.T, text string) *engine.Treefile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "Treefile")
	if err := os.WriteFile(path, []byte("amends \"orbital:/treefile.pkl\"\n\n"+text), 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := treefile.Load(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// A Treefile that was evaluated makes a tree, and makes one that is there be
// what it says, with the tree's own file evaluated to open it.
func TestATreefileThatWasEvaluatedMakesATreeBeWhatItSays(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root)}
	}
	listed := func(opened *engine.Orbital) []string {
		t.Helper()
		entries, err := opened.Repositories()
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, entry := range entries {
			names = append(names, entry.Repository().String())
		}
		return names
	}
	first := treefileSaying(t, "os = \"linux\"\narch = \"arm64\"\nsecurity = \"offline\"\nreversible = 3\n"+
		"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n    channels { \"stable\" }\n  }\n}\n")
	made, err := open().WithTreefile(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	if got := made.Tree().Config(); got.Platform.String() != "linux-arm64" || got.Security != tree.SecurityOffline || got.Reversible != 3 {
		t.Errorf("made with %+v", got)
	}
	if names := listed(made); len(names) != 1 || names[0] != "a.example/main" {
		t.Errorf("the trust list has %q", names)
	}
	made.Close()

	// one that says nothing of the platform, and other things of the rest
	second := treefileSaying(t, "reversible = 4\n")
	opened, err := open().WithTreefile(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if names := listed(opened); len(names) != 0 {
		t.Errorf("the trust list has %q", names)
	}
	opened.Close()
	// the configuration was written, and is what the tree is opened with
	reader, err := open().Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got := reader.Tree().Config(); got.Platform.String() != "linux-arm64" || got.Security != tree.SecurityDefault || got.Reversible != 4 {
		t.Errorf("opened with %+v", got)
	}
	// a file for another platform is not this tree's
	other := treefileSaying(t, "os = \"darwin\"\n")
	if _, err := open().WithTreefile(t.Context(), other); orbital.CodeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}
}
