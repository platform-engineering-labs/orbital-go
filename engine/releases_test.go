package engine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The releases of a package against the rules in Design.md of the Rust
// repository: the builds of one release taken together, how each release
// stands to what is installed, and what an update would move to.
//
// The vectors are shared with the Rust implementation, which generates them.

type releaseHeld struct {
	ID     string `json:"id"`
	Frozen bool   `json:"frozen"`
}

type releaseListed struct {
	Version   string   `json:"version"`
	Preferred string   `json:"preferred"`
	Builds    []string `json:"builds"`
	// Standing is installed, newer or older, or nil where nothing is
	// installed.
	Standing *string `json:"standing"`
}

type releasesOutcome struct {
	Releases      []releaseListed `json:"releases"`
	Installed     *string         `json:"installed"`
	Newest        *string         `json:"newest"`
	Update        *string         `json:"update"`
	UpdateBuild   *string         `json:"update_build"`
	Find          []*string       `json:"find"`
	NewestAtLeast []*string       `json:"newest_at_least"`
}

// orNone writes what may not be there, with - for nothing.
func orNone(text *string) string {
	if text == nil {
		return "-"
	}
	return *text
}

func (o releasesOutcome) String() string {
	var lines []string
	for _, listed := range o.Releases {
		lines = append(lines, fmt.Sprintf("%s preferred=%s builds=%q standing=%s",
			listed.Version, listed.Preferred, listed.Builds, orNone(listed.Standing)))
	}
	each := func(all []*string) string {
		said := []string{}
		for _, one := range all {
			said = append(said, orNone(one))
		}
		return strings.Join(said, ",")
	}
	return fmt.Sprintf("%q installed=%s newest=%s update=%s update_build=%s find=[%s] newest_at_least=[%s]",
		lines, orNone(o.Installed), orNone(o.Newest), orNone(o.Update), orNone(o.UpdateBuild),
		each(o.Find), each(o.NewestAtLeast))
}

type releasesCase struct {
	Name       string          `json:"name"`
	Package    string          `json:"package"`
	Installed  *releaseHeld    `json:"installed"`
	Candidates []string        `json:"candidates"`
	Find       []string        `json:"find"`
	AtLeast    []string        `json:"at_least"`
	Expect     releasesOutcome `json:"expect"`
}

// plainHeader is the header of the build id, for every platform, that says
// nothing else.
func plainHeader(t testing.TB, text string) *orbital.Header {
	t.Helper()
	id := mustGet[orbital.ID](t)(orbital.ParseID(text))
	return &orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher,
		OS: mustGet[orbital.OS](t)(orbital.ParseOS("all")), Arch: mustGet[orbital.Arch](t)(orbital.ParseArch("all")),
	}
}

func headerID(t testing.TB, header *orbital.Header) string {
	t.Helper()
	return mustGet[orbital.ID](t)(header.ID()).String()
}

func runReleases(t *testing.T, c releasesCase) releasesOutcome {
	name := mustGet[orbital.PackageName](t)(orbital.ParsePackageName(c.Package))
	var installed *solve.Installed
	if c.Installed != nil {
		installed = &solve.Installed{Header: plainHeader(t, c.Installed.ID), Frozen: c.Installed.Frozen, Requested: true}
	}
	var candidates []*orbital.Header
	for _, id := range c.Candidates {
		candidates = append(candidates, plainHeader(t, id))
	}
	releases := mustGet[*engine.Releases](t)(engine.ReleasesOf(name, installed, candidates))
	version := func(release *engine.Release) *string {
		if release == nil {
			return nil
		}
		text := release.Version().String()
		return &text
	}
	got := releasesOutcome{
		Installed: version(releases.Installed()), Newest: version(releases.Newest()), Update: version(releases.Update()),
	}
	for _, release := range releases.Slice() {
		listed := releaseListed{Version: release.Version().String(), Preferred: headerID(t, release.Preferred())}
		for _, build := range release.Builds() {
			listed.Builds = append(listed.Builds, headerID(t, build))
		}
		if standing := release.Standing().String(); standing != "" {
			listed.Standing = &standing
		}
		got.Releases = append(got.Releases, listed)
	}
	if build := releases.UpdateBuild(); build != nil {
		text := build.String()
		got.UpdateBuild = &text
	}
	for _, text := range c.Find {
		got.Find = append(got.Find, version(releases.Find(mustGet[orbital.Version](t)(orbital.ParseVersion(text)))))
	}
	for _, text := range c.AtLeast {
		least := mustGet[orbital.Version](t)(orbital.ParseVersion(text))
		got.NewestAtLeast = append(got.NewestAtLeast, version(releases.NewestAtLeast(least)))
	}
	return got
}

func TestReleasesVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/releases.json", 18,
		func(c releasesCase) string { return c.Name },
		func(t *testing.T, c releasesCase) {
			// a case says as many of each as it asks for
			if len(c.Expect.Find) != len(c.Find) || len(c.Expect.NewestAtLeast) != len(c.AtLeast) {
				t.Fatalf("the case asks for %d and %d, and expects %d and %d",
					len(c.Find), len(c.AtLeast), len(c.Expect.Find), len(c.Expect.NewestAtLeast))
			}
			if got := runReleases(t, c); got.String() != c.Expect.String() {
				t.Errorf("\n got %s\nwant %s", got, c.Expect)
			}
		})
}

// The package the releases here are of, and the build times, the oldest
// first.
const (
	releasesName = "a.example/app"
	releaseT1    = "20261221T093000Z"
	releaseT2    = "20261222T093000Z"
	releaseT3    = "20261223T093000Z"
)

func buildID(release, time string) string { return releasesName + "@" + release + "_" + time }

func TestAReleaseSaysWhatItIs(t *testing.T) {
	installed := &solve.Installed{Header: plainHeader(t, buildID("1.0.0", releaseT1)), Frozen: true, Requested: true}
	candidates := []*orbital.Header{plainHeader(t, buildID("1.0.0", releaseT2)), plainHeader(t, buildID("1.0.0", releaseT1))}
	name := mustGet[orbital.PackageName](t)(orbital.ParsePackageName(releasesName))
	releases := mustGet[*engine.Releases](t)(engine.ReleasesOf(name, installed, candidates))
	if releases.Name().String() != releasesName || len(releases.Slice()) != 1 || releases.IsEmpty() {
		t.Fatalf("%s: %d releases", releases.Name(), len(releases.Slice()))
	}
	release := releases.Installed()
	if release == nil || !release.IsInstalled() || release.Standing() != engine.StandingInstalled {
		t.Fatalf("%+v", release)
	}
	if release.Version().String() != "1.0.0" || release.Version().IsBuild() {
		t.Errorf("version %s", release.Version())
	}
	if release.BuiltAt().String() != releaseT2 {
		t.Errorf("built at %s", release.BuiltAt())
	}
	// the installed build says that it is frozen
	held := releases.InstalledBuild()
	if held == nil || !held.Frozen || headerID(t, held.Header) != buildID("1.0.0", releaseT1) {
		t.Errorf("%+v", held)
	}
	// what was given is not what is kept: changing it afterwards changes
	// nothing here
	installed.Frozen = false
	if !releases.InstalledBuild().Frozen {
		t.Error("the installed build is the caller's own")
	}

	// nothing at all
	none := mustGet[*engine.Releases](t)(engine.ReleasesOf(name, nil, nil))
	if !none.IsEmpty() || none.Newest() != nil || none.Installed() != nil || none.InstalledBuild() != nil ||
		none.Update() != nil || none.UpdateBuild() != nil || none.Find(release.Version()) != nil ||
		none.NewestAtLeast(release.Version()) != nil {
		t.Error("there is something where there is nothing")
	}

	// a header whose version has no build time is not a build
	bare := plainHeader(t, buildID("1.0.0", releaseT1))
	bare.Version = bare.Version.Release()
	for what, give := range map[string]func() (*engine.Releases, error){
		"a candidate": func() (*engine.Releases, error) {
			return engine.ReleasesOf(name, nil, []*orbital.Header{bare})
		},
		"the installed": func() (*engine.Releases, error) {
			return engine.ReleasesOf(name, &solve.Installed{Header: bare}, candidates)
		},
	} {
		_, err := give()
		if codeOfAny(err) != "invalid-header" || err.Error() != "invalid header: the version 1.0.0 has no build time" {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func codeOfAny(err error) string {
	if err == nil {
		return ""
	}
	return string(orbital.CodeOf(err))
}

func operationOf(t *testing.T, short string, install bool) tree.Operation {
	t.Helper()
	id := mustGet[orbital.ID](t)(orbital.ParseID("a.example/" + short))
	if install {
		return tree.InstallOf(id, true)
	}
	return tree.RemoveOf(id)
}

// versionOr writes a version that may not be there, with - for none.
func versionOr(version orbital.Version, has bool) string {
	if !has {
		return "-"
	}
	return version.String()
}

func TestOperationsAreFoldedIntoWhatIsDoneToEachPackage(t *testing.T) {
	old, newer, rebuilt := "1.0.0_"+releaseT1, "2.0.0_"+releaseT1, "1.0.0_"+releaseT2
	operations := []tree.Operation{
		// in the order a proposal has them: what comes, and then what goes
		operationOf(t, "lib@"+newer, true),
		operationOf(t, "tool@"+rebuilt, true),
		operationOf(t, "new@"+old, true),
		operationOf(t, "down@"+old, true),
		operationOf(t, "tool@"+old, false),
		operationOf(t, "lib@"+old, false),
		operationOf(t, "gone@"+old, false),
		operationOf(t, "down@"+newer, false),
	}
	var said []string
	for _, change := range engine.ChangesOf(operations) {
		var kind string
		switch [3]bool{change.IsInstall(), change.IsRemoval(), change.IsChange()} {
		case [3]bool{true, false, false}:
			kind = "install"
		case [3]bool{false, true, false}:
			kind = "removal"
		case [3]bool{false, false, true}:
			kind = "change"
		default:
			t.Fatalf("%s is %v %v %v", change.Name(), change.IsInstall(), change.IsRemoval(), change.IsChange())
		}
		said = append(said, fmt.Sprintf("%s %s %s %s", change.Name().Name, versionOr(change.From()), versionOr(change.To()), kind))
	}
	want := []string{
		"down " + newer + " " + old + " change",
		"gone " + old + " - removal",
		"lib " + old + " " + newer + " change",
		"new - " + old + " install",
		"tool " + old + " " + rebuilt + " change",
	}
	if !slices.Equal(said, want) {
		t.Errorf("\n got %q\nwant %q", said, want)
	}
	if len(engine.ChangesOf(nil)) != 0 {
		t.Error("no operations are a change")
	}
	// they are plain values
	if !slices.Equal(engine.ChangesOf(operations), engine.ChangesOf(operations)) {
		t.Error("the same operations are not the same changes")
	}
}

func TestAQueryIsMatchedAgainstAHeader(t *testing.T) {
	plugin := plainHeader(t, buildID("1.0.0", releaseT1))
	plugin.Summary = "Manages AWS resources"
	plugin.Description = "A plugin for the Formae engine.\nIt talks to S3."
	plugin.Metadata = orbital.Metadata{
		"formae": {"kind": "plugin", "api": "2"},
		"other":  {"kind": "tool"},
	}
	plain := plainHeader(t, buildID("1.0.0", releaseT1))
	yes := func(what string, query engine.Query, header *orbital.Header) {
		t.Helper()
		if !query.Matches(header) {
			t.Errorf("%s: it does not match", what)
		}
	}
	no := func(what string, query engine.Query, header *orbital.Header) {
		t.Helper()
		if query.Matches(header) {
			t.Errorf("%s: it matches", what)
		}
	}

	// a query with nothing in it matches everything
	yes("nothing asked", engine.NewQuery(), plugin)
	yes("the zero value", engine.Query{}, plain)

	// the value at a key of a namespace is one of those given, as written
	kind := func(values ...string) engine.Query { return engine.NewQuery().Metadata("formae", "kind", values...) }
	yes("plugin", kind("plugin"), plugin)
	yes("tool or plugin", kind("tool", "plugin"), plugin)
	no("tool", kind("tool"), plugin)
	no("Plugin", kind("Plugin"), plugin)
	no("no value", kind(), plugin)
	no("no metadata", kind("plugin"), plain)
	// another namespace's key is another key
	no("a key it has not", engine.NewQuery().Metadata("formae", "missing", "plugin"), plugin)
	yes("another namespace", engine.NewQuery().Metadata("other", "kind", "tool"), plugin)
	// every condition has to hold
	yes("both", kind("plugin").Metadata("formae", "api", "1", "2"), plugin)
	no("one of two", kind("plugin").Metadata("formae", "api", "3"), plugin)

	// text is found in the name, the summary and the description, whatever
	// the case of the letters
	for _, text := range []string{"APP", "a.example/app", "aws", "formae ENGINE", "s3", ""} {
		yes(text, engine.NewQuery().Text(text), plugin)
	}
	no("azure", engine.NewQuery().Text("azure"), plugin)
	no("aws in nothing", engine.NewQuery().Text("aws"), plain)
	// and with the rest
	yes("plugin and aws", kind("plugin").Text("aws"), plugin)
	no("tool and aws", kind("tool").Text("aws"), plugin)
	no("plugin and azure", kind("plugin").Text("azure"), plugin)
	no("aws and azure", engine.NewQuery().Text("aws").Text("azure"), plugin)
	yes("aws and S3", engine.NewQuery().Text("aws").Text("S3"), plugin)

	// it is a plain value: what is added to one is not added to the one it
	// was added to, nor to another that was made from it
	plugins := kind("plugin")
	second := plugins.Metadata("formae", "api", "3")
	first := plugins.Metadata("formae", "api", "2")
	named := plugins.Text("azure")
	yes("the one it was added to", plugins, plugin)
	yes("made from it first", first, plugin)
	no("made from it second", second, plugin)
	no("with a text", named, plugin)
	yes("with another text", plugins.Text("aws"), plugin)
}
