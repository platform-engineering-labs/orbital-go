//go:build unix

package engine_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// byName is a renderer that evaluates no Pkl. It writes the text of a
// template as it is, and for an expression that is names, cfg.app.port say,
// what the module says is there: a string as its text, and anything else as
// it is written. A name that is not there cannot be evaluated, and is said
// with the line of the template. It evaluates no code.
//
// That a template is evaluated with Pkl is tested in the package template.
type byName struct{}

var (
	rootOpens   = regexp.MustCompile("^\\s*(?:local )?`?([^` ]+)`? = new Dynamic \\{$")
	rootSays    = regexp.MustCompile("^\\s*`?([^` ]+)`? = (.*)$")
	interpolate = regexp.MustCompile(`^"\\\((.*)\)"$`)
)

func (byName) Render(compiled *engine.CompiledTemplate, named string) (string, error) {
	cannot := func(at int, why string) (string, error) {
		return "", &orbital.Error{Code: orbital.CodePkl,
			Message: fmt.Sprintf("the template %s cannot be evaluated: %s (line %d)", named, why, compiled.Lines[at])}
	}
	said := map[string]string{}
	var within []string
	var out strings.Builder
	parts := false
	for at, line := range strings.Split(strings.TrimSuffix(compiled.Module, "\n"), "\n") {
		switch {
		case line == "local __parts: Listing<String> = new {":
			parts = true
		case !parts:
			if opens := rootOpens.FindStringSubmatch(line); opens != nil {
				within = append(within, opens[1])
			} else if strings.TrimSpace(line) == "}" {
				within = within[:len(within)-1]
			} else if says := rootSays.FindStringSubmatch(line); says != nil {
				said[strings.Join(append(slices.Clone(within), says[1]), ".")] = says[2]
			}
		case line == "}" || strings.HasPrefix(line, "text = "):
		default:
			element := strings.TrimPrefix(line, "  ")
			value := element
			if expression := interpolate.FindStringSubmatch(element); expression != nil {
				name := strings.ReplaceAll(expression[1], "`", "")
				found, has := said[name]
				if !has {
					return cannot(at, "Cannot find property `"+name+"`.")
				}
				value = found
			}
			if text, err := strconv.Unquote(value); err == nil {
				value = text
			} else if !strings.HasPrefix(value, `"`) && value == element {
				return cannot(at, "byName evaluates no code")
			}
			out.WriteString(value)
		}
	}
	return out.String(), nil
}

// withTemplates publishes a package with templates, which are files of it:
// one that writes what the tree was told, server, and one that writes what
// the machine is.
func withTemplates(o *outside, short, server string) {
	o.t.Helper()
	o.publishWith("a.example", short, "linux-arm64", func(builder *archive.Builder) {
		check := func(err error) {
			o.t.Helper()
			if err != nil {
				o.t.Fatal(err)
			}
		}
		check(builder.FileBytes("share/conf/server.conf.otpl", "root", "root", 0o644, []byte(server)))
		check(builder.FileBytes("share/conf/machine.otpl", "root", "root", 0o644, []byte(
			"<%= pkg.publisher %>/<%= pkg.name %> <%= pkg.version %> on <%= tree.os %>-<%= tree.arch %>\n"+
				"cores <%= sys.cores_usable %> of <%= sys.cores %>, in <%= tree.root %>\n")))
		check(builder.Template("etc/conf/server.conf", "root", "root", 0o640, "server.conf", "share/conf/server.conf.otpl"))
		check(builder.Template("etc/conf/machine", "root", "root", 0o644, "machine", "share/conf/machine.otpl"))
	})
}

// A tree is configured: the templates of its packages are evaluated with
// what the tree was told, and what they come to is written, is the
// package's, and goes when the package does. What the Rust implementation's
// a_tree_is_configured_and_what_is_written_is_its_packages holds it to that
// needs no Pkl: the same with templates that Pkl evaluates is in the package
// template.
func TestATreeIsConfiguredAndWhatIsWrittenIsItsPackages(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := publisherOnly(t)
	withTemplates(remote, "conf@1.0.0",
		"listen <%= cfg.app.port %>;\nhosts <%= cfg.app.hostnames %>\nchannel <%= tree.properties.channel %>\n")
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Remote: remote, Renderer: byName{}, Clock: func() time.Time { return refreshNow }}
	}
	treefile := func(packages, config string) string {
		return saidIn(t, dir, "Treefile", `{"os": "linux", "arch": "arm64", `+mainRepository+
			`, "takes": {"channel": {"kind": "String", "default": "stable"}}, "packages": [`+packages+`], "config": {`+config+`}}`)
	}
	apply := func(from engine.Open, path string) *engine.Orbital {
		t.Helper()
		opened, outcome, err := from.WithIntent(t.Context(), bySaid{}, asking(false, false, nil, path))
		if err != nil {
			t.Fatal(err)
		}
		mustGet[*tree.RefreshReport](t)(opened.Refresh())
		mustGet[*engine.Applied](t)(opened.Apply(mustGet[*engine.Proposal](t)(opened.ProposeOutcome(outcome))))
		return opened
	}
	said := func(written []engine.Written) []string {
		lines := []string{}
		for _, one := range written {
			lines = append(lines, fmt.Sprintf("%s %s %s %t", one.Package, one.Name, one.Path, one.Changed))
		}
		return lines
	}
	read := func(path string) string {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return "<nothing>"
		}
		return string(text)
	}
	recorded := func(opened *engine.Orbital) []tree.Rendered {
		t.Helper()
		state := mustGet[*tree.State](t)(opened.Tree().State())
		defer state.Close()
		return mustGet[[]tree.Rendered](t)(state.Rendered())
	}
	faults := func(opened *engine.Orbital) []string {
		t.Helper()
		lines := []string{}
		for _, one := range mustGet[[]tree.RenderedFault](t)(opened.Tree().RenderedFaults()) {
			lines = append(lines, one.Rendered.Path.String()+" "+string(one.Fault))
		}
		return lines
	}
	found := func(opened *engine.Orbital, names ...orbital.Reference) []string {
		t.Helper()
		lines := []string{}
		for _, issue := range mustGet[[]tree.Issue](t)(opened.Verify(names...)) {
			kind := string(issue.Kind)
			if kind == "" {
				kind = "-"
			}
			lines = append(lines, fmt.Sprintf("%s %s %s %s", issue.Package, issue.Path, kind, issue.Fault.Code))
		}
		return lines
	}
	remove := func(path string) {
		t.Helper()
		if err := os.Remove(filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	set := func(opened *engine.Orbital, name, value string) {
		t.Helper()
		if err := opened.Set("app", tree.Setting{Name: name, Kind: "Int", Value: value}); err != nil {
			t.Fatal(err)
		}
	}

	// Applied, the base is built: the templates are in the tree, as the
	// files they are, and nothing is written from them.
	file := treefile(`"a.example/conf", "a.example/app"`, `"app": {"port": 8443, "hostnames": ["a.example", "b.example"]}`)
	opened := apply(open(), file)
	if read("share/conf/server.conf.otpl") == "<nothing>" || read("etc/conf/server.conf") != "<nothing>" || len(recorded(opened)) != 0 {
		t.Errorf("after it was applied: %q %q %v", read("share/conf/server.conf.otpl"), read("etc/conf/server.conf"), recorded(opened))
	}

	// to see what configuring would write writes nothing
	would := mustGet[[]engine.Written](t)(opened.PlanConfigure())
	expect(t, "would be written", said(would),
		"a.example/conf machine etc/conf/machine true",
		"a.example/conf server.conf etc/conf/server.conf true")
	if read("etc/conf/server.conf") != "<nothing>" {
		t.Error("planning wrote something")
	}

	// Configured, each is written where it says, with what the tree was
	// told, the package, the tree and the machine.
	written := mustGet[[]engine.Written](t)(opened.Configure())
	expect(t, "written", said(written), said(would)...)
	const server = "listen 8443;\nhosts new Listing { \"a.example\"; \"b.example\" }\nchannel stable\n"
	if got := read("etc/conf/server.conf"); got != server {
		t.Errorf("the server's configuration is %q", got)
	}
	machine := read("etc/conf/machine")
	if !strings.HasPrefix(machine, "a.example/conf 1.0.0 on linux-arm64\ncores ") || !strings.HasSuffix(machine, ", in "+root+"\n") {
		t.Errorf("what the machine is was written as %q", machine)
	}
	// with the mode its template says, without what only root gives
	mode := func(path string) os.FileMode {
		t.Helper()
		return mustGet[os.FileInfo](t)(os.Stat(filepath.Join(root, path))).Mode()
	}
	if mode("etc/conf/server.conf") != 0o640 || mode("etc/conf/machine") != 0o644 {
		t.Errorf("the modes are %v and %v", mode("etc/conf/server.conf"), mode("etc/conf/machine"))
	}
	// and it is recorded, with what it is
	rows := []string{}
	for _, one := range recorded(opened) {
		rows = append(rows, fmt.Sprintf("%s %s %s", one.Path, one.Package, one.Name))
	}
	expect(t, "recorded", rows,
		"etc/conf/machine a.example/conf machine",
		"etc/conf/server.conf a.example/conf server.conf")
	if got := recorded(opened)[1].Digest; got != opki.DigestOf([]byte(server)) {
		t.Errorf("the digest recorded is %s", got)
	}
	expect(t, "faults", faults(opened))

	// again, and nothing is not as it is to be: by a name, the one
	again := mustGet[[]engine.Written](t)(opened.Configure(refOf(t, "conf")))
	if len(again) != 2 || again[0].Changed || again[1].Changed {
		t.Errorf("configured again: %v", said(again))
	}
	// a package with no template has nothing to configure
	expect(t, "written for app", said(mustGet[[]engine.Written](t)(opened.Configure(refOf(t, "app")))))
	if _, err := opened.Configure(refOf(t, "nothing")); codeOf(err) != "not-installed" {
		t.Errorf("a package that is not installed: %v", err)
	}

	// What was changed by hand, and what is gone, is found: and is written
	// over when the tree is configured.
	if err := os.WriteFile(filepath.Join(root, "etc/conf/server.conf"), []byte("by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	remove("etc/conf/machine")
	expect(t, "faults", faults(opened), "etc/conf/machine missing", "etc/conf/server.conf contents")
	// verifying the tree says so, for the package and by its name
	wrong := []string{
		"a.example/conf etc/conf/machine template missing",
		"a.example/conf etc/conf/server.conf template contents",
	}
	expect(t, "found", found(opened), wrong...)
	expect(t, "found for conf", found(opened, refOf(t, "conf")), wrong...)
	expect(t, "found for app", found(opened, refOf(t, "app")))
	// and repairing it writes them again, from their templates
	repaired := mustGet[tree.Repaired](t)(opened.Repair())
	if len(repaired.Unrepaired) != 0 || len(repaired.Repaired) != 2 {
		t.Errorf("repaired: %+v", repaired)
	}
	expect(t, "found once repaired", found(opened))
	// a template that is gone is put back from its package first, and what
	// it writes is then written
	remove("share/conf/machine.otpl")
	remove("etc/conf/machine")
	if _, err := opened.Configure(); codeOf(err) != "invalid-tree" || !strings.Contains(err.Error(), "the template share/conf/machine.otpl of a.example/conf cannot be read") {
		t.Errorf("a template that is gone: %v", err)
	}
	repaired = mustGet[tree.Repaired](t)(opened.Repair())
	if len(repaired.Unrepaired) != 0 || len(repaired.Repaired) != 2 {
		t.Errorf("repaired: %+v", repaired)
	}
	if read("etc/conf/machine") != machine || read("share/conf/machine.otpl") == "<nothing>" || read("etc/conf/server.conf") != server {
		t.Errorf("after the repair: %q %q", read("etc/conf/machine"), read("etc/conf/server.conf"))
	}
	expect(t, "faults", faults(opened))

	// What the tree is told changes what is written, when it is configured
	// again and not before.
	set(opened, "port", "9000")
	if read("etc/conf/server.conf") != server {
		t.Error("what was written changed before the tree was configured")
	}
	written = mustGet[[]engine.Written](t)(opened.Configure())
	expect(t, "written", said(written),
		"a.example/conf machine etc/conf/machine false",
		"a.example/conf server.conf etc/conf/server.conf true")
	if !strings.HasPrefix(read("etc/conf/server.conf"), "listen 9000;") {
		t.Errorf("the server's configuration is %q", read("etc/conf/server.conf"))
	}

	// One template that cannot be evaluated writes nothing: the tree is as
	// it was, and which template it is and where is said.
	if _, err := opened.Unset("app", "hostnames"); err != nil {
		t.Fatal(err)
	}
	set(opened, "port", "1")
	before := read("etc/conf/server.conf")
	_, err := opened.Configure()
	if codeOf(err) != "pkl" || !strings.Contains(err.Error(), "the template share/conf/server.conf.otpl of a.example/conf cannot be evaluated: ") || !strings.Contains(err.Error(), "(line 2)") {
		t.Errorf("a template that cannot be evaluated: %v", err)
	}
	if read("etc/conf/server.conf") != before || read("etc/conf/machine") != machine {
		t.Error("something was written though a template could not be evaluated")
	}
	if _, err := opened.PlanConfigure(); codeOf(err) != "pkl" {
		t.Errorf("planning: %v", err)
	}
	// what cannot be put right for that is given back with why
	remove("etc/conf/machine")
	repaired = mustGet[tree.Repaired](t)(opened.Repair())
	if len(repaired.Repaired) != 0 || len(repaired.Unrepaired) != 1 ||
		!strings.HasPrefix(repaired.Unrepaired[0].Why, "its package could not be configured: the template share/conf/server.conf.otpl of a.example/conf cannot be evaluated: ") {
		t.Errorf("repaired: %+v", repaired)
	}
	// What would stop a file being written is found before any is written:
	// so the tree is as it was, and what is recorded of it is what is there.
	if err := opened.Set("app", tree.Setting{Name: "hostnames", Kind: "other", Value: "[]"}); err != nil {
		t.Fatal(err)
	}
	rowsBefore, machineBefore := recorded(opened), read("etc/conf/machine")
	remove("etc/conf/server.conf")
	if err := os.Mkdir(filepath.Join(root, "etc/conf/server.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := opened.Configure(); codeOf(err) != "invalid-tree" || !strings.Contains(err.Error(), "a directory is there") {
		t.Errorf("a directory where a template writes: %v", err)
	}
	if read("etc/conf/machine") != machineBefore || !slices.Equal(recorded(opened), rowsBefore) {
		t.Error("something was written or recorded though a file could not be written")
	}
	remove("etc/conf/server.conf")
	// and with it out of the way, it is written
	mustGet[[]engine.Written](t)(opened.Configure())
	if !strings.HasPrefix(read("etc/conf/server.conf"), "listen 1;") {
		t.Errorf("the server's configuration is %q", read("etc/conf/server.conf"))
	}
	opened.Close()

	// a tree that was opened to read is not configured, and one that was
	// opened with nothing that evaluates a template evaluates none
	reader := mustGet[*engine.Orbital](t)(open().Open(t.Context()))
	expect(t, "would be written for app", said(mustGet[[]engine.Written](t)(reader.PlanConfigure(refOf(t, "app")))))
	if _, err := reader.Configure(); codeOf(err) != "read-only" {
		t.Errorf("a tree that was opened to read: %v", err)
	}
	reader.Close()
	without := open()
	without.Renderer, without.Writable = nil, true
	bare := mustGet[*engine.Orbital](t)(without.Open(t.Context()))
	set(bare, "hostnames", "2")
	before = read("etc/conf/server.conf")
	if _, err := bare.Configure(); codeOf(err) != "invalid-request" || read("etc/conf/server.conf") != before {
		t.Errorf("with nothing that evaluates a template: %v", err)
	}
	expect(t, "written for app", said(mustGet[[]engine.Written](t)(bare.Configure(refOf(t, "app")))))
	bare.Close()

	// What a template wrote goes when its package does, and so does what is
	// recorded of it.
	opened = apply(open(), treefile(`"a.example/app"`, ""))
	defer opened.Close()
	for _, path := range []string{"etc/conf/server.conf", "etc/conf/machine", "share/conf/server.conf.otpl"} {
		if read(path) != "<nothing>" {
			t.Errorf("%s is there still", path)
		}
	}
	if got := recorded(opened); len(got) != 0 {
		t.Errorf("recorded still: %v", got)
	}
}

// The path a template writes is its package's from when the package is
// installed: no other package has it, a version that has a file there keeps
// its file, and what was written is known for the package's through a
// version that replaces it. What the Rust implementation's
// the_path_a_template_writes_is_its_packages_own holds it to.
func TestThePathATemplateWritesIsItsPackagesOwn(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	remote := publisherOnly(t)
	withTemplates(remote, "conf@1.0.0", "listen <%= pkg.version %>;\n")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// a version that has a file where the one before wrote, and writes the
	// other still
	remote.publishWith("a.example", "conf@2.0.0", "linux-arm64", func(builder *archive.Builder) {
		check(builder.FileBytes("etc/conf/server.conf", "root", "root", 0o644, []byte("a file of the package\n")))
		check(builder.FileBytes("share/conf/machine.otpl", "root", "root", 0o644, []byte("<%= pkg.name %> <%= pkg.version %>\n")))
		check(builder.Template("etc/conf/machine", "root", "root", 0o644, "machine", "share/conf/machine.otpl"))
	})
	// and a package of another's that has a file where a template writes
	remote.publishWith("a.example", "grab@1.0.0", "linux-arm64", func(builder *archive.Builder) {
		check(builder.FileBytes("etc/conf/machine", "root", "root", 0o644, []byte("another's\n")))
	})
	open := engine.Open{Which: engine.At(root), Remote: remote, Renderer: byName{}, Clock: func() time.Time { return refreshNow }}
	read := func(path string) string {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return "<nothing>"
		}
		return string(text)
	}
	firstLine := func(path string) string {
		line, _, _ := strings.Cut(read(path), "\n")
		return line
	}
	install := func(opened *engine.Orbital, short string) error {
		_, err := opened.Install(engine.Package(requestOf(t, "a.example/"+short)))
		return err
	}
	recorded := func(opened *engine.Orbital) []string {
		t.Helper()
		state := mustGet[*tree.State](t)(opened.Tree().State())
		defer state.Close()
		rows := []string{}
		for _, one := range mustGet[[]tree.Rendered](t)(state.Rendered()) {
			rows = append(rows, fmt.Sprintf("%s %s %s", one.Path, one.Package, one.Name))
		}
		return rows
	}

	opened := mustGet[*engine.Orbital](t)(open.WithTreefile(t.Context(), treefileOf(t, nil)))
	defer opened.Close()
	mustGet[*tree.RefreshReport](t)(opened.Refresh())
	check(install(opened, "conf@1.0.0"))
	// whose the path is is known before anything is written there
	state := mustGet[*tree.State](t)(opened.Tree().State())
	whose := []string{}
	for _, owner := range mustGet[[]tree.Owner](t)(state.Owners("etc/conf/machine")) {
		whose = append(whose, owner.Package.String()+" "+string(owner.Kind))
	}
	state.Close()
	expect(t, "whose the path is", whose, "a.example/conf template")
	// and another package that has a file there is not installed, written
	// or not
	if err := install(opened, "grab"); codeOf(err) != "clash" {
		t.Errorf("before anything was written: %v", err)
	}
	mustGet[[]engine.Written](t)(opened.Configure())
	if err := install(opened, "grab"); codeOf(err) != "clash" {
		t.Errorf("after it was written: %v", err)
	}
	if read("etc/conf/server.conf") != "listen 1.0.0;\n" || firstLine("etc/conf/machine") != "a.example/conf 1.0.0 on linux-arm64" {
		t.Errorf("configured: %q %q", read("etc/conf/server.conf"), read("etc/conf/machine"))
	}

	// A version that has a file where the one before wrote keeps its file.
	// What the one before wrote where this one writes still is there, as it
	// was written, and is recorded of this one.
	mustGet[*engine.Applied](t)(opened.Update(refOf(t, "conf")))
	if read("etc/conf/server.conf") != "a file of the package\n" || firstLine("etc/conf/machine") != "a.example/conf 1.0.0 on linux-arm64" {
		t.Errorf("updated: %q %q", read("etc/conf/server.conf"), read("etc/conf/machine"))
	}
	expect(t, "recorded", recorded(opened), "etc/conf/machine a.example/conf machine")
	if issues := mustGet[[]tree.Issue](t)(opened.Verify()); len(issues) != 0 {
		t.Errorf("after the update: %v", issues)
	}
	// configured, it is this version's
	mustGet[[]engine.Written](t)(opened.Configure())
	if read("etc/conf/machine") != "conf 2.0.0\n" || read("etc/conf/server.conf") != "a file of the package\n" {
		t.Errorf("configured again: %q %q", read("etc/conf/machine"), read("etc/conf/server.conf"))
	}

	// And what was written goes with the package, though the package was
	// replaced since it was written and has not been configured.
	check(install(opened, "conf@1.0.0"))
	if read("etc/conf/machine") == "<nothing>" {
		t.Error("what was written went when the package was replaced")
	}
	mustGet[*engine.Applied](t)(opened.Remove(solve.KeepDependents, refOf(t, "conf")))
	if read("etc/conf/machine") != "<nothing>" || read("etc/conf/server.conf") != "<nothing>" {
		t.Errorf("removed: %q %q", read("etc/conf/machine"), read("etc/conf/server.conf"))
	}
	expect(t, "recorded", recorded(opened))
	// and the path is another's to have
	check(install(opened, "grab"))
	if read("etc/conf/machine") != "another's\n" {
		t.Errorf("the path is %q", read("etc/conf/machine"))
	}
}

// A tree has templates of its own, which its Treefile says: one in the
// place of a package's of the same name, and one beside them. They are part
// of its intent, and are written when it is configured. What the Rust
// implementation's a_tree_has_templates_of_its_own holds it to that needs no
// Pkl: the same with a Treefile that Pkl evaluates is in the package
// template.
func TestATreeHasTemplatesOfItsOwn(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := publisherOnly(t)
	withTemplates(remote, "conf@1.0.0", "the package's, for <%= cfg.app.port %>\n")
	remote.publishWith("a.example", "grab@1.0.0", "linux-arm64", func(builder *archive.Builder) {
		if err := builder.FileBytes("etc/conf/limits", "root", "root", 0o644, []byte("another's\n")); err != nil {
			t.Fatal(err)
		}
	})
	open := engine.Open{Which: engine.At(root), Remote: remote, Renderer: byName{}, Clock: func() time.Time { return refreshNow }}
	read := func(path string) string {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return "<nothing>"
		}
		return string(text)
	}
	// a Treefile with a property, what the tree is told, and templates
	write := func(name, templates string) string {
		return saidIn(t, dir, name, `{"os": "linux", "arch": "arm64", `+mainRepository+
			`, "takes": {"port": {"kind": "Int", "default": "8080", "runtime": true, "tells": "app.port"}}, "packages": ["a.example/conf"], "templates": [`+templates+`]}`)
	}
	with := func(asked engine.Asked) (*engine.Orbital, *engine.Outcome, error) {
		return open.WithIntent(t.Context(), bySaid{}, asked)
	}
	apply := func(asked engine.Asked) (*engine.Orbital, *engine.Outcome) {
		t.Helper()
		opened, outcome, err := with(asked)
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
	saidIn(t, dir, "templates/server.conf.otpl", "the tree's, for <%= cfg.app.port %> on <%= tree.properties.port %>\n")
	file := write("Treefile", `{"package": "a.example/conf", "name": "server.conf", "source": "templates/server.conf.otpl", "mode": 384},
		{"package": "a.example/conf", "name": "limits", "path": "etc/conf/limits", "text": "cores <%= sys.cores_usable %>\n"},
		{"package": "a.example/absent", "name": "x", "path": "etc/x", "text": "x"}`)
	opened, outcome := apply(asking(false, false, nil, file))
	// they are the intent's, with their text: and the file that was named
	// is kept with the Treefile, which is evaluated again so
	templates := []string{}
	for _, one := range outcome.Intent.Said.Templates {
		templates = append(templates, one.Package.String()+" "+one.Name)
	}
	expect(t, "the templates of the intent", templates, "a.example/absent x", "a.example/conf limits", "a.example/conf server.conf")
	if layer := outcome.Intent.Layers[0]; !layer.Replayable || len(layer.Files) != 1 || layer.Files[0].Path != "templates/server.conf.otpl" ||
		layer.Files[0].Text != "the tree's, for <%= cfg.app.port %> on <%= tree.properties.port %>\n" {
		t.Errorf("the Treefile was recorded as %+v", layer)
	}
	if recorded := mustGet[*engine.Intent](t)(opened.Intent()); recorded == nil || !sameIntent(recorded, outcome.Intent) {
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
	grab := engine.Package(requestOf(t, "a.example/grab"))
	if _, err := opened.Install(grab); codeOf(err) != "clash" {
		t.Errorf("a package with a file where the tree's own wrote: %v", err)
	}

	// What the intent evaluates to says them, with their text, and applied
	// it is the same intent.
	intent := mustGet[*engine.Intent](t)(opened.Intent())
	shown := saidIn(t, dir, "Shown", string(mustGet[[]byte](t)(json.Marshal(intent.Said.Value()))))
	same := mustGet[*engine.Outcome](t)(opened.PlanIntent(bySaid{}, asking(false, false, nil, shown)))
	if !same.Intent.Said.Equal(intent.Said) || !slices.EqualFunc(same.Intent.Said.Templates, intent.Said.Templates, func(a, b engine.TreeTemplate) bool {
		return a.Package == b.Package && a.Name == b.Name && a.Text == b.Text && a.Path == b.Path
	}) {
		t.Errorf("what the intent says is read back as %+v", same.Intent.Said)
	}
	// and written out as a Treefile, each is there with its text
	if pkl := intent.Said.Pkl(intent.Properties); !strings.Contains(pkl, "templates {\n  new {\n    package = \"a.example/absent\"\n    name = \"x\"\n    path = \"etc/x\"\n    text = \"x\"\n  }\n") ||
		!strings.Contains(pkl, "    name = \"server.conf\"\n    mode = 0o600\n    text = \"the tree's, for <%= cfg.app.port %> on <%= tree.properties.port %>\\n\"\n") {
		t.Errorf("written out as:\n%s", pkl)
	}
	opened.Close()

	// With the file that was named gone from beside the Treefile, the
	// Treefile is evaluated again all the same, from what the tree kept:
	// and a property that is given changes what is written.
	if err := os.RemoveAll(filepath.Join(dir, "templates")); err != nil {
		t.Fatal(err)
	}
	opened, outcome = apply(asking(false, false, map[string]string{"port": "9000"}))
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
	over := write("Over", `{"package": "a.example/conf", "name": "limits", "path": "etc/conf/bounds", "text": "laid over\n"}`)
	opened, _ = apply(asking(true, false, nil, over))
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
	opened, _ = apply(asking(false, false, nil, write("Plain", "")))
	configure(opened)
	if read("etc/conf/server.conf") != "the package's, for 9000\n" || read("etc/conf/bounds") != "<nothing>" || mode("etc/conf/server.conf") != 0o640 {
		t.Errorf("with none of its own: %q %q %v", read("etc/conf/server.conf"), read("etc/conf/bounds"), mode("etc/conf/server.conf"))
	}
	opened.Close()

	// What a Treefile may not say of one
	for _, templates := range []string{
		// neither its text nor where it is, and both
		`{"package": "a.example/conf", "name": "x"}`,
		`{"package": "a.example/conf", "name": "x", "text": "a", "source": "b"}`,
		// a file that is not beside the Treefile, and one that is not there
		`{"package": "a.example/conf", "name": "x", "source": "../x.otpl"}`,
		`{"package": "a.example/conf", "name": "x", "source": "a/../../x.otpl"}`,
		`{"package": "a.example/conf", "name": "x", "source": "./x.otpl"}`,
		`{"package": "a.example/conf", "name": "x", "source": "/etc/hosts"}`,
		`{"package": "a.example/conf", "name": "x", "source": ""}`,
		`{"package": "a.example/conf", "name": "x", "source": "none.otpl"}`,
		// a package without its publisher, a name that is none, and one twice
		`{"package": "conf", "name": "x", "text": "a"}`,
		`{"package": "a.example/conf", "name": "a name", "text": "a"}`,
		`{"package": "a.example/conf", "name": "x", "text": "a"}, {"package": "a.example/conf", "name": "x", "text": "b"}`,
	} {
		if _, _, err := with(asking(false, false, nil, write("Bad", templates))); codeOf(err) != "invalid-treefile" {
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
		opened, _ = apply(asking(false, false, nil, write("Over", `{"package": "a.example/conf", "name": "mine", "path": "`+c[0]+`", "text": "mine"}`)))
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
	opened, _ = apply(asking(false, false, nil, write("Through", `{"package": "a.example/conf", "name": "mine", "path": "out/escaped", "text": "mine"}`)))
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
	opened, _ = apply(asking(false, false, nil, write("None", "")))
	mustGet[[]engine.Written](t)(opened.Configure())
	opened.Close()
	opened, _ = apply(asking(false, false, nil, write("Shared", `{"package": "a.example/conf", "name": "mine", "path": "etc/shared", "text": "conf's"}, {"package": "a.example/grab", "name": "mine", "path": "etc/shared", "text": "grab's"}`)))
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
	if _, err := opened.ConfigureGiven(bySaid{}, map[string]string{"port": "7000"}); codeOf(err) != "invalid-tree" || !strings.Contains(err.Error(), "both write it") {
		t.Errorf("with a property given: %v", err)
	}
	if now := mustGet[*engine.Intent](t)(opened.Intent()); !sameIntent(now, was) || !slices.Equal(mustGet[[]tree.Setting](t)(opened.Properties()), keptBefore) ||
		read("etc/shared") != "<nothing>" || !slices.Equal(rendered(), rows) {
		t.Errorf("what was given was kept, or something written: %v", mustGet[[]tree.Setting](t)(opened.Properties()))
	}
	opened.Close()

	// It does not set the bits that make what is written run as its owner:
	// which the schema refuses where Pkl evaluates a Treefile, and what
	// reads what one evaluated to refuses here.
	high := write("High", `{"package": "a.example/conf", "name": "x", "path": "etc/x", "text": "a", "mode": 2541}`)
	if _, _, err := with(asking(false, false, nil, high)); codeOf(err) != "invalid-treefile" {
		t.Errorf("a mode with more than its permissions: %v", err)
	}
	// A file that is recorded of a Treefile at a place that is not beside
	// it is not written: a database is not taken at its word.
	reader := mustGet[*engine.Orbital](t)(open.Open(t.Context()))
	kept := mustGet[*engine.Intent](t)(reader.Intent())
	reader.Close()
	for _, outside := range []string{"../escaped", "/tmp/escaped", "a/../../escaped", ""} {
		kept.Layers[0].Files = []tree.IntentFile{{Path: outside, Text: "text"}}
		if _, err := engine.IntentProperties(bySaid{}, kept); codeOf(err) != "invalid-tree" {
			t.Errorf("a file kept at %q: %v", outside, err)
		}
	}

	// One of the tree's alone that does not say where it is written is
	// found when the tree is configured, since which the package has is
	// known then.
	opened, _ = apply(asking(false, false, nil, write("Nowhere", `{"package": "a.example/conf", "name": "nowhere", "text": "a"}`)))
	defer opened.Close()
	if _, err := opened.Configure(); codeOf(err) != "invalid-treefile" || !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("one that does not say where it is written: %v", err)
	}
}

// A property that is marked for it is given when a tree is configured: the
// tree's Treefiles are evaluated again, and only what the tree is told and
// its templates are taken of what they then say. What the Rust
// implementation's a_property_is_given_when_a_tree_is_configured holds it to
// that needs no Pkl: the same with a Treefile that Pkl evaluates is in the
// package template.
func TestAPropertyIsGivenWhenATreeIsConfigured(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := publisherOnly(t)
	withTemplates(remote, "conf@1.0.0", "listen <%= cfg.app.port %>; # <%= tree.properties.port %>\n")
	open := engine.Open{Which: engine.At(root), Remote: remote, Renderer: byName{}, Clock: func() time.Time { return refreshNow }}
	read := func(path string) string {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return "<nothing>"
		}
		return string(text)
	}
	file := saidIn(t, dir, "Treefile", `{"os": "linux", "arch": "arm64", `+mainRepository+`, "takes": {
		"channel": {"kind": "String", "default": "stable"},
		"port": {"kind": "Int", "default": "8080", "runtime": true, "tells": "app.port", "most": 65535},
		"tool": {"kind": "Boolean", "default": "false", "runtime": true}},
		"adds": {"tool": "a.example/tool"}, "packages": ["a.example/conf"]}`)
	// which of them are given when it is configured is said of them
	marked := []string{}
	for _, one := range mustGet[[]engine.Property](t)(bySaid{}.Properties(file)) {
		marked = append(marked, fmt.Sprintf("%s:%t", one.Name, one.Runtime))
	}
	expect(t, "marked", marked, "channel:false", "port:true", "tool:true")

	opened, outcome, err := open.WithIntent(t.Context(), bySaid{}, asking(false, false, nil, file))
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
	would := mustGet[[]engine.Written](t)(opened.PlanConfigureGiven(bySaid{}, map[string]string{"port": "9000"}))
	if !slices.ContainsFunc(would, func(one engine.Written) bool { return one.Name == "server.conf" && one.Changed }) {
		t.Errorf("would be written: %+v", would)
	}
	if now := mustGet[*engine.Intent](t)(opened.Intent()); !sameIntent(now, before) || read("etc/conf/server.conf") != "listen 8080; # 8080\n" {
		t.Errorf("planning recorded or wrote something: %q", read("etc/conf/server.conf"))
	}

	// Given, it is what the tree is told, what the property came to, and
	// what is kept of what was given: and what is written.
	mustGet[[]engine.Written](t)(opened.ConfigureGiven(bySaid{}, map[string]string{"port": "9000"}))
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
		!slices.Contains(after.Properties, tree.Setting{Name: "port", Kind: "Int", Value: "9000"}) {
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
		if _, err := opened.ConfigureGiven(bySaid{}, given); codeOf(err) != c[2] || !strings.Contains(err.Error(), c[3]) {
			t.Errorf("%s=%s: %v", c[0], c[1], err)
		}
		if _, err := opened.PlanConfigureGiven(bySaid{}, given); codeOf(err) != c[2] {
			t.Errorf("planning with %s=%s: %v", c[0], c[1], err)
		}
	}
	// and with nothing to evaluate a Treefile with, none is given
	if _, err := opened.ConfigureGiven(nil, map[string]string{"port": "1"}); codeOf(err) != "invalid-request" {
		t.Errorf("with no loader: %v", err)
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
	if _, err := opened.ConfigureGiven(bySaid{}, map[string]string{"port": "7000"}); codeOf(err) != "invalid-tree" {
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
	opened, outcome, err = open.WithIntent(t.Context(), bySaid{}, asking(false, false, map[string]string{"tool": "true"}, file))
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if len(outcome.Intent.Said.Packages) != 2 || told(opened)[0] != "app.port=9000" {
		t.Errorf("applied again: %v %v", packagesOf(outcome.Intent.Said), told(opened))
	}

	// with no intent there is no property to give
	if had, err := opened.ClearIntent(); err != nil || !had {
		t.Fatalf("%v %v", had, err)
	}
	if _, err := opened.ConfigureGiven(bySaid{}, map[string]string{"port": "1"}); codeOf(err) != "no-intent" {
		t.Errorf("with no intent: %v", err)
	}
}

// A template of the tree's own that is in the place of a package's is
// written where the package's says and as it says, but for what the tree's
// says: and without the bits that make what is written run as its owner,
// which are the package's to say of its own text, and not of a tree's. In a
// tree that root owns those bits would be kept, so it is the template that
// is written that is looked at here, and not a file.
func TestATemplateInThePlaceOfAPackagesDoesNotRunAsItsOwner(t *testing.T) {
	packaged := &orbital.Template{Path: "bin/run", Owner: "app", Group: "daemon", Mode: 0o4755, Name: "run", Source: "share/run.otpl"}
	mode := func(bits orbital.Mode) *orbital.Mode { return &bits }
	name := mustGet[orbital.PackageName](t)(orbital.ParsePackageName("a.example/app"))
	for what, c := range map[string]struct {
		own  engine.TreeTemplate
		want orbital.Template
	}{
		"saying nothing, it is the package's without the bits": {
			engine.TreeTemplate{Package: name, Name: "run", Text: "mine"},
			orbital.Template{Path: "bin/run", Owner: "app", Group: "daemon", Mode: 0o755, Name: "run", Source: "share/run.otpl"},
		},
		"saying a mode, it is that": {
			engine.TreeTemplate{Package: name, Name: "run", Text: "mine", Mode: mode(0o700)},
			orbital.Template{Path: "bin/run", Owner: "app", Group: "daemon", Mode: 0o700, Name: "run", Source: "share/run.otpl"},
		},
		"saying where and whose, it is those": {
			engine.TreeTemplate{Package: name, Name: "run", Text: "mine", Path: "bin/other", Owner: "root", Group: "wheel"},
			orbital.Template{Path: "bin/other", Owner: "root", Group: "wheel", Mode: 0o755, Name: "run", Source: "share/run.otpl"},
		},
	} {
		if got := engine.InPlaceOf(packaged, c.own); *got != c.want {
			t.Errorf("%s: %+v", what, *got)
		}
	}
	// the package's own is as it was
	if packaged.Mode != 0o4755 || packaged.Path != "bin/run" {
		t.Errorf("the package's template was changed: %+v", packaged)
	}
	for _, bits := range []orbital.Mode{0o7777, 0o2644, 0o1777} {
		with := *packaged
		with.Mode = bits
		if got := engine.InPlaceOf(&with, engine.TreeTemplate{Package: name, Name: "run"}); got.Mode != bits&0o777 {
			t.Errorf("%s is written as %s", bits, got.Mode)
		}
	}
	// and a Treefile does not say them: neither read, nor made by a program
	file := &engine.Treefile{Templates: []engine.TreeTemplate{{Package: name, Name: "run", Text: "mine", Mode: mode(0o4755)}}}
	if err := file.Validate(); codeOf(err) != "invalid-treefile" || !strings.Contains(err.Error(), "has a mode over 0o777") {
		t.Errorf("%v", err)
	}
}
