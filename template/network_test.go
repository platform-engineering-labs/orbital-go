package template_test

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/opkgfile"
	"github.com/platform-engineering-labs/orbital-go/template"
	"github.com/platform-engineering-labs/orbital-go/treefile"
)

// listening is something on this machine that answers whatever connects to
// it with a module of Pkl, and counts each that does.
type listening struct {
	address string
	asked   atomic.Int64
}

func listen(t *testing.T) *listening {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	heard := &listening{address: listener.Addr().String()}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			heard.asked.Add(1)
			connection.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 6\r\nConnection: close\r\n\r\nx = 1\n"))
			connection.Close()
		}
	}()
	return heard
}

// No evaluation sends anything over the network, whatever the file says: not
// a template, a Treefile, a Treefile that is given values, or an Opkgfile.
// Pkl asks for a module at a URL before it looks at whether the module is
// allowed, so that it is refused is not enough: something listens here, and
// nothing connects to it.
func TestNothingIsAskedOverTheNetwork(t *testing.T) {
	ctx := t.Context()
	heard := listen(t)
	dir := t.TempDir()
	written := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	at := func(scheme, path string) string { return scheme + "://" + heard.address + path }
	refused := func(what string, err error) {
		t.Helper()
		if orbital.CodeOf(err) != "pkl" || !strings.Contains(err.Error(), heard.address) {
			t.Errorf("%s: %v", what, err)
		}
	}

	// a template: a module that is imported, and what is read
	for _, source := range []string{
		`<%= import("` + at("http", "/x.pkl") + `").x %>`,
		`<%= import("` + at("https", "/x.pkl") + `").x %>`,
		`<%= read("` + at("http", "/x") + `").text %>`,
		`<%= read?("` + at("https", "/x") + `") ?? "none" %>`,
		`<%= import("package://` + heard.address + `/x@1.0.0#/x.pkl").x %>`,
		`<%= read("package://` + heard.address + `/x@1.0.0#/x.pkl").text %>`,
	} {
		_, err := template.Render(ctx, source, reads(), "x.otpl")
		refused(source, err)
	}
	// and what Rust is held to: a name that is nowhere is refused as it is
	// named, and is not looked for
	for _, source := range []string{
		`<%= import("https://unreachable.invalid/x.pkl") %>`,
		`<%= read("https://unreachable.invalid/x") %>`,
	} {
		if _, err := template.Render(ctx, source, reads(), "x.otpl"); orbital.CodeOf(err) != "pkl" || !strings.Contains(err.Error(), "unreachable.invalid") {
			t.Errorf("%s: %v", source, err)
		}
	}

	// a Treefile: one that imports a module, and one that amends one
	const says = "os = \"linux\"\narch = \"arm64\"\n"
	for name, text := range map[string]string{
		"Imports": "amends \"orbital:/treefile.pkl\"\nimport \"" + at("http", "/x.pkl") + "\" as more\n\n" + says + "history = more.x\n",
		"Secure":  "amends \"orbital:/treefile.pkl\"\nimport \"" + at("https", "/x.pkl") + "\" as more\n\n" + says + "history = more.x\n",
		"Amends":  "amends \"" + at("http", "/treefile.pkl") + "\"\n\n" + says,
		"Reads":   "amends \"orbital:/treefile.pkl\"\n\n" + says + "history = read(\"" + at("http", "/x") + "\").text.length\n",
	} {
		path := written(name, text)
		_, err := treefile.Load(ctx, path)
		refused("a Treefile, "+name, err)
		// and as it is evaluated for its properties, and with values for them
		_, err = treefile.Properties(ctx, path)
		refused("the properties of a Treefile, "+name, err)
	}
	given := written("Given", "extends \"orbital:/treefile.pkl\"\nimport \""+at("http", "/x.pkl")+"\" as more\n\n"+
		"properties: Given\nclass Given {\n  channel: String = \"stable\"\n}\n\n"+says+"history = more.x\n")
	_, _, _, err := treefile.EvaluateWith(ctx, given, map[string]string{"channel": "beta"})
	refused("a Treefile that is given values", err)

	// an Opkgfile
	platform, err := orbital.NewPlatform(orbital.Linux, orbital.X8664)
	if err != nil {
		t.Fatal(err)
	}
	built, _ := orbital.BuildTimeFromUnix(1_797_845_400)
	for name, text := range map[string]string{
		"Opkgfile":       "amends \"orbital:/opkg.pkl\"\n\nimport \"pkl:semver\"\nimport \"" + at("http", "/x.pkl") + "\" as more\n\nname = \"formae\"\nversion = semver.Version(\"1.2.\\(more.x)\")\npublisher = \"platform.engineering\"\n",
		"OpkgfileAmends": "amends \"" + at("https", "/opkg.pkl") + "\"\n\nname = \"formae\"\n",
	} {
		_, err := opkgfile.Load(ctx, written(name, text), opkgfile.Options{Platform: platform, BuildTime: built})
		refused("an Opkgfile, "+name, err)
	}

	// what was sent would have been heard by now
	time.Sleep(200 * time.Millisecond)
	if asked := heard.asked.Load(); asked != 0 {
		t.Errorf("%d connections were made over the network", asked)
	}
	// and it is heard, where something is sent
	connection, err := net.Dial("tcp", heard.address)
	if err != nil {
		t.Fatal(err)
	}
	connection.Close()
	for wait := 0; wait < 100 && heard.asked.Load() == 0; wait++ {
		time.Sleep(10 * time.Millisecond)
	}
	if heard.asked.Load() != 1 {
		t.Errorf("what listens heard %d connections of the one that was made", heard.asked.Load())
	}
}
