//go:build unix

package template_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/opki-go/ca"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/template"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/orbital-go/treefile"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// now is the time a tree is refreshed and changed at, in these tests.
var now = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

func mustGet[T any](t testing.TB) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

// outside is what is outside the tree: the repository main of the publisher
// a.example, and what a lookup of that publisher finds. It is the one the
// tests of the package engine have, with what these tests need of it.
type outside struct {
	t     testing.TB
	dir   string
	store *ostore.MemoryStore
	trust *opki.DomainTrust
	key   *opki.PrivateKey
}

const publisher = "a.example"

func newOutside(t testing.TB) *outside {
	t.Helper()
	key := func() *opki.PrivateKey { return mustGet[*opki.PrivateKey](t)(opki.GenerateKey(opki.Ed25519)) }
	rootKey, issuerKey, signerKey := key(), key(), key()
	at := func(name string) ca.Params {
		return ca.Params{Name: name, NotBefore: now.Add(-72 * time.Hour)}
	}
	domain := opki.MustParseDomain(publisher)
	root := mustGet[*opki.Certificate](t)(ca.Root(domain, rootKey, at("root")))
	issuer := mustGet[*opki.Certificate](t)(ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer")))
	leaf := mustGet[*opki.Certificate](t)(ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release")))
	o := &outside{t: t, dir: t.TempDir(), store: ostore.NewMemoryStore(), key: signerKey, trust: &opki.DomainTrust{
		Domain: domain, Authority: domain,
		Roots: []opki.KeyID{root.KeyID()}, Certs: []*opki.Certificate{root, issuer, leaf},
		FetchedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
	}}
	if err := o.repo().Init(); err != nil {
		t.Fatal(err)
	}
	return o
}

func (o *outside) repo() *repository.Repository {
	name, _ := orbital.ParseName("main")
	return repository.New(o.store, repository.RepositoryName{Publisher: opki.MustParseDomain(publisher), Name: name})
}

// publish builds the package short of the publisher for linux-arm64, with
// the program every package of the tests has and what more gives its
// builder, signs it, and publishes it on the channel stable.
func (o *outside) publish(short string, more func(*archive.Builder)) {
	t := o.t
	t.Helper()
	name, version, _ := strings.Cut(short, "@")
	id := mustGet[orbital.ID](t)(orbital.ParseID(publisher + "/" + name + "@" + version + "_20261221T093000Z"))
	header := &orbital.Header{Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher, OS: orbital.Linux, Arch: orbital.Arm64}
	builder := archive.NewBuilder(header)
	if err := builder.FileBytes(orbital.TreePath("bin/"+name), "root", "root", 0o755, []byte(name+" "+version)); err != nil {
		t.Fatal(err)
	}
	if more != nil {
		more(builder)
	}
	_, path, err := builder.WriteInto(o.dir)
	if err != nil {
		t.Fatal(err)
	}
	built := mustGet[*os.File](t)(os.Open(path))
	defer built.Close()
	info := mustGet[os.FileInfo](t)(built.Stat())
	opened := mustGet[*archive.Archive](t)(archive.Open(built, info.Size()))
	var signed bytes.Buffer
	if _, err := opened.Sign(o.key, now.Add(-14*time.Hour), &signed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, signed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	stable := mustGet[repository.Channel](t)(repository.ParseChannel("stable"))
	if _, err := o.repo().Publish([]string{path}, []repository.Channel{stable}, 0); err != nil {
		t.Fatal(err)
	}
}

// What a publisher has is found as it is in DNS: its roots by its name, and
// the certificates of a key that signs by the key.
func (o *outside) Trust(of opki.Domain, held *opki.DomainTrust) (*opki.DomainTrust, error) {
	if of.String() != publisher {
		return nil, errors.New("the name servers cannot be reached")
	}
	found := o.trust.Clone()
	found.Certs = slices.DeleteFunc(found.Certs, func(certificate *opki.Certificate) bool {
		return !o.trust.HasRoot(certificate.KeyID()) && (held == nil || held.Cert(certificate.KeyID()) == nil)
	})
	return found, nil
}

func (o *outside) Chain(of opki.Domain, signer opki.KeyID) (*opki.DomainTrust, error) {
	if of.String() != publisher {
		return nil, errors.New("the name servers cannot be reached")
	}
	if o.trust.Cert(signer) == nil {
		return nil, &opki.Error{Code: opki.CodeCertificateNotFound, Message: "no published signer certificate for key " + signer.String()}
	}
	return o.trust.Clone(), nil
}

func (o *outside) Store(entry tree.TrustEntry) (ostore.Store, error) {
	if entry.Repository().String() == publisher+"/main" {
		return o.store, nil
	}
	return nil, &orbital.Error{Code: orbital.CodeNoSuchRepository, Message: "no repository " + entry.Repository().String()}
}

func (o *outside) Source(entry tree.TrustEntry) (ostore.Source, error) {
	if entry.Repository().String() == publisher+"/main" {
		return o.store, nil
	}
	return nil, &orbital.Error{Code: orbital.CodeNoSuchRepository, Message: "no repository " + entry.Repository().String()}
}

func (o *outside) Fetch(url string, _ io.Writer) error {
	return &orbital.Error{Code: orbital.CodeNoSuchPackage, Message: "package " + url + " not found"}
}

// withTemplates publishes a package with templates, which are files of it:
// one that writes what the tree was told, server, and one that writes what
// the machine is.
func withTemplates(o *outside, short, server string) {
	o.t.Helper()
	o.publish(short, func(builder *archive.Builder) {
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

func expect(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) && len(got)+len(want) > 0 {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func refOf(t *testing.T, text string) orbital.Reference {
	t.Helper()
	return mustGet[orbital.Reference](t)(orbital.ParseReference(text))
}

func codeOf(err error) string {
	if err == nil {
		return "ok"
	}
	return orbital.CodeOf(err)
}

// A tree is configured: the templates of its packages are evaluated with
// what the tree was told, and what they come to is written, is the
// package's, and goes when the package does. It is what the Rust
// implementation's a_tree_is_configured_and_what_is_written_is_its_packages
// holds it to, with a Treefile and templates that Pkl evaluates.
func TestATreeIsConfiguredWithWhatItsTemplatesEvaluateTo(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	root := filepath.Join(dir, "tree")
	remote := newOutside(t)
	remote.publish("app@1.0.0", nil)
	withTemplates(remote, "conf@1.0.0",
		"listen <%= cfg.app.port %>;\n<% for (host in cfg.app.hostnames) { %>\nserver_name <%= host %>;\n<% } %>\nchannel <%= tree.properties.channel ?? \"none\" %>\n")
	loader := treefile.Loader(ctx)
	open := func() engine.Open {
		return engine.Open{Which: engine.At(root), Remote: remote, Renderer: template.Renderer(ctx), Clock: func() time.Time { return now }}
	}
	said := func(packages, config string) string {
		t.Helper()
		path := filepath.Join(dir, "Treefile")
		text := "extends \"orbital:/treefile.pkl\"\n\nproperties: Given\nclass Given {\n  channel: String? = \"stable\"\n}\n\n" +
			"os = \"linux\"\narch = \"arm64\"\n" +
			"repositories {\n  new {\n    address = \"https://r.example/a.example/main\"\n    channels { \"stable\" }\n  }\n}\n" +
			"packages {\n" + packages + "}\nconfig {\n" + config + "}\n"
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	apply := func(path string) *engine.Orbital {
		t.Helper()
		asked := engine.Asked{Files: []engine.TreefileAt{engine.NewTreefileAt(path)}}
		opened, outcome, err := open().WithIntent(ctx, loader, asked)
		if err != nil {
			t.Fatal(err)
		}
		mustGet[*tree.RefreshReport](t)(opened.Refresh())
		mustGet[*engine.Applied](t)(opened.Apply(mustGet[*engine.Proposal](t)(opened.ProposeOutcome(outcome))))
		return opened
	}
	lines := func(written []engine.Written) []string {
		all := []string{}
		for _, one := range written {
			all = append(all, fmt.Sprintf("%s %s %s %t", one.Package, one.Name, one.Path, one.Changed))
		}
		return all
	}
	// what is at a path in the tree, or that nothing is
	const nothing = "<nothing>"
	read := func(path string) string {
		text, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return nothing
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
		all := []string{}
		for _, one := range mustGet[[]tree.RenderedFault](t)(opened.Tree().RenderedFaults()) {
			all = append(all, one.Rendered.Path.String()+" "+string(one.Fault))
		}
		return all
	}
	found := func(opened *engine.Orbital, names ...orbital.Reference) []string {
		t.Helper()
		all := []string{}
		for _, issue := range mustGet[[]tree.Issue](t)(opened.Verify(names...)) {
			kind := string(issue.Kind)
			if kind == "" {
				kind = "-"
			}
			all = append(all, fmt.Sprintf("%s %s %s %s", issue.Package, issue.Path, kind, issue.Fault.Code))
		}
		return all
	}
	remove := func(path string) {
		t.Helper()
		if err := os.Remove(filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	port := func(opened *engine.Orbital, value string) {
		t.Helper()
		if err := opened.Set("app", tree.Setting{Name: "port", Kind: "Int", Value: value}); err != nil {
			t.Fatal(err)
		}
	}

	// Applied, the base is built: the templates are in the tree, as the
	// files they are, and nothing is written from them.
	opened := apply(said("  \"a.example/conf\"\n  \"a.example/app\"\n",
		"  [\"app\"] {\n    port = 8443\n    hostnames { \"a.example\"; \"b.example\" }\n  }\n"))
	if read("share/conf/server.conf.otpl") == nothing || read("etc/conf/server.conf") != nothing || len(recorded(opened)) != 0 {
		t.Errorf("after it was applied: %q %q %v", read("share/conf/server.conf.otpl"), read("etc/conf/server.conf"), recorded(opened))
	}

	// to see what configuring would write writes nothing
	would := mustGet[[]engine.Written](t)(opened.PlanConfigure())
	expect(t, "would be written", lines(would),
		"a.example/conf machine etc/conf/machine true",
		"a.example/conf server.conf etc/conf/server.conf true")
	if read("etc/conf/server.conf") != nothing {
		t.Error("planning wrote something")
	}

	// Configured, each is written where it says, with what the tree was
	// told, the package, the tree and the machine.
	written := mustGet[[]engine.Written](t)(opened.Configure())
	expect(t, "written", lines(written), lines(would)...)
	const server = "listen 8443;\nserver_name a.example;\nserver_name b.example;\nchannel stable\n"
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
	if all := recorded(opened); len(all) == 2 && all[1].Digest != opki.DigestOf([]byte(server)) {
		t.Errorf("the digest recorded is %s", all[1].Digest)
	}
	expect(t, "faults", faults(opened))

	// again, and nothing is not as it is to be: by a name, the one
	again := mustGet[[]engine.Written](t)(opened.Configure(refOf(t, "conf")))
	if len(again) != 2 || again[0].Changed || again[1].Changed {
		t.Errorf("configured again: %v", lines(again))
	}
	// a package with no template has nothing to configure
	expect(t, "written for app", lines(mustGet[[]engine.Written](t)(opened.Configure(refOf(t, "app")))))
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
	if _, err := opened.Configure(); codeOf(err) != "invalid-tree" {
		t.Errorf("a template that is gone: %v", err)
	}
	repaired = mustGet[tree.Repaired](t)(opened.Repair())
	if len(repaired.Unrepaired) != 0 {
		t.Errorf("repaired: %+v", repaired)
	}
	if read("etc/conf/machine") == nothing || read("share/conf/machine.otpl") == nothing || !strings.HasPrefix(read("etc/conf/server.conf"), "listen 8443;") {
		t.Errorf("after the repair: %q %q", read("etc/conf/machine"), read("etc/conf/server.conf"))
	}
	expect(t, "faults", faults(opened))

	// What the tree is told changes what is written, when it is configured
	// again and not before.
	port(opened, "9000")
	if !strings.HasPrefix(read("etc/conf/server.conf"), "listen 8443;") {
		t.Error("what was written changed before the tree was configured")
	}
	written = mustGet[[]engine.Written](t)(opened.Configure())
	expect(t, "written", lines(written),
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
	port(opened, "1")
	before := read("etc/conf/server.conf")
	_, err := opened.Configure()
	if codeOf(err) != "pkl" || !strings.HasPrefix(err.Error(), "the template share/conf/server.conf.otpl of a.example/conf cannot be evaluated: ") || !strings.Contains(err.Error(), "(line 2)") {
		t.Errorf("a template that cannot be evaluated: %v", err)
	}
	if read("etc/conf/server.conf") != before {
		t.Error("something was written though a template could not be evaluated")
	}
	if _, err := opened.PlanConfigure(); codeOf(err) != "pkl" {
		t.Errorf("planning: %v", err)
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
	// a tree that was opened to read is not configured
	opened.Close()
	reader := mustGet[*engine.Orbital](t)(open().Open(ctx))
	expect(t, "would be written for app", lines(mustGet[[]engine.Written](t)(reader.PlanConfigure(refOf(t, "app")))))
	if _, err := reader.Configure(refOf(t, "app")); codeOf(err) != "read-only" {
		t.Errorf("a tree that was opened to read: %v", err)
	}
	reader.Close()

	// What a template wrote goes when its package does, and so does what is
	// recorded of it.
	opened = apply(said("  \"a.example/app\"\n", ""))
	defer opened.Close()
	for _, path := range []string{"etc/conf/server.conf", "etc/conf/machine", "share/conf/server.conf.otpl"} {
		if read(path) != nothing {
			t.Errorf("%s is there still", path)
		}
	}
	if got := recorded(opened); len(got) != 0 {
		t.Errorf("recorded still: %v", got)
	}
}
