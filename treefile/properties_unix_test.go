//go:build unix

package treefile_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/treefile"
)

// withProperties writes a Treefile that takes properties, with more among
// them, and returns where it is.
func withProperties(t *testing.T, dir, more string) string {
	t.Helper()
	text := `extends "orbital:/treefile.pkl"

properties: Given

class Given {
  /// The channel to install from.
  channel: "stable"|"beta" = "stable"

  /// What is no String, Int, Float or Boolean, and is given no value.
  labels: Listing<String> = new { "one" }

  /// How much of the tree's priority it has. A type by another name, with
  /// no default to tell it by.
  priority: UInt32?

  /// Whether the tool is installed too.
  tool: Boolean = false

  /// How many transactions can be reversed.
  history: UInt16 = 5

  /// The version of the app. Left out, the newest.
  @Flag { name = "app-version" }
  appVersion: String(matches(Regex(#"\d+\.\d+\.\d+"#)))?

  /// What the private repository is fetched with.
  @Sensitive {}
  token: String?
` + more + `}

os = "linux"
arch = "arm64"
history = properties.history

repositories {
  new {
    address = "https://r.example/a.example/main"
    channels { properties.channel }
    when (properties.token != null) { fetchCredential = "token" }
  }
}

packages {
  "a.example/app" + (if (properties.appVersion != null) "@\(properties.appVersion)" else "")
  when (properties.tool) { "a.example/tool" }
}
`
	path := filepath.Join(dir, "Treefile")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A Treefile is given properties, and the tree keeps what it was applied
// with: what the Rust implementation's test of the same name holds it to.
func TestATreefileIsGivenPropertiesAndTheTreeKeepsThem(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "tree")
	dir := t.TempDir()
	path := withProperties(t, dir, "")
	loader := treefile.Loader(ctx)
	apply := func(path string, forget bool, given map[string]string) (*engine.Orbital, *engine.Treefile, error) {
		open := engine.Open{Which: engine.At(root)}
		return open.WithTreefileAt(ctx, loader, path, given, forget)
	}
	applied := func(path string, forget bool, given map[string]string) (*engine.Orbital, *engine.Treefile) {
		t.Helper()
		opened, file, err := apply(path, forget, given)
		if err != nil {
			t.Fatal(err)
		}
		return opened, file
	}
	packages := func(file *engine.Treefile) string {
		var names []string
		for _, request := range file.Packages {
			names = append(names, request.String())
		}
		return strings.Join(names, " ")
	}
	kept := func(opened *engine.Orbital) string {
		t.Helper()
		settings, err := opened.Properties()
		if err != nil {
			t.Fatal(err)
		}
		var said []string
		for _, one := range settings {
			said = append(said, one.Name+":"+one.Kind+"="+one.Value)
		}
		return strings.Join(said, " ")
	}

	// what it takes: each by the name it is given by, in their order
	properties, err := treefile.Properties(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, one := range properties {
		fallback := "-"
		if one.HasDefault {
			fallback = one.Default
		}
		said = append(said, fmt.Sprintf("%s/%s/%s/%s/%t", one.Name, one.Member, one.Kind, fallback, one.Sensitive))
	}
	want := []string{
		"app-version/appVersion/String/-/false",
		"channel/channel/String/stable/false",
		"history/history/Int/5/false",
		`labels/labels/other/["one"]/false`,
		"priority/priority/Int/-/false",
		"token/token/String/-/true",
		"tool/tool/Boolean/false/false",
	}
	if !slices.Equal(said, want) {
		t.Errorf("properties:\n got %q\nwant %q", said, want)
	}
	if len(properties) > 1 && properties[1].About != "The channel to install from." {
		t.Errorf("about: %q", properties[1].About)
	}
	// one that amends, and declares none, takes none
	plainDir := t.TempDir()
	plain := filepath.Join(plainDir, "Treefile")
	plainText := "amends \"orbital:/treefile.pkl\"\n\nos = \"linux\"\narch = \"arm64\"\n" +
		"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n    channels { \"stable\" }\n  }\n}\n" +
		"packages {\n  \"a.example/app\"\n}\n"
	if err := os.WriteFile(plain, []byte(plainText), 0o644); err != nil {
		t.Fatal(err)
	}
	if none, err := treefile.Properties(ctx, plain); err != nil || len(none) != 0 {
		t.Errorf("%v %v", none, err)
	}

	// and so does one that does not amend the schema at all, which is a
	// Treefile still
	bare := filepath.Join(t.TempDir(), "Treefile")
	if err := os.WriteFile(bare, []byte("os = \"linux\"\narch = \"arm64\"\npackages = new Listing { \"a.example/app\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if none, err := treefile.Properties(ctx, bare); err != nil || len(none) != 0 {
		t.Errorf("%v %v", none, err)
	}
	if said, keep, err := engine.ResolveTreefile(loader, bare, nil, nil); err != nil || len(said.Packages) != 1 || len(keep) != 0 {
		t.Errorf("%v %v %v", said, keep, err)
	}

	// with nothing given it is its defaults, and the tree keeps nothing
	opened, file := applied(path, false, nil)
	if packages(file) != "a.example/app" || file.History != 5 || kept(opened) != "" {
		t.Errorf("defaults: %s, %d, kept %q", packages(file), file.History, kept(opened))
	}
	opened.Close()

	// what is given is what it says, and is kept: but for what is sensitive,
	// which is used and not kept
	opened, file = applied(path, false, map[string]string{
		"channel": "beta", "tool": "true", "history": "9", "app-version": "1.0.0", "token": "s3cr3t",
	})
	if packages(file) != "a.example/app@1.0.0 a.example/tool" || file.History != 9 {
		t.Errorf("given: %s, %d", packages(file), file.History)
	}
	if file.Repositories[0].FetchCredential != "token" {
		t.Errorf("the credential is %q", file.Repositories[0].FetchCredential)
	}
	if got := kept(opened); got != "app-version:String=1.0.0 channel:String=beta history:Int=9 tool:Boolean=true" {
		t.Errorf("kept %q", got)
	}
	if opened.Tree().Config().History != 9 {
		t.Errorf("the tree reverses %d", opened.Tree().Config().History)
	}
	opened.Close()

	// given nothing the next time, it is what the tree kept: and one that is
	// given takes the place of the one that was kept
	opened, file = applied(path, false, map[string]string{"tool": "false"})
	if packages(file) != "a.example/app@1.0.0" || file.History != 9 || file.Repositories[0].FetchCredential != "" {
		t.Errorf("kept: %s, %d, %q", packages(file), file.History, file.Repositories[0].FetchCredential)
	}
	if got := kept(opened); got != "app-version:String=1.0.0 channel:String=beta history:Int=9 tool:Boolean=false" {
		t.Errorf("kept %q", got)
	}
	// to see what applying would do keeps nothing
	seen, err := opened.TreefileAt(loader, path, map[string]string{"history": "2"}, false)
	if err != nil || seen.History != 2 || !strings.Contains(kept(opened), "history:Int=9") {
		t.Errorf("%v %v %q", seen, err, kept(opened))
	}
	opened.Close()

	// The tree keeps the Treefile it was applied with, and applies it again
	// with none given: with what it kept of its properties.
	keptText, _ := os.ReadFile(filepath.Join(root, ".ops", "Treefile"))
	wasText, _ := os.ReadFile(path)
	if len(keptText) == 0 || string(keptText) != string(wasText) {
		t.Errorf("the tree keeps %q", keptText)
	}
	opened, file = applied("", false, nil)
	if packages(file) != "a.example/app@1.0.0" {
		t.Errorf("the kept Treefile says %s", packages(file))
	}
	if _, has := opened.KeptTreefile(); !has {
		t.Error("the tree keeps no Treefile")
	}
	opened.Close()

	// a value that will not do is refused by the Treefile's own types
	for _, bad := range [][3]string{
		{"channel", "nightly", "pkl"},
		{"history", "70000", "pkl"},
		{"app-version", "latest", "pkl"},
		// nothing that is given is evaluated
		{"history", "1 + 1", "invalid-treefile"},
		{"tool", `read("env:HOME") != null`, "invalid-treefile"},
		{"tool", "maybe", "invalid-treefile"},
		{"chanel", "beta", "invalid-treefile"},
		// one that is none of the four is given no value
		{"labels", "two", "invalid-treefile"},
		{"priority", "-1", "pkl"},
	} {
		opened, _, err := apply(path, false, map[string]string{bad[0]: bad[1]})
		if orbital.CodeOf(err) != bad[2] {
			t.Errorf("%s=%s: %v", bad[0], bad[1], err)
		}
		if opened != nil {
			opened.Close()
		}
	}
	// and a string is a string, whatever is in it
	odd := "a \"quoted\" \\(1 + 1) \\ and\nmore"
	if _, err := treefile.LoadWith(ctx, withProperties(t, t.TempDir(), "  note: String = \"\"\n"), map[string]string{"note": odd}); err != nil {
		t.Errorf("%v", err)
	}

	// with what was kept forgotten, it is its defaults again
	opened, file = applied(path, true, nil)
	if packages(file) != "a.example/app" || kept(opened) != "" {
		t.Errorf("forgotten: %s, kept %q", packages(file), kept(opened))
	}
	opened.Close()

	// what was kept for a property the Treefile has no more is not used, and
	// is not kept again
	opened, _ = applied(path, false, map[string]string{"channel": "beta", "tool": "true"})
	opened.Close()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	without := strings.ReplaceAll(string(text), "  /// Whether the tool is installed too.\n  tool: Boolean = false\n", "")
	without = strings.ReplaceAll(without, "  when (properties.tool) { \"a.example/tool\" }\n", "")
	if err := os.WriteFile(path, []byte(without), 0o644); err != nil {
		t.Fatal(err)
	}
	opened, file = applied(path, false, nil)
	if packages(file) != "a.example/app" || kept(opened) != "channel:String=beta" {
		t.Errorf("without: %s, kept %q", packages(file), kept(opened))
	}
	opened.Close()

	// and one that takes none leaves the tree keeping none
	opened, _ = applied(plain, false, nil)
	if kept(opened) != "" {
		t.Errorf("kept %q", kept(opened))
	}
	opened.Close()
	if opened, _, err := apply(plain, false, map[string]string{"channel": "beta"}); orbital.CodeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
		if opened != nil {
			opened.Close()
		}
	}
}
