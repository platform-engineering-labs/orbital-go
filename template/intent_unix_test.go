//go:build unix

package template_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/template"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/orbital-go/treefile"
)

// asking is what is asked: Treefiles, or none, with values.
func asking(layer bool, given map[string]string, paths ...string) engine.Asked {
	asked := engine.Asked{Layer: layer, Given: given}
	for _, path := range paths {
		asked.Files = append(asked.Files, engine.NewTreefileAt(path))
	}
	return asked
}

// sameIntent reports whether two intents say the same.
func sameIntent(a, b *engine.Intent) bool {
	return a != nil && b != nil && a.Said.Equal(b.Said) && slices.Equal(a.Properties, b.Properties) &&
		slices.EqualFunc(a.Layers, b.Layers, tree.IntentLayer.Equal)
}

// A tree has templates of its own, which its Treefile says: one in the
// place of a package's of the same name, and one beside them. They are part
// of its intent, and are written when it is configured. It is what the Rust
// implementation's a_tree_has_templates_of_its_own holds it to, with a
// Treefile and templates that Pkl evaluates.
func TestATreeHasTemplatesOfItsOwnThatPklEvaluates(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := newOutside(t)
	withTemplates(remote, "conf@1.0.0", "the package's, for <%= cfg.app.port %>\n")
	remote.publish("grab@1.0.0", func(builder *archive.Builder) {
		if err := builder.FileBytes("etc/conf/limits", "root", "root", 0o644, []byte("another's\n")); err != nil {
			t.Fatal(err)
		}
	})
	loader := treefile.Loader(ctx)
	open := engine.Open{Which: engine.At(root), Remote: remote, Renderer: template.Renderer(ctx), Clock: func() time.Time { return now }}
	read := func(path string) string {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return "<nothing>"
		}
		return string(text)
	}
	put := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// a Treefile with a property, what the tree is told, and templates
	write := func(name, templates string) string {
		return put(name, "extends \"orbital:/treefile.pkl\"\n\nproperties: Given\nclass Given {\n  @Runtime {}\n  port: UInt16 = 8080\n}\n\n"+
			"os = \"linux\"\narch = \"arm64\"\n"+
			"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n    channels { \"stable\" }\n  }\n}\n"+
			"packages {\n  \"a.example/conf\"\n}\n"+
			"config {\n  [\"app\"] { port = properties.port }\n}\n"+
			"templates {\n"+templates+"}\n")
	}
	apply := func(asked engine.Asked) (*engine.Orbital, *engine.Outcome) {
		t.Helper()
		opened, outcome, err := open.WithIntent(ctx, loader, asked)
		if err != nil {
			t.Fatal(err)
		}
		mustGet[*tree.RefreshReport](t)(opened.Refresh())
		mustGet[*engine.Applied](t)(opened.Apply(mustGet[*engine.Proposal](t)(opened.ProposeOutcome(outcome))))
		return opened, outcome
	}
	configure := func(opened *engine.Orbital) []string {
		t.Helper()
		lines := []string{}
		for _, one := range mustGet[[]engine.Written](t)(opened.Configure()) {
			lines = append(lines, one.Name+" "+one.Path)
		}
		return lines
	}
	mode := func(path string) os.FileMode {
		t.Helper()
		return mustGet[os.FileInfo](t)(os.Stat(filepath.Join(root, path))).Mode()
	}

	// One in the place of the package's, given by where its file is, which
	// is beside the Treefile: and one of the tree's alone, which says where
	// it is written.
	if err := os.Mkdir(filepath.Join(dir, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	const ours = "the tree's, for <%= cfg.app.port %> on <%= tree.properties.port %>\n"
	put("templates/server.conf.otpl", ours)
	file := write("Treefile",
		"  new {\n    package = \"a.example/conf\"\n    name = \"server.conf\"\n    source = \"templates/server.conf.otpl\"\n    mode = 0o600\n  }\n"+
			"  new {\n    package = \"a.example/conf\"\n    name = \"limits\"\n    path = \"etc/conf/limits\"\n    text = \"\"\"\n      cores <%= sys.cores_usable %>\n      \"\"\"\n  }\n"+
			"  new {\n    package = \"a.example/absent\"\n    name = \"x\"\n    path = \"etc/x\"\n    text = \"x\"\n  }\n")
	opened, outcome := apply(asking(false, nil, file))
	// they are the intent's, with their text and exactly what each said:
	// and the file that was named is kept with the Treefile, which is
	// evaluated again so
	said := []string{}
	for _, one := range outcome.Intent.Said.Templates {
		mode := "-"
		if one.Mode != nil {
			mode = one.Mode.String()
		}
		said = append(said, fmt.Sprintf("%s %s %q path=%q mode=%s owner=%q group=%q", one.Package, one.Name, one.Text, one.Path, mode, one.Owner, one.Group))
	}
	expect(t, "the templates of the intent", said,
		`a.example/absent x "x" path="etc/x" mode=- owner="" group=""`,
		`a.example/conf limits "cores <%= sys.cores_usable %>" path="etc/conf/limits" mode=- owner="" group=""`,
		`a.example/conf server.conf "the tree's, for <%= cfg.app.port %> on <%= tree.properties.port %>\n" path="" mode=0600 owner="" group=""`)
	if layer := outcome.Intent.Layers[0]; !layer.Replayable || len(layer.Files) != 1 || layer.Files[0] != (tree.IntentFile{Path: "templates/server.conf.otpl", Text: ours}) {
		t.Errorf("the Treefile was recorded as %+v", layer)
	}
	if recorded := mustGet[*engine.Intent](t)(opened.Intent()); !sameIntent(recorded, outcome.Intent) {
		t.Errorf("the intent recorded is %+v", recorded)
	}
	// applying wrote nothing of them
	if read("etc/conf/server.conf") != "<nothing>" {
		t.Error("applying wrote what a template writes")
	}

	// Configured: the tree's is written in the place of the package's,
	// where the package says and as the tree says, and the tree's own where
	// it says. The package's other is the package's still.
	expect(t, "written", configure(opened), "limits etc/conf/limits", "machine etc/conf/machine", "server.conf etc/conf/server.conf")
	if read("etc/conf/server.conf") != "the tree's, for 8080 on 8080\n" || !strings.HasPrefix(read("etc/conf/limits"), "cores ") ||
		!strings.HasPrefix(read("etc/conf/machine"), "a.example/conf 1.0.0") {
		t.Errorf("configured: %q %q %q", read("etc/conf/server.conf"), read("etc/conf/limits"), read("etc/conf/machine"))
	}
	if mode("etc/conf/server.conf") != 0o600 || mode("etc/conf/limits") != 0o644 {
		t.Errorf("the modes are %v and %v", mode("etc/conf/server.conf"), mode("etc/conf/limits"))
	}
	// where the tree's own wrote is the package's, and no other's
	grab := engine.Package(mustGet[orbital.Request](t)(orbital.ParseRequest("a.example/grab")))
	if _, err := opened.Install(grab); codeOf(err) != "clash" {
		t.Errorf("a package with a file where the tree's own wrote: %v", err)
	}

	// What is written out of the intent says them, with their text, and
	// applied it is the same intent.
	intent := mustGet[*engine.Intent](t)(opened.Intent())
	shown := put("Shown", intent.Said.Pkl(intent.Properties))
	same := mustGet[*engine.Outcome](t)(opened.PlanIntent(loader, asking(false, nil, shown)))
	if !same.Intent.Said.Equal(intent.Said) {
		t.Errorf("what was written out is read back as %+v, from\n%s", same.Intent.Said, intent.Said.Pkl(intent.Properties))
	}
	opened.Close()

	// With the file that was named gone from beside the Treefile, the
	// Treefile is evaluated again all the same, from what the tree kept:
	// and a property that is given changes what is written.
	if err := os.RemoveAll(filepath.Join(dir, "templates")); err != nil {
		t.Fatal(err)
	}
	opened, outcome = apply(asking(false, map[string]string{"port": "9000"}))
	if outcome.AsRecorded {
		t.Error("the intent was not evaluated again")
	}
	configure(opened)
	if read("etc/conf/server.conf") != "the tree's, for 9000 on 9000\n" {
		t.Errorf("given a port: %q", read("etc/conf/server.conf"))
	}
	opened.Close()

	// Laid over: one of the same package and name is in the place of the
	// one that was said, whole.
	over := write("Over", "  new {\n    package = \"a.example/conf\"\n    name = \"limits\"\n    path = \"etc/conf/bounds\"\n    text = \"laid over\\n\"\n  }\n")
	opened, _ = apply(asking(true, nil, over))
	configure(opened)
	// what it wrote before and writes no more is gone: and what the
	// property was given is what it is still
	if read("etc/conf/bounds") != "laid over\n" || read("etc/conf/limits") != "<nothing>" || read("etc/conf/server.conf") != "the tree's, for 9000 on 9000\n" {
		t.Errorf("laid over: %q %q %q", read("etc/conf/bounds"), read("etc/conf/limits"), read("etc/conf/server.conf"))
	}
	// and the path it left is another's to have
	mustGet[*engine.Applied](t)(opened.Install(grab))
	opened.Close()

	// A Treefile that says none: the package's own are written, and what
	// the tree's wrote is gone.
	opened, _ = apply(asking(false, nil, write("Plain", "")))
	configure(opened)
	if read("etc/conf/server.conf") != "the package's, for 9000\n" || read("etc/conf/bounds") != "<nothing>" || mode("etc/conf/server.conf") != 0o640 {
		t.Errorf("with none of its own: %q %q %v", read("etc/conf/server.conf"), read("etc/conf/bounds"), mode("etc/conf/server.conf"))
	}
	opened.Close()

	// What a Treefile may not say of one
	for _, templates := range []string{
		// neither its text nor where it is, and both
		"  new { package = \"a.example/conf\"; name = \"x\" }\n",
		"  new { package = \"a.example/conf\"; name = \"x\"; text = \"a\"; source = \"b\" }\n",
		// a file that is not beside the Treefile, and one that is not there
		"  new { package = \"a.example/conf\"; name = \"x\"; source = \"../x.otpl\" }\n",
		"  new { package = \"a.example/conf\"; name = \"x\"; source = \"/etc/hosts\" }\n",
		"  new { package = \"a.example/conf\"; name = \"x\"; source = \"none.otpl\" }\n",
		// a package without its publisher, a name that is none, and one twice
		"  new { package = \"conf\"; name = \"x\"; text = \"a\" }\n",
		"  new { package = \"a.example/conf\"; name = \"a name\"; text = \"a\" }\n",
		"  new { package = \"a.example/conf\"; name = \"x\"; text = \"a\" }\n  new { package = \"a.example/conf\"; name = \"x\"; text = \"b\" }\n",
	} {
		if _, _, err := open.WithIntent(ctx, loader, asking(false, nil, write("Bad", templates))); codeOf(err) != "invalid-treefile" {
			t.Errorf("%s: %v", templates, err)
		}
	}
	// A template of the tree's own does not write over what its package
	// has, nor where another of the package's templates writes: found
	// before anything is written or recorded.
	for _, c := range [][2]string{
		{"bin/conf", "its package has a File at bin/conf"},
		{"share/conf/machine.otpl", "its package has a File"},
		{"bin/conf/beneath", "its package has a File at bin/conf"},
		{"share/conf", "its package has a File at share/conf/"},
		{"etc/conf/machine", "two templates of its package write it"},
	} {
		opened, _ = apply(asking(false, nil, write("Over", "  new { package = \"a.example/conf\"; name = \"mine\"; path = \""+c[0]+"\"; text = \"mine\" }\n")))
		state := mustGet[*tree.State](t)(opened.Tree().State())
		rows := mustGet[[]tree.Rendered](t)(state.Rendered())
		state.Close()
		if _, err := opened.Configure(); codeOf(err) != "invalid-tree" || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: %v", c[0], err)
		}
		state = mustGet[*tree.State](t)(opened.Tree().State())
		after := mustGet[[]tree.Rendered](t)(state.Rendered())
		state.Close()
		if read("bin/conf") != "conf 1.0.0" || !slices.Equal(after, rows) {
			t.Errorf("%s: something was written or recorded: %q", c[0], read("bin/conf"))
		}
		if issues := mustGet[[]tree.Issue](t)(opened.Verify()); len(issues) != 0 {
			t.Errorf("%s: %v", c[0], issues)
		}
		opened.Close()
	}
	// A symbolic link above where one is written is not followed: where it
	// leads may be outside the tree.
	elsewhere := filepath.Join(dir, "elsewhere")
	if err := os.Mkdir(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	opened, _ = apply(asking(false, nil, write("Through", "  new { package = \"a.example/conf\"; name = \"mine\"; path = \"out/escaped\"; text = \"mine\" }\n")))
	if _, err := opened.Configure(); codeOf(err) != "invalid-tree" || !strings.Contains(err.Error(), "is a symbolic link") {
		t.Errorf("a symbolic link above where one is written: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(elsewhere, "escaped")); err == nil {
		t.Error("something was written outside the tree")
	}
	if err := os.Remove(filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	opened.Close()

	// Two packages' templates do not write one path: found of them
	// together, before either is written.
	opened, _ = apply(asking(false, nil, write("None", "")))
	mustGet[[]engine.Written](t)(opened.Configure())
	opened.Close()
	opened, _ = apply(asking(false, nil, write("Shared", "  new { package = \"a.example/conf\"; name = \"mine\"; path = \"etc/shared\"; text = \"conf's\" }\n  new { package = \"a.example/grab\"; name = \"mine\"; path = \"etc/shared\"; text = \"grab's\" }\n")))
	mustGet[*engine.Applied](t)(opened.Install(grab))
	rendered := func() []tree.Rendered {
		t.Helper()
		state := mustGet[*tree.State](t)(opened.Tree().State())
		defer state.Close()
		return mustGet[[]tree.Rendered](t)(state.Rendered())
	}
	rows := rendered()
	if _, err := opened.Configure(); codeOf(err) != "invalid-tree" || !strings.Contains(err.Error(), "templates of a.example/conf and of a.example/grab both write it") {
		t.Errorf("two packages' templates that write one path: %v", err)
	}
	if read("etc/shared") != "<nothing>" || !slices.Equal(rendered(), rows) {
		t.Errorf("something was written or recorded: %q", read("etc/shared"))
	}
	// nor with a property given: what the tree keeps is what it kept
	was := mustGet[*engine.Intent](t)(opened.Intent())
	keptBefore := mustGet[[]tree.Setting](t)(opened.Properties())
	if _, err := opened.ConfigureGiven(loader, map[string]string{"port": "7000"}); codeOf(err) != "invalid-tree" || !strings.Contains(err.Error(), "both write it") {
		t.Errorf("with a property given: %v", err)
	}
	if now := mustGet[*engine.Intent](t)(opened.Intent()); !sameIntent(now, was) || !slices.Equal(mustGet[[]tree.Setting](t)(opened.Properties()), keptBefore) ||
		read("etc/shared") != "<nothing>" || !slices.Equal(rendered(), rows) {
		t.Errorf("what was given was kept, or something written: %v", mustGet[[]tree.Setting](t)(opened.Properties()))
	}
	opened.Close()

	// It does not set the bits that make what is written run as its owner.
	high := write("High", "  new { package = \"a.example/conf\"; name = \"x\"; path = \"etc/x\"; text = \"a\"; mode = 0o4755 }\n")
	if _, _, err := open.WithIntent(ctx, loader, asking(false, nil, high)); codeOf(err) != "pkl" {
		t.Errorf("a mode with more than its permissions: %v", err)
	}
	// A file that is recorded of a Treefile at a place that is not beside
	// it is not written: a database is not taken at its word.
	reader := mustGet[*engine.Orbital](t)(open.Open(ctx))
	kept := mustGet[*engine.Intent](t)(reader.Intent())
	reader.Close()
	for _, outside := range []string{"../escaped", "/tmp/escaped", "a/../../escaped", ""} {
		kept.Layers[0].Files = []tree.IntentFile{{Path: outside, Text: "text"}}
		if _, err := engine.IntentProperties(loader, kept); codeOf(err) != "invalid-tree" {
			t.Errorf("a file kept at %q: %v", outside, err)
		}
	}

	// One of the tree's alone that does not say where it is written is
	// found when the tree is configured, since which the package has is
	// known then.
	opened, _ = apply(asking(false, nil, write("Nowhere", "  new { package = \"a.example/conf\"; name = \"nowhere\"; text = \"a\" }\n")))
	defer opened.Close()
	if _, err := opened.Configure(); codeOf(err) != "invalid-treefile" || !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("one that does not say where it is written: %v", err)
	}
}

// A property that is marked for it is given when a tree is configured: the
// tree's Treefiles are evaluated again, and only what the tree is told and
// its templates are taken of what they then say. It is what the Rust
// implementation's a_property_is_given_when_a_tree_is_configured holds it
// to, with a Treefile and templates that Pkl evaluates.
func TestAPropertyThatPklHoldsToItsTypeIsGivenWhenATreeIsConfigured(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := newOutside(t)
	remote.publish("tool@1.0.0", nil)
	withTemplates(remote, "conf@1.0.0", "listen <%= cfg.app.port %>; # <%= tree.properties.port %>\n")
	loader := treefile.Loader(ctx)
	open := engine.Open{Which: engine.At(root), Remote: remote, Renderer: template.Renderer(ctx), Clock: func() time.Time { return now }}
	read := func(path string) string {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return "<nothing>"
		}
		return string(text)
	}
	file := filepath.Join(dir, "Treefile")
	if err := os.WriteFile(file, []byte("extends \"orbital:/treefile.pkl\"\n\nproperties: Given\nclass Given {\n  "+
		"channel: \"stable\"|\"beta\" = \"stable\"\n  "+
		"@Runtime {}\n  port: UInt16 = 8080\n  "+
		"@Runtime {}\n  tool: Boolean = false\n}\n\n"+
		"os = \"linux\"\narch = \"arm64\"\n"+
		"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n    channels { properties.channel }\n  }\n}\n"+
		"packages {\n  \"a.example/conf\"\n  when (properties.tool) { \"a.example/tool\" }\n}\n"+
		"config {\n  [\"app\"] { port = properties.port }\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// which of them are given when it is configured is said of them
	marked := []string{}
	for _, one := range mustGet[[]engine.Property](t)(treefile.Properties(ctx, file)) {
		marked = append(marked, fmt.Sprintf("%s:%t", one.Name, one.Runtime))
	}
	expect(t, "marked", marked, "channel:false", "port:true", "tool:true")

	opened, outcome, err := open.WithIntent(ctx, loader, asking(false, nil, file))
	if err != nil {
		t.Fatal(err)
	}
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	mustGet[*engine.Applied](t)(opened.Apply(mustGet[*engine.Proposal](t)(opened.ProposeOutcome(outcome))))
	mustGet[[]engine.Written](t)(opened.Configure())
	if read("etc/conf/server.conf") != "listen 8080; # 8080\n" {
		t.Errorf("configured: %q", read("etc/conf/server.conf"))
	}
	before := mustGet[*engine.Intent](t)(opened.Intent())

	// to see what one would do records nothing, and writes nothing
	would := mustGet[[]engine.Written](t)(opened.PlanConfigureGiven(loader, map[string]string{"port": "9000"}))
	if !slices.ContainsFunc(would, func(one engine.Written) bool { return one.Name == "server.conf" && one.Changed }) {
		t.Errorf("would be written: %+v", would)
	}
	if now := mustGet[*engine.Intent](t)(opened.Intent()); !sameIntent(now, before) || read("etc/conf/server.conf") != "listen 8080; # 8080\n" {
		t.Errorf("planning recorded or wrote something: %q", read("etc/conf/server.conf"))
	}

	// Given, it is what the tree is told, what the property came to, and
	// what is kept of what was given: and what is written.
	mustGet[[]engine.Written](t)(opened.ConfigureGiven(loader, map[string]string{"port": "9000"}))
	if read("etc/conf/server.conf") != "listen 9000; # 9000\n" {
		t.Errorf("given a port: %q", read("etc/conf/server.conf"))
	}
	told := func(opened *engine.Orbital) []string {
		t.Helper()
		said := []string{}
		for _, one := range mustGet[[]tree.NamedSetting](t)(opened.Settings()) {
			if one.Namespace == "app" || one.Namespace == "properties" {
				said = append(said, one.Namespace+"."+one.Name+"="+one.Value)
			}
		}
		return said
	}
	expect(t, "told", told(opened), "app.port=9000", "properties.port=9000")
	after := mustGet[*engine.Intent](t)(opened.Intent())
	if !slices.Equal(after.Said.Packages, before.Said.Packages) || !slices.EqualFunc(after.Layers, before.Layers, tree.IntentLayer.Equal) ||
		!slices.ContainsFunc(after.Properties, func(one tree.Setting) bool { return one.Name == "port" && one.Value == "9000" }) {
		t.Errorf("the intent after: %+v %+v", after.Said, after.Properties)
	}
	// configured again with none given, it is what was given
	mustGet[[]engine.Written](t)(opened.Configure())
	if read("etc/conf/server.conf") != "listen 9000; # 9000\n" {
		t.Errorf("configured again: %q", read("etc/conf/server.conf"))
	}

	// What is not given when a tree is configured is refused: a property
	// that is not marked, a name that is none, a value that will not do,
	// and one that would change more than what the tree is told. Nothing is
	// recorded or written of any.
	for _, c := range [][4]string{
		{"channel", "beta", "invalid-treefile", "not marked @Runtime"},
		{"prot", "1", "invalid-treefile", "no property prot"},
		{"port", "70000", "pkl", "port"},
		{"port", "1 + 1", "invalid-treefile", "port"},
		{"tool", "true", "invalid-treefile", "would change the packages"},
	} {
		given := map[string]string{c[0]: c[1]}
		if _, err := opened.ConfigureGiven(loader, given); codeOf(err) != c[2] || !strings.Contains(err.Error(), c[3]) {
			t.Errorf("%s=%s: %v", c[0], c[1], err)
		}
		if _, err := opened.PlanConfigureGiven(loader, given); codeOf(err) != c[2] {
			t.Errorf("planning with %s=%s: %v", c[0], c[1], err)
		}
	}
	if now := mustGet[*engine.Intent](t)(opened.Intent()); !sameIntent(now, after) || read("etc/conf/server.conf") != "listen 9000; # 9000\n" {
		t.Errorf("what was refused recorded or wrote something: %q", read("etc/conf/server.conf"))
	}
	expect(t, "told", told(opened), "app.port=9000", "properties.port=9000")

	// Where what is written cannot be, nothing is recorded of what was
	// given either: the tree is as it was.
	if err := os.Remove(filepath.Join(root, "etc/conf/server.conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "etc/conf/server.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.ConfigureGiven(loader, map[string]string{"port": "7000"}); codeOf(err) != "invalid-tree" {
		t.Errorf("a directory where a template writes: %v", err)
	}
	if now := mustGet[*engine.Intent](t)(opened.Intent()); !sameIntent(now, after) {
		t.Error("what was given was recorded though nothing could be written")
	}
	expect(t, "told", told(opened), "app.port=9000", "properties.port=9000")
	if err := os.Remove(filepath.Join(root, "etc/conf/server.conf")); err != nil {
		t.Fatal(err)
	}
	mustGet[[]engine.Written](t)(opened.Configure())
	opened.Close()

	// applying gives every property still, and what was given when it was
	// configured is what it has where it is given nothing
	opened, outcome, err = open.WithIntent(ctx, loader, asking(false, map[string]string{"tool": "true"}, file))
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if len(outcome.Intent.Said.Packages) != 2 || told(opened)[0] != "app.port=9000" {
		t.Errorf("applied again: %v %v", outcome.Intent.Said.Packages, told(opened))
	}

	// with no intent there is no property to give
	if had, err := opened.ClearIntent(); err != nil || !had {
		t.Fatalf("%v %v", had, err)
	}
	if _, err := opened.ConfigureGiven(loader, map[string]string{"port": "1"}); codeOf(err) != "no-intent" {
		t.Errorf("with no intent: %v", err)
	}
}
