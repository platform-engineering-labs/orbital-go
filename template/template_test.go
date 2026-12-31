package template_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/template"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// What makes a template a module evaluates nothing, and is tested in the
// package engine, with the vectors. Here is what Pkl makes of the module.

func setting(name, kind, value string) tree.Setting {
	return tree.Setting{Name: name, Kind: kind, Value: value}
}

// reads is what a template of the tests reads.
func reads() string {
	app := func(one tree.Setting) tree.NamedSetting { return tree.NamedSetting{Namespace: "app", Setting: one} }
	told := []tree.NamedSetting{
		app(setting("debug", "Boolean", "false")),
		app(setting("hostnames", "other", `["app.example.com","www.example.com"]`)),
		app(setting("log-level", "String", "info")),
		app(setting("port", "Int", "8443")),
		app(setting("upstreams", "other", `{"api":{"url":"http://10.0.0.5:9000","weight":3},"static":{"url":"http://10.0.0.6:9001","weight":1}}`)),
		{Namespace: "logging", Setting: setting("level", "String", "warn")},
	}
	of := engine.TemplateOf{Name: "app", Publisher: "a.example", Version: "1.4.0"}
	within := engine.TemplateIn{Root: "/opt/pel", OS: "linux", Arch: "arm64", Properties: []tree.Setting{setting("channel", "String", "beta")}}
	machine := []tree.Setting{
		setting("arch", "String", "arm64"),
		setting("cores", "Int", "8"),
		setting("cores_usable", "Int", "2"),
		setting("cores_limit", "Float", "2.5"),
		setting("fqdn", "String", "web-1.example.com"),
		setting("hostname", "String", "web-1"),
		setting("memory", "Int", "17179869184"),
		setting("memory_usable", "Int", "17179869184"),
		setting("os", "String", "linux"),
		setting("os_version", "String", "6.8.0"),
	}
	return engine.TemplateRoots(told, of, within, machine)
}

// A template is evaluated, and writes what it says: with what the tree was
// told, the package, the tree and the machine each read by its name.
func TestATemplateWritesWhatItSaysOfWhatItReads(t *testing.T) {
	source := "<%# The server's configuration. -%>\n" +
		"# Written by ops for <%= pkg.publisher %>/<%= pkg.name %> <%= pkg.version %> in <%= tree.root %>.\n" +
		"<% local scheme = if (cfg.app.debug) \"http\" else \"https\" %>\n" +
		"server {\n  listen <%= cfg.app.port %><% when (!cfg.app.debug) { %> ssl<% } %>;\n  " +
		"server_name <%= cfg.app.hostnames.join(\" \") %>;\n  " +
		"error_log <%= tree.root %>/var/log/app.log <%= cfg.app.`log-level` %>;\n  " +
		"workers <%= sys.cores_usable %>; # of <%= sys.cores %>, held to <%= sys.cores_limit ?? \"all\" %>\n  " +
		"cache <%= (sys.memory_usable.toUnit(\"mib\").value / 4).toInt() %>m; # <%= sys.memory_limit ?? \"no limit\" %>\n\n  " +
		"<% for (name, upstream in cfg.app.upstreams) { %>\n  location /<%= name %>/ {\n    proxy_pass <%= upstream.url %>;\n    " +
		"<% when (upstream.weight > 1) { %>\n    # weight <%= upstream.weight %>\n    <% } %>\n  }\n  <% } %>\n}\n" +
		"# on <%= sys.fqdn %> (<%= sys.domain ?? \"no domain\" %>), channel <%= tree.properties.channel %>, over <%= scheme %>, logging <%= cfg.logging.level %>\n"
	written, err := template.Render(t.Context(), source, reads(), "share/app/server.conf.otpl")
	if err != nil {
		t.Fatal(err)
	}
	want := "# Written by ops for a.example/app 1.4.0 in /opt/pel.\n" +
		"server {\n  listen 8443 ssl;\n  server_name app.example.com www.example.com;\n  " +
		"error_log /opt/pel/var/log/app.log info;\n  workers 2; # of 8, held to 2.5\n  cache 4096m; # no limit\n\n  " +
		"location /api/ {\n    proxy_pass http://10.0.0.5:9000;\n    # weight 3\n  }\n  " +
		"location /static/ {\n    proxy_pass http://10.0.0.6:9001;\n  }\n}\n" +
		"# on web-1.example.com (no domain), channel beta, over https, logging warn\n"
	if written != want {
		t.Errorf("got\n%s\nwant\n%s", written, want)
	}
	// text that is awkward to write is written as it is
	awkward := "path = \"C:\\Program Files\\app\"\t# a tab, and ^\\(a|b\\)\\.conf$\nmotto = 'naïve café — 日本語 ✓'\nno line at the end: "
	if got, err := template.Render(t.Context(), awkward+"<%= pkg.name %>", reads(), "x"); err != nil || got != awkward+"app" {
		t.Errorf("%q %v", got, err)
	}
	if got, err := template.Render(t.Context(), "", reads(), "x"); err != nil || got != "" {
		t.Errorf("nothing at all: %q %v", got, err)
	}
}

// What cannot be evaluated is said with the template it is and the line of
// it: the line of the template, and not of the module it was made.
func TestATemplateThatCannotBeEvaluatedSaysWhere(t *testing.T) {
	for _, c := range []struct{ source, code, said string }{
		// a setting that is not there, and a namespace that is not
		{"line one\n<%= cfg.app.prot %>\n", "pkl", "`prot`"},
		{"line one\n<%= cfg.app.prot %>\n", "pkl", "(line 2)"},
		{"<%= cfg.nope.x %>", "pkl", "(line 1)"},
		// in what is generated, at the line that is so
		{"a\nb\n<% for (x in cfg.app.hostnames) { %>\n<%= x.nope %>\n<% } %>\n", "pkl", "(line 4)"},
		// in an expression that is written over lines, at the line it begins on
		{"a\n\n<%= 1 +\n  nope %>\n", "pkl", "(line 3)"},
		// what is no text, at the line it is on
		{"a\n<% 5 %>\n", "pkl", "(line 2)"},
		// code that is not closed, and a tag that is not
		{"a\n<% when (true) { %>\nb\n", "pkl", "the template x.otpl cannot be evaluated: "},
		{"a\n<%= open\n", "invalid-template", "x.otpl: line 2"},
	} {
		_, err := template.Render(t.Context(), c.source, reads(), "x.otpl")
		if orbital.CodeOf(err) != c.code || !strings.Contains(err.Error(), c.said) || !strings.Contains(err.Error(), "x.otpl") {
			t.Errorf("%q: %v", c.source, err)
		}
		// nothing of the module it was made is said: not where it is, and
		// not a line of it
		if err != nil && (strings.Contains(err.Error(), "template.pkl") || strings.Contains(err.Error(), "__parts")) {
			t.Errorf("%q says something of the module: %v", c.source, err)
		}
	}
	// the prefix is the template and its package, as configuring names one
	_, err := template.Render(t.Context(), "a\n<%= cfg.app.prot %>\n", reads(), "share/conf/server.conf.otpl of a.example/conf")
	if err == nil || !strings.HasPrefix(err.Error(), "the template share/conf/server.conf.otpl of a.example/conf cannot be evaluated: ") || !strings.HasSuffix(err.Error(), " (line 2)") {
		t.Errorf("%v", err)
	}
}

// A template reads nothing of the machine but what it is given: not the
// environment, no file, and no module but Pkl's own.
func TestATemplateReadsNothingOfTheMachine(t *testing.T) {
	const secret = "not-to-be-read-4f1c"
	t.Setenv("ORBITAL_TEMPLATE_SECRET", secret)
	dir := t.TempDir()
	file, module := filepath.Join(dir, "secret.txt"), filepath.Join(dir, "secret.pkl")
	if err := os.WriteFile(file, []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(module, []byte("secret = \""+secret+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ source, said string }{
		{`<%= read("env:HOME") %>`, "env:HOME"},
		{`<%= read("env:ORBITAL_TEMPLATE_SECRET") %>`, "env:ORBITAL_TEMPLATE_SECRET"},
		{`<%= read?("env:ORBITAL_TEMPLATE_SECRET") ?? "none" %>`, "env:ORBITAL_TEMPLATE_SECRET"},
		{`<%= read("file:///etc/hosts") %>`, "file:///etc/hosts"},
		{`<%= read("file://` + file + `").text %>`, "secret.txt"},
		{`<%= read("prop:channel") %>`, "prop:channel"},
		{`<%= import("file:///etc/hosts.pkl") %>`, "hosts.pkl"},
		{`<%= import("file://` + module + `").secret %>`, "secret.pkl"},
		{`<%= import("` + module + `").secret %>`, "secret.pkl"},
		{`<%= import*("file://` + dir + `/*.pkl").length %>`, dir},
		// nor a module of the schema, which an Opkgfile and a Treefile amend
		{`<%= import("orbital:/action.pkl") %>`, "orbital:/action.pkl"},
	} {
		got, err := template.Render(t.Context(), c.source, reads(), "x.otpl")
		if orbital.CodeOf(err) != "pkl" || !strings.Contains(err.Error(), c.said) || !strings.Contains(err.Error(), "(line 1)") {
			t.Errorf("%s: %q %v", c.source, got, err)
		}
		if strings.Contains(got, secret) || (err != nil && strings.Contains(err.Error(), secret)) {
			t.Errorf("%s: what was not to be read was read: %q %v", c.source, got, err)
		}
	}
	// Pkl's own modules are read, since they are no part of the machine
	if got, err := template.Render(t.Context(), `<%= import("pkl:math").maxInt8 %>`, reads(), "x.otpl"); err != nil || got != "127" {
		t.Errorf("a module of Pkl's own: %q %v", got, err)
	}
}
