package tree_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type configOutcome struct {
	Result     string   `json:"result"`
	Platform   *string  `json:"platform"`
	Security   *string  `json:"security"`
	Reversible *uint16  `json:"reversible"`
	Written    []string `json:"written"`
}

func (o configOutcome) String() string {
	if o.Platform == nil {
		return o.Result
	}
	return fmt.Sprintf("%s %s %s %d %q", o.Result, *o.Platform, *o.Security, *o.Reversible, o.Written)
}

type configCase struct {
	Name     string        `json:"name"`
	Settings []string      `json:"settings"`
	Machine  *string       `json:"machine"`
	Expect   configOutcome `json:"expect"`
}

func TestTreeConfigVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/tree_configs.json", 26,
		func(c configCase) string { return c.Name },
		func(t *testing.T, c configCase) {
			var settings []tree.Setting
			for _, short := range c.Settings {
				name, value, _ := strings.Cut(short, "=")
				// what it is written as is a record, and is not read
				settings = append(settings, tree.Setting{Name: name, Kind: "String", Value: value})
			}
			var machine orbital.Platform
			if c.Machine != nil {
				var err error
				if machine, err = orbital.ParsePlatform(*c.Machine); err != nil {
					t.Fatal(err)
				}
			}
			config, err := tree.ConfigOfSettings(settings, machine, c.Machine != nil)
			got := configOutcome{Result: orbital.CodeOf(err)}
			if err == nil {
				platform, security := config.Platform.String(), string(config.Security)
				got = configOutcome{Result: "ok", Platform: &platform, Security: &security, Reversible: &config.Reversible}
				for _, one := range config.Settings() {
					got.Written = append(got.Written, one.Name+":"+one.Kind+"="+one.Value)
				}
			}
			if got.String() != c.Expect.String() {
				t.Errorf("got %s, want %s (%v)", got, c.Expect, err)
			}
		})
}

func TestWhatIsWrittenIsReadBack(t *testing.T) {
	for _, text := range []string{"linux-arm64", "linux-x8664", "darwin-arm64"} {
		platform, _ := orbital.ParsePlatform(text)
		config, err := tree.NewConfig(platform)
		if err != nil {
			t.Fatal(err)
		}
		for _, set := range []struct {
			security   tree.Security
			reversible uint16
		}{{tree.SecurityDefault, 5}, {tree.SecurityOffline, 0}, {tree.SecurityDefault, 12}} {
			config.Security, config.Reversible = set.security, set.reversible
			if back, err := tree.ConfigOfSettings(config.Settings(), orbital.Platform{}, false); err != nil || back != config {
				t.Errorf("%+v: %+v %v", config, back, err)
			}
		}
	}
	for _, text := range []string{"linux-all", "all-all", "darwin-all"} {
		platform, _ := orbital.ParsePlatform(text)
		if _, err := tree.NewConfig(platform); codeOf(err) != "invalid-platform" {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// A tree says what it is in its database, and is opened with that: one that
// says what no tree may be is refused, and one that says nothing is as a new
// tree is.
func TestATreeIsOpenedWithWhatItsDatabaseSays(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	config := linuxConfig(t)
	config.Reversible = 2
	made, err := tree.Init(root, config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		opened, err := tree.Open(root, access)
		if err != nil || opened.Config() != config || opened.Access() != access {
			t.Fatalf("opened: %v %v", opened, err)
		}
		opened.Close()
	}
	state := func() *tree.State {
		t.Helper()
		opened, err := tree.OpenState(filepath.Join(root, ".ops", "state.db"), tree.Writable)
		if err != nil {
			t.Fatal(err)
		}
		return opened
	}
	said := func() []string {
		t.Helper()
		opened := state()
		defer opened.Close()
		settings, err := opened.Config(tree.TreeNamespace)
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		for _, one := range settings {
			all = append(all, one.Name+"="+one.Value)
		}
		return all
	}
	if got := said(); !slices.Equal(got, []string{"arch=arm64", "os=linux", "reversible=2", "security=default"}) {
		t.Errorf("the database says %q", got)
	}

	// a configuration that is not one a tree may have is said, to read and
	// to change, and the lock was given up
	set := func(value string) {
		t.Helper()
		opened := state()
		defer opened.Close()
		if err := opened.Set(tree.TreeNamespace, tree.Setting{Name: "security", Kind: "String", Value: value}); err != nil {
			t.Fatal(err)
		}
	}
	set("none")
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.Open(root, access); codeOf(err) != "invalid-tree" {
			t.Errorf("%v", err)
		}
	}
	set("offline")
	opened, err := tree.Open(root, tree.Writable)
	if err != nil || opened.Config().Security != tree.SecurityOffline {
		t.Fatalf("%v %v", opened, err)
	}
	// it is written again whole, and its platform is not changed
	changed := opened.Config()
	changed.Reversible = 9
	if err := opened.SetConfig(changed); err != nil {
		t.Fatal(err)
	}
	other := changed
	other.Platform, _ = orbital.ParsePlatform("darwin-arm64")
	if err := opened.SetConfig(other); codeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}
	opened.Close()
	if got := said(); !slices.Equal(got, []string{"arch=arm64", "os=linux", "reversible=9", "security=offline"}) {
		t.Errorf("the database says %q", got)
	}

	// A tree that does not say what it is is one as a new tree is: for this
	// machine, where it is one a tree may be for. Read, it is not written;
	// opened to be changed, it says so from then on.
	empty := state()
	if err := empty.SetConfig(tree.TreeNamespace, nil); err != nil {
		t.Fatal(err)
	}
	empty.Close()
	if machine, known := orbital.CurrentPlatform(); known {
		fresh, _ := tree.NewConfig(machine)
		reader, err := tree.Open(root, tree.ReadOnly)
		if err != nil || reader.Config() != fresh {
			t.Fatalf("%v %v", reader, err)
		}
		reader.Close()
		if got := said(); len(got) != 0 {
			t.Errorf("reading wrote %q", got)
		}
		writer, err := tree.Open(root, tree.Writable)
		if err != nil {
			t.Fatal(err)
		}
		writer.Close()
		want := []string{"arch=" + machine.Arch.String(), "os=" + machine.OS.String(), "reversible=5", "security=default"}
		if got := said(); !slices.Equal(got, want) {
			t.Errorf("the database says %q, want %q", got, want)
		}
	}

	// a directory with no database of a tree's is no tree, whatever else it
	// has
	if _, err := tree.Open(filepath.Join(root, "none"), tree.ReadOnly); codeOf(err) != "invalid-tree" {
		t.Errorf("%v", err)
	}
}
