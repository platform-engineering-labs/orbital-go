//go:build unix

package engine_test

import (
	"bytes"
	"encoding/json"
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
)

// bySaid is a loader that evaluates no Pkl. A Treefile is JSON: what it
// evaluates to, and beside that
//
//   - takes, the properties it takes, each by its name: its kind, its
//     default, and whether it is sensitive. One named history is how many
//     transactions keep what they removed, where it has a value.
//   - adds, for a property that is true, a package that is listed then.
//   - imports, the name of a file beside it whose packages are its own, as
//     a Treefile that imports is.
//
// A template it gives by where its file is is read from beside it, as one
// is for any loader.
//
// That a Treefile is evaluated with Pkl is tested in the package treefile.
type bySaid struct{}

type takenBySaid struct {
	Kind      string  `json:"kind"`
	Default   *string `json:"default"`
	Sensitive bool    `json:"sensitive"`
	// Runtime is whether it may be given when a tree is configured.
	Runtime bool `json:"runtime"`
	// Tells is the setting the tree is told what it came to as, as
	// namespace.name, for one that is an integer.
	Tells string `json:"tells"`
	// Most is the most an integer may be, where its type says.
	Most *int64 `json:"most"`
}

func (bySaid) read(path string) (map[string]any, map[string]takenBySaid, map[string]string, error) {
	failed := func(err error) (map[string]any, map[string]takenBySaid, map[string]string, error) {
		return nil, nil, nil, &orbital.Error{Code: orbital.CodePkl, Message: err.Error()}
	}
	decoded := func(path string) (map[string]any, error) {
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(text))
		decoder.UseNumber()
		var said map[string]any
		return said, decoder.Decode(&said)
	}
	said, err := decoded(path)
	if err != nil {
		return failed(err)
	}
	again := func(name string, to any) {
		text, _ := json.Marshal(said[name])
		json.Unmarshal(text, to)
		delete(said, name)
	}
	takes, adds := map[string]takenBySaid{}, map[string]string{}
	again("takes", &takes)
	again("adds", &adds)
	if name, imports := said["imports"].(string); imports {
		delete(said, "imports")
		beside, err := decoded(filepath.Join(filepath.Dir(path), name))
		if err != nil {
			return failed(err)
		}
		said["packages"] = beside["packages"]
	}
	return said, takes, adds, nil
}

func (l bySaid) Properties(path string) ([]engine.Property, error) {
	_, takes, _, err := l.read(path)
	if err != nil {
		return nil, err
	}
	properties := []engine.Property{}
	for name, one := range takes {
		property := engine.Property{Name: name, Member: name, Kind: engine.PropertyKind(one.Kind), Sensitive: one.Sensitive, Runtime: one.Runtime}
		if one.Default != nil {
			property.Default, property.HasDefault = *one.Default, true
		}
		properties = append(properties, property)
	}
	slices.SortFunc(properties, func(a, b engine.Property) int { return strings.Compare(a.Name, b.Name) })
	return properties, nil
}

func (l bySaid) LoadWith(path string, values map[string]string) (*engine.Treefile, error) {
	file, _, _, err := l.EvaluateWith(path, values)
	return file, err
}

func (l bySaid) EvaluateWith(path string, values map[string]string) (*engine.Treefile, map[string]any, []tree.IntentFile, error) {
	said, takes, adds, err := l.read(path)
	if err != nil {
		return nil, nil, nil, err
	}
	properties, err := l.Properties(path)
	if err != nil {
		return nil, nil, nil, err
	}
	for name := range values {
		if _, has := takes[name]; !has {
			return nil, nil, nil, engine.UnknownProperty(name, properties)
		}
	}
	cameTo := map[string]any{}
	for _, property := range properties {
		value, has := values[property.Name]
		if !has {
			value, has = property.Default, property.HasDefault
		}
		if !has {
			continue
		}
		if _, err := property.Literal(value); err != nil {
			return nil, nil, nil, err
		}
		// a value its type does not take is what Pkl would refuse
		if most := takes[property.Name].Most; most != nil {
			if number, err := strconv.ParseInt(value, 10, 64); err != nil || number > *most {
				return nil, nil, nil, &orbital.Error{Code: orbital.CodePkl, Message: "the Treefile cannot be evaluated: " + property.Name + " is " + value}
			}
		}
		if tells := takes[property.Name].Tells; tells != "" {
			namespace, name, _ := strings.Cut(tells, ".")
			config, _ := said["config"].(map[string]any)
			if config == nil {
				config = map[string]any{}
			}
			within, _ := config[namespace].(map[string]any)
			if within == nil {
				within = map[string]any{}
			}
			within[name] = json.Number(value)
			config[namespace], said["config"] = within, config
		}
		switch property.Kind {
		case engine.PropertyBoolean:
			cameTo[property.Name] = value == "true"
		case engine.PropertyInt, engine.PropertyFloat:
			cameTo[property.Name] = json.Number(value)
		default:
			cameTo[property.Name] = value
		}
		if property.Name == "history" {
			said["history"] = json.Number(value)
		}
		if adds[property.Name] != "" && value == "true" {
			listed, _ := said["packages"].([]any)
			said["packages"] = append(listed, adds[property.Name])
		}
	}
	if len(takes) > 0 {
		said["properties"] = cameTo
	}
	return engine.TreefileBeside(said, filepath.Dir(path))
}

// saidIn writes a Treefile for [bySaid] at name in dir, and returns where it
// is.
func saidIn(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func packagesOf(file *engine.Treefile) []string {
	names := []string{}
	for _, request := range file.Packages {
		names = append(names, request.String())
	}
	return names
}

func settingsOf(all []tree.Setting) []string {
	said := []string{}
	for _, one := range all {
		said = append(said, one.Name+":"+one.Kind+"="+one.Value)
	}
	return said
}

// asking is what is asked: Treefiles, or none, with values.
func asking(layer, forget bool, given map[string]string, paths ...string) engine.Asked {
	asked := engine.Asked{Layer: layer, Given: given, Forget: forget}
	for _, path := range paths {
		asked.Files = append(asked.Files, engine.NewTreefileAt(path))
	}
	return asked
}

const mainRepository = `"repositories": [{"address": "https://r.example/a.example/main", "channels": ["stable"]}]`

// A tree records its intent, and the Treefiles it is from as they were
// written: with none given it is made what its intent says, and with values
// its Treefiles are evaluated again. What the Rust implementation's
// a_treefile_is_given_properties_and_the_tree_keeps_them holds it to that
// needs no Pkl: the rest is in the package treefile.
func TestATreeRecordsItsIntentAndAppliesItAgain(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Clock: func() time.Time { return refreshNow }}
	}
	apply := func(forget bool, given map[string]string, paths ...string) (*engine.Orbital, *engine.Outcome, error) {
		return open().WithIntent(t.Context(), bySaid{}, asking(false, forget, given, paths...))
	}
	applied := func(forget bool, given map[string]string, paths ...string) (*engine.Orbital, *engine.Outcome) {
		t.Helper()
		opened, outcome, err := apply(forget, given, paths...)
		if err != nil {
			t.Fatal(err)
		}
		return opened, outcome
	}
	kept := func(opened *engine.Orbital) []string {
		t.Helper()
		return settingsOf(mustGet[[]tree.Setting](t)(opened.Properties()))
	}
	intentOf := func(opened *engine.Orbital) *engine.Intent {
		t.Helper()
		intent := mustGet[*engine.Intent](t)(opened.Intent())
		if intent == nil {
			t.Fatal("the tree has no intent")
		}
		return intent
	}
	text := `{"os": "linux", "arch": "arm64", ` + mainRepository + `, "packages": ["a.example/app"],
		"takes": {
			"channel": {"kind": "String", "default": "stable"},
			"history": {"kind": "Int", "default": "5"},
			"ratio": {"kind": "Float", "default": "2"},
			"token": {"kind": "String", "sensitive": true},
			"tool": {"kind": "Boolean", "default": "false"}
		},
		"adds": {"tool": "a.example/tool"}}`
	path := saidIn(t, dir, "Treefile", text)

	// with none given, and no tree to have an intent, there is none: and no
	// tree is made
	if _, _, err := apply(false, nil); codeOf(err) != "no-intent" {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(root); err == nil {
		t.Fatal("a tree was made")
	}

	// a Treefile is not evaluated with nothing to evaluate it
	if _, err := engine.WorkOut(nil, nil, nil, asking(false, false, nil, path), ""); codeOf(err) != "invalid-request" {
		t.Errorf("%v", err)
	}

	// with nothing given it is its defaults, and the tree keeps nothing: but
	// what each property came to is in its intent
	opened, outcome := applied(false, nil, path)
	expect(t, "packages", packagesOf(outcome.Intent.Said), "a.example/app")
	if !outcome.Intent.Said.HasHistory || outcome.Intent.Said.History != 5 || !outcome.Change.Exactly() || outcome.AsRecorded {
		t.Errorf("%+v", outcome)
	}
	expect(t, "kept", kept(opened))
	expect(t, "came to", settingsOf(intentOf(opened).Properties),
		"channel:String=stable", "history:Int=5", "ratio:Float=2.0", "tool:Boolean=false")
	opened.Close()

	// what is given is what it says, and is kept: but for what is sensitive
	opened, outcome = applied(false, map[string]string{"tool": "true", "history": "9", "token": "s3cr3t"}, path)
	expect(t, "packages", packagesOf(outcome.Intent.Said), "a.example/app", "a.example/tool")
	expect(t, "kept", kept(opened), "history:Int=9", "tool:Boolean=true")
	expect(t, "came to", settingsOf(intentOf(opened).Properties),
		"channel:String=stable", "history:Int=9", "ratio:Float=2.0", "tool:Boolean=true")
	if history := opened.Tree().Config().History; history != 9 {
		t.Errorf("history is %d", history)
	}
	// to see what applying would do keeps nothing
	seen := mustGet[*engine.Outcome](t)(opened.PlanIntent(bySaid{}, asking(false, false, map[string]string{"history": "2"}, path)))
	if seen.Intent.Said.History != 2 || intentOf(opened).Said.History != 9 {
		t.Errorf("%+v", seen.Intent.Said)
	}
	expect(t, "kept", kept(opened), "history:Int=9", "tool:Boolean=true")
	opened.Close()

	// The tree has its intent, and the Treefile it is from as it was
	// written: with none given, the tree is made what its intent says, and
	// nothing is evaluated, whatever became of the file.
	if err := os.WriteFile(path, []byte("not a Treefile"), 0o644); err != nil {
		t.Fatal(err)
	}
	opened, outcome = applied(false, nil)
	if !outcome.AsRecorded || !outcome.Change.Exactly() {
		t.Errorf("%+v", outcome)
	}
	expect(t, "packages", packagesOf(outcome.Intent.Said), "a.example/app", "a.example/tool")
	if layers := outcome.Intent.Layers; len(layers) != 1 || !layers[0].Equal(tree.IntentLayer{
		Mode: "exact", Origin: path, Applied: "2026-12-22T00:00:00Z", Source: text, Replayable: true,
	}) {
		t.Errorf("%+v", layers)
	}
	if _, err := os.Stat(filepath.Join(root, ".ops", "Treefile")); err == nil {
		t.Error("the tree keeps a Treefile")
	}
	// With none given and a value, the Treefile the intent is from is
	// evaluated again with it: to see what that would do
	seen = mustGet[*engine.Outcome](t)(opened.PlanIntent(bySaid{}, asking(false, false, map[string]string{"tool": "false"})))
	if seen.AsRecorded {
		t.Error("nothing was evaluated")
	}
	expect(t, "packages", packagesOf(seen.Intent.Said), "a.example/app")
	expect(t, "packages", packagesOf(intentOf(opened).Said), "a.example/app", "a.example/tool")
	opened.Close()
	// and to do it, which is the intent from then on
	opened, outcome = applied(false, map[string]string{"tool": "false"})
	expect(t, "packages", packagesOf(outcome.Intent.Said), "a.example/app")
	expect(t, "kept", kept(opened), "history:Int=9", "tool:Boolean=false")
	if !intentOf(opened).Said.Equal(outcome.Intent.Said) || len(intentOf(opened).Layers) != 1 {
		t.Errorf("%+v", intentOf(opened))
	}
	if properties := engine.RecordedProperties(bySaid{}, root); len(properties) != 5 || properties[0].Name != "channel" {
		t.Errorf("%+v", properties)
	}
	opened.Close()
	// a name that is no property of a Treefile of the intent is refused
	if _, _, err := apply(false, map[string]string{"chanel": "beta"}); codeOf(err) != "invalid-treefile" ||
		!strings.Contains(err.Error(), "it has channel, history, ratio, token, tool") {
		t.Errorf("%v", err)
	}
	// with what was kept forgotten, it is its defaults again
	opened, outcome = applied(true, nil)
	if outcome.Intent.Said.History != 5 {
		t.Errorf("%+v", outcome.Intent.Said)
	}
	expect(t, "kept", kept(opened))
	opened.Close()

	// A Treefile that imports a file beside it is the tree's intent as any
	// is, and is applied again as it was recorded. But it cannot be
	// evaluated again from what the tree has of it, so it is given no other
	// values without the Treefile itself.
	saidIn(t, dir, "names", `{"packages": ["a.example/lib"]}`)
	importing := saidIn(t, dir, "Importing", `{"os": "linux", "arch": "arm64", "imports": "names"}`)
	opened, outcome = applied(false, nil, importing)
	expect(t, "packages", packagesOf(outcome.Intent.Said), "a.example/lib")
	if outcome.Intent.Layers[0].Replayable {
		t.Error("a Treefile that imports can be evaluated again")
	}
	opened.Close()
	opened, outcome = applied(false, nil)
	expect(t, "packages", packagesOf(outcome.Intent.Said), "a.example/lib")
	opened.Close()
	if _, _, err := apply(true, nil); codeOf(err) != "not-replayable" {
		t.Errorf("%v", err)
	}
	if properties := engine.RecordedProperties(bySaid{}, root); len(properties) != 0 {
		t.Errorf("%+v", properties)
	}

	// and one that takes none leaves the tree keeping none
	plain := saidIn(t, dir, "Plain", `{"os": "linux", "arch": "arm64", `+mainRepository+`}`)
	opened, _ = applied(false, nil, plain)
	expect(t, "kept", kept(opened))
	if _, _, err := apply(false, map[string]string{"channel": "beta"}, plain); codeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	// a tree that was opened to read records nothing
	reader := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	if err := reader.RecordIntent(outcome); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	if _, err := reader.ClearIntent(); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	reader.Close()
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
	expect(t, "listed", listedIn(t, opened), "a.example/main")
	opened.Close()
	if _, _, err := apply(false, nil); codeOf(err) != "no-intent" {
		t.Errorf("%v", err)
	}
}

// A Treefile that is laid over a tree's intent adds to the tree and to its
// intent, and takes nothing away: and the intent, applied with no Treefile,
// is what the tree is made to be exactly. What the Rust implementation's
// test of the same name holds it to, with no Pkl evaluated.
func TestATreefileIsLaidOverTheIntentOfATree(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := publisherOnly(t)
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Remote: remote, Clock: func() time.Time { return refreshNow }}
	}
	with := func(open engine.Open, layer bool, paths ...string) (*engine.Orbital, *engine.Outcome) {
		t.Helper()
		opened, outcome, err := open.WithIntent(t.Context(), bySaid{}, asking(layer, false, nil, paths...))
		if err != nil {
			t.Fatal(err)
		}
		return opened, outcome
	}
	proposed := func(opened *engine.Orbital, outcome *engine.Outcome) *engine.Proposal {
		t.Helper()
		return mustGet[*engine.Proposal](t)(opened.ProposeOutcome(outcome))
	}
	base := saidIn(t, dir, "Treefile", `{"os": "linux", "arch": "arm64", "history": 7, `+mainRepository+`, "packages": ["a.example/lib"]}`)

	// the first, applied exactly: the tree is what it says
	opened, outcome := with(open(), false, base)
	if !outcome.Change.Exactly() {
		t.Errorf("%+v", outcome.Change)
	}
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	mustGet[*engine.Applied](t)(opened.Apply(proposed(opened, outcome)))
	expect(t, "installed", installedOf(t, opened.Tree()), "lib@1.0.0!")
	// and something installed by hand, which is no part of the intent
	mustGet[*engine.Applied](t)(opened.Install(engine.Package(requestOf(t, "a.example/tool"))))
	address := mustGet[repository.Address](t)(repository.ParseAddress("https://r.example/a.example/hand"))
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	if err := opened.AddRepository(tree.NewTrustEntry(address, stable)); err != nil {
		t.Fatal(err)
	}
	opened.Close()

	// Two laid over it, in order: what they say is added, the later holds
	// where both say, and what they do not say is as it was.
	app := saidIn(t, dir, "App", `{"history": 3, "packages": ["a.example/app"]}`)
	last := saidIn(t, dir, "Last", `{"history": 4, "repositories": [{"address": "https://r.example/a.example/main", "channels": ["stable"], "priority": 2}]}`)
	opened, outcome = with(open(), true, app, last)
	over := outcome.Change.Adding
	if over == nil {
		t.Fatalf("%+v", outcome.Change)
	}
	expect(t, "over", packagesOf(over), "a.example/app")
	expect(t, "intent", packagesOf(outcome.Intent.Said), "a.example/lib", "a.example/app")
	if over.History != 4 || !over.HasHistory || outcome.Intent.Said.History != 4 {
		t.Errorf("history is %d over %d", over.History, outcome.Intent.Said.History)
	}
	modes := func(intent *engine.Intent) []string {
		all := []string{}
		for _, layer := range intent.Layers {
			all = append(all, layer.Mode)
		}
		return all
	}
	expect(t, "modes", modes(outcome.Intent), "exact", "layer", "layer")
	// the tree is given what they say: its own repositories stay, and the
	// one that was said again is as it is said now
	if history := opened.Tree().Config().History; history != 4 {
		t.Errorf("history is %d", history)
	}
	expect(t, "listed", listedIn(t, opened), "a.example/hand", "a.example/main")
	if !slices.ContainsFunc(mustGet[[]tree.TrustEntry](t)(opened.Repositories()), func(entry tree.TrustEntry) bool { return entry.Priority == 2 }) {
		t.Error("the repository that was said again is as it was")
	}
	// and nothing is removed for not being listed
	proposal := proposed(opened, outcome)
	expect(t, "proposed", written(proposal.Operations()), "+app@1.0.0!")
	mustGet[*engine.Applied](t)(opened.Apply(proposal))
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0!", "tool@1.0.0!")
	// to see what one more would do records nothing
	seen := mustGet[*engine.Outcome](t)(opened.PlanIntent(bySaid{}, asking(true, false, nil, app)))
	if len(seen.Intent.Layers) != 4 || len(mustGet[*engine.Intent](t)(opened.Intent()).Layers) != 3 {
		t.Errorf("%v", modes(seen.Intent))
	}
	opened.Close()
	// One that is laid over itself is there once, however often: but laid
	// over another it is there again, since it is what holds then.
	for range 2 {
		opened, outcome = with(open(), true, last)
		if len(outcome.Intent.Layers) != 3 || outcome.Intent.Layers[0].Mode != "exact" {
			t.Errorf("%v", modes(outcome.Intent))
		}
		if operations := proposed(opened, outcome).Operations(); len(operations) != 0 {
			t.Errorf("%v", operations)
		}
		opened.Close()
	}
	planner := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	seen = mustGet[*engine.Outcome](t)(planner.PlanIntent(bySaid{}, asking(true, false, nil, app, app, last, last)))
	if len(seen.Intent.Layers) != 5 {
		t.Errorf("%v", modes(seen.Intent))
	}
	planner.Close()

	// The intent, applied with no Treefile, is what the tree is made
	// exactly: what was installed and added by hand is taken away.
	opened, outcome = with(open(), false)
	if !outcome.AsRecorded {
		t.Error("the intent was evaluated")
	}
	expect(t, "listed", listedIn(t, opened), "a.example/main")
	proposal = proposed(opened, outcome)
	expect(t, "proposed", written(proposal.Operations()), "-tool@1.0.0")
	mustGet[*engine.Applied](t)(opened.Apply(proposal))
	opened.Close()

	// one laid over a tree for another platform is refused, and nothing is
	// recorded
	other := saidIn(t, dir, "Other", `{"os": "darwin"}`)
	if _, _, err := open().WithIntent(t.Context(), bySaid{}, asking(true, false, nil, other)); codeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}
	reader := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	if layers := mustGet[*engine.Intent](t)(reader.Intent()).Layers; len(layers) != 3 {
		t.Errorf("%+v", layers)
	}
	reader.Close()
	// A Treefile that is applied exactly is the whole of the intent again,
	// in the place of all of it.
	opened, outcome = with(open(), false, app)
	expect(t, "intent", packagesOf(outcome.Intent.Said), "a.example/app")
	expect(t, "modes", modes(outcome.Intent), "exact")
	expect(t, "listed", listedIn(t, opened))
	opened.Close()

	// laid over no tree, one makes the tree, and is its intent
	fresh := engine.Open{Which: engine.At(filepath.Join(dir, "fresh")), Remote: remote, Clock: func() time.Time { return refreshNow }}
	opened, outcome = with(fresh, true, base)
	defer opened.Close()
	expect(t, "modes", modes(outcome.Intent), "layer")
	expect(t, "listed", listedIn(t, opened), "a.example/main")
	if history := opened.Tree().Config().History; history != 7 {
		t.Errorf("history is %d", history)
	}
}

// What a Treefile tells a tree, by namespace, is what the tree is told: a
// namespace a Treefile says is its own, and one that none says is left as it
// is. What the machine is is found, and is not set. What the Rust
// implementation's what_a_treefile_tells_a_tree_is_in_its_namespaces holds
// it to, with no Pkl evaluated.
func TestWhatATreefileTellsATreeIsInItsNamespaces(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := publisherOnly(t)
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Remote: remote, Clock: func() time.Time { return refreshNow }}
	}
	write := func(name, config string) string {
		t.Helper()
		return saidIn(t, dir, name, `{"os": "linux", "arch": "arm64", "config": {`+config+`}}`)
	}
	apply := func(layer bool, paths ...string) *engine.Orbital {
		t.Helper()
		opened, _, err := open().WithIntent(t.Context(), bySaid{}, asking(layer, false, nil, paths...))
		if err != nil {
			t.Fatal(err)
		}
		return opened
	}
	// what the tree was told, but for what it is and what the machine is
	told := func(opened *engine.Orbital) []string {
		t.Helper()
		said := []string{}
		for _, one := range mustGet[[]tree.NamedSetting](t)(opened.Settings()) {
			if one.Namespace != tree.TreeNamespace && one.Namespace != tree.SysNamespace {
				said = append(said, one.Namespace+"."+one.Name+":"+one.Kind+"="+one.Value)
			}
		}
		return said
	}
	holds := func(opened *engine.Orbital, want ...string) {
		t.Helper()
		if got := told(opened); !slices.Equal(got, want) {
			t.Errorf("the tree was told %q, want %q", got, want)
		}
	}
	set := func(opened *engine.Orbital, namespace, name, value string) error {
		return opened.Set(namespace, tree.Setting{Name: name, Kind: "String", Value: value})
	}

	base := write("Base", `"app": {"port": 8443, "hostnames": ["a.example"]}, "logging": {"level": "warn"}`)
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
	over := write("Over", `"app": {"port": 9000}, "cache": {"size": 64}`)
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
	fewer := write("Fewer", `"app": {"port": 1}`)
	opened = apply(false, fewer)
	holds(opened, "app.port:Int=1", "mine.note:String=kept")

	// what the machine is is there to be read, and is not set
	all := mustGet[[]tree.NamedSetting](t)(opened.Settings())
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
	if err := set(opened, "sys", "cores", "99"); codeOf(err) != "invalid-tree" {
		t.Errorf("sys.cores=99: %v", err)
	}
	if _, err := opened.Unset("sys", "cores"); codeOf(err) != "invalid-tree" {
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
	bad := write("Bad", `"sys": {"cores": 99}`)
	opened.Close()
	if _, _, err := open().WithIntent(t.Context(), bySaid{}, asking(false, false, nil, bad)); codeOf(err) != "invalid-treefile" {
		t.Errorf("a Treefile that says sys: %v", err)
	}
}
