//go:build unix

package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// treefileOf is a Treefile for linux-arm64 with the repository of
// a.example, the packages given, and more.
func treefileOf(t *testing.T, more string, packages ...string) *engine.Treefile {
	t.Helper()
	listed := ""
	for _, name := range packages {
		listed += "  \"a.example/" + name + "\"\n"
	}
	text := "amends \"orbital:/treefile.pkl\"\n\nos = \"linux\"\narch = \"arm64\"\n" + more +
		"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n" +
		"    channels { \"stable\" }\n  }\n}\npackages {\n" + listed + "}\n"
	return treefileFrom(t, text)
}

func treefileFrom(t *testing.T, text string) *engine.Treefile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "Treefile")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return mustGet[*engine.Treefile](t)(engine.LoadTreefile(t.Context(), path))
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
		return mustGet[*tree.TransactionID](t)(opened.ApplyTreefile(file))
	}

	// there is no tree, and one is made with what the file says
	file := treefileOf(t, "", "app")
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
	file = treefileOf(t, "reversible = 2\n", "tool", "lib")
	opened := with(file)
	if reversible := opened.Tree().Config().Reversible; reversible != 2 {
		t.Errorf("reversible is %d", reversible)
	}
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeTreefile(file))
	expect(t, "proposed", written(proposal.Operations), "+tool@1.0.0!", "-app@1.0.0")
	wantJobs := []solve.Job{installJob(t, "tool"), installJob(t, "lib"), {Kind: solve.JobRemove, Name: nameOf(t, "app")}}
	if !slices.EqualFunc(proposal.Jobs, wantJobs, func(a, b solve.Job) bool {
		return a.Kind == b.Kind && a.Name == b.Name && a.Dependents == b.Dependents &&
			a.Requirement.Name == b.Requirement.Name && a.Requirement.Operator == b.Requirement.Operator
	}) {
		t.Errorf("jobs %+v", proposal.Jobs)
	}
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0")
	second := mustGet[*tree.TransactionID](t)(opened.Apply(proposal))
	expect(t, "installed", installedOf(t, opened.Tree()), "lib@1.0.0!", "tool@1.0.0!")
	if readIn(opened.Tree(), "bin/app") != "" {
		t.Error("app is still in the tree")
	}
	opened.Close()
	// the configuration was written, and is what the tree is opened with
	reader := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	if reversible := reader.Tree().Config().Reversible; reversible != 2 {
		t.Errorf("reversible is %d", reversible)
	}
	// what a Treefile did is a transaction
	if all := mustGet[[]tree.TransactionStatus](t)(reader.Transactions()); len(all) != 2 || second == nil {
		t.Errorf("%v", all)
	}
	reader.Close()

	file = treefileOf(t, "reversible = 2\n", "tool")
	opened = with(file)
	lib := requestOf(t, "lib")
	mustGet[[]bool](t)(opened.SetFrozen(true, lib))
	// a frozen package that the file does not want stops it
	if _, err := opened.ProposeTreefile(file); codeOf(err) != "frozen" {
		t.Errorf("%v", err)
	}
	mustGet[[]bool](t)(opened.SetFrozen(false, lib))
	apply(opened, file)
	expect(t, "installed", installedOf(t, opened.Tree()), "tool@1.0.0!")
	apply(opened, treefileOf(t, "reversible = 2\n", "tool", "lib"))
	file = treefileOf(t, "reversible = 2\n", "tool", "app")
	proposal = mustGet[*engine.Proposal](t)(opened.ProposeTreefile(file))
	expect(t, "proposed", written(proposal.Operations), "+app@1.0.0!")
	mustGet[*tree.TransactionID](t)(opened.Apply(proposal))
	// lib stays, since app needs it, and is no longer asked for
	expect(t, "installed", installedOf(t, opened.Tree()), "app@1.0.0!", "lib@1.0.0", "tool@1.0.0!")
	opened.Close()

	// a file for another platform is not this tree's
	other := treefileFrom(t, "amends \"orbital:/treefile.pkl\"\n\nos = \"darwin\"\n")
	if _, err := open().WithTreefile(t.Context(), other); codeOf(err) != string(orbital.CodeInvalidPlatform) {
		t.Errorf("%v", err)
	}

	// a file that says nothing of the platform is of the tree's own, and
	// one with no repositories and no packages leaves none
	nothing := treefileFrom(t, "amends \"orbital:/treefile.pkl\"\n")
	opened = with(nothing)
	defer opened.Close()
	expect(t, "listed", listedIn(t, opened))
	if reversible := opened.Tree().Config().Reversible; reversible != 5 {
		t.Errorf("reversible is %d", reversible)
	}
	proposal = mustGet[*engine.Proposal](t)(opened.ProposeTreefile(nothing))
	expect(t, "proposed", written(proposal.Operations), "-tool@1.0.0", "-app@1.0.0", "-lib@1.0.0")
	mustGet[*tree.TransactionID](t)(opened.Apply(proposal))
	expect(t, "installed", installedOf(t, opened.Tree()))
}

// heard is what was said of what was done, each event as a line.
type heard struct{ lines []string }

func (h *heard) Event(event tree.Event) {
	shortID := func(id orbital.ID) string { return id.Name.Name.String() + "@" + short(id.Version) }
	line := string(event.Kind)
	switch event.Kind {
	case tree.EventRefreshing:
		line += " " + event.Repository
	case tree.EventRefreshed:
		how := "ok"
		if event.Refreshed.Err != nil {
			how = codeOf(event.Refreshed.Err)
		}
		line += " " + event.Refreshed.Repository + " " + how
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
	file := treefileOf(t, "", "app")
	opening := engine.Open{
		Which: engine.At(root), Remote: publisherOnly(t), Progress: listening,
		Clock: func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(opening.WithTreefile(t.Context(), file))
	defer opened.Close()
	expect(t, "heard", listening.take())

	// a refresh, the packages fetched, and the transaction
	mustGet[*tree.TransactionID](t)(opened.ApplyTreefile(file))
	expect(t, "heard", listening.take(),
		"refreshing a.example/main", "refreshed a.example/main ok",
		"fetching lib@1.0.0 none", "fetching lib@1.0.0 all", "verified lib@1.0.0",
		"fetching app@1.0.0 none", "fetching app@1.0.0 all", "verified app@1.0.0",
		"doing +lib@1.0.0 1/2", "done +lib@1.0.0 1/2", "doing +app@1.0.0! 2/2", "done +app@1.0.0! 2/2")

	// what is removed, and then what is in the cache already
	lib := requestOf(t, "lib")
	mustGet[*tree.TransactionID](t)(opened.Remove(true, lib))
	expect(t, "heard", listening.take(),
		"doing -app@1.0.0! 1/2", "done -app@1.0.0! 1/2", "doing -lib@1.0.0 2/2", "done -lib@1.0.0 2/2")
	mustGet[*tree.TransactionID](t)(opened.Install(lib))
	expect(t, "heard", listening.take(), "cached lib@1.0.0", "doing +lib@1.0.0! 1/1", "done +lib@1.0.0! 1/1")

	// a repository that cannot be refreshed is said too
	other := entryOf(t, "b.example")
	other.Priority = 1
	if err := opened.AddRepository(other); err != nil {
		t.Fatal(err)
	}
	mustGet[[]tree.Refreshed](t)(opened.Refresh())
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
		Repositories: []tree.TrustEntry{entryOf(t, "a.example")},
		Clock:        func() time.Time { return refreshNow },
	}
	opened := mustGet[*engine.Orbital](t)(making.Init(linuxTree(t)))
	defer opened.Close()
	mustGet[[]tree.Refreshed](t)(opened.Refresh())

	// what is a file, and what is a name
	for given, want := range map[string]bool{
		"./extra.opkg": true, url: true, "file:///tmp/x": true, "a.example/extra": false, "extra@1.0.0": false,
	} {
		if engine.IsFile(given) != want {
			t.Errorf("IsFile(%q) is %v", given, !want)
		}
	}
	bring := func(given string) *engine.Brought {
		t.Helper()
		return mustGet[*engine.Brought](t)(opened.Bring(given))
	}

	// a file joins what there is, and what it needs comes from the
	// repository
	given := bring(extra)
	if given.ID.Name.String() != "a.example/extra" {
		t.Errorf("%s", given.ID)
	}
	proposal := mustGet[*engine.Proposal](t)(opened.ProposeInstallWith([]engine.Brought{*given}, requestOf(t, "tool")))
	expect(t, "proposed", written(proposal.Operations), "+lib@1.0.0", "+extra@1.0.0!", "+tool@1.0.0!")
	// what was given is not fetched
	var fetched []string
	for _, one := range proposal.Fetch {
		fetched = append(fetched, one.ID.Name.Name.String())
	}
	expect(t, "fetched", fetched, "lib", "tool")
	mustGet[*tree.TransactionID](t)(opened.Apply(proposal))
	if readIn(opened.Tree(), "bin/extra") != "extra 1.0.0" {
		t.Error("extra was not installed")
	}
	// it is kept in the cache as any package is, so it can be put back
	removed := mustGet[*tree.TransactionID](t)(opened.Remove(false, requestOf(t, "extra")))
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	back := mustGet[*engine.Proposal](t)(opened.ProposeReversal(*removed))
	if len(back.Fetch) != 0 {
		t.Errorf("%v", back.Fetch)
	}
	mustGet[*tree.TransactionID](t)(opened.Apply(back))
	if readIn(opened.Tree(), "bin/extra") == "" {
		t.Error("extra was not put back")
	}

	// one at a URL, of a publisher that has no repository in the trust
	// list: it is fetched, and verified against that publisher's trust
	given = bring(url)
	if given.Path == other {
		t.Error("what is at a URL was not fetched")
	}
	mustGet[*tree.TransactionID](t)(opened.InstallWith([]engine.Brought{*given}))
	if readIn(opened.Tree(), "bin/other") != "other 1.0.0" {
		t.Error("other was not installed")
	}

	// a file URL is the file where it is
	given = bring("file://" + mac)
	if given.Path != mac {
		t.Errorf("%s", given.Path)
	}
	// and what does not run on what the tree is for is refused
	if _, err := opened.InstallWith([]engine.Brought{*given}); codeOf(err) != "invalid-platform" {
		t.Errorf("%v", err)
	}

	// what its publisher did not sign is not installed, and the file is
	// left as it is
	given = bring(forged)
	if _, err := opened.InstallWith([]engine.Brought{*given}); codeOf(err) != "no-valid-signature" {
		t.Errorf("%v", err)
	}
	if _, err := os.Stat(forged); err != nil || readIn(opened.Tree(), "bin/forged") != "" {
		t.Errorf("%v", err)
	}

	// what is not there, and what is not a package
	if _, err := opened.Bring("missing.opkg"); codeOf(err) != "io" {
		t.Errorf("%v", err)
	}
	if _, err := opened.Bring("https://dl.example/none.opkg"); codeOf(err) != "no-such-package" {
		t.Errorf("%v", err)
	}
	junk := filepath.Join(t.TempDir(), "junk.opkg")
	if err := os.WriteFile(junk, []byte("not a package"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Bring(junk); codeOf(err) != "invalid-archive" {
		t.Errorf("%v", err)
	}
}
