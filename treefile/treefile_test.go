package treefile_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/opkgfile"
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

// needPkl skips a test that cannot evaluate Pkl: the program was built to
// run the pkl command, and there is none.
func needPkl(t testing.TB) {
	t.Helper()
	if opkgfile.InProcess {
		return
	}
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("built without the tag libpkl, and no pkl is installed")
	}
}

func TestTreeConfigVectors(t *testing.T) {
	needPkl(t)
	vectortest.Run(t, "../testdata/vectors/tree_configs.json", 25,
		func(c configCase) string { return c.Name },
		func(t *testing.T, c configCase) {
			path := filepath.Join(t.TempDir(), "tree.pkl")
			if err := os.WriteFile(path, []byte(c.Text), 0o644); err != nil {
				t.Fatal(err)
			}
			config, err := treefile.Load(context.Background(), path)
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
	needPkl(t)
	path := filepath.Join(t.TempDir(), "tree.pkl")
	for _, text := range []string{"linux-arm64", "linux-x8664", "darwin-arm64"} {
		platform, _ := orbital.ParsePlatform(text)
		config, err := tree.NewConfig(platform)
		if err != nil {
			t.Fatal(err)
		}
		config.Security, config.Reversible = tree.SecurityOffline, 12
		os.WriteFile(path, []byte(config.PKL()), 0o644)
		if back, err := treefile.Load(context.Background(), path); err != nil || back != config {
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
