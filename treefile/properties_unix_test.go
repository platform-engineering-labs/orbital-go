//go:build unix

package treefile_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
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

// now is the time a Treefile is applied at, in these tests.
var now = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

// asking is what is asked: Treefiles, or none, with values.
func asking(layer, forget bool, given map[string]string, paths ...string) engine.Asked {
	asked := engine.Asked{Layer: layer, Given: given, Forget: forget}
	for _, path := range paths {
		asked.Files = append(asked.Files, engine.NewTreefileAt(path))
	}
	return asked
}

func packagesOf(file *engine.Treefile) string {
	var names []string
	for _, request := range file.Packages {
		names = append(names, request.String())
	}
	return strings.Join(names, " ")
}

func settingsOf(all []tree.Setting) string {
	var said []string
	for _, one := range all {
		said = append(said, one.Name+":"+one.Kind+"="+one.Value)
	}
	return strings.Join(said, " ")
}

// plainText is a Treefile for linux-arm64 with the repository of a.example
// and the package app, which takes no properties.
const plainText = "amends \"orbital:/treefile.pkl\"\n\nos = \"linux\"\narch = \"arm64\"\n" +
	"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n    channels { \"stable\" }\n  }\n}\n" +
	"packages {\n  \"a.example/app\"\n}\n"

// A Treefile is given properties, and the tree keeps what it was applied
// with: what the Rust implementation's test of the same name holds it to.
func TestATreefileIsGivenPropertiesAndTheTreeKeepsThem(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "tree")
	dir := t.TempDir()
	path := withProperties(t, dir, "")
	loader := treefile.Loader(ctx)
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Clock: func() time.Time { return now }}
	}
	// a Treefile, or with "" none, with values
	asked := func(path string, forget bool, given map[string]string) engine.Asked {
		if path == "" {
			return asking(false, forget, given)
		}
		return asking(false, forget, given, path)
	}
	apply := func(path string, forget bool, given map[string]string) (*engine.Orbital, *engine.Outcome, error) {
		return open().WithIntent(ctx, loader, asked(path, forget, given))
	}
	applied := func(path string, forget bool, given map[string]string) (*engine.Orbital, *engine.Treefile, *engine.Outcome) {
		t.Helper()
		opened, outcome, err := apply(path, forget, given)
		if err != nil {
			t.Fatal(err)
		}
		return opened, outcome.Intent.Said, outcome
	}
	kept := func(opened *engine.Orbital) string {
		t.Helper()
		settings, err := opened.Properties()
		if err != nil {
			t.Fatal(err)
		}
		return settingsOf(settings)
	}
	intentOf := func(opened *engine.Orbital) *engine.Intent {
		t.Helper()
		intent, err := opened.Intent()
		if err != nil || intent == nil {
			t.Fatalf("%v %v", intent, err)
		}
		return intent
	}
	cameTo := func(opened *engine.Orbital) string {
		t.Helper()
		return settingsOf(intentOf(opened).Properties)
	}
	history := func(file *engine.Treefile, count uint16) bool {
		return file.HasHistory && file.History == count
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
	if one, err := engine.ResolveTreefile(loader, bare, nil, nil); err != nil || len(one.File.Packages) != 1 || len(one.Given) != 0 || len(one.Resolved) != 0 {
		t.Errorf("%+v %v", one, err)
	}
	if _, err := treefile.LoadWith(ctx, bare, map[string]string{"channel": "beta"}); orbital.CodeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}

	// with nothing given it is its defaults, and the tree keeps nothing: but
	// what each property came to is in its intent
	opened, file, _ := applied(path, false, nil)
	if packagesOf(file) != "a.example/app" || !history(file, 5) || kept(opened) != "" {
		t.Errorf("defaults: %s, %d, kept %q", packagesOf(file), file.History, kept(opened))
	}
	if got := cameTo(opened); got != `channel:String=stable history:Int=5 labels:other=["one"] tool:Boolean=false` {
		t.Errorf("came to %q", got)
	}
	opened.Close()

	// what is given is what it says, and is kept: but for what is sensitive,
	// which is used and not kept
	opened, file, _ = applied(path, false, map[string]string{
		"channel": "beta", "tool": "true", "history": "9", "app-version": "1.0.0", "token": "s3cr3t",
	})
	if packagesOf(file) != "a.example/app@1.0.0 a.example/tool" || !history(file, 9) {
		t.Errorf("given: %s, %d", packagesOf(file), file.History)
	}
	if entry := file.Repositories[0]; !entry.HasFetchCredential || entry.FetchCredential != "token" {
		t.Errorf("the credential is %q", entry.FetchCredential)
	}
	if got := kept(opened); got != "app-version:String=1.0.0 channel:String=beta history:Int=9 tool:Boolean=true" {
		t.Errorf("kept %q", got)
	}
	if got := cameTo(opened); got != `app-version:String=1.0.0 channel:String=beta history:Int=9 labels:other=["one"] tool:Boolean=true` {
		t.Errorf("came to %q", got)
	}
	if opened.Tree().Config().History != 9 {
		t.Errorf("the tree reverses %d", opened.Tree().Config().History)
	}
	opened.Close()

	// given nothing the next time, it is what the tree kept: and one that is
	// given takes the place of the one that was kept
	opened, file, _ = applied(path, false, map[string]string{"tool": "false"})
	// the token was not kept, so the repository has none now
	if packagesOf(file) != "a.example/app@1.0.0" || !history(file, 9) || file.Repositories[0].HasFetchCredential {
		t.Errorf("kept: %s, %d, %q", packagesOf(file), file.History, file.Repositories[0].FetchCredential)
	}
	if got := kept(opened); got != "app-version:String=1.0.0 channel:String=beta history:Int=9 tool:Boolean=false" {
		t.Errorf("kept %q", got)
	}
	// to see what applying would do keeps nothing
	seen, err := opened.PlanIntent(loader, asked(path, false, map[string]string{"history": "2"}))
	if err != nil || !history(seen.Intent.Said, 2) || !strings.Contains(kept(opened), "history:Int=9") || !history(intentOf(opened).Said, 9) {
		t.Errorf("%+v %v %q", seen, err, kept(opened))
	}
	opened.Close()

	// The tree has its intent, and the Treefile it is from as it was
	// written: with none given, the tree is made what its intent says, and
	// nothing is evaluated.
	opened, file, outcome := applied("", false, nil)
	if !outcome.AsRecorded || !outcome.Change.Exactly() || packagesOf(file) != "a.example/app@1.0.0" {
		t.Errorf("the intent says %s: %+v", packagesOf(file), outcome)
	}
	wasText, _ := os.ReadFile(path)
	if layers := outcome.Intent.Layers; len(layers) != 1 || !layers[0].Equal(tree.IntentLayer{
		Mode: "exact", Origin: path, Applied: "2026-12-22T00:00:00Z", Source: string(wasText), Replayable: true,
	}) {
		t.Errorf("%+v", layers)
	}
	if _, err := os.Stat(filepath.Join(root, ".ops", "Treefile")); err == nil {
		t.Error("the tree keeps a Treefile")
	}
	// With none given and a value, the Treefile the intent is from is
	// evaluated again with it: to see what that would do
	seen, err = opened.PlanIntent(loader, asked("", false, map[string]string{"tool": "true"}))
	if err != nil || seen.AsRecorded || packagesOf(seen.Intent.Said) != "a.example/app@1.0.0 a.example/tool" {
		t.Errorf("%+v %v", seen, err)
	}
	if len(intentOf(opened).Said.Packages) != 1 {
		t.Errorf("the intent says %s", packagesOf(intentOf(opened).Said))
	}
	opened.Close()
	// and to do it, which is the intent from then on
	opened, file, _ = applied("", false, map[string]string{"tool": "true"})
	if packagesOf(file) != "a.example/app@1.0.0 a.example/tool" || !strings.HasSuffix(kept(opened), " tool:Boolean=true") {
		t.Errorf("again: %s, kept %q", packagesOf(file), kept(opened))
	}
	if !intentOf(opened).Said.Equal(file) {
		t.Errorf("the intent says %+v", intentOf(opened).Said)
	}
	opened.Close()
	// the properties of the Treefiles the intent is from, for a value to be
	// given with no Treefile
	if recorded := engine.RecordedProperties(loader, root); len(recorded) != 7 || recorded[0].Name != "app-version" {
		t.Errorf("%+v", recorded)
	}
	// a name that is no property of a Treefile of the intent is refused
	if _, _, err := apply("", false, map[string]string{"chanel": "beta"}); orbital.CodeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	// where there is no tree there is no intent to apply
	nowhere := filepath.Join(dir, "nowhere")
	if _, _, err := (engine.Open{Which: engine.At(nowhere)}).WithIntent(ctx, loader, asked("", false, nil)); orbital.CodeOf(err) != "no-intent" {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(nowhere); err == nil {
		t.Error("a tree was made")
	}

	// a value that will not do is refused by the Treefile's own types, and
	// the tree is as it was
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
	opened, file, _ = applied(path, true, nil)
	if packagesOf(file) != "a.example/app" || kept(opened) != "" {
		t.Errorf("forgotten: %s, kept %q", packagesOf(file), kept(opened))
	}
	opened.Close()

	// what was kept for a property the Treefile has no more is not used, and
	// is not kept again
	opened, _, _ = applied(path, false, map[string]string{"channel": "beta", "tool": "true"})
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
	opened, file, _ = applied(path, false, nil)
	if packagesOf(file) != "a.example/app" || kept(opened) != "channel:String=beta" {
		t.Errorf("without: %s, kept %q", packagesOf(file), kept(opened))
	}
	opened.Close()

	// A Treefile that imports a file beside it is the tree's intent as any
	// is, and is applied again as it was recorded. But it cannot be
	// evaluated again from what the tree has of it, so it is given no other
	// values without the Treefile itself.
	beside := t.TempDir()
	if err := os.WriteFile(filepath.Join(beside, "names.pkl"), []byte("names = new Listing { \"a.example/app\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	importing := filepath.Join(beside, "Treefile")
	importingText := "amends \"orbital:/treefile.pkl\"\nimport \"names.pkl\"\n\nos = \"linux\"\narch = \"arm64\"\n" +
		"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n    channels { \"stable\" }\n  }\n}\n" +
		"packages = names.names\n"
	if err := os.WriteFile(importing, []byte(importingText), 0o644); err != nil {
		t.Fatal(err)
	}
	opened, file, outcome = applied(importing, false, nil)
	if packagesOf(file) != "a.example/app" || outcome.Intent.Layers[0].Replayable {
		t.Errorf("importing: %s, %+v", packagesOf(file), outcome.Intent.Layers)
	}
	opened.Close()
	opened, file, _ = applied("", false, nil)
	if packagesOf(file) != "a.example/app" {
		t.Errorf("importing, again: %s", packagesOf(file))
	}
	opened.Close()
	if _, _, err := apply("", true, nil); orbital.CodeOf(err) != "not-replayable" {
		t.Errorf("%v", err)
	}

	// and one that takes none leaves the tree keeping none
	opened, _, _ = applied(plain, false, nil)
	if kept(opened) != "" {
		t.Errorf("kept %q", kept(opened))
	}
	if other, _, err := apply(plain, false, map[string]string{"channel": "beta"}); orbital.CodeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
		if other != nil {
			other.Close()
		}
	}
	// An intent that is cleared is none, and the tree is as it was
	// otherwise.
	for index, want := range []bool{true, false} {
		if had, err := opened.ClearIntent(); err != nil || had != want {
			t.Errorf("clear %d: %v %v", index, had, err)
		}
	}
	if intent, err := opened.Intent(); err != nil || intent != nil {
		t.Errorf("%+v %v", intent, err)
	}
	if entries, err := opened.Repositories(); err != nil || len(entries) != 1 {
		t.Errorf("%v %v", entries, err)
	}
	opened.Close()
	if _, _, err := apply("", false, nil); orbital.CodeOf(err) != "no-intent" {
		t.Errorf("%v", err)
	}
}

// A Treefile that is laid over a tree's intent adds to the tree and to its
// intent, and takes nothing away: and the intent, applied with no Treefile,
// is what the tree is made to be exactly. This is the Rust implementation's
// a_treefile_is_laid_over_the_intent_of_a_tree, with the Treefiles
// evaluated: what that holds the tree's packages to needs repositories to
// take them from, and is held in the package engine, by
// TestATreefileIsLaidOverTheIntentOfATree there.
func TestATreefileThatWasEvaluatedIsLaidOverTheIntentOfATree(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	loader := treefile.Loader(ctx)
	open := func(root string) engine.Open {
		return engine.Open{Which: engine.At(root), Clock: func() time.Time { return now }}
	}
	with := func(root string, layer bool, paths ...string) (*engine.Orbital, *engine.Outcome) {
		t.Helper()
		opened, outcome, err := open(root).WithIntent(ctx, loader, asking(layer, false, nil, paths...))
		if err != nil {
			t.Fatal(err)
		}
		return opened, outcome
	}
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	listed := func(opened *engine.Orbital) string {
		t.Helper()
		entries, err := opened.Repositories()
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Repository().String())
		}
		return strings.Join(names, " ")
	}
	modes := func(intent *engine.Intent) string {
		var all []string
		for _, layer := range intent.Layers {
			all = append(all, layer.Mode)
		}
		return strings.Join(all, " ")
	}
	base := write("Treefile", strings.Replace(strings.Replace(plainText, "arch = \"arm64\"\n", "arch = \"arm64\"\nhistory = 7\n", 1),
		"a.example/app", "a.example/lib", 1))

	// the first, applied exactly: the tree is what it says
	opened, outcome := with(root, false, base)
	if !outcome.Change.Exactly() || packagesOf(outcome.Intent.Said) != "a.example/lib" {
		t.Errorf("%+v", outcome)
	}
	// and a repository added by hand, which is no part of the intent
	address, err := repository.ParseAddress("https://r.example/a.example/hand")
	if err != nil {
		t.Fatal(err)
	}
	stable, err := repository.ParseChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	if err := opened.AddRepository(tree.NewTrustEntry(address, stable)); err != nil {
		t.Fatal(err)
	}
	opened.Close()

	// Two laid over it, in order: what they say is added, the later holds
	// where both say, and what they do not say is as it was.
	app := write("App", "amends \"orbital:/treefile.pkl\"\n\nhistory = 3\npackages {\n  \"a.example/app\"\n}\n")
	last := write("Last", "amends \"orbital:/treefile.pkl\"\n\nhistory = 4\nrepositories {\n  new {\n    "+
		"address = \"https://r.example/a.example/main\"\n    channels { \"stable\" }\n    priority = 2\n  }\n}\n")
	opened, outcome = with(root, true, app, last)
	over := outcome.Change.Adding
	if over == nil {
		t.Fatalf("%+v", outcome.Change)
	}
	if packagesOf(over) != "a.example/app" || !over.HasHistory || over.History != 4 {
		t.Errorf("over: %s, %d", packagesOf(over), over.History)
	}
	if said := outcome.Intent.Said; packagesOf(said) != "a.example/lib a.example/app" || !said.HasHistory || said.History != 4 {
		t.Errorf("the intent: %s, %d", packagesOf(said), said.History)
	}
	if modes(outcome.Intent) != "exact layer layer" {
		t.Errorf("modes: %s", modes(outcome.Intent))
	}
	// the tree is given what they say: its own repositories stay, and the
	// one that was said again is as it is said now
	if opened.Tree().Config().History != 4 {
		t.Errorf("history is %d", opened.Tree().Config().History)
	}
	if listed(opened) != "a.example/hand a.example/main" {
		t.Errorf("listed: %s", listed(opened))
	}
	entries, err := opened.Repositories()
	if err != nil || !slices.ContainsFunc(entries, func(entry tree.TrustEntry) bool { return entry.Priority == 2 }) {
		t.Errorf("%+v %v", entries, err)
	}
	// to see what one more would do records nothing
	seen, err := opened.PlanIntent(loader, asking(true, false, nil, app))
	if err != nil || len(seen.Intent.Layers) != 4 {
		t.Errorf("%+v %v", seen, err)
	}
	if intent, err := opened.Intent(); err != nil || intent == nil || len(intent.Layers) != 3 {
		t.Errorf("%+v %v", intent, err)
	}
	opened.Close()

	// The intent, applied with no Treefile, is what the tree is made
	// exactly: what was added by hand is taken away.
	opened, outcome = with(root, false)
	if !outcome.AsRecorded || !outcome.Change.Exactly() || listed(opened) != "a.example/main" {
		t.Errorf("%+v, listed: %s", outcome, listed(opened))
	}
	opened.Close()

	// one laid over a tree for another platform is refused, and nothing is
	// recorded
	other := write("Other", "amends \"orbital:/treefile.pkl\"\n\nos = \"darwin\"\n")
	if _, _, err := open(root).WithIntent(ctx, loader, asking(true, false, nil, other)); orbital.CodeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}
	reader, err := open(root).Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if intent, err := reader.Intent(); err != nil || intent == nil || len(intent.Layers) != 3 {
		t.Errorf("%+v %v", intent, err)
	}
	reader.Close()
	// A Treefile that is applied exactly is the whole of the intent again,
	// in the place of all of it.
	opened, outcome = with(root, false, app)
	if packagesOf(outcome.Intent.Said) != "a.example/app" || len(outcome.Intent.Layers) != 1 || listed(opened) != "" {
		t.Errorf("%+v, listed: %s", outcome.Intent, listed(opened))
	}
	opened.Close()

	// laid over no tree, one makes the tree, and is its intent
	opened, outcome = with(filepath.Join(dir, "fresh"), true, base)
	defer opened.Close()
	if outcome.Intent.Layers[0].Mode != "layer" || listed(opened) != "a.example/main" || opened.Tree().Config().History != 7 {
		t.Errorf("%+v, listed: %s, history %d", outcome.Intent.Layers, listed(opened), opened.Tree().Config().History)
	}
}

// What a Treefile tells a tree, by namespace, is what the tree is told: a
// namespace a Treefile says is its own, and one that none says is left as it
// is. What the machine is is found, and is not set. What the Rust
// implementation's what_a_treefile_tells_a_tree_is_in_its_namespaces holds
// it to, with the Treefiles evaluated.
func TestWhatATreefileThatWasEvaluatedTellsATreeIsInItsNamespaces(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	loader := treefile.Loader(ctx)
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Clock: func() time.Time { return now }}
	}
	write := func(name, config string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		text := "amends \"orbital:/treefile.pkl\"\n\nos = \"linux\"\narch = \"arm64\"\n\nconfig {\n" + config + "}\n"
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	apply := func(layer bool, paths ...string) *engine.Orbital {
		t.Helper()
		opened, _, err := open().WithIntent(ctx, loader, asking(layer, false, nil, paths...))
		if err != nil {
			t.Fatal(err)
		}
		return opened
	}
	settings := func(opened *engine.Orbital) []tree.NamedSetting {
		t.Helper()
		all, err := opened.Settings()
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	// what the tree was told, but for what it is and what the machine is
	holds := func(opened *engine.Orbital, want ...string) {
		t.Helper()
		got := []string{}
		for _, one := range settings(opened) {
			if one.Namespace != tree.TreeNamespace && one.Namespace != tree.SysNamespace {
				got = append(got, one.Namespace+"."+one.Name+":"+one.Kind+"="+one.Value)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("the tree was told %q, want %q", got, want)
		}
	}
	set := func(opened *engine.Orbital, namespace, name, value string) error {
		return opened.Set(namespace, tree.Setting{Name: name, Kind: "String", Value: value})
	}

	base := write("Base", "  [\"app\"] {\n    port = 8443\n    hostnames { \"a.example\" }\n  }\n  [\"logging\"] { level = \"warn\" }\n")
	opened := apply(false, base)
	holds(opened, `app.hostnames:other=["a.example"]`, "app.port:Int=8443", "logging.level:String=warn")
	// set by hand: in a namespace no Treefile says, and in one that one does
	for _, one := range [][3]string{{"mine", "note", "kept"}, {"app", "port", "changed"}, {"app", "more", "by hand"}} {
		if err := set(opened, one[0], one[1], one[2]); err != nil {
			t.Fatal(err)
		}
	}
	opened.Close()

	// Laid over: what it says is added, and is in the place of what was said
	// of the same name. What was set by hand in the namespace stays, since
	// nothing is taken away.
	over := write("Over", "  [\"app\"] { port = 9000 }\n  [\"cache\"] { size = 64 }\n")
	opened = apply(true, over)
	holds(opened, `app.hostnames:other=["a.example"]`, "app.more:String=by hand", "app.port:Int=9000",
		"cache.size:Int=64", "logging.level:String=warn", "mine.note:String=kept")
	opened.Close()

	// The intent again, exactly: each namespace it says is what it says, so
	// what was set by hand in one is gone. The one that no Treefile says is
	// as it was.
	opened = apply(false)
	holds(opened, `app.hostnames:other=["a.example"]`, "app.port:Int=9000",
		"cache.size:Int=64", "logging.level:String=warn", "mine.note:String=kept")
	opened.Close()

	// A Treefile that says fewer: the namespaces the intent said and says no
	// more are left with nothing.
	fewer := write("Fewer", "  [\"app\"] { port = 1 }\n")
	opened = apply(false, fewer)
	holds(opened, "app.port:Int=1", "mine.note:String=kept")

	// what the machine is is there to be read, and is not set
	all := settings(opened)
	var machine []string
	for _, one := range all {
		if one.Namespace == tree.SysNamespace {
			machine = append(machine, one.Name)
		}
	}
	for _, name := range []string{"arch", "cores", "cores_usable", "fqdn", "hostname", "memory", "memory_usable", "os", "os_version"} {
		if !slices.Contains(machine, name) {
			t.Errorf("%s: %q", name, machine)
		}
	}
	if err := set(opened, "sys", "cores", "99"); orbital.CodeOf(err) != "invalid-tree" {
		t.Errorf("sys.cores=99: %v", err)
	}
	if _, err := opened.Unset("sys", "cores"); orbital.CodeOf(err) != "invalid-tree" {
		t.Errorf("unset sys.cores: %v", err)
	}
	// and what was kept under its name by an older orbital is not it
	at := slices.IndexFunc(all, func(one tree.NamedSetting) bool {
		return one.Namespace == tree.SysNamespace && one.Name == "cores"
	})
	if cores, err := strconv.ParseUint(all[at].Value, 10, 64); err != nil || cores < 1 {
		t.Errorf("sys.cores is %q", all[at].Value)
	}
	// a Treefile does not say the tree's own namespaces
	bad := write("Bad", "  [\"sys\"] { cores = 99 }\n")
	opened.Close()
	if _, _, err := open().WithIntent(ctx, loader, asking(false, false, nil, bad)); orbital.CodeOf(err) != "invalid-treefile" {
		t.Errorf("a Treefile that says sys: %v", err)
	}

	// A number that is whole and is no integer is a Float still, and a
	// namespace with nothing said of it is there, with nothing in it.
	kinds := write("Kinds", "  [\"app\"] {\n    whole = 2.0\n    ratio = 0.5\n    debug = false\n    `log-level` = \"info\"\n    unsaid = null\n    `new` = \"n\"\n    hostnames { \"a.example\"; \"b.example\" }\n"+
		"    upstreams = new Mapping { [\"api\"] = new Mapping { [\"weight\"] = 3; [\"url\"] = \"http://10.0.0.5\" } }\n  }\n  [\"empty\"] {}\n")
	file, err := treefile.Load(ctx, kinds)
	if err != nil {
		t.Fatal(err)
	}
	if got := settingsOf(file.Told["app"]); got != `debug:Boolean=false hostnames:other=["a.example","b.example"] log-level:String=info new:String=n ratio:Float=0.5 `+
		`upstreams:other={"api":{"url":"http://10.0.0.5","weight":3}} whole:Float=2.0` {
		t.Errorf("app is told %s", got)
	}
	if empty, said := file.Told["empty"]; !said || len(empty) != 0 || len(file.Told) != 2 {
		t.Errorf("told %+v", file.Told)
	}
	// and what it is written as evaluates to it again
	written := filepath.Join(dir, "Written")
	if err := os.WriteFile(written, []byte(file.Pkl(nil)), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, err := treefile.Load(ctx, written); err != nil || !again.Equal(file) {
		t.Errorf("written as\n%s\nit is %+v: %v", file.Pkl(nil), again, err)
	}
}

// A property says whether it is given when a tree is configured, by being
// marked @Runtime, whatever else it is marked: and one that is sensitive is
// not marked so. And a Treefile says the tree's own templates, each with
// exactly what it says of it.
func TestAPropertyIsMarkedForConfiguringAndATreefileSaysTemplates(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	write := func(name, properties, more string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		text := "extends \"orbital:/treefile.pkl\"\n\nproperties: Given\nclass Given {\n" + properties + "}\n\nos = \"linux\"\narch = \"arm64\"\n" + more
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := write("Treefile", "  /// The port.\n  @Flag { name = \"app-port\" }\n  @Runtime {}\n  port: UInt16 = 8080\n\n"+
		"  /// Whether it is on.\n  @Runtime {}\n  on: Boolean = false\n\n"+
		"  @Sensitive {}\n  token: String?\n\n  @Sensitive { value = false }\n  @Runtime {}\n  shown: String = \"x\"\n\n  channel: String = \"stable\"\n",
		"templates {\n  new {\n    package = \"a.example/app\"\n    name = \"all\"\n    path = \"etc/app/all\"\n    mode = 0o600\n    owner = \"app\"\n    group = \"daemon\"\n    text = \"port <%= cfg.app.port %>\\n\"\n  }\n"+
			"  new { package = \"a.example/app\"; name = \"least\"; text = \"\" }\n"+
			"  when (properties.on) { new { package = \"a.example/app\"; name = \"more\"; text = \"on\" } }\n}\n")
	properties, err := treefile.Properties(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	marked := []string{}
	for _, one := range properties {
		marked = append(marked, fmt.Sprintf("%s runtime=%t sensitive=%t", one.Name, one.Runtime, one.Sensitive))
	}
	want := []string{"app-port runtime=true sensitive=false", "channel runtime=false sensitive=false", "on runtime=true sensitive=false",
		"shown runtime=true sensitive=false", "token runtime=false sensitive=true"}
	if !slices.Equal(marked, want) {
		t.Errorf("marked %q, want %q", marked, want)
	}

	said := func(file *engine.Treefile) []string {
		all := []string{}
		for _, one := range file.Templates {
			mode := "-"
			if one.Mode != nil {
				mode = one.Mode.String()
			}
			all = append(all, fmt.Sprintf("%s %s %q path=%q mode=%s owner=%q group=%q", one.Package, one.Name, one.Text, one.Path, mode, one.Owner, one.Group))
		}
		return all
	}
	file, err := treefile.Load(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	wantTemplates := []string{
		`a.example/app all "port <%= cfg.app.port %>\n" path="etc/app/all" mode=0600 owner="app" group="daemon"`,
		`a.example/app least "" path="" mode=- owner="" group=""`,
	}
	if got := said(file); !slices.Equal(got, wantTemplates) {
		t.Errorf("templates %q, want %q", got, wantTemplates)
	}
	// with a value for a property, the module that amends it says them too
	file, _, files, err := treefile.EvaluateWith(ctx, path, map[string]string{"on": "true"})
	if err != nil || len(files) != 0 {
		t.Fatalf("%v %v", files, err)
	}
	if got := said(file); !slices.Equal(got, append(wantTemplates, `a.example/app more "on" path="" mode=- owner="" group=""`)) {
		t.Errorf("templates %q", got)
	}
	// one that says none has none, and what it is written as says none
	none, err := treefile.Load(ctx, write("None", "", ""))
	if err != nil || len(none.Templates) != 0 || strings.Contains(none.Pkl(nil), "templates") {
		t.Errorf("%+v %v", none, err)
	}

	// a property that is not to be shown is not given when a tree is
	// configured
	both := write("Both", "  @Runtime {}\n  @Sensitive {}\n  token: String?\n", "")
	if _, err := treefile.Properties(ctx, both); orbital.CodeOf(err) != "invalid-treefile" || !strings.Contains(err.Error(), "token is marked both @Runtime and @Sensitive") {
		t.Errorf("%v", err)
	}
	if _, err := treefile.LoadWith(ctx, both, map[string]string{"token": "x"}); orbital.CodeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	// what a template may not be, by the schema: a mode that sets more
	// than permissions, of which 0o1000 is the least
	for _, mode := range []string{"0o1000", "0o4755", "0o10000", "-1"} {
		bad := write("Bad", "", "templates {\n  new { package = \"a.example/app\"; name = \"x\"; text = \"\"; mode = "+mode+" }\n}\n")
		if _, err := treefile.Load(ctx, bad); orbital.CodeOf(err) != "pkl" {
			t.Errorf("a mode of %s: %v", mode, err)
		}
	}
	most := write("Most", "", "templates {\n  new { package = \"a.example/app\"; name = \"x\"; text = \"\"; mode = 0o777 }\n}\n")
	if file, err := treefile.Load(ctx, most); err != nil || len(file.Templates) != 1 || file.Templates[0].Mode == nil || *file.Templates[0].Mode != 0o777 {
		t.Errorf("a mode of 0o777: %+v %v", file, err)
	}
}
