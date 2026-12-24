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

const garbage = "this is not Pkl {{{"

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

// The loader of this package is what engine.Open.LoadConfig is given: the
// tree's file is evaluated, and is what the tree is opened with.
func TestOrbitalIsOpenedWithItsConfigurationEvaluated(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	file := filepath.Join(root, ".ops", "tree.pkl")
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), LoadConfig: treefile.Config(t.Context())}
	}
	platform, _ := orbital.ParsePlatform("linux-arm64")
	config, err := tree.NewConfig(platform)
	if err != nil {
		t.Fatal(err)
	}
	config.Security, config.Reversible = tree.SecurityOffline, 3

	made, err := open().Init(config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	for _, writable := range []bool{false, true} {
		opening := open()
		opening.Writable = writable
		opened, err := opening.Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if opened.Tree().Config() != config {
			t.Errorf("opened with %+v", opened.Tree().Config())
		}
		opened.Close()
	}
	// what is written to the file by hand is what the tree is opened with
	if err := os.WriteFile(file, []byte("amends \"orbital:/tree.pkl\"\n\nos = \"linux\"\narch = \"arm64\"\nreversible = 2 + 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opened, err := open().Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := opened.Tree().Config(); got.Reversible != 7 || got.Security != tree.SecurityDefault || got.Platform != platform {
		t.Errorf("opened with %+v", got)
	}
	opened.Close()

	// a file that cannot be evaluated is said, for a tree that is opened and
	// for one that another is made over, which is not destroyed
	if err := os.WriteFile(file, []byte(garbage), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := open().Open(t.Context()); orbital.CodeOf(err) != "pkl" {
		t.Errorf("a broken configuration: %v", err)
	}
	forcing := open()
	forcing.Force = true
	if _, err := forcing.Init(config); orbital.CodeOf(err) != "pkl" {
		t.Errorf("made over a broken configuration: %v", err)
	}
	if text, _ := os.ReadFile(file); string(text) != garbage {
		t.Errorf("the file says %q", text)
	}
	// with the configuration given the loader is not used, and the tree
	// opens
	giving := open()
	giving.Config = &config
	opened, err = giving.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if opened.Tree().Config() != config {
		t.Errorf("opened with %+v", opened.Tree().Config())
	}
	opened.Close()
	// and without either, nothing says how the file is read
	if _, err := (engine.Open{Which: engine.At(root)}).Open(t.Context()); orbital.CodeOf(err) != "invalid-request" {
		t.Errorf("with neither: %v", err)
	}
}

// The same loader is what tree.Open is given.
func TestATreeIsOpenedWithTheLoaderThatEvaluatesItsFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	file := filepath.Join(root, ".ops", "tree.pkl")
	platform, _ := orbital.ParsePlatform("darwin-arm64")
	config, _ := tree.NewConfig(platform)
	config.Reversible = 9
	made, err := tree.Init(root, config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	load := treefile.Config(t.Context())
	if read, err := load(file); err != nil || read != config {
		t.Errorf("the loader gives %+v %v", read, err)
	}
	if read, err := treefile.LoadConfig(t.Context(), file); err != nil || read != config {
		t.Errorf("read %+v %v", read, err)
	}
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		opened, err := tree.Open(root, access, load)
		if err != nil || opened.Config() != config {
			t.Fatalf("opened: %v %v", opened, err)
		}
		opened.Close()
	}
	// what evaluates, and is no tree's configuration
	if err := os.WriteFile(file, []byte("os = \"linux\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tree.Open(root, tree.Writable, load); orbital.CodeOf(err) != "invalid-tree" {
		t.Errorf("a file that is not a configuration: %v", err)
	}
	// the lock was given up, and the tree opens with its configuration given
	opened, err := tree.OpenGiven(root, tree.Writable, config)
	if err != nil {
		t.Fatal(err)
	}
	opened.Close()
}

// A Treefile that was evaluated makes a tree, and makes one that is there be
// what it says, with the tree's own file evaluated to open it.
func TestATreefileThatWasEvaluatedMakesATreeBeWhatItSays(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), LoadConfig: treefile.Config(t.Context())}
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
	// the configuration was written, and is what the tree's file evaluates to
	reader, err := open().Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got := reader.Tree().Config(); got.Platform.String() != "linux-arm64" || got.Security != tree.SecurityDefault || got.Reversible != 4 {
		t.Errorf("opened with %+v", got)
	}
	if read, err := treefile.LoadConfig(t.Context(), filepath.Join(root, ".ops", "tree.pkl")); err != nil || read != reader.Tree().Config() {
		t.Errorf("read %+v %v", read, err)
	}
	// a file for another platform is not this tree's
	other := treefileSaying(t, "os = \"darwin\"\n")
	if _, err := open().WithTreefile(t.Context(), other); orbital.CodeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}
}
