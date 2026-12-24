package tree_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// What reads a tree.pkl with Pkl is the package treefile, and the tests of
// that are there, with the vectors. Here is what needs no Pkl.

func TestATreeIsForAMachinesPlatform(t *testing.T) {
	for _, text := range []string{"linux-arm64", "linux-x8664", "darwin-arm64"} {
		platform, _ := orbital.ParsePlatform(text)
		if config, err := tree.NewConfig(platform); err != nil || config.Platform != platform {
			t.Errorf("%s: %+v %v", text, config, err)
		}
	}
	for _, text := range []string{"linux-all", "all-all", "darwin-all"} {
		platform, _ := orbital.ParsePlatform(text)
		if _, err := tree.NewConfig(platform); orbital.CodeOf(err) != "invalid-platform" {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestAConfigurationIsWhatAFileEvaluatedTo(t *testing.T) {
	evaluated := func() map[string]any {
		return map[string]any{"os": "linux", "arch": "arm64", "security": "offline", "reversible": json.Number("12")}
	}
	want := linuxConfig(t)
	want.Security, want.Reversible = tree.SecurityOffline, 12
	if config, err := tree.ConfigOf(evaluated()); err != nil || config != want {
		t.Errorf("%+v %v", config, err)
	}
	for what, change := range map[string]func(map[string]any){
		"missing `os`":            func(fields map[string]any) { delete(fields, "os") },
		"`arch` must be a string": func(fields map[string]any) { fields["arch"] = true },
		"`security` must be \"default\" or \"offline\", found \"none\"": func(fields map[string]any) { fields["security"] = "none" },
		"`reversible` is missing or not a number":                       func(fields map[string]any) { fields["reversible"] = "12" },
		"`reversible` must be an integer from 0 to 65535":               func(fields map[string]any) { fields["reversible"] = json.Number("65536") },
		"unknown field `more`":                                          func(fields map[string]any) { fields["more"] = "x" },
	} {
		fields := evaluated()
		change(fields)
		if _, err := tree.ConfigOf(fields); codeOf(err) != "invalid-tree" || err.Error() != "invalid tree: tree.pkl: "+what {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := tree.ConfigOf("text"); codeOf(err) != "invalid-tree" || err.Error() != "invalid tree: tree.pkl: expected an object" {
		t.Errorf("not an object: %v", err)
	}
	every := evaluated()
	every["arch"] = "all"
	if _, err := tree.ConfigOf(every); codeOf(err) != "invalid-platform" {
		t.Errorf("for every architecture: %v", err)
	}
}

func TestATreeIsOpenedWithWhatALoaderReadsOfItsFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	config := linuxConfig(t)
	config.Reversible = 2
	made, err := tree.Init(root, config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	// the loader is given the tree's file, and what it gives is the tree's
	var asked []string
	load := func(path string) (tree.Config, error) {
		asked = append(asked, path)
		return config, nil
	}
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		opened, err := tree.Open(root, access, load)
		if err != nil || opened.Config() != config || opened.Access() != access {
			t.Fatalf("opened: %v %v", opened, err)
		}
		opened.Close()
	}
	file := filepath.Join(root, ".ops", "tree.pkl")
	if len(asked) != 2 || asked[0] != file || asked[1] != file {
		t.Errorf("asked for %q", asked)
	}
	// what the loader fails with is said, and the lock given up
	refused := &orbital.Error{Code: orbital.CodeInvalidTree, Message: "invalid tree: tree.pkl: refused"}
	refuse := func(string) (tree.Config, error) { return tree.Config{}, refused }
	if _, err := tree.Open(root, tree.Writable, refuse); err != error(refused) {
		t.Errorf("a loader that fails: %v", err)
	}
	opened, err := tree.Open(root, tree.Writable, load)
	if err != nil {
		t.Fatal(err)
	}
	opened.Close()
	// where there is no tree, nothing is read
	asked = nil
	if _, err := tree.Open(filepath.Join(root, "none"), tree.ReadOnly, load); codeOf(err) != "invalid-tree" || len(asked) != 0 {
		t.Errorf("where there is none: %v, asked for %q", err, asked)
	}
}

func TestATreeIsNotOpenedWithNoWayToReadItsConfiguration(t *testing.T) {
	const said = "tree.pkl: no way to read the tree's configuration was given: give the configuration, or a loader such as treefile.Config"
	root := filepath.Join(t.TempDir(), "tree")
	// said whether there is a tree or not
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.Open(root, access, nil); codeOf(err) != "invalid-request" || err.Error() != said {
			t.Errorf("where there is none: %v", err)
		}
	}
	made, err := tree.Init(root, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	// and before the lock is waited for: the tree is open to be changed here
	defer made.Close()
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.Open(root, access, nil); codeOf(err) != "invalid-request" || err.Error() != said {
			t.Errorf("%v", err)
		}
	}
	// with the configuration given, none is needed
	opened, err := tree.OpenGiven(root, tree.ReadOnly, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	opened.Close()
}
