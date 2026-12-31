//go:build unix

package tree_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// templated is a package of a.example for linux-arm64, with the files of
// files, each a path and what it holds, and the templates of templates, each
// the path it writes, its name and the file it is made from.
type templated struct {
	manifest *orbital.Manifest
	files    map[string]string
}

func (p templated) Package(id orbital.ID) (*orbital.Manifest, tree.Contents, error) {
	if p.manifest == nil || p.manifest.ID() != id {
		return nil, nil, &orbital.Error{Code: orbital.CodeNoSuchPackage, Message: "no such package: " + id.String()}
	}
	return p.manifest, texts(p.files), nil
}

func withTemplates(t *testing.T, id string, files map[string]string, templates ...[3]string) templated {
	t.Helper()
	header := emptyManifest(t, "a.example/"+id+"_20261221T093000Z", "linux-arm64").Header()
	var actions []orbital.Action
	for path, text := range files {
		actions = append(actions, &orbital.File{
			Path: orbital.TreePath(path), Owner: "root", Group: "root", Mode: 0o644,
			Digest: opki.DigestOf([]byte(text)), Size: uint64(len(text)),
		})
	}
	for _, one := range templates {
		actions = append(actions, &orbital.Template{
			Path: orbital.TreePath(one[0]), Owner: "nobody-there", Group: "nobody-there", Mode: 0o4640,
			Name: one[1], Source: orbital.TreePath(one[2]),
		})
	}
	manifest, err := orbital.NewManifest(header, actions)
	if err != nil {
		t.Fatal(err)
	}
	return templated{manifest, files}
}

func exists(root, path string) bool {
	_, err := os.Lstat(filepath.Join(root, path))
	return err == nil
}

func TestATemplateIsPassedOverUntilATreeIsConfigured(t *testing.T) {
	root := t.TempDir()
	// a package with a template, written where no directory is listed
	with := withTemplates(t, "app@1.0.0", map[string]string{"share/app.conf.otpl": ""},
		[3]string{"etc/app.conf", "app.conf", "share/app.conf.otpl"})
	manifest := with.manifest
	if got := len(manifest.Contents()); got != 2 {
		t.Fatalf("the package has %d things", got)
	}

	// its owner is not looked for, and nothing is made for it
	if err := tree.CheckFiles(root, manifest, mine{}); err != nil {
		t.Fatal(err)
	}
	if err := tree.InstallFiles(root, manifest, texts(with.files), nil); err != nil {
		t.Fatal(err)
	}
	if !exists(root, "share/app.conf.otpl") || exists(root, "etc") {
		t.Error("the template's source is not there, or something was made for what it writes")
	}
	if issues := tree.VerifyFiles(root, manifest, nil, tree.DirectoriesOf(manifest)); len(issues) != 0 {
		t.Errorf("%v", issues)
	}

	// and what is at its path is not the package's to take out
	if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/app.conf"), []byte("port = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tree.CheckFiles(root, manifest, nil); err != nil {
		t.Fatal(err)
	}
	if err := tree.RemoveFiles(root, manifest, func(string) (bool, error) { return false, nil }); err != nil {
		t.Fatal(err)
	}
	if exists(root, "share") || !exists(root, "etc/app.conf") {
		t.Error("the package's files were not taken out, or what was at the template's path was")
	}

	// what puts a package's files right makes nothing of what a template wrote
	issue := tree.Issue{Package: manifest.Header().PackageName(), Path: "etc/app.conf", Kind: tree.KindTemplate, Fault: tree.Fault{Code: tree.FaultContents}}
	done := tree.RepairFiles(root, manifest, []tree.Issue{issue}, func() (tree.Contents, error) { return nil, errors.New("not asked") }, nil)
	if len(done.Repaired) != 0 || len(done.Unrepaired) != 1 || !strings.Contains(done.Unrepaired[0].Why, "written by a template") {
		t.Errorf("%+v", done)
	}
	if found, err := os.Lstat(filepath.Join(root, "etc/app.conf")); err != nil || !found.Mode().IsRegular() {
		t.Errorf("what was at the template's path is not a file any more: %v", err)
	}
}

func TestWhatATemplateWroteIsItsPackagesAndGoesWithIt(t *testing.T) {
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(t.TempDir(), "tree")
	opened, err := tree.Init(root, linuxConfig(t))
	fatal(err)
	defer opened.Close()
	ids := []string{"3NnzQ7g1lKPBDW6SDpUWZGSOIGd", "3NnzQ7g1lKPBDW6SDpUWZGSOIGe", "3NnzQ7g1lKPBDW6SDpUWZGSOIGf", "3NnzQ7g1lKPBDW6SDpUWZGSOIGg", "3NnzQ7g1lKPBDW6SDpUWZGSOIGh"}
	next := 0
	transact := func(from templated, operations ...tree.Operation) {
		t.Helper()
		id, err := tree.ParseTransactionID(ids[next])
		next++
		fatal(err)
		fatal(opened.Begin(id, nil, solve.Updated, nil, operations, from))
		fatal(opened.Resume(id, from))
	}
	rendered := func() []string {
		t.Helper()
		state, err := opened.State()
		fatal(err)
		defer state.Close()
		all, err := state.Rendered()
		fatal(err)
		var lines []string
		for _, one := range all {
			lines = append(lines, one.Path.String()+" "+one.Package.String()+" "+one.Name+" "+one.Digest.String())
		}
		return lines
	}
	issues := func(names ...orbital.PackageName) []string {
		t.Helper()
		found, err := opened.Verify(names...)
		fatal(err)
		var lines []string
		for _, issue := range found {
			lines = append(lines, issueLine(issue)+" "+string(issue.Kind))
		}
		return lines
	}
	read := func(path string) string {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(root, path))
		fatal(err)
		return string(text)
	}
	write := func(path, text string) {
		t.Helper()
		fatal(os.WriteFile(filepath.Join(root, path), []byte(text), 0o644))
	}

	source := map[string]string{"share/conf/a.otpl": "a", "share/conf/b.otpl": "b"}
	one := withTemplates(t, "conf@1.0.0", source,
		[3]string{"etc/conf/a.conf", "a", "share/conf/a.otpl"},
		[3]string{"etc/conf/b.conf", "b", "share/conf/b.otpl"})
	other := withTemplates(t, "other@1.0.0", map[string]string{"share/other/x": "x"})
	conf, others := one.manifest.Header().PackageName(), other.manifest.Header().PackageName()
	template := func(of templated, path string) *orbital.Template {
		t.Helper()
		found, _ := of.manifest.At(orbital.TreePath(path))
		is, _ := found.(*orbital.Template)
		if is == nil {
			t.Fatalf("%s is not a template", path)
		}
		return is
	}
	both := []tree.Rendering{
		{Template: template(one, "etc/conf/a.conf"), Text: []byte("a = 1\n")},
		{Template: template(one, "etc/conf/b.conf"), Text: []byte("b = 2\n")},
	}

	// a package that is not installed has nothing written for it
	if _, err := opened.WriteRendered(conf, both); codeOf(err) != "not-installed" {
		t.Errorf("%v", err)
	}
	transact(one, tree.InstallOf(one.manifest.ID(), true))
	transact(other, tree.InstallOf(other.manifest.ID(), true))
	// The path a template writes is its package's from then, with nothing
	// written there: and a package that has a file there, or something
	// beneath it, is not begun.
	state, err := opened.State()
	fatal(err)
	owners, err := state.Owners("etc/conf/a.conf")
	state.Close()
	if err != nil || len(owners) != 1 || owners[0].Package != conf || owners[0].Kind != tree.KindTemplate {
		t.Errorf("the path a template writes is had by %v: %v", owners, err)
	}
	clash, _ := tree.ParseTransactionID("3NnzQ7g1lKPBDW6SDpUWZGSOIGz")
	for _, path := range []string{"etc/conf/a.conf", "etc/conf/a.conf/beneath"} {
		grab := withTemplates(t, "grab@1.0.0", map[string]string{path: "another's"})
		operations := []tree.Operation{tree.InstallOf(grab.manifest.ID(), true)}
		if err := opened.Begin(clash, nil, solve.Updated, nil, operations, grab); codeOf(err) != "clash" {
			t.Errorf("a package with %s: %v", path, err)
		}
	}
	// installing writes nothing for a template, and records nothing
	if exists(root, "etc") || len(rendered()) != 0 || len(issues()) != 0 {
		t.Errorf("something was written or recorded: %v %v", rendered(), issues())
	}

	// what is written is recorded with its digest, and has its template's
	// mode without the bits that change who a file runs as
	changed, err := opened.WriteRendered(conf, both)
	fatal(err)
	if !slices.Equal(changed, []bool{true, true}) {
		t.Errorf("%v", changed)
	}
	if read("etc/conf/a.conf") != "a = 1\n" || read("etc/conf/b.conf") != "b = 2\n" {
		t.Error("what was written is not what the templates came to")
	}
	if found, err := os.Lstat(filepath.Join(root, "etc/conf/a.conf")); err != nil || found.Mode() != 0o640 {
		t.Errorf("the mode is %v: %v", found.Mode(), err)
	}
	want := []string{
		"etc/conf/a.conf a.example/conf a " + opki.DigestOf([]byte("a = 1\n")).String(),
		"etc/conf/b.conf a.example/conf b " + opki.DigestOf([]byte("b = 2\n")).String(),
	}
	if got := rendered(); !slices.Equal(got, want) {
		t.Errorf("recorded %v", got)
	}
	// written again, nothing is changed
	changed, err = opened.WriteRendered(conf, both)
	fatal(err)
	if slices.Contains(changed, true) || len(issues()) != 0 {
		t.Errorf("%v %v", changed, issues())
	}
	if faults, err := opened.RenderedFaults(); err != nil || len(faults) != 0 {
		t.Errorf("%v %v", faults, err)
	}

	// one that was changed by hand, one that is gone and one that is no
	// file are found, each of the kind template: and by its package's name
	write("etc/conf/a.conf", "a = 9\n")
	fatal(os.Remove(filepath.Join(root, "etc/conf/b.conf")))
	if got := issues(); !slices.Equal(got, []string{"conf etc/conf/a.conf contents template", "conf etc/conf/b.conf missing template"}) {
		t.Errorf("%v", got)
	}
	if got := issues(others); len(got) != 0 {
		t.Errorf("%v", got)
	}
	fatal(os.Mkdir(filepath.Join(root, "etc/conf/b.conf"), 0o755))
	if got := issues(conf); !slices.Equal(got, []string{"conf etc/conf/a.conf contents template", "conf etc/conf/b.conf wrong-kind found=directory template"}) {
		t.Errorf("%v", got)
	}
	fatal(os.Remove(filepath.Join(root, "etc/conf/b.conf")))
	// putting the package's files right leaves them, and says why
	found, err := opened.Verify()
	fatal(err)
	done, err := opened.Repair(found, func(*orbital.Manifest) (tree.Contents, error) { return nil, errors.New("not asked") })
	fatal(err)
	if len(done.Repaired) != 0 || len(done.Unrepaired) != 2 || !strings.Contains(done.Unrepaired[0].Why, "configure the tree") {
		t.Errorf("%+v", done)
	}
	if read("etc/conf/a.conf") != "a = 9\n" {
		t.Error("what a template wrote was changed by a repair of files")
	}
	// writing it again writes over what was changed by hand
	changed, err = opened.WriteRendered(conf, both)
	fatal(err)
	if !slices.Equal(changed, []bool{true, true}) || read("etc/conf/a.conf") != "a = 1\n" || len(issues()) != 0 {
		t.Errorf("%v %v", changed, issues())
	}

	// a path another package has, one another package's template wrote, and
	// one in the tree's own directory are refused before anything is written
	at := func(path string) []tree.Rendering {
		return []tree.Rendering{
			{Template: template(one, "etc/conf/a.conf"), Text: []byte("a = 7\n")},
			{Template: &orbital.Template{Path: orbital.TreePath(path), Owner: "root", Group: "root", Mode: 0o644, Name: "x", Source: "share/conf/a.otpl"}, Text: []byte("x")},
		}
	}
	for _, path := range []string{"share/other/x", "share/other", ".ops", ".ops/state.db"} {
		if _, err := opened.WriteRendered(conf, at(path)); codeOf(err) != "invalid-tree" {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, err := opened.WriteRendered(others, at("etc/conf/b.conf")[1:]); codeOf(err) != "invalid-tree" {
		t.Errorf("%v", err)
	}
	// and so is one where a directory is, and one beneath what is no
	// directory: found before anything is written
	if err := os.Mkdir(filepath.Join(root, "etc/conf/dir.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"etc/conf/dir.conf", "etc/conf/a.conf/x.conf"} {
		_, err := opened.WriteRendered(conf, at(path))
		if codeOf(err) != "invalid-tree" {
			t.Errorf("%s: %v", path, err)
		}
	}
	if read("etc/conf/a.conf") != "a = 1\n" || !slices.Equal(rendered(), want) {
		t.Error("something was written before what could not be was refused")
	}

	// what the package's templates wrote before and write no more is removed
	changed, err = opened.WriteRendered(conf, both[:1])
	fatal(err)
	if slices.Contains(changed, true) || exists(root, "etc/conf/b.conf") || !slices.Equal(rendered(), want[:1]) {
		t.Errorf("%v %v", changed, rendered())
	}
	_, err = opened.WriteRendered(conf, both)
	fatal(err)

	// Replaced by a version that has a file where one template wrote, and a
	// template of another name where the other did: the file is the new
	// one's own, and what the other wrote stays as it was written, and is
	// recorded of the new one under its template's name.
	files := map[string]string{"share/conf/a.otpl": "a", "etc/conf/b.conf": "a file of the package\n"}
	two := withTemplates(t, "conf@2.0.0", files, [3]string{"etc/conf/a.conf", "a2", "share/conf/a.otpl"})
	transact(two, tree.InstallOf(two.manifest.ID(), true), tree.RemoveOf(one.manifest.ID()))
	if read("etc/conf/a.conf") != "a = 1\n" || read("etc/conf/b.conf") != "a file of the package\n" {
		t.Errorf("after it was replaced: %q %q", read("etc/conf/a.conf"), read("etc/conf/b.conf"))
	}
	carried := []string{"etc/conf/a.conf a.example/conf a2 " + opki.DigestOf([]byte("a = 1\n")).String()}
	if got := rendered(); !slices.Equal(got, carried) || len(issues()) != 0 {
		t.Errorf("after it was replaced: %v %v", got, issues())
	}

	// removed, with nothing written since it was replaced: what its
	// templates wrote goes with it, and nothing is recorded of it
	transact(two, tree.RemoveOf(two.manifest.ID()))
	if exists(root, "etc/conf/a.conf") || exists(root, "etc/conf/b.conf") || exists(root, "share/conf") || len(rendered()) != 0 || len(issues()) != 0 {
		t.Errorf("after it was removed: %v %v", rendered(), issues())
	}

	// a tree that was opened to read is not written to
	opened.Close()
	reader, err := tree.Open(root, tree.ReadOnly)
	fatal(err)
	defer reader.Close()
	if _, err := reader.WriteRendered(conf, nil); codeOf(err) != "read-only" {
		t.Errorf("%v", err)
	}
	if faults, err := reader.RenderedFaults(); err != nil || len(faults) != 0 {
		t.Errorf("%v %v", faults, err)
	}
}
