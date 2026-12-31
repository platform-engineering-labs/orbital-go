//go:build unix

package engine_test

import (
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
