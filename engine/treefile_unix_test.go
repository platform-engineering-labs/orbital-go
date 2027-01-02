//go:build unix

package engine_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// treefileOf is a Treefile for linux-arm64 with the repository of
// a.example, the packages given, and more.
func treefileOf(t *testing.T, more map[string]any, packages ...string) *engine.Treefile {
	t.Helper()
	listed := []any{}
	for _, name := range packages {
		listed = append(listed, "a.example/"+name)
	}
	said := map[string]any{
		"os": "linux", "arch": "arm64",
		"repositories": []any{map[string]any{
			"address":  "https://r.example/a.example/main",
			"channels": []any{"stable"},
		}},
		"packages": listed,
	}
	for name, value := range more {
		said[name] = value
	}
	return treefileFrom(t, said)
}

// withHistory is what a Treefile says of how many transactions can be
// reversed.
func withHistory(count int) map[string]any {
	return map[string]any{"history": json.Number(strconv.Itoa(count))}
}

// treefileFrom is the Treefile that a file which says said evaluates to:
// what Pkl gives of one, with no Pkl evaluated. That a Treefile is evaluated
// with Pkl is tested in the package treefile.
func treefileFrom(t *testing.T, said map[string]any) *engine.Treefile {
	t.Helper()
	return mustGet[*engine.Treefile](t)(engine.TreefileOf(said))
}

func TestATreefileMakesATreeAndMakesItBeWhatItSays(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	remote := publisherOnly(t)
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Remote: remote, Clock: func() time.Time { return refreshNow }}
	}
	with := func(file *engine.Treefile) *engine.Orbital {
		t.Helper()
		return mustGet[*engine.Orbital](t)(open().WithTreefile(t.Context(), file))
	}
	apply := func(opened *engine.Orbital, file *engine.Treefile) *tree.TransactionID {
		t.Helper()
		return mustGet[*engine.Applied](t)(opened.ApplyTreefile(file)).Transaction
	}

	// there is no tree, and one is made with what the file says
	file := treefileOf(t, nil, "app")
	made := with(file)
	expect(t, "listed", listedIn(t, made), "a.example/main")
	if platform := made.Tree().Config().Platform.String(); platform != "linux-arm64" {
		t.Errorf("the tree is for %s", platform)
	}
	expect(t, "installed", installedOf(t, made.Tree()))
	first := apply(made, file)
	if first == nil {
		t.Fatal("nothing was done")
	}
	expect(t, "installed", installedOf(t, made.Tree()), "app@1.0.0!", "lib@1.0.0")
	// again, and there is nothing to do
	if again := apply(made, file); again != nil {
		t.Errorf("%v", again)
	}
	made.Close()

	// another file: what it lists that is missing comes, what it does not
	// list and nothing needs goes, and what stays is asked for as the file
	// has it
	file = treefileOf(t, withHistory(2), "tool", "lib")
	opened := with(file)
	if history := opened.Tree().Config().History; history != 2 {
		t.Errorf("history is %d", history)
	}
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeTreefile(file))
	expect(t, "proposed", written(proposal.Operations()), "+tool@1.0.0!", "-app@1.0.0")
	wantJobs := []solve.Job{installJob(t, "tool"), installJob(t, "lib"), {Kind: solve.JobRemove, Name: nameOf(t, "app")}}
	if !slices.EqualFunc(proposal.Jobs(), wantJobs, func(a, b solve.Job) bool {
		return a.Kind == b.Kind && a.Name == b.Name && a.Dependents == b.Dependents &&
			a.Requirement.Name == b.Requirement.Name && a.Requirement.Operator == b.Requirement.Operator
	}) {
		t.Errorf("jobs %+v", proposal.Jobs())
	}
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0")
	second := mustGet[*engine.Applied](t)(opened.Apply(proposal)).Transaction
	expect(t, "installed", installedOf(t, opened.Tree()), "lib@1.0.0!", "tool@1.0.0!")
	if readIn(opened.Tree(), "bin/app") != "" {
		t.Error("app is still in the tree")
	}
	opened.Close()
	// the configuration was written, and is what the tree is opened with
	reader := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	if history := reader.Tree().Config().History; history != 2 {
		t.Errorf("history is %d", history)
	}
	// what a Treefile did is a transaction
	if all := mustGet[[]tree.TransactionStatus](t)(reader.Transactions()); len(all) != 2 || second == nil {
		t.Errorf("%v", all)
	}
	reader.Close()

	file = treefileOf(t, withHistory(2), "tool")
	opened = with(file)
	lib := refOf(t, "lib")
	mustGet[[]bool](t)(opened.Freeze(lib))
	// a frozen package that the file does not want stops it
	if _, err := opened.ProposeTreefile(file); codeOf(err) != "frozen" {
		t.Errorf("%v", err)
	}
	mustGet[[]bool](t)(opened.Thaw(lib))
	apply(opened, file)
	expect(t, "installed", installedOf(t, opened.Tree()), "tool@1.0.0!")
	apply(opened, treefileOf(t, withHistory(2), "tool", "lib"))
	file = treefileOf(t, withHistory(2), "tool", "app")
	proposal = mustGet[*engine.Proposal](t)(opened.ProposeTreefile(file))
	expect(t, "proposed", written(proposal.Operations()), "+app@1.0.0!")
	mustGet[*engine.Applied](t)(opened.Apply(proposal))
	// lib stays, since app needs it, and is no longer asked for
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0", "tool@1.0.0!")
	opened.Close()

	// a file for another platform is not this tree's
	other := treefileFrom(t, map[string]any{"os": "darwin"})
	if _, err := open().WithTreefile(t.Context(), other); codeOf(err) != string(orbital.CodeInvalidPlatform) {
		t.Errorf("%v", err)
	}

	// a file that says nothing of the platform is of the tree's own, and
	// one with no repositories and no packages leaves none
	nothing := treefileFrom(t, map[string]any{})
	opened = with(nothing)
	defer opened.Close()
	expect(t, "listed", listedIn(t, opened))
	if history := opened.Tree().Config().History; history != 5 {
		t.Errorf("history is %d", history)
	}
	proposal = mustGet[*engine.Proposal](t)(opened.ProposeTreefile(nothing))
	expect(t, "proposed", written(proposal.Operations()), "-tool@1.0.0", "-app@1.0.0", "-lib@1.0.0")
	mustGet[*engine.Applied](t)(opened.Apply(proposal))
	expect(t, "installed", installedOf(t, opened.Tree()))
}

// heard is what was said of what was done, each event as a line.
type heard struct{ lines []string }

func (h *heard) Event(event tree.Event) {
	shortID := func(id orbital.ID) string { return id.Name.Name.String() + "@" + short(id.Version) }
	line := string(event.Kind)
	switch event.Kind {
	case tree.EventRefreshing:
		line += " " + event.Repository.String()
	case tree.EventRefreshed:
		how := "ok"
		if event.Refreshed.Err != nil {
			how = codeOf(event.Refreshed.Err)
		}
		line += " " + event.Refreshed.Repository.String() + " " + how
	case tree.EventCached, tree.EventVerified:
		line += " " + shortID(event.ID)
	case tree.EventFetching:
		how := "some"
		switch event.Fetched {
		case 0:
			how = "none"
		case event.Size:
			how = "all"
		}
		line += " " + shortID(event.ID) + " " + how
	case tree.EventDoing, tree.EventDone:
		line += fmt.Sprintf(" %s %d/%d", written([]tree.Operation{*event.Operation})[0], event.Place, event.Of)
	}
	h.lines = append(h.lines, line)
}

func (h *heard) take() []string {
	lines := h.lines
	h.lines = nil
	return lines
}

func TestWhatIsDoneToATreeIsSaidAsItIsDone(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	listening := &heard{}
	file := treefileOf(t, nil, "app")
	opening := engine.Open{
		Which: engine.At(root), Remote: publisherOnly(t), Progress: listening,
		Clock: func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(opening.WithTreefile(t.Context(), file))
	defer opened.Close()
	expect(t, "heard", listening.take())

	// a refresh, the packages fetched, and the transaction
	mustGet[*engine.Applied](t)(opened.ApplyTreefile(file))
	expect(t, "heard", listening.take(),
		"refreshing a.example/main", "refreshed a.example/main ok",
		"fetching lib@1.0.0 none", "fetching lib@1.0.0 all", "verified lib@1.0.0",
		"fetching app@1.0.0 none", "fetching app@1.0.0 all", "verified app@1.0.0",
		"doing +lib@1.0.0 1/2", "done +lib@1.0.0 1/2", "doing +app@1.0.0! 2/2", "done +app@1.0.0! 2/2")

	// what is removed, and then what is in the cache already
	lib := refOf(t, "lib")
	mustGet[*engine.Applied](t)(opened.Remove(engine.RemoveDependents, lib))
	expect(t, "heard", listening.take(),
		"doing -app@1.0.0! 1/2", "done -app@1.0.0! 1/2", "doing -lib@1.0.0 2/2", "done -lib@1.0.0 2/2")
	mustGet[*engine.Applied](t)(opened.Install(engine.Package(requestOf(t, "lib"))))
	expect(t, "heard", listening.take(), "cached lib@1.0.0", "doing +lib@1.0.0! 1/1", "done +lib@1.0.0! 1/1")

	// a repository that cannot be refreshed is said too
	other := entryOf(t, "b.example")
	other.Priority = 1
	if err := opened.AddRepository(other); err != nil {
		t.Fatal(err)
	}
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	expect(t, "heard", listening.take(),
		"refreshing a.example/main", "refreshed a.example/main ok",
		"refreshing b.example/main", "refreshed b.example/main trust-lookup")
}

func TestAPackageThatIsGivenAsAFileIsInstalledWithWhatItNeeds(t *testing.T) {
	remote := publisherOnly(t)
	// a publisher with no repository in the tree's trust list
	remote.publisher("c.example")
	ours, theirs := remote.keys["a.example"], remote.keys["c.example"]
	extra := remote.build("a.example", "extra@1.0.0", "all-all", ours, "lib")
	other := remote.build("c.example", "other@1.0.0", "linux-arm64", theirs)
	mac := remote.build("a.example", "mac@1.0.0", "darwin-arm64", ours)
	// one that says it is a.example's, and that a.example did not sign
	forged := remote.build("a.example", "forged@1.0.0", "all-all", theirs)
	const url = "https://dl.example/builds/other.opkg"
	remote.at = map[string]string{url: other}

	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: remote,
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	mustGet[*tree.RefreshReport](t)(opened.Refresh())

	// what is a file, what is at a URL, and what is a name
	target := func(text string) engine.InstallTarget {
		t.Helper()
		return mustGet[engine.InstallTarget](t)(engine.ParseInstallTarget(text))
	}
	for text, want := range map[string]engine.InstallTarget{
		"./extra.opkg": engine.File("./extra.opkg"), url: engine.URL(url), "file:///tmp/x": engine.File("/tmp/x"),
	} {
		if got := target(text); got != want {
			t.Errorf("%q is %+v", text, got)
		}
	}
	if named := target("a.example/extra@1.0.0"); named.File != "" || named.URL != "" || named.Request.String() != "a.example/extra@1.0.0" {
		t.Errorf("%+v", named)
	}
	if _, err := engine.ParseInstallTarget("file://elsewhere/x"); codeOf(err) != "invalid-request" {
		t.Errorf("%v", err)
	}
	if !engine.IsFile("./extra.opkg") || !engine.IsFile(url) || engine.IsFile("extra@1.0.0") {
		t.Error("what is a file and what is a name are not told apart")
	}

	// a file is installed with a package that is asked for by name, in one:
	// it joins what there is, and what it needs comes from the repository
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeInstall(engine.File(extra), engine.Package(requestOf(t, "tool"))))
	expect(t, "proposed", written(proposal.Operations()), "+lib@1.0.0", "+extra@1.0.0!", "+tool@1.0.0!")
	// what was given is not fetched
	var fetched []string
	for _, one := range proposal.Fetch() {
		fetched = append(fetched, one.ID.Name.Name.String())
	}
	expect(t, "fetched", fetched, "lib", "tool")
	mustGet[*engine.Applied](t)(opened.Apply(proposal))
	if readIn(opened.Tree(), "bin/extra") != "extra 1.0.0" {
		t.Error("extra was not installed")
	}
	// it is kept in the cache as any package is, so it can be put back
	removed := mustGet[*engine.Applied](t)(opened.Remove(engine.KeepDependents, refOf(t, "extra"))).Transaction
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	back := mustGet[*engine.Proposal](t)(opened.ProposeReversal(*removed))
	if len(back.Fetch()) != 0 {
		t.Errorf("%v", back.Fetch())
	}
	mustGet[*engine.Applied](t)(opened.Apply(back))
	if readIn(opened.Tree(), "bin/extra") == "" {
		t.Error("extra was not put back")
	}

	// one at a URL, of a publisher that has no repository in the trust
	// list: it is fetched, and verified against that publisher's trust
	mustGet[*engine.Applied](t)(opened.Install(target(url)))
	if readIn(opened.Tree(), "bin/other") != "other 1.0.0" {
		t.Error("other was not installed")
	}

	// what does not run on what the tree is for is refused, given as a file
	// URL
	if _, err := opened.Install(target("file://" + mac)); codeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}

	// what its publisher did not sign is not installed, and the file is
	// left as it is
	if _, err := opened.Install(engine.File(forged)); codeOf(err) != "no-valid-signature" {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(forged); err != nil || readIn(opened.Tree(), "bin/forged") != "" {
		t.Errorf("%v", err)
	}

	// what is not there, and what is not a package
	junk := filepath.Join(t.TempDir(), "junk.opkg")
	if err := os.WriteFile(junk, []byte("not a package"), 0o644); err != nil {
		t.Fatal(err)
	}
	for code, given := range map[string]engine.InstallTarget{
		"io": engine.File("missing.opkg"), "no-such-package": engine.URL("https://dl.example/none.opkg"),
		"invalid-archive": engine.File(junk),
	} {
		if _, err := opened.ProposeInstall(given); codeOf(err) != code {
			t.Errorf("%s: %v", code, err)
		}
	}
}

// listing is what a repository lists, each package as name@version platform
// channels.
func listing(listed []engine.Listed) []string {
	lines := []string{}
	for _, one := range listed {
		var channels []string
		for _, channel := range one.Entry.Channels {
			channels = append(channels, channel.String())
		}
		lines = append(lines, one.Entry.Header.Name.String()+"@"+short(one.Entry.Header.Version)+" "+
			one.Platform.String()+" "+strings.Join(channels, ","))
	}
	return lines
}

func TestARepositoryOfTheTrustListIsReadAndChangedByItsName(t *testing.T) {
	remote := publisherOnly(t)
	remote.publisher("b.example")
	remote.publish("a.example", "mac@1.0.0", "darwin-arm64")
	added := remote.build("a.example", "new@2.0.0", "linux-arm64", remote.keys["a.example"])
	// a repository that the trust list has, and that is not made yet
	remote.stores["a.example/next"] = ostore.NewMemoryStore()

	next := entryOf(t, "a.example")
	next.Address = mustGet[repository.Address](t)(repository.ParseAddress("https://r.example/a.example/next"))
	next.Priority = 1
	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: remote,
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example"), entryOf(t, "b.example"), next},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	mustGet[*tree.RefreshReport](t)(opened.Refresh())

	// a repository is named by its publisher and its name, and not by its
	// name alone
	for _, text := range []string{"main", "Not A Name"} {
		if _, err := repository.ParseRepositoryName(text); codeOf(err) != "invalid-repository" {
			t.Errorf("%s: %v", text, err)
		}
	}
	named := func(text string) repository.RepositoryName {
		t.Helper()
		return mustGet[repository.RepositoryName](t)(repository.ParseRepositoryName(text))
	}
	if _, err := opened.Repository(named("c.example/main")); codeOf(err) != "no-such-repository" {
		t.Errorf("%v", err)
	}

	// had once, it is read and changed
	main := mustGet[*engine.TrustedRepository](t)(opened.Repository(named("a.example/main")))
	if main.Name().String() != "a.example/main" || main.Entry().Priority != 0 {
		t.Errorf("%s %d", main.Name(), main.Entry().Priority)
	}
	contents := func(of *engine.TrustedRepository, view engine.View) []string {
		t.Helper()
		return listing(mustGet[[]engine.Listed](t)(of.Contents(view)))
	}

	// what the tree takes from it, and everything it has
	expect(t, "taken", contents(main, engine.Subscribed),
		"app@1.0.0 linux-arm64 stable", "lib@1.0.0 linux-arm64 stable", "tool@1.0.0 all-all stable")
	expect(t, "all", contents(main, engine.All),
		"tool@1.0.0 all-all stable", "mac@1.0.0 darwin-arm64 stable",
		"app@1.0.0 linux-arm64 stable", "lib@1.0.0 linux-arm64 stable")

	// published to, with a channel added and taken away, and yanked
	dev, stable := repository.Channel("dev"), repository.Channel("stable")
	published := mustGet[[]repository.Published](t)(main.Publish([]string{added}, dev))
	if len(published) != 1 || len(published[0].Added) != 1 {
		t.Fatalf("%+v", published)
	}
	id := published[0].Added[0]
	has := func(line string) {
		t.Helper()
		if all := contents(main, engine.All); !slices.Contains(all, line) {
			t.Errorf("%q is not in %q", line, all)
		}
	}
	has("new@2.0.0 linux-arm64 dev")
	mustGet[[]repository.Changed](t)(main.AddToChannel(id, stable))
	has("new@2.0.0 linux-arm64 dev,stable")
	mustGet[[]repository.Changed](t)(main.RemoveFromChannel(id, dev))
	has("new@2.0.0 linux-arm64 stable")
	// what there is to keep it in order with
	linux := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-arm64"))
	if check := mustGet[*repository.Check](t)(main.Check(linux)); len(check.Missing) != 0 {
		t.Errorf("%v", check.Missing)
	}
	for _, kept := range [][]repository.Changed{
		mustGet[[]repository.Changed](t)(main.Prune()), mustGet[[]repository.Changed](t)(main.Repair()),
	} {
		for _, one := range kept {
			if one.Changed {
				t.Errorf("%+v", one)
			}
		}
	}
	// what changes it is done to the platforms that are said, and one that
	// does not have the package has nothing to yank
	intel := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-x8664"))
	if _, err := main.On(intel).Yank(id); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	if yanked := mustGet[[]repository.Changed](t)(main.On(linux).Yank(id)); len(yanked) != 1 {
		t.Errorf("%+v", yanked)
	}
	// the trust the tree has of the publisher is read through it
	if held := mustGet[*tree.Snapshot](t)(opened.Snapshot(entryOf(t, "a.example").Address.Publisher)); held == nil {
		t.Error("there is no snapshot")
	}
	if all := contents(main, engine.All); len(all) != 4 {
		t.Errorf("%q", all)
	}

	// one that is not made yet is made where its entry says, published to,
	// and emptied
	later := mustGet[*engine.TrustedRepository](t)(opened.Repository(named("a.example/next")))
	expect(t, "next", contents(later, engine.Subscribed))
	if _, err := later.Publish([]string{added}, stable); codeOf(err) != "no-such-repository" {
		t.Errorf("%v", err)
	}
	if err := later.Init(); err != nil {
		t.Fatal(err)
	}
	if err := later.Init(); codeOf(err) != "repository-exists" {
		t.Errorf("%v", err)
	}
	mustGet[[]repository.Published](t)(later.Publish([]string{added}, stable))
	expect(t, "next", contents(later, engine.All), "new@2.0.0 linux-arm64 stable")
	if err := later.Reset(); err != nil {
		t.Fatal(err)
	}
	expect(t, "next", contents(later, engine.All))
}

func TestAPackageIsFetchedWithoutBeingInstalledAndAnArchiveChecked(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	remote := publisherOnly(t)
	remote.publisher("c.example")
	remote.publish("a.example", "app@2.0.0", "linux-arm64")
	remote.publish("a.example", "mac@1.0.0", "darwin-arm64")
	forged := remote.build("a.example", "forged@1.0.0", "all-all", remote.keys["c.example"])
	open := engine.Open{
		Which: engine.At(root), Remote: remote, ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock: func() time.Time { return refreshNow },
	}
	mustGet[*engine.Orbital](t)(open.Init(linuxTree(t))).Close()

	// on a tree that was opened to read, and never refreshed
	opened := mustGet[*engine.Orbital](t)(open.Open(t.Context()))
	defer opened.Close()
	to := filepath.Join(t.TempDir(), "fetched")
	names := func(paths []string) []string {
		var names []string
		for _, path := range paths {
			if _, err := os.Stat(path); err != nil {
				t.Error(err)
			}
			names = append(names, filepath.Base(path))
		}
		return names
	}
	// the newest, and a version that is asked for
	got := mustGet[[]string](t)(opened.Fetch(to, nil, requestOf(t, "a.example/app"), requestOf(t, "a.example/app@1.0.0")))
	expect(t, "fetched", names(got), "app@2.0.0_"+built+"-linux-arm64.opkg", "app@1.0.0_"+built+"-linux-arm64.opkg")
	// nothing was installed, and nothing of the tree was changed
	expect(t, "installed", installedOf(t, opened.Tree()))
	if all := mustGet[[]engine.PackageStatus](t)(opened.Available()); len(all) != 0 {
		t.Errorf("%d names", len(all))
	}

	// for a platform the tree is not for
	mac := mustGet[orbital.Platform](t)(orbital.ParsePlatform("darwin-arm64"))
	got = mustGet[[]string](t)(opened.Fetch(to, &mac, requestOf(t, "a.example/mac")))
	expect(t, "fetched", names(got), "mac@1.0.0_"+built+"-darwin-arm64.opkg")
	if _, err := opened.Fetch(to, nil, requestOf(t, "a.example/mac")); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}

	// an archive that is in no tree is checked against its publisher
	if id := mustGet[orbital.ID](t)(opened.VerifyArchive(got[0])); id.Name.String() != "a.example/mac" {
		t.Errorf("%s", id)
	}
	if _, err := opened.VerifyArchive(forged); codeOf(err) != "no-valid-signature" {
		t.Errorf("%v", err)
	}
	if _, err := opened.VerifyArchive(filepath.Join(t.TempDir(), "none.opkg")); codeOf(err) != "io" {
		t.Errorf("%v", err)
	}
}

func TestATreeIsDestroyedAndOneIsMadeOverAnother(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	remote := publisherOnly(t)
	var logged bytes.Buffer
	open := engine.Open{
		Which: engine.At(root), Remote: remote, ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:  func() time.Time { return refreshNow },
		Logger: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	opened := mustGet[*engine.Orbital](t)(open.Init(linuxTree(t)))
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	mustGet[*engine.Applied](t)(opened.Install(engine.Package(requestOf(t, "app"))))
	// something in the tree that no package put there
	mine := filepath.Join(root, "bin", "mine")
	if err := os.WriteFile(mine, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	opened.Close()

	// what was done was logged, to the logger that was given
	for _, said := range []string{
		`msg="created a tree"`, `msg="refreshed repository"`, `msg="fetched a package"`,
		`msg="started transaction"`, `msg="completed operation"`, `msg="finished transaction"`,
	} {
		if !strings.Contains(logged.String(), said) {
			t.Errorf("%s was not logged:\n%s", said, logged.String())
		}
	}

	// a tree is not made over another unless that is asked for
	if _, err := open.Init(linuxTree(t)); codeOf(err) != "tree-exists" {
		t.Errorf("%v", err)
	}
	forcing := open
	forcing.Force = true
	opened = mustGet[*engine.Orbital](t)(forcing.Init(linuxTree(t)))
	expect(t, "installed", installedOf(t, opened.Tree()))
	if readIn(opened.Tree(), "bin/app") != "" || readIn(opened.Tree(), "bin/mine") != "mine" {
		t.Error("what a package put there stayed, or what none did went")
	}

	// destroyed: what packages put there goes, and what did not stays
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	mustGet[*engine.Applied](t)(opened.Install(engine.Package(requestOf(t, "tool"))))
	if err := opened.Destroy(); err != nil {
		t.Fatal(err)
	}
	gone := func(path string) bool { _, err := os.Lstat(path); return os.IsNotExist(err) }
	if open.Ready() || !gone(filepath.Join(root, ".ops")) || !gone(filepath.Join(root, "bin", "tool")) || gone(mine) {
		t.Error("the tree was not destroyed as it is to be")
	}

	// a tree that has nothing else in it goes with its directory
	other := filepath.Join(t.TempDir(), "other")
	empty := mustGet[*engine.Orbital](t)(engine.Open{Which: engine.At(other), Remote: remote}.Init(linuxTree(t)))
	if err := empty.Destroy(); err != nil || !gone(other) {
		t.Errorf("%v", err)
	}

	// with everything in it, when that is asked for: what no package put
	// there goes too
	whole := mustGet[*engine.Orbital](t)(open.Init(linuxTree(t)))
	if err := whole.Purge(); err != nil || gone(mine) == false || !gone(root) {
		t.Errorf("%v", err)
	}

	// a tree that the registry has is forgotten there when it is destroyed
	kept := filepath.Join(t.TempDir(), "registry")
	name := mustGet[orbital.Name](t)(orbital.ParseName("mine"))
	second := filepath.Join(t.TempDir(), "second")
	mustGet[*engine.Orbital](t)(engine.Open{Which: engine.At(second), Remote: remote}.Init(linuxTree(t))).Close()
	registered := open
	registered.Registry, registered.Writable = kept, true
	registry := mustGet[*tree.Registry](t)(tree.OpenOrCreateRegistry(kept))
	defer registry.Close()
	listed := func() string {
		t.Helper()
		line := fmt.Sprint(len(mustGet[[]tree.Listed](t)(registry.List())))
		if current := mustGet[*tree.Registered](t)(registry.Current()); current != nil {
			line += " " + current.Name.String()
		}
		return line
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// the current tree that is the only one is not destroyed, and nothing
	// of it is deleted
	made := mustGet[*engine.Orbital](t)(registered.Init(linuxTree(t)))
	must(registry.Add(name, root))
	must(registry.Switch(name))
	current := engine.Open{Which: engine.Current(), Remote: remote, Registry: kept}
	if at, err := current.Root(); err != nil || filepath.Base(at) != "tree" {
		t.Errorf("%s %v", at, err)
	}
	if err := made.Destroy(); codeOf(err) != "invalid-request" || !open.Ready() || listed() != "1 mine" {
		t.Errorf("%v, %s", err, listed())
	}
	made.Close()

	// with another, it is destroyed and forgotten, and the first of the
	// rest is the current tree
	must(registry.Add(mustGet[orbital.Name](t)(orbital.ParseName("other")), second))
	for _, everything := range []bool{false, true} {
		opened := mustGet[*engine.Orbital](t)(registered.Open(t.Context()))
		destroy := opened.Destroy
		if everything {
			destroy = opened.Purge
		}
		must(destroy())
		if open.Ready() || listed() != "1 other" {
			t.Errorf("%s", listed())
		}
		// and one that is not the current tree is destroyed as it is
		mustGet[*engine.Orbital](t)(open.Init(linuxTree(t))).Close()
		must(registry.Add(name, root))
		must(mustGet[*engine.Orbital](t)(registered.Open(t.Context())).Destroy())
		if listed() != "1 other" {
			t.Errorf("%s", listed())
		}
		mustGet[*engine.Orbital](t)(open.Init(linuxTree(t))).Close()
		must(registry.Add(name, root))
		must(registry.Switch(name))
	}
	unregistered := open
	unregistered.Writable = true
	must(mustGet[*engine.Orbital](t)(unregistered.Open(t.Context())).Purge())

	// one that was opened to read is not destroyed
	mustGet[*engine.Orbital](t)(open.Init(linuxTree(t))).Close()
	reader := mustGet[*engine.Orbital](t)(open.Open(t.Context()))
	defer reader.Close()
	if err := reader.Purge(); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	if err := reader.Destroy(); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
}

func TestATreeThatMayNotBeDestroyedIsNotForgotten(t *testing.T) {
	root, second := filepath.Join(t.TempDir(), "tree"), filepath.Join(t.TempDir(), "second")
	kept := filepath.Join(t.TempDir(), "registry")
	remote := publisherOnly(t)
	open := func(root string) engine.Open {
		return engine.Open{Which: engine.At(root), Remote: remote, Registry: kept}
	}
	mustGet[*engine.Orbital](t)(open(root).Init(linuxTree(t))).Close()
	mustGet[*engine.Orbital](t)(open(second).Init(linuxTree(t))).Close()
	registry := mustGet[*tree.Registry](t)(tree.OpenOrCreateRegistry(kept))
	defer registry.Close()
	for name, path := range map[string]string{"mine": root, "other": second} {
		if err := registry.Add(mustGet[orbital.Name](t)(orbital.ParseName(name)), path); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.Switch(mustGet[orbital.Name](t)(orbital.ParseName("other"))); err != nil {
		t.Fatal(err)
	}

	// opened to read, neither the one that is current nor the one that is
	// not is destroyed, and the registry is as it was
	for _, which := range []string{root, second} {
		for _, everything := range []bool{false, true} {
			reader := mustGet[*engine.Orbital](t)(open(which).Open(t.Context()))
			destroy := reader.Destroy
			if everything {
				destroy = reader.Purge
			}
			if err := destroy(); codeOf(err) != "read-only" {
				t.Errorf("%v", err)
			}
			reader.Close()
			current := mustGet[*tree.Registered](t)(registry.Current())
			listed := mustGet[[]tree.Listed](t)(registry.List())
			if !open(which).Ready() || len(listed) != 2 || current == nil || current.Name.String() != "other" {
				t.Errorf("%v %v", listed, current)
			}
		}
	}
}

func TestATrustListThatIsRefusedChangesNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	remote := publisherOnly(t)
	remote.publisher("b.example")
	open := engine.Open{Which: engine.At(root), Remote: remote, Clock: func() time.Time { return refreshNow }}
	making := open
	making.ManagedRepositories = []tree.TrustEntry{entryOf(t, "a.example")}
	made := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	mustGet[*tree.RefreshReport](t)(made.Refresh())
	publisher := opki.MustParseDomain("a.example")
	snapshot := func(opened *engine.Orbital) bool {
		t.Helper()
		return mustGet[*tree.Snapshot](t)(opened.Tree().Snapshot(publisher, refreshNow)) != nil
	}
	if !snapshot(made) {
		t.Fatal("there is no snapshot to lose")
	}
	made.Close()

	// another in its place, which is no entry: it has no channel. One that
	// is good beside it changes nothing either, and nor does a repository
	// that is said twice.
	bad := entryOf(t, "b.example")
	bad.Channels = nil
	for code, declared := range map[string][]tree.TrustEntry{
		"invalid-channel":    {entryOf(t, "b.example"), bad},
		"invalid-repository": {entryOf(t, "b.example"), entryOf(t, "b.example")},
	} {
		declaring := open
		declaring.Writable, declaring.Managed, declaring.ManagedRepositories = true, true, declared
		if _, err := declaring.Open(t.Context()); codeOf(err) != code {
			t.Errorf("%s: %v", code, err)
		}
	}
	alone := open
	alone.Writable, alone.Managed, alone.ManagedRepositories = true, true, []tree.TrustEntry{bad}
	if _, err := alone.Open(t.Context()); codeOf(err) != "invalid-channel" {
		t.Errorf("%v", err)
	}

	// the list is as it was, and so is the snapshot of its publisher
	reader := mustGet[*engine.Orbital](t)(open.Open(t.Context()))
	defer reader.Close()
	expect(t, "listed", listedIn(t, reader), "a.example/main")
	if !snapshot(reader) {
		t.Error("the snapshot is gone")
	}
}

func TestATreefileThatAProgramMadeIsLookedAtBeforeItIsUsed(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	remote := publisherOnly(t)
	open := engine.Open{Which: engine.At(root), Remote: remote, Clock: func() time.Time { return refreshNow }}
	good := treefileOf(t, nil, "app")
	opened := mustGet[*engine.Orbital](t)(open.WithTreefile(t.Context(), good))
	mustGet[*engine.Applied](t)(opened.ApplyTreefile(good))
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0")

	// one that lists a package without its publisher: it is not left out,
	// which would remove what is installed
	made := *good
	made.Packages = []orbital.Request{requestOf(t, "app")}
	if err := made.Validate(); codeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	if _, err := made.Requirements(); codeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	if _, err := opened.ProposeTreefile(&made); codeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	if _, err := opened.ApplyTreefile(&made); codeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	opened.Close()
	if _, err := open.WithTreefile(t.Context(), &made); codeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}

	// one that tells the tree what a Treefile may not: a namespace of the
	// tree's own, one that is none, a name that is none, and a name twice
	told := func(namespace string, names ...string) *engine.Treefile {
		made := *good
		var settings []tree.Setting
		for _, name := range names {
			settings = append(settings, tree.Setting{Name: name, Kind: "String", Value: "x"})
		}
		made.Told = map[string][]tree.Setting{namespace: settings}
		return &made
	}
	if err := told("app", "port", "log-level", "a.b").Validate(); err != nil {
		t.Errorf("%v", err)
	}
	for _, made := range []*engine.Treefile{
		told("tree", "history"), told("properties", "channel"), told("sys", "cores"),
		told("a.b", "c"), told("", "c"), told("app", "a name"), told("app", ""), told("app", "port", "port"),
	} {
		if err := made.Validate(); codeOf(err) != "invalid-treefile" {
			t.Errorf("%v: %v", made.Told, err)
		}
		if _, err := open.WithTreefile(t.Context(), made); codeOf(err) != "invalid-treefile" {
			t.Errorf("%v: %v", made.Told, err)
		}
	}

	// and one whose repositories are not ones: the tree's are as they were
	made = *good
	made.Repositories = []tree.TrustEntry{good.Repositories[0]}
	made.Repositories[0].Channels = nil
	if _, err := open.WithTreefile(t.Context(), &made); codeOf(err) != "invalid-channel" {
		t.Errorf("%v", err)
	}
	made = *good
	made.Repositories = []tree.TrustEntry{good.Repositories[0], good.Repositories[0]}
	if _, err := open.WithTreefile(t.Context(), &made); codeOf(err) != "invalid-treefile" {
		t.Errorf("%v", err)
	}
	reader := mustGet[*engine.Orbital](t)(open.Open(t.Context()))
	defer reader.Close()
	expect(t, "listed", listedIn(t, reader), "a.example/main")
	expect(t, "installed", installedOf(t, reader.Tree()), "app@1.0.0!", "lib@1.0.0")
}

func TestTwoPackagesAreNotFetchedToOneFile(t *testing.T) {
	remote := publisherOnly(t)
	remote.publisher("b.example")
	remote.publish("b.example", "tool@1.0.0", "all-all")
	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: remote,
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example"), entryOf(t, "b.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()

	// a tool of each publisher, of one version, built at one time, for one
	// platform: their archives have one name
	to := filepath.Join(t.TempDir(), "fetched")
	ours, theirs := requestOf(t, "a.example/tool"), requestOf(t, "b.example/tool")
	if _, err := opened.Fetch(to, nil, ours, theirs); codeOf(err) != "invalid-request" {
		t.Errorf("%v", err)
	}
	// nothing was written
	if _, err := os.Stat(to); !os.IsNotExist(err) {
		t.Errorf("%v", err)
	}

	// one, and then the other where the first is: it is not written over
	got := mustGet[[]string](t)(opened.Fetch(to, nil, ours))
	first := mustGet[[]byte](t)(os.ReadFile(got[0]))
	if _, err := opened.Fetch(to, nil, theirs); codeOf(err) != "invalid-request" {
		t.Errorf("%v", err)
	}
	if !bytes.Equal(mustGet[[]byte](t)(os.ReadFile(got[0])), first) {
		t.Error("the archive that was there was written over")
	}
	// the same again is the same file, and to another directory is well
	if again := mustGet[[]string](t)(opened.Fetch(to, nil, ours)); !slices.Equal(again, got) {
		t.Errorf("%v", again)
	}
	mustGet[[]string](t)(opened.Fetch(filepath.Join(t.TempDir(), "other"), nil, theirs))
}

func TestATreeIsOpenedAndReadWithNothingToReachOutsideIt(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	// made and changed with what reaches outside it given
	making := engine.Open{
		Which: engine.At(root), Remote: publisherOnly(t),
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	made := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	mustGet[*tree.RefreshReport](t)(made.Refresh())
	mustGet[*engine.Applied](t)(made.Install(engine.Package(requestOf(t, "app"))))
	made.Close()

	// and then opened with none: what only reads the tree needs none
	opened := mustGet[*engine.Orbital](t)(engine.Open{Which: engine.At(root)}.Open(t.Context()))
	defer opened.Close()
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0")
	expect(t, "listed", listedIn(t, opened), "a.example/main")
	if all := mustGet[[]engine.PackageStatus](t)(opened.Available()); len(all) != 3 {
		t.Errorf("%d names", len(all))
	}
	if status := mustGet[*engine.PackageStatus](t)(opened.Status(refOf(t, "lib"))); status.Installed == nil {
		t.Error("lib is installed, and is not said to be")
	}
	main := mustGet[repository.RepositoryName](t)(repository.ParseRepositoryName("a.example/main"))
	had := mustGet[*engine.TrustedRepository](t)(opened.Repository(main))
	if listed := mustGet[[]engine.Listed](t)(had.Contents(engine.Subscribed)); len(listed) != 3 {
		t.Errorf("%d listed", len(listed))
	}
	// what has to reach outside says that nothing was given to
	linux := mustGet[orbital.Platform](t)(orbital.ParsePlatform("linux-arm64"))
	if _, err := had.Check(linux); codeOf(err) != "invalid-request" {
		t.Errorf("%v", err)
	}
}

func TestAProposalSaysWhatWouldChangeAndApplyingItWhatDid(t *testing.T) {
	file := treefileOf(t, nil, "app")
	opening := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: publisherOnly(t),
		Clock: func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(opening.WithTreefile(t.Context(), file))
	defer opened.Close()
	mustGet[*tree.RefreshReport](t)(opened.Refresh())

	// packages are installed, and none that stays is recorded anew
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeTreefile(file))
	if proposal.IsEmpty() || proposal.IsNoop() || len(proposal.Marks()) != 0 {
		t.Errorf("%+v", proposal.Marks())
	}
	applied := mustGet[*engine.Applied](t)(opened.Apply(proposal))
	if applied.Transaction == nil || len(applied.Marked) != 0 || applied.IsNoop() {
		t.Errorf("%+v", applied)
	}

	// the same again changes nothing at all
	again := mustGet[*engine.Proposal](t)(opened.ProposeTreefile(file))
	if !again.IsEmpty() || !again.IsNoop() {
		t.Error("the same again would change something")
	}
	if applied := mustGet[*engine.Applied](t)(opened.Apply(again)); !applied.IsNoop() {
		t.Errorf("%+v", applied)
	}

	// a file that lists what was only needed: no package is installed or
	// removed, and yet something would change, which is said
	both := treefileOf(t, nil, "app", "lib")
	proposal = mustGet[*engine.Proposal](t)(opened.ProposeTreefile(both))
	marks := proposal.Marks()
	if !proposal.IsEmpty() || proposal.IsNoop() || len(marks) != 1 ||
		marks[0].Name.String() != "a.example/lib" || !marks[0].Requested {
		t.Errorf("%+v", marks)
	}
	applied = mustGet[*engine.Applied](t)(opened.Apply(proposal))
	if applied.Transaction != nil || !slices.Equal(applied.Marked, marks) || applied.IsNoop() {
		t.Errorf("%+v", applied)
	}
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0!")
	if all := mustGet[[]tree.TransactionStatus](t)(opened.Transactions()); len(all) != 1 {
		t.Errorf("%v", all)
	}

	// one that is asked for by name says no such thing
	named := mustGet[*engine.Proposal](t)(opened.ProposeInstall(engine.Package(requestOf(t, "tool"))))
	if len(named.Marks()) != 0 || named.IsNoop() {
		t.Errorf("%+v", named.Marks())
	}
	if there := mustGet[*engine.Proposal](t)(opened.ProposeInstall(engine.Package(requestOf(t, "app")))); !there.IsNoop() {
		t.Error("installing what is installed would change something")
	}
}

func TestARefreshSaysWhetherItWasWhole(t *testing.T) {
	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: publisherOnly(t),
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	report := mustGet[*tree.RefreshReport](t)(opened.Refresh())
	if !report.IsComplete() || len(report.Failures()) != 0 || len(report.Unverified()) != 0 || len(report.Repositories) != 1 {
		t.Errorf("%+v", report)
	}

	// a repository that cannot be refreshed does not stop the other, and
	// the refresh says that it was not whole, and why
	unreachable := entryOf(t, "b.example")
	unreachable.Priority = 1
	if err := opened.AddRepository(unreachable); err != nil {
		t.Fatal(err)
	}
	report = mustGet[*tree.RefreshReport](t)(opened.Refresh())
	failures := report.Failures()
	if report.IsComplete() || len(failures) != 1 || failures[0].Repository.String() != "b.example/main" ||
		codeOf(failures[0].Err) != "trust-lookup" {
		t.Errorf("%+v", failures)
	}
	if len(report.Repositories) != 2 || report.Repositories[0].Err != nil {
		t.Errorf("%+v", report.Repositories)
	}
}

// countingTrust is what looks up trust, counting what it is asked: a
// program's own, in the place of the standard one.
type countingTrust struct {
	tree.TrustLookup
	asked *int
}

func (c countingTrust) Trust(publisher opki.Domain, held *opki.DomainTrust) (*opki.DomainTrust, error) {
	*c.asked++
	return c.TrustLookup.Trust(publisher, held)
}

func TestWhatReachesOutsideIsPutTogetherFromParts(t *testing.T) {
	outside := publisherOnly(t)
	asked := 0
	// a program's own lookup of trust, with the stores and the fetching that
	// there were
	remote := tree.Provided{TrustLookup: countingTrust{outside, &asked}, Backends: outside, Fetcher: outside}
	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: remote,
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	if report := mustGet[*tree.RefreshReport](t)(opened.Refresh()); !report.IsComplete() {
		t.Errorf("%+v", report.Failures())
	}
	mustGet[*engine.Applied](t)(opened.Install(engine.Package(requestOf(t, "app"))))
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0")
	// the trust was looked up through the program's own, and the
	// repositories were reached through the others
	if asked == 0 || len(outside.reached) == 0 {
		t.Errorf("asked %d, reached %v", asked, outside.reached)
	}
}

// served is a repository that is in no store: what is asked of it is asked
// as operations, as it would be of a server, and written down.
type served struct {
	*outside
	asked *[]string
}

func (s served) Store(entry tree.TrustEntry) (ostore.Store, error) {
	return nil, &orbital.Error{Code: orbital.CodeInvalidRepository, Message: entry.Repository().String() + " is in no store"}
}

func (s served) Operations(entry tree.TrustEntry) (repository.Operations, error) {
	return asked{name: entry.Repository().String(), asked: s.asked}, nil
}

type asked struct {
	name  string
	asked *[]string
}

func (a asked) note(format string, args ...any) {
	*a.asked = append(*a.asked, a.name+" "+fmt.Sprintf(format, args...))
}

func (a asked) Init() error  { a.note("init"); return nil }
func (a asked) Reset() error { a.note("reset"); return nil }
func (a asked) Publish(archives []string, channels []repository.Channel, prune uint32) ([]repository.Published, error) {
	a.note("publish %d keeping %d", len(archives), prune)
	return nil, nil
}
func (a asked) Yank(id orbital.ID, _ []orbital.Platform) ([]repository.Changed, error) {
	a.note("yank %s", id)
	return nil, nil
}
func (a asked) AddToChannel(id orbital.ID, channel repository.Channel, _ []orbital.Platform) ([]repository.Changed, error) {
	a.note("add %s to %s", id, channel)
	return nil, nil
}
func (a asked) RemoveFromChannel(id orbital.ID, channel repository.Channel, _ []orbital.Platform) ([]repository.Changed, error) {
	a.note("remove %s from %s", id, channel)
	return nil, nil
}
func (a asked) Prune(count uint32, _ []orbital.Platform) ([]repository.Changed, error) {
	a.note("prune to %d", count)
	return nil, nil
}
func (a asked) Check(platform orbital.Platform) (*repository.Check, error) {
	a.note("check %s", platform)
	return &repository.Check{}, nil
}
func (a asked) Repair(_ []orbital.Platform) ([]repository.Changed, error) {
	a.note("repair")
	return nil, nil
}
func (a asked) GC(platform orbital.Platform, _ time.Time) ([]ostore.ObjectKey, error) {
	a.note("gc %s", platform)
	return nil, nil
}

func TestARepositoryThatIsInNoStoreIsChangedByOperations(t *testing.T) {
	outside := publisherOnly(t)
	var noted []string
	remote := tree.Provided{TrustLookup: outside, Backends: served{outside, &noted}, Fetcher: outside}
	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: remote,
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	// it is read as any repository is: from the copies a tree keeps
	if report := mustGet[*tree.RefreshReport](t)(opened.Refresh()); !report.IsComplete() {
		t.Errorf("%+v", report.Failures())
	}
	mustGet[*engine.Applied](t)(opened.Install(engine.Package(requestOf(t, "app"))))
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0")

	// and changed by what it is asked, with no store reached
	main := entryOf(t, "a.example").Repository()
	handle := mustGet[*engine.TrustedRepository](t)(opened.Repository(main))
	lib, edge := idOf(t, "lib@1.0.0"), mustGet[repository.Channel](t)(repository.ParseChannel("edge"))
	mustGet[[]repository.Changed](t)(handle.AddToChannel(lib, edge))
	mustGet[[]repository.Changed](t)(handle.RemoveFromChannel(lib, edge))
	mustGet[[]repository.Changed](t)(handle.Yank(lib))
	mustGet[[]repository.Changed](t)(handle.Repair())
	mustGet[*repository.Check](t)(handle.Check(linuxTree(t).Platform))
	expect(t, "asked", noted,
		"a.example/main add "+lib.String()+" to edge",
		"a.example/main remove "+lib.String()+" from edge",
		"a.example/main yank "+lib.String(),
		"a.example/main repair",
		"a.example/main check linux-arm64")
}

func TestARepositoryWithNothingLeftInItIsListedAsNothing(t *testing.T) {
	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: publisherOnly(t),
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	handle := mustGet[*engine.TrustedRepository](t)(opened.Repository(entryOf(t, "a.example").Repository()))
	listed := mustGet[[]engine.Listed](t)(handle.Contents(engine.All))
	if len(listed) == 0 {
		t.Fatal("nothing is listed")
	}
	// every platform's metadata is left there, with no package in it
	for _, one := range listed {
		mustGet[[]repository.Changed](t)(handle.Yank(mustGet[orbital.ID](t)(one.Entry.Header.ID())))
	}
	if left := mustGet[[]engine.Listed](t)(handle.Contents(engine.All)); len(left) != 0 {
		t.Errorf("%+v", left)
	}
}

func TestATreeIsNotMadeWithRepositoriesItCannotHave(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	// the same repository twice: nothing is made, and nothing is left
	making := engine.Open{
		Which: engine.At(root), Remote: publisherOnly(t),
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example"), entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	if _, err := making.Init(linuxTree(t)); codeOf(err) != "invalid-repository" {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("the tree was made: %v", err)
	}
}

func TestWhatIsKeptInTheCacheIsReadByEverybody(t *testing.T) {
	making := engine.Open{
		Which: engine.At(filepath.Join(t.TempDir(), "tree")), Remote: publisherOnly(t),
		ManagedRepositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:               func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	mustGet[*engine.Applied](t)(opened.Install(engine.Package(requestOf(t, "app"))))

	// the copies of metadata, what says which they are, and the archives:
	// whoever reads the tree reads them, whoever made them
	seen := 0
	err := filepath.WalkDir(opened.Tree().CacheDir(), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		switch {
		case entry.IsDir() && mode&0o755 != 0o755:
			t.Errorf("%s is %o", path, mode)
		case !entry.IsDir() && mode != 0o644:
			t.Errorf("%s is %o", path, mode)
		}
		if !entry.IsDir() {
			seen++
		}
		return nil
	})
	if err != nil || seen < 4 {
		t.Errorf("%v, %d files", err, seen)
	}
}

func TestATreeThatIsThereIsNotDestroyedForOneThatCannotBeMade(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	config := linuxTree(t)
	mustGet[*engine.Orbital](t)(engine.Open{Which: engine.At(root)}.Init(config)).Close()

	// a configuration that was changed to what no tree is for
	every := config
	every.Platform = orbital.Platform{OS: orbital.OSAll, Arch: orbital.ArchAll}
	if _, err := (engine.Open{Which: engine.At(root), Force: true}).Init(every); codeOf(err) != "invalid-platform" {
		t.Fatalf("%v", err)
	}
	// what was there is there still
	if !tree.IsTree(root) {
		t.Error("the tree was destroyed")
	}
}

func TestAProgramActsOnTheTreeItIsInOrTheCurrentOne(t *testing.T) {
	// this test is a program that is in no tree: with no registry, it has none
	dir := t.TempDir()
	none := engine.Open{Which: engine.ForProgram(), Registry: filepath.Join(dir, "registry")}
	if _, err := none.Root(); codeOf(err) != "no-tree" {
		t.Fatalf("%v", err)
	}
	// and with a current tree, it is that one
	root := filepath.Join(dir, "tree")
	mustGet[*engine.Orbital](t)(engine.Open{Which: engine.At(root)}.Init(linuxTree(t))).Close()
	registry := mustGet[*tree.Registry](t)(tree.OpenOrCreateRegistry(filepath.Join(dir, "registry")))
	name := mustGet[orbital.Name](t)(orbital.ParseName("work"))
	if err := registry.Add(name, root); err != nil {
		t.Fatal(err)
	}
	if err := registry.Switch(name); err != nil {
		t.Fatal(err)
	}
	registry.Close()
	found := mustGet[string](t)(none.Root())
	if same, _ := filepath.EvalSymlinks(root); found != root && found != same {
		t.Errorf("%s is not %s", found, root)
	}
	// what sudo runs for somebody is told from the rest by being root
	if engine.OnBehalf() && os.Geteuid() != 0 {
		t.Error("a program that is not root is taken to be run by sudo")
	}
}
