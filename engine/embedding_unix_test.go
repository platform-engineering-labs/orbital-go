//go:build unix

package engine_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// What a program that embeds the library asks of a tree: the releases of a
// package, whose a file is, a version that is named, finding packages by
// what they are, what a change did, and a tree that is opened with
// everything given.

// The build times of what is published here, the oldest first.
const (
	embedT1 = "20261219T093000Z"
	embedT2 = "20261220T093000Z"
)

// says is what a package that is published says of itself.
type says struct {
	summary, description string
	// tags is its metadata in the namespace formae.
	tags map[string]string
}

// put publishes short, like app@1.0.0, built at time, in channel of the
// repository main of a.example. It has one file, bin/<name>, that says the
// name and the version with its build time.
func (o *outside) put(short, at, channel string, says says) {
	t := o.t
	t.Helper()
	name, version, _ := strings.Cut(short, "@")
	id := mustGet[orbital.ID](t)(orbital.ParseID("a.example/" + name + "@" + version + "_" + at))
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-arm64"))
	header := &orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher,
		OS: platform.OS, Arch: platform.Arch, Summary: says.summary, Description: says.description,
	}
	if len(says.tags) > 0 {
		header.Metadata = orbital.Metadata{"formae": says.tags}
	}
	builder := archive.NewBuilder(header)
	root := mustGet[orbital.Owner](t)(orbital.ParseOwner("root"))
	mode := mustGet[orbital.Mode](t)(orbital.ParseMode("0755"))
	file := mustGet[orbital.TreePath](t)(orbital.ParseTreePath("bin/" + name))
	if err := builder.FileBytes(file, root, root, mode, []byte(name+" "+version+" "+at)); err != nil {
		t.Fatal(err)
	}
	o.release(builder, channel)
}

// release writes the package a builder has, signs it as a.example, and
// publishes it in channel of the repository main.
func (o *outside) release(builder *archive.Builder, channel string) {
	t := o.t
	t.Helper()
	_, path, err := builder.WriteInto(o.dir)
	if err != nil {
		t.Fatal(err)
	}
	built := mustGet[*os.File](t)(os.Open(path))
	defer built.Close()
	info := mustGet[os.FileInfo](t)(built.Stat())
	opened := mustGet[*archive.Archive](t)(archive.Open(built, info.Size()))
	var signed bytes.Buffer
	if _, err := opened.Sign(o.keys["a.example"], refreshNow.Add(-14*time.Hour), &signed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, signed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	in := mustGet[repository.Channel](t)(repository.ParseChannel(channel))
	if _, err := o.repo("a.example").Publish([]string{path}, []repository.Channel{in}, 0); err != nil {
		t.Fatal(err)
	}
}

// embedOutside is a publisher with three builds of app in two releases, a
// plugin, and a package that is in the channel beta alone.
func embedOutside(t *testing.T) *outside {
	t.Helper()
	o := newOutside(t)
	o.publisher("a.example")
	app := says{summary: "The application"}
	o.put("app@1.0.0", embedT1, "stable", app)
	o.put("app@1.0.0", embedT2, "stable", app)
	o.put("app@2.0.0", embedT1, "stable", app)
	o.put("aws@1.0.0", embedT1, "stable", says{
		summary: "Manages AWS resources", description: "A plugin for the application.",
		tags: map[string]string{"kind": "plugin", "api": "2"},
	})
	o.put("azure@1.0.0", embedT1, "stable", says{
		summary: "Manages Azure resources", tags: map[string]string{"kind": "plugin", "api": "1"},
	})
	o.put("next@1.0.0", embedT1, "beta", says{})
	return o
}

// openIn is how a tree at root is opened, with o outside it: what is
// outside is the same each time a tree is opened.
func openIn(o *outside, root string) engine.Open {
	return engine.Open{LoadConfig: asWritten, Which: engine.At(root), Remote: o, Clock: func() time.Time { return refreshNow }}
}

// madeIn makes a tree with the repository of a.example, refreshed.
func madeIn(t *testing.T, o *outside, root string) *engine.Orbital {
	t.Helper()
	making := openIn(o, root)
	making.ManagedRepositories = []tree.TrustEntry{entryOf(t, "a.example")}
	made := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	mustGet[*tree.RefreshReport](t)(made.Refresh())
	return made
}

// embedTree is a tree with the repository of a.example, refreshed, and
// where it is.
func embedTree(t *testing.T) (*engine.Orbital, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "tree")
	made := madeIn(t, embedOutside(t), root)
	t.Cleanup(func() { made.Close() })
	return made, root
}

func embedRef(t *testing.T, short string) orbital.Reference {
	t.Helper()
	return refOf(t, "a.example/"+short)
}

func embedTarget(t *testing.T, short string) engine.InstallTarget {
	t.Helper()
	return engine.Package(requestOf(t, "a.example/"+short))
}

func versionOf(t *testing.T, text string) orbital.Version {
	t.Helper()
	return mustGet[orbital.Version](t)(orbital.ParseVersion(text))
}

// heldIn is what is installed, each written name@version, with its build
// time.
func heldIn(t *testing.T, opened *engine.Orbital) []string {
	t.Helper()
	lines := []string{}
	for _, one := range mustGet[[]solve.Installed](t)(opened.Installed()) {
		lines = append(lines, one.Header.Name.String()+"@"+one.Header.Version.String())
	}
	return lines
}

// saidOf is changes, each written name from to, with - for none.
func saidOf(changes []engine.PackageChange) []string {
	lines := []string{}
	for _, change := range changes {
		lines = append(lines, fmt.Sprintf("%s %s %s", change.Name().Name, versionOr(change.From()), versionOr(change.To())))
	}
	return lines
}

func TestTheReleasesOfAPackageAreReadFromATree(t *testing.T) {
	opened, _ := embedTree(t)

	// nothing is installed: two releases, the newest first, and the builds
	// of one release together
	releases := mustGet[*engine.Releases](t)(opened.Releases(embedRef(t, "app")))
	if releases.Name() != nameOf(t, "app") {
		t.Errorf("the releases of %s", releases.Name())
	}
	var listed []string
	for _, release := range releases.Slice() {
		listed = append(listed, fmt.Sprintf("%s %d %q", release.Version(), len(release.Builds()), release.Standing()))
	}
	expect(t, "releases", listed, `2.0.0 1 ""`, `1.0.0 2 ""`)
	if at := releases.Slice()[1].BuiltAt().String(); at != embedT2 {
		t.Errorf("built at %s", at)
	}
	if releases.Installed() != nil || releases.InstalledBuild() != nil || releases.Update() != nil || releases.UpdateBuild() != nil {
		t.Error("nothing is installed, and something is said to be")
	}
	// a name without its publisher is resolved, as for how a name stands
	if short := mustGet[*engine.Releases](t)(opened.Releases(refOf(t, "app"))); !reflect.DeepEqual(short, releases) {
		t.Errorf("by its name alone: %+v", short)
	}

	// the older build of the older release is installed
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "app@1.0.0_"+embedT1)))
	releases = mustGet[*engine.Releases](t)(opened.Releases(embedRef(t, "app")))
	installed := releases.Installed()
	if installed == nil || installed.Version() != versionOf(t, "1.0.0") || installed.Standing() != engine.StandingInstalled {
		t.Fatalf("installed %+v", installed)
	}
	if build := releases.InstalledBuild(); build == nil || build.Header.Version != versionOf(t, "1.0.0_"+embedT1) {
		t.Errorf("the installed build %+v", build)
	}
	if newest := releases.Newest(); newest.Version() != versionOf(t, "2.0.0") || newest.Standing() != engine.StandingNewer {
		t.Errorf("newest %s %s", newest.Version(), newest.Standing())
	}
	if update := releases.Update(); update == nil || update.Version() != versionOf(t, "2.0.0") {
		t.Errorf("update %+v", update)
	}
	if build := releases.UpdateBuild(); build == nil || build.String() != "a.example/app@2.0.0_"+embedT1 {
		t.Errorf("update build %v", build)
	}
	// it is what how the name stands says
	status := mustGet[*engine.PackageStatus](t)(opened.Status(embedRef(t, "app")))
	if status.Update == nil || *status.Update != *releases.UpdateBuild() {
		t.Errorf("status says %v", status.Update)
	}
	// a version that is typed is looked for before it is installed
	if releases.Find(versionOf(t, "2.0.0")) == nil || releases.Find(versionOf(t, "3.0.0")) != nil {
		t.Error("2.0.0 is there, and 3.0.0 is not")
	}
	if least := releases.NewestAtLeast(versionOf(t, "1.5.0")); least == nil || least.Version() != versionOf(t, "2.0.0") {
		t.Errorf("at least 1.5.0: %+v", least)
	}

	// frozen, it has no update
	mustGet[[]bool](t)(opened.Freeze(embedRef(t, "app")))
	releases = mustGet[*engine.Releases](t)(opened.Releases(embedRef(t, "app")))
	if !releases.InstalledBuild().Frozen || releases.Update() != nil || releases.UpdateBuild() != nil {
		t.Error("a frozen package has an update")
	}

	// nothing of the name
	if _, err := opened.Releases(embedRef(t, "missing")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	if _, err := opened.Releases(refOf(t, "missing")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
}

func TestAFileIsThePackageThatInstalledIt(t *testing.T) {
	opened, root := embedTree(t)
	dir := filepath.Dir(root)
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "app"), embedTarget(t, "aws")))
	owner := func(path string) string {
		t.Helper()
		found := mustGet[*orbital.PackageName](t)(opened.OwnerOf(path))
		if found == nil {
			return "-"
		}
		return found.String()
	}

	if got := owner(filepath.Join(root, "bin/app")); got != "a.example/app" {
		t.Errorf("bin/app is %s's", got)
	}
	if got := owner(filepath.Join(root, "bin/aws")); got != "a.example/aws" {
		t.Errorf("bin/aws is %s's", got)
	}
	// by a symlink to it, from outside the tree and from inside it
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(root, "bin/app"), link); err != nil {
		t.Fatal(err)
	}
	if got := owner(link); got != "a.example/app" {
		t.Errorf("the link is %s's", got)
	}
	inside := filepath.Join(root, "bin/alias")
	if err := os.Symlink("aws", inside); err != nil {
		t.Fatal(err)
	}
	if got := owner(inside); got != "a.example/aws" {
		t.Errorf("the alias is %s's", got)
	}
	// and by a path that is not written from the root of the file system
	t.Chdir(filepath.Join(root, "bin"))
	if got := owner("app"); got != "a.example/app" {
		t.Errorf("app, from its directory, is %s's", got)
	}

	// a directory is no package's, nor is a file no package put there, nor
	// one that is not in the tree
	if got := owner(filepath.Join(root, "bin")); got != "-" {
		t.Errorf("bin is %s's", got)
	}
	if got := owner(root); got != "-" {
		t.Errorf("the tree is %s's", got)
	}
	if err := os.WriteFile(filepath.Join(root, "bin/stray"), []byte("stray"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := owner(filepath.Join(root, "bin/stray")); got != "-" {
		t.Errorf("the stray file is %s's", got)
	}
	elsewhere := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(elsewhere, []byte("elsewhere"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := owner(elsewhere); got != "-" {
		t.Errorf("what is elsewhere is %s's", got)
	}
	// and what is not there cannot be followed
	if _, err := opened.OwnerOf(filepath.Join(root, "bin/missing")); codeOf(err) != "io" {
		t.Errorf("%v", err)
	}

	// the program that runs this test is in no tree
	if own := mustGet[*orbital.PackageName](t)(opened.OwnPackage()); own != nil {
		t.Errorf("this program is %s's", own)
	}

	// once the package is removed, its file is nobody's
	mustGet[*engine.Applied](t)(opened.Remove(engine.KeepDependents, embedRef(t, "aws")))
	if found, _ := opened.OwnerOf(inside); found != nil {
		t.Errorf("the alias is %s's", found)
	}
}

// A symlink that a package installed is that package's, though what it
// leads to is nobody's: where what a path leads to has no owner, it is
// looked for as it was given.
func TestASymlinkThatAPackageInstalledIsThatPackages(t *testing.T) {
	o := embedOutside(t)
	// a package whose one thing is a symlink, to a file beside it that no
	// package has
	id := mustGet[orbital.ID](t)(orbital.ParseID("a.example/linked@1.0.0_" + embedT1))
	platform := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-arm64"))
	builder := archive.NewBuilder(&orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher, OS: platform.OS, Arch: platform.Arch,
	})
	owner := mustGet[orbital.Owner](t)(orbital.ParseOwner("root"))
	at := mustGet[orbital.TreePath](t)(orbital.ParseTreePath("bin/linked"))
	if err := builder.SymLink(at, owner, owner, mustGet[orbital.Target](t)(orbital.ParseTarget("stray"))); err != nil {
		t.Fatal(err)
	}
	o.release(builder, "stable")
	root := filepath.Join(t.TempDir(), "tree")
	opened := madeIn(t, o, root)
	defer opened.Close()
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "linked"), embedTarget(t, "app")))
	link := filepath.Join(root, "bin/linked")

	// it leads nowhere yet, and cannot be followed
	if _, err := opened.OwnerOf(link); codeOf(err) != "io" {
		t.Errorf("%v", err)
	}
	// it leads to a file that is nobody's, and is its package's
	if err := os.WriteFile(filepath.Join(root, "bin/stray"), []byte("stray"), 0o644); err != nil {
		t.Fatal(err)
	}
	found := mustGet[*orbital.PackageName](t)(opened.OwnerOf(link))
	if found == nil || found.String() != "a.example/linked" {
		t.Errorf("the symlink is %v's", found)
	}
	// and so it is by a directory that is a symlink to the one it is in
	if err := os.Symlink(filepath.Join(root, "bin"), filepath.Join(filepath.Dir(root), "there")); err != nil {
		t.Fatal(err)
	}
	found = mustGet[*orbital.PackageName](t)(opened.OwnerOf(filepath.Join(filepath.Dir(root), "there", "linked")))
	if found == nil || found.String() != "a.example/linked" {
		t.Errorf("the symlink, by another way to it, is %v's", found)
	}
	// where what it leads to is a package's file, it is that package's: a
	// program that is run by a symlink is found as the file it is
	if err := os.Remove(filepath.Join(root, "bin/stray")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("app", filepath.Join(root, "bin/stray")); err != nil {
		t.Fatal(err)
	}
	found = mustGet[*orbital.PackageName](t)(opened.OwnerOf(link))
	if found == nil || found.String() != "a.example/app" {
		t.Errorf("what the symlink leads to is %v's", found)
	}
}

func TestAVersionThatIsNamedIsInstalledWhetherNewerOrOlder(t *testing.T) {
	opened, root := embedTree(t)
	read := func(name string) string {
		t.Helper()
		return string(mustGet[[]byte](t)(os.ReadFile(filepath.Join(root, name))))
	}
	install := func(short ...string) *engine.Applied {
		t.Helper()
		var targets []engine.InstallTarget
		for _, one := range short {
			targets = append(targets, embedTarget(t, one))
		}
		return mustGet[*engine.Applied](t)(opened.Install(targets...))
	}

	// with no version, the best there is
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeInstall(embedTarget(t, "app")))
	expect(t, "proposed", saidOf(proposal.Changes()), "app - 2.0.0_"+embedT1)
	if !proposal.Changes()[0].IsInstall() {
		t.Error("it is not an install")
	}
	applied := mustGet[*engine.Applied](t)(opened.Apply(proposal))
	if !slices.Equal(applied.Changes(), proposal.Changes()) {
		t.Errorf("applied %q", saidOf(applied.Changes()))
	}
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1)

	// an update names no version, and moves nothing to an older one
	update := mustGet[*engine.Proposal](t)(opened.ProposeUpdate(embedRef(t, "app")))
	if !update.IsEmpty() || len(update.Changes()) != 0 {
		t.Errorf("an update would do %q", saidOf(update.Changes()))
	}
	updated := mustGet[*engine.Applied](t)(opened.Update())
	if !updated.IsNoop() || len(updated.Changes()) != 0 {
		t.Errorf("an update did %q", saidOf(updated.Changes()))
	}
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1)

	// an older release that is named takes the place of the newer one: its
	// preferred build, which is the one that was built last
	proposal = mustGet[*engine.Proposal](t)(opened.ProposeInstall(embedTarget(t, "app@1.0.0")))
	expect(t, "proposed", saidOf(proposal.Changes()), "app 2.0.0_"+embedT1+" 1.0.0_"+embedT2)
	if change := proposal.Changes()[0]; !change.IsChange() || change.IsInstall() || change.IsRemoval() {
		t.Error("it is not a change")
	}
	// proposing changes nothing
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1)
	applied = install("app@1.0.0")
	if applied.Transaction == nil || !slices.Equal(applied.Changes(), proposal.Changes()) {
		t.Errorf("applied %q", saidOf(applied.Changes()))
	}
	expect(t, "installed", heldIn(t, opened), "app@1.0.0_"+embedT2)
	if got := read("bin/app"); got != "app 1.0.0 "+embedT2 {
		t.Errorf("bin/app says %q", got)
	}
	// it is still asked for
	if !mustGet[[]solve.Installed](t)(opened.Installed())[0].Requested {
		t.Error("it is no longer asked for")
	}

	// an older build of the same release that is named, exactly it
	exact := "app@1.0.0_" + embedT1
	applied = install(exact)
	expect(t, "applied", saidOf(applied.Changes()), "app 1.0.0_"+embedT2+" 1.0.0_"+embedT1)
	if !applied.Changes()[0].IsChange() {
		t.Error("another build of the release is not a change")
	}
	expect(t, "installed", heldIn(t, opened), exact)
	if got := read("bin/app"); got != "app 1.0.0 "+embedT1 {
		t.Errorf("bin/app says %q", got)
	}
	// named again, there is nothing to do
	if !install(exact).IsNoop() {
		t.Error("the build that is installed was installed again")
	}
	// the release it is a build of is installed already, so naming the
	// release is nothing to do either
	if !install("app@1.0.0").IsNoop() {
		t.Error("the release that is installed was installed again")
	}

	// a newer release that is named
	applied = install("app@2.0.0")
	expect(t, "applied", saidOf(applied.Changes()), "app 1.0.0_"+embedT1+" 2.0.0_"+embedT1)
	if got := read("bin/app"); got != "app 2.0.0 "+embedT1 {
		t.Errorf("bin/app says %q", got)
	}

	// down again, and this time an update brings it back up
	install("app@1.0.0")
	applied = mustGet[*engine.Applied](t)(opened.Update(embedRef(t, "app")))
	expect(t, "updated", saidOf(applied.Changes()), "app 1.0.0_"+embedT2+" 2.0.0_"+embedT1)

	// a frozen package stays as it is, whatever version is named
	mustGet[[]bool](t)(opened.Freeze(embedRef(t, "app")))
	if _, err := opened.Install(embedTarget(t, "app@1.0.0")); codeOf(err) != "unsolvable" {
		t.Errorf("%v", err)
	}
	mustGet[[]bool](t)(opened.Thaw(embedRef(t, "app")))
	// and a version there is not is not installed
	if _, err := opened.Install(embedTarget(t, "app@3.0.0")); codeOf(err) != "unsolvable" {
		t.Errorf("%v", err)
	}
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1)

	// what a removal did, and what reversing it did
	applied = mustGet[*engine.Applied](t)(opened.Remove(engine.KeepDependents, embedRef(t, "app")))
	expect(t, "removed", saidOf(applied.Changes()), "app 2.0.0_"+embedT1+" -")
	if !applied.Changes()[0].IsRemoval() {
		t.Error("it is not a removal")
	}
	back := mustGet[*engine.Proposal](t)(opened.ProposeReversal(*applied.Transaction))
	expect(t, "reversal", saidOf(back.Changes()), "app - 2.0.0_"+embedT1)
	if reversed := mustGet[*engine.Applied](t)(opened.Apply(back)); !slices.Equal(reversed.Changes(), back.Changes()) {
		t.Errorf("reversed %q", saidOf(reversed.Changes()))
	}

	// several packages are in the order of their names
	applied = install("azure", "aws")
	expect(t, "applied", saidOf(applied.Changes()), "aws - 1.0.0_"+embedT1, "azure - 1.0.0_"+embedT1)
}

func TestPackagesAreFoundByWhatTheyAre(t *testing.T) {
	opened, _ := embedTree(t)
	names := func(query engine.Query) []string {
		t.Helper()
		found := []string{}
		for _, releases := range mustGet[[]engine.Releases](t)(opened.Search(query)) {
			found = append(found, releases.Name().Name.String())
		}
		return found
	}

	// everything, in the order of the names: what is in another channel is
	// not there to find
	expect(t, "everything", names(engine.NewQuery()), "app", "aws", "azure")
	plugins := engine.NewQuery().Metadata("formae", "kind", "plugin")
	expect(t, "plugins", names(plugins), "aws", "azure")
	second := plugins.Metadata("formae", "api", "2", "3")
	expect(t, "of the second api", names(second), "aws")
	expect(t, "plugins named azure", names(plugins.Text("AZURE")), "azure")
	// what was added to it was added to a copy
	expect(t, "plugins, still", names(plugins), "aws", "azure")
	expect(t, "resources", names(engine.NewQuery().Text("resources")), "aws", "azure")
	expect(t, "a description", names(engine.NewQuery().Text("a plugin for")), "aws")
	expect(t, "a name with its publisher", names(engine.NewQuery().Text("a.example/app")), "app")
	if found := names(engine.NewQuery().Text("nothing has this")); len(found) != 0 {
		t.Errorf("found %q", found)
	}
	// each is its releases: the application, and the plugin whose
	// description names it
	expect(t, "application", names(engine.NewQuery().Text("application")), "app", "aws")
	found := mustGet[[]engine.Releases](t)(opened.Search(engine.NewQuery().Text("application")))
	if len(found) != 2 || len(found[0].Slice()) != 2 || found[0].Installed() != nil {
		t.Errorf("%+v", found)
	}

	// nothing is installed yet
	if held := mustGet[[]solve.Installed](t)(opened.InstalledMatching(engine.NewQuery())); len(held) != 0 {
		t.Errorf("%d installed", len(held))
	}
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "app"), embedTarget(t, "azure")))
	held := func(query engine.Query) []string {
		t.Helper()
		found := []string{}
		for _, one := range mustGet[[]solve.Installed](t)(opened.InstalledMatching(query)) {
			found = append(found, one.Header.Name.String())
		}
		return found
	}
	expect(t, "installed", held(engine.NewQuery()), "app", "azure")
	expect(t, "installed plugins", held(plugins), "azure")
	if found := held(second); len(found) != 0 {
		t.Errorf("installed of the second api: %q", found)
	}
	expect(t, "installed by text", held(engine.NewQuery().Text("the APPLICATION")), "app")
	// and what is found says what is installed of it
	found = mustGet[[]engine.Releases](t)(opened.Search(plugins))
	if len(found) != 2 || found[0].Installed() != nil || found[1].Installed() == nil {
		t.Errorf("%+v", found)
	}
}

func TestATreeIsOpenedWithItsConfigurationGiven(t *testing.T) {
	// a file that is not as a configuration is written is not read by what
	// reads it here; with Pkl, in configuration_pkl_unix_test.go, it is one
	// that cannot be evaluated
	aTreeIsOpenedWithItsConfigurationGiven(t, asWritten, "invalid-tree")
}

// aTreeIsOpenedWithItsConfigurationGiven is the test of a tree that is
// opened with its configuration given, where load is what reads the file of
// one that is opened without, and unread is the code it fails with for a
// file that it cannot read.
func aTreeIsOpenedWithItsConfigurationGiven(t *testing.T, load tree.ConfigLoader, unread string) {
	root := filepath.Join(t.TempDir(), "tree")
	file := filepath.Join(root, ".ops", "tree.pkl")
	o := embedOutside(t)
	open := func() engine.Open {
		opening := openIn(o, root)
		opening.LoadConfig = load
		return opening
	}
	with := func(config tree.Config) engine.Open {
		opening := open()
		opening.Config = &config
		return opening
	}
	text := func() string {
		t.Helper()
		return string(mustGet[[]byte](t)(os.ReadFile(file)))
	}
	const garbage = "this is not Pkl {{{"

	// made with the configuration given: the file is written, and a tree
	// that is made without it reads the same
	given := linuxTree(t)
	given.Reversible = 2
	// one to open with and another to make with is refused, with nothing
	// made
	_, err := with(given).Init(linuxTree(t))
	if codeOf(err) != "invalid-request" ||
		err.Error() != root+": the configuration to create the tree with differs from the one given to open it with" {
		t.Errorf("%v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("something was made at %s", root)
	}
	making := with(given)
	making.ManagedRepositories = []tree.TrustEntry{entryOf(t, "a.example")}
	opened := mustGet[*engine.Orbital](t)(making.Init(given))
	if opened.Tree().Config() != given || text() != given.PKL() {
		t.Errorf("made with %+v, and the file says %q", opened.Tree().Config(), text())
	}
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	opened.Close()
	read := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	if read.Tree().Config() != given {
		t.Errorf("read %+v", read.Tree().Config())
	}
	read.Close()

	// The file is made to be what cannot be evaluated. Without the
	// configuration the tree does not open, and with it the tree opens and
	// does everything: so the file is not evaluated.
	if err := os.WriteFile(file, []byte(garbage), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := open().Open(t.Context()); codeOf(err) != unread {
		t.Errorf("%v", err)
	}
	reader := mustGet[*engine.Orbital](t)(with(given).Open(t.Context()))
	if reader.Tree().Config() != given {
		t.Errorf("opened with %+v", reader.Tree().Config())
	}
	if releases := mustGet[*engine.Releases](t)(reader.Releases(embedRef(t, "app"))); len(releases.Slice()) != 2 {
		t.Errorf("%d releases", len(releases.Slice()))
	}
	if found := mustGet[[]engine.Releases](t)(reader.Search(engine.NewQuery())); len(found) != 3 {
		t.Errorf("%d names", len(found))
	}
	reader.Close()
	writing := with(given)
	writing.Writable = true
	opened = mustGet[*engine.Orbital](t)(writing.Open(t.Context()))
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "app@1.0.0")))
	mustGet[*engine.Applied](t)(opened.Update())
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1)
	mustGet[*engine.Applied](t)(opened.Remove(engine.KeepDependents, embedRef(t, "app")))
	if held := heldIn(t, opened); len(held) != 0 {
		t.Errorf("installed %q", held)
	}
	// the file was left as it was
	if text() != garbage {
		t.Errorf("the file says %q", text())
	}
	opened.Close()

	// the configuration that is given is the one that is used, whatever the
	// file says
	if err := os.WriteFile(file, []byte(linuxTree(t).PKL()), 0o644); err != nil {
		t.Fatal(err)
	}
	reader = mustGet[*engine.Orbital](t)(with(given).Open(t.Context()))
	if reader.Tree().Config().Reversible != 2 {
		t.Errorf("reversible %d", reader.Tree().Config().Reversible)
	}
	reader.Close()
	// one that no tree may have is refused
	every := given
	every.Platform = mustGet[orbital.Platform](t)(orbital.ParsePlatform("all-all"))
	if _, err := with(every).Open(t.Context()); codeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}
	// a directory is a tree by having the file, given or not
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := with(given).Open(t.Context()); codeOf(err) != "invalid-tree" {
		t.Errorf("%v", err)
	}

	// a tree that is made anew in the place of one whose file cannot be
	// evaluated: the old one is opened to be destroyed, and not read
	if err := os.WriteFile(file, []byte(garbage), 0o644); err != nil {
		t.Fatal(err)
	}
	again := with(given)
	again.Force = true
	opened = mustGet[*engine.Orbital](t)(again.Init(given))
	defer opened.Close()
	if text() != given.PKL() {
		t.Errorf("the file says %q", text())
	}
	if listed := listedIn(t, opened); len(listed) != 0 {
		t.Errorf("the trust list has %q", listed)
	}
}

// A tree that is opened with a Treefile and with its configuration given has
// the Treefile's, and its own file is not read to open it.
func TestATreefileIsNotReadBackWhereTheConfigurationIsGiven(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	file := treefileOf(t, withReversible(3))
	given := linuxTree(t)
	given.Reversible = 2
	opening := openIn(embedOutside(t), root)
	opening.Config = &given

	// made with the file's, though another was given to open it with
	made := mustGet[*engine.Orbital](t)(opening.WithTreefile(t.Context(), file))
	if got := made.Tree().Config().Reversible; got != 3 {
		t.Errorf("made with reversible %d", got)
	}
	made.Close()

	// its own file cannot be evaluated, and it is opened with the Treefile
	// all the same, and is the Treefile's again
	path := filepath.Join(root, ".ops", "tree.pkl")
	if err := os.WriteFile(path, []byte("this is not Pkl {{{"), 0o644); err != nil {
		t.Fatal(err)
	}
	opened := mustGet[*engine.Orbital](t)(opening.WithTreefile(t.Context(), file))
	defer opened.Close()
	if got := opened.Tree().Config().Reversible; got != 3 {
		t.Errorf("opened with reversible %d", got)
	}
}

func TestEveryRepositoryIsReadInTheChannelsThatAreGiven(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	o := embedOutside(t)
	madeIn(t, o, root).Close()
	beta := mustGet[repository.Channel](t)(repository.ParseChannel("beta"))
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	stored := repositoryLine(entryOf(t, "a.example"))
	main := mustGet[repository.RepositoryName](t)(repository.ParseRepositoryName("a.example/main"))
	in := func(writable bool, channels ...repository.Channel) *engine.Orbital {
		t.Helper()
		opening := openIn(o, root)
		opening.Channels, opening.Writable = channels, writable
		opened := mustGet[*engine.Orbital](t)(opening.Open(t.Context()))
		t.Cleanup(func() { opened.Close() })
		return opened
	}
	listed := func(opened *engine.Orbital, view engine.View) []string {
		t.Helper()
		had := mustGet[*engine.TrustedRepository](t)(opened.Repository(main))
		names := []string{}
		for _, one := range mustGet[[]engine.Listed](t)(had.Contents(view)) {
			names = append(names, one.Entry.Header.Name.String())
		}
		return slices.Compact(names)
	}
	// the trust list, as the tree has it stored
	trusted := func(opened *engine.Orbital) []string {
		t.Helper()
		lines := []string{}
		for _, entry := range mustGet[[]tree.TrustEntry](t)(opened.Repositories()) {
			lines = append(lines, repositoryLine(entry))
		}
		return lines
	}
	found := func(opened *engine.Orbital) []engine.Releases {
		t.Helper()
		return mustGet[[]engine.Releases](t)(opened.Search(engine.NewQuery()))
	}

	// as the trust list has it, what is in beta alone is not there
	opened := in(false)
	if _, err := opened.Status(embedRef(t, "next")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	if _, err := opened.Releases(embedRef(t, "next")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	if all := found(opened); len(all) != 3 {
		t.Errorf("%d names", len(all))
	}
	expect(t, "subscribed", listed(opened, engine.Subscribed), "app", "aws", "azure")
	opened.Close()

	// read in beta, it is, and what is in stable alone is not: nothing was
	// refreshed for this
	opened = in(false, beta)
	if status := mustGet[*engine.PackageStatus](t)(opened.Status(embedRef(t, "next"))); status.Installed != nil {
		t.Error("next is installed")
	}
	if releases := mustGet[*engine.Releases](t)(opened.Releases(embedRef(t, "next"))); len(releases.Slice()) != 1 {
		t.Errorf("%d releases", len(releases.Slice()))
	}
	if header := mustGet[*orbital.Header](t)(opened.Info(refOf(t, "next"))); header.Name.String() != "next" {
		t.Errorf("info of %s", header.Name)
	}
	if _, err := opened.Status(embedRef(t, "app")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	if all := mustGet[[]engine.PackageStatus](t)(opened.Available()); len(all) != 1 {
		t.Errorf("%d available", len(all))
	}
	if all := found(opened); len(all) != 1 || all[0].Name() != nameOf(t, "next") {
		t.Errorf("found %+v", all)
	}
	expect(t, "subscribed, in beta", listed(opened, engine.Subscribed), "next")
	// everything a repository has is everything, as it was
	expect(t, "all", listed(opened, engine.All), "app", "aws", "azure", "next")
	// the entry is the trust list's own, and so is the trust list
	had := mustGet[*engine.TrustedRepository](t)(opened.Repository(main))
	if line := repositoryLine(had.Entry()); line != stored {
		t.Errorf("the entry is %s", line)
	}
	expect(t, "the trust list", trusted(opened), stored)
	// the tree says which it reads each in, and the entry keeps its own
	entry := had.Entry()
	if read := opened.Tree().ChannelsOf(entry); !slices.Equal(read, []repository.Channel{beta}) ||
		!slices.Equal(entry.Channels, []repository.Channel{stable}) {
		t.Errorf("read in %q, and the entry has %q", read, entry.Channels)
	}
	// fetching without installing reads in them too
	to := filepath.Join(dir, "fetched")
	if fetched := mustGet[[]string](t)(opened.Fetch(to, nil, requestOf(t, "a.example/next"))); len(fetched) != 1 {
		t.Errorf("fetched %q", fetched)
	}
	if _, err := opened.Fetch(to, nil, requestOf(t, "a.example/app")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	opened.Close()

	// in both, and a change takes what is in either
	opened = in(true, stable, beta)
	if all := found(opened); len(all) != 4 {
		t.Errorf("%d names", len(all))
	}
	applied := mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "next"), embedTarget(t, "app")))
	if len(applied.Changes()) != 2 {
		t.Errorf("applied %q", saidOf(applied.Changes()))
	}
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1, "next@1.0.0_"+embedT1)
	// a refresh is as it was, and nothing was written of the channels
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	expect(t, "the trust list", trusted(opened), stored)
	opened.Close()

	// opened without them, the trust list is as it was stored, and what was
	// installed from beta stays though nothing has it to install
	opened = in(false)
	expect(t, "the trust list", trusted(opened), stored)
	releases := mustGet[*engine.Releases](t)(opened.Releases(embedRef(t, "next")))
	if releases.Installed() == nil || releases.Update() != nil {
		t.Errorf("next: installed %v, update %v", releases.Installed(), releases.Update())
	}
	expect(t, "subscribed", listed(opened, engine.Subscribed), "app", "aws", "azure")
	// what is said to a tree that is open holds from there on, and is
	// unsaid again
	if err := opened.Tree().SetChannels([]repository.Channel{beta, beta}); err != nil {
		t.Fatal(err)
	}
	expect(t, "subscribed, said later", listed(opened, engine.Subscribed), "next")
	const none = "invalid channel: no channels were given to read the repositories in: at least one is required"
	if err := opened.Tree().SetChannels([]repository.Channel{}); codeOf(err) != "invalid-channel" || err.Error() != none {
		t.Errorf("%v", err)
	}
	expect(t, "subscribed, after what was refused", listed(opened, engine.Subscribed), "next")
	if err := opened.Tree().SetChannels(nil); err != nil {
		t.Fatal(err)
	}
	expect(t, "subscribed, unsaid", listed(opened, engine.Subscribed), "app", "aws", "azure")
	opened.Close()

	// no channels at all is refused when the tree is opened, and when one is
	// made
	nothing := openIn(o, root)
	nothing.Channels = []repository.Channel{}
	if _, err := nothing.Open(t.Context()); codeOf(err) != "invalid-channel" || err.Error() != none {
		t.Errorf("%v", err)
	}
	other := filepath.Join(dir, "other")
	nothing = openIn(o, other)
	nothing.Channels = []repository.Channel{}
	if _, err := nothing.Init(linuxTree(t)); codeOf(err) != "invalid-channel" {
		t.Errorf("%v", err)
	}
	if _, err := os.Lstat(other); !os.IsNotExist(err) {
		t.Errorf("something was made at %s", other)
	}
	// a tree that is made with them has the trust list it was given
	making := openIn(o, other)
	making.Channels = []repository.Channel{beta}
	making.ManagedRepositories = []tree.TrustEntry{entryOf(t, "a.example")}
	made := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer made.Close()
	expect(t, "the trust list of a tree that was made", trusted(made), stored)
}

// An update does not move a package back, though the installed build is one
// that no repository the tree reads has and all there is to install is
// older. A version that is named does. See "Which answer is best" in
// Design.md of the Rust repository.
func TestAnUpdateKeepsWhatIsNewerThanAllThereIs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	o := embedOutside(t)
	o.put("next@2.0.0", embedT1, "beta", says{})
	o.put("next@0.9.0", embedT2, "stable", says{})
	madeIn(t, o, root).Close()
	beta := mustGet[repository.Channel](t)(repository.ParseChannel("beta"))

	// installed from beta, where it is the best there is
	opening := openIn(o, root)
	opening.Writable, opening.Channels = true, []repository.Channel{beta}
	opened := mustGet[*engine.Orbital](t)(opening.Open(t.Context()))
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "next")))
	expect(t, "installed", heldIn(t, opened), "next@2.0.0_"+embedT1)
	// read in beta, there is nothing to update to
	if applied := mustGet[*engine.Applied](t)(opened.Update()); !applied.IsNoop() {
		t.Errorf("an update did %q", saidOf(applied.Changes()))
	}
	opened.Close()

	// read in stable, as the trust list has it, no repository has the
	// installed build, and what one has is older: there is no update, and
	// an update of the package, or of everything, changes nothing
	opening.Channels = nil
	opened = mustGet[*engine.Orbital](t)(opening.Open(t.Context()))
	defer opened.Close()
	releases := mustGet[*engine.Releases](t)(opened.Releases(embedRef(t, "next")))
	if releases.Update() != nil || releases.UpdateBuild() != nil {
		t.Fatalf("an update would move to %v", releases.UpdateBuild())
	}
	if listed := releases.Slice(); len(listed) != 2 || listed[1].Standing() != engine.StandingOlder {
		t.Errorf("the older release is not listed: %+v", listed)
	}
	for _, names := range [][]orbital.Reference{{embedRef(t, "next")}, nil} {
		if applied := mustGet[*engine.Applied](t)(opened.Update(names...)); !applied.IsNoop() {
			t.Errorf("an update of %v did %q", names, saidOf(applied.Changes()))
		}
	}
	expect(t, "installed", heldIn(t, opened), "next@2.0.0_"+embedT1)
	// the older version is installed by naming it
	applied := mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "next@0.9.0")))
	expect(t, "installed older", saidOf(applied.Changes()), "next 2.0.0_"+embedT1+" 0.9.0_"+embedT2)
}

// An update does not move a package to an older version while a repository
// the tree reads still has the build that is installed.
func TestAnUpdateDoesNotMoveToAnOlderVersionWhileTheInstalledBuildIsToBeHad(t *testing.T) {
	opened, _ := embedTree(t)
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "app")))
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1)
	releases := mustGet[*engine.Releases](t)(opened.Releases(embedRef(t, "app")))
	if releases.Update() != nil || releases.UpdateBuild() != nil {
		t.Errorf("an update would move to %v", releases.UpdateBuild())
	}
	for _, names := range [][]orbital.Reference{nil, {embedRef(t, "app")}} {
		proposal := mustGet[*engine.Proposal](t)(opened.ProposeUpdate(names...))
		if !proposal.IsEmpty() || len(proposal.Changes()) != 0 {
			t.Errorf("an update of %v would do %q", names, saidOf(proposal.Changes()))
		}
		if applied := mustGet[*engine.Applied](t)(opened.Update(names...)); !applied.IsNoop() || len(applied.Changes()) != 0 {
			t.Errorf("an update of %v did %q", names, saidOf(applied.Changes()))
		}
	}
	expect(t, "installed", heldIn(t, opened), "app@2.0.0_"+embedT1)
}

// A tree that is there is opened with its configuration given or with a way
// to read it, and with neither that is said before anything is done.
func TestATreeIsNotOpenedWithNoWayToHaveItsConfiguration(t *testing.T) {
	const said = "tree.pkl: no way to read the tree's configuration was given: give the configuration, or a loader such as treefile.Config"
	root := filepath.Join(t.TempDir(), "tree")
	file := filepath.Join(root, ".ops", "tree.pkl")
	neither := engine.Open{Which: engine.At(root)}
	refused := func(what string, err error) {
		t.Helper()
		if codeOf(err) != "invalid-request" || err.Error() != said {
			t.Errorf("%s: %v", what, err)
		}
	}
	// it is what the tree itself says of being opened with no loader
	_, err := tree.Open(root, tree.ReadOnly, nil)
	refused("the tree", err)

	// where there is no tree: nothing is opened, and nothing is made
	if got, err := neither.Root(); got != root || err != nil || neither.Ready() {
		t.Errorf("root %q %v, ready %t", got, err, neither.Ready())
	}
	_, err = neither.Open(t.Context())
	refused("to open what is not there", err)
	_, err = neither.WithTreefile(t.Context(), treefileOf(t, nil))
	refused("with a Treefile, where there is no tree", err)
	forcing := neither
	forcing.Force = true
	_, err = forcing.Init(linuxTree(t))
	refused("to make one over another, where there is none", err)
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("something was made at %s", root)
	}

	// a tree is made with neither: it has what it was made with, and
	// nothing is read
	made := mustGet[*engine.Orbital](t)(neither.Init(linuxTree(t)))
	if made.Tree().Config() != linuxTree(t) {
		t.Errorf("made with %+v", made.Tree().Config())
	}
	made.Close()
	if got, err := neither.Root(); got != root || err != nil || !neither.Ready() {
		t.Errorf("root %q %v, ready %t", got, err, neither.Ready())
	}

	// and now that there is one, nothing of it is changed
	kept := filepath.Join(root, ".ops", "cache", "kept")
	if err := os.WriteFile(kept, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, writable := range []bool{false, true} {
		opening := neither
		opening.Writable, opening.SwitchUser = writable, writable
		_, err = opening.Open(t.Context())
		refused("to open", err)
	}
	different := treefileOf(t, withReversible(9))
	_, err = neither.WithTreefile(t.Context(), different)
	refused("with a Treefile", err)
	_, err = forcing.Init(linuxTree(t))
	refused("to make one over another", err)
	if text, err := os.ReadFile(file); err != nil || string(text) != linuxTree(t).PKL() {
		t.Errorf("the file says %q: %v", text, err)
	}
	if _, err := os.Lstat(kept); err != nil {
		t.Errorf("the tree was destroyed: %v", err)
	}

	// with the configuration given, nothing is read: not by a loader either
	given := linuxTree(t)
	never := func(path string) (tree.Config, error) {
		t.Errorf("%s was read", path)
		return tree.Config{}, errors.New("read")
	}
	for _, opening := range []engine.Open{
		{Which: engine.At(root), Config: &given},
		{Which: engine.At(root), Config: &given, LoadConfig: never},
	} {
		reader := mustGet[*engine.Orbital](t)(opening.Open(t.Context()))
		if reader.Tree().Config() != given {
			t.Errorf("opened with %+v", reader.Tree().Config())
		}
		reader.Close()
	}
	// with a loader, what it reads of the tree's file is the configuration
	other := linuxTree(t)
	other.Reversible = 7
	var asked []string
	loading := engine.Open{Which: engine.At(root), LoadConfig: func(path string) (tree.Config, error) {
		asked = append(asked, path)
		return other, nil
	}}
	reader := mustGet[*engine.Orbital](t)(loading.Open(t.Context()))
	if reader.Tree().Config() != other || len(asked) != 1 || asked[0] != file {
		t.Errorf("opened with %+v, asked for %q", reader.Tree().Config(), asked)
	}
	reader.Close()
	// and what it fails with is what opening fails with
	failing := engine.Open{Which: engine.At(root), LoadConfig: func(string) (tree.Config, error) {
		return tree.Config{}, &orbital.Error{Code: orbital.CodePkl, Message: "tree.pkl: not read"}
	}}
	if _, err := failing.Open(t.Context()); codeOf(err) != "pkl" || err.Error() != "tree.pkl: not read" {
		t.Errorf("%v", err)
	}

	// one is made over another with either: the one that is there is opened
	// to be destroyed
	for _, opening := range []engine.Open{
		{Which: engine.At(root), Force: true, Config: &given},
		{Which: engine.At(root), Force: true, LoadConfig: asWritten},
	} {
		if err := os.WriteFile(kept, []byte("kept"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustGet[*engine.Orbital](t)(opening.Init(given)).Close()
		if _, err := os.Lstat(kept); !os.IsNotExist(err) {
			t.Errorf("the tree that was there was not destroyed: %v", err)
		}
	}
}

// A tree is looked at against what is installed, and put right: only what
// differs is written, from an archive that is fetched again where the cache
// has it no more.
func TestATreeIsLookedAtAndPutRight(t *testing.T) {
	opened, root := embedTree(t)
	mustGet[*engine.Applied](t)(opened.Install(embedTarget(t, "app"), embedTarget(t, "aws")))
	said := func(issues []tree.Issue) string {
		lines := []string{}
		for _, issue := range issues {
			lines = append(lines, issue.Package.Name.String()+" "+issue.Path+" "+string(issue.Fault.Code))
		}
		return strings.Join(lines, ", ")
	}
	if got := said(mustGet[[]tree.Issue](t)(opened.Verify())); got != "" {
		t.Fatalf("what was installed: %s", got)
	}
	was, err := os.ReadFile(filepath.Join(root, "bin/app"))
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "bin/app"), []byte("something else entirely"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "bin/aws")); err != nil {
		t.Fatal(err)
	}
	if got := said(mustGet[[]tree.Issue](t)(opened.Verify())); got != "app bin/app size, aws bin/aws missing" {
		t.Errorf("found: %s", got)
	}
	// one package alone, by its name
	if got := said(mustGet[[]tree.Issue](t)(opened.Verify(embedRef(t, "app")))); got != "app bin/app size" {
		t.Errorf("found for app: %s", got)
	}
	if _, err := opened.Verify(embedRef(t, "lib")); codeOf(err) != "not-installed" {
		t.Errorf("%v", err)
	}

	// the archives are not in the cache any more
	deleted := 0
	filepath.WalkDir(filepath.Join(root, ".ops"), func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".opkg") {
			if os.Remove(path) == nil {
				deleted++
			}
		}
		return nil
	})
	if deleted == 0 {
		t.Fatal("no archive was in the cache")
	}
	done := mustGet[tree.Repaired](t)(opened.Repair(embedRef(t, "app")))
	if len(done.Unrepaired) != 0 || said(done.Repaired) != "app bin/app size" {
		t.Errorf("repaired %s, left %v", said(done.Repaired), done.Unrepaired)
	}
	if now, _ := os.ReadFile(filepath.Join(root, "bin/app")); string(now) != string(was) {
		t.Errorf("bin/app holds %q", now)
	}
	// the other package is as it was left
	if got := said(mustGet[[]tree.Issue](t)(opened.Verify())); got != "aws bin/aws missing" {
		t.Errorf("left: %s", got)
	}
	done = mustGet[tree.Repaired](t)(opened.Repair())
	if len(done.Unrepaired) != 0 || said(done.Repaired) != "aws bin/aws missing" {
		t.Errorf("repaired %s, left %v", said(done.Repaired), done.Unrepaired)
	}
	if got := said(mustGet[[]tree.Issue](t)(opened.Verify())); got != "" {
		t.Errorf("after: %s", got)
	}
}
