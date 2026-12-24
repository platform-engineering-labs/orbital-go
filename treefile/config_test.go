package treefile_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/orbital-go/treefile"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type configOutcome struct {
	Result     string  `json:"result"`
	Platform   *string `json:"platform"`
	Security   *string `json:"security"`
	Reversible *uint16 `json:"reversible"`
	Written    *string `json:"written"`
}

func (o configOutcome) String() string {
	if o.Platform == nil {
		return o.Result
	}
	return fmt.Sprintf("%s %s %s %d %q", o.Result, *o.Platform, *o.Security, *o.Reversible, *o.Written)
}

type configCase struct {
	Name   string        `json:"name"`
	Text   string        `json:"text"`
	Expect configOutcome `json:"expect"`
}

func TestTreeConfigVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/tree_configs.json", 25,
		func(c configCase) string { return c.Name },
		func(t *testing.T, c configCase) {
			path := filepath.Join(t.TempDir(), "tree.pkl")
			if err := os.WriteFile(path, []byte(c.Text), 0o644); err != nil {
				t.Fatal(err)
			}
			config, err := treefile.LoadConfig(context.Background(), path)
			got := configOutcome{Result: orbital.CodeOf(err)}
			if err == nil {
				platform, security, written := config.Platform.String(), string(config.Security), config.PKL()
				got = configOutcome{Result: "ok", Platform: &platform, Security: &security, Reversible: &config.Reversible, Written: &written}
			}
			if got.String() != c.Expect.String() {
				t.Errorf("got %s, want %s (%v)", got, c.Expect, err)
			}
		})
}

func TestWhatIsWrittenIsReadBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tree.pkl")
	for _, text := range []string{"linux-arm64", "linux-x8664", "darwin-arm64"} {
		platform, _ := orbital.ParsePlatform(text)
		config, err := tree.NewConfig(platform)
		if err != nil {
			t.Fatal(err)
		}
		config.Security, config.Reversible = tree.SecurityOffline, 12
		os.WriteFile(path, []byte(config.PKL()), 0o644)
		if back, err := treefile.LoadConfig(context.Background(), path); err != nil || back != config {
			t.Errorf("%s: %+v %v", text, back, err)
		}
	}
	for _, text := range []string{"linux-all", "all-all", "darwin-all"} {
		platform, _ := orbital.ParsePlatform(text)
		if _, err := tree.NewConfig(platform); orbital.CodeOf(err) != "invalid-platform" {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestATreeIsOpenedWithItsConfigurationRead(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	platform, _ := orbital.ParsePlatform("linux-x8664")
	config, _ := tree.NewConfig(platform)
	config.Security = tree.SecurityOffline
	made, err := tree.Init(root, config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		opened, err := tree.Open(root, access, treefile.Config(context.Background()))
		if err != nil || opened.Config() != config {
			t.Fatalf("opened: %v %v", opened, err)
		}
		opened.Close()
	}
	// a configuration that cannot be evaluated is said, and the lock given up
	os.WriteFile(filepath.Join(root, ".ops", "tree.pkl"), []byte("this is not Pkl {"), 0o644)
	if _, err := tree.Open(root, tree.Writable, treefile.Config(context.Background())); orbital.CodeOf(err) != "pkl" {
		t.Errorf("a broken configuration: %v", err)
	}
	os.WriteFile(filepath.Join(root, ".ops", "tree.pkl"), []byte(config.PKL()), 0o644)
	opened, err := tree.Open(root, tree.Writable, treefile.Config(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	opened.Close()
}
