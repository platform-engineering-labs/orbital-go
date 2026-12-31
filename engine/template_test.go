package engine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// What evaluates a template with Pkl is the package template, and the tests
// of that are there. Here is what makes a template a module, which evaluates
// nothing: the cases are shared with the Rust implementation, which
// generates them.

type templateCase struct {
	Name string `json:"name"`
	// Kind is compile, for the template Source made a module with
	// templateRoots as what it reads, or roots, for what a template reads:
	// from Told, each a namespace, a name, a type and a value; Properties
	// and Machine, each a name, a type and a value; a package a.example/app
	// at 1.4.0; and a tree at /opt/pel for linux and arm64.
	Kind       string      `json:"kind"`
	Source     string      `json:"source"`
	Told       [][4]string `json:"told"`
	Properties [][3]string `json:"properties"`
	Machine    [][3]string `json:"machine"`
	Expect     struct {
		// Result is ok, or the code of the error.
		Result string `json:"result"`
		// Lines is what is written between what a template reads and the
		// end of the module: each line of the listing's body, and before it
		// the line of the template it is from, as "12: text".
		Lines []string `json:"lines"`
		// Text is, for roots, the Pkl that says what a template reads.
		Text *string `json:"text"`
	} `json:"expect"`
}

// templateRoots is what a template of the compile cases reads: one line, so
// that what follows it in the module is what is looked at.
const templateRoots = "local cfg = new Dynamic {}\n"

func TestTemplateVectors(t *testing.T) {
	name := func(c templateCase) string { return c.Name }
	vectortest.Run(t, "../testdata/vectors/templates.json", 18, name, func(t *testing.T, c templateCase) {
		switch c.Kind {
		case "compile":
			compiled, err := engine.CompileTemplate(c.Source, templateRoots)
			if err != nil {
				if got := orbital.CodeOf(err); got != c.Expect.Result {
					t.Fatalf("got %s, want %s (error: %v)", got, c.Expect.Result, err)
				}
				return
			}
			if c.Expect.Result != "ok" {
				t.Fatalf("got ok, want %s", c.Expect.Result)
			}
			module := strings.Split(strings.TrimSuffix(compiled.Module, "\n"), "\n")
			if len(module) != len(compiled.Lines) || len(module) < 4 {
				t.Fatalf("the module has %d lines, and %d are said to be from the template", len(module), len(compiled.Lines))
			}
			// the module is what a template reads, the listing, and the text
			// it comes to: each as it is known to be, and from no line
			last := len(module) - 1
			for at, want := range map[int]string{
				0:        strings.TrimSuffix(templateRoots, "\n"),
				1:        "local __parts: Listing<String> = new {",
				last - 1: "}",
				last:     `text = __parts.join("")`,
			} {
				if module[at] != want || compiled.Lines[at] != 0 {
					t.Errorf("line %d of the module is %q, from line %d", at+1, module[at], compiled.Lines[at])
				}
			}
			lines := []string{}
			for at := 2; at < last-1; at++ {
				lines = append(lines, fmt.Sprintf("%d: %s", compiled.Lines[at], module[at][2:]))
			}
			if !slices.Equal(lines, append([]string{}, c.Expect.Lines...)) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(c.Expect.Lines, "\n"))
			}
		case "roots":
			var told []tree.NamedSetting
			for _, one := range c.Told {
				told = append(told, tree.NamedSetting{Namespace: one[0], Setting: tree.Setting{Name: one[1], Kind: one[2], Value: one[3]}})
			}
			three := func(all [][3]string) []tree.Setting {
				var settings []tree.Setting
				for _, one := range all {
					settings = append(settings, tree.Setting{Name: one[0], Kind: one[1], Value: one[2]})
				}
				return settings
			}
			of := engine.TemplateOf{Name: "app", Publisher: "a.example", Version: "1.4.0"}
			within := engine.TemplateIn{Root: "/opt/pel", OS: "linux", Arch: "arm64", Properties: three(c.Properties)}
			got := engine.TemplateRoots(told, of, within, three(c.Machine))
			if c.Expect.Result != "ok" || c.Expect.Text == nil || got != *c.Expect.Text {
				t.Errorf("got\n%s\nwant %s\n%v", got, c.Expect.Result, c.Expect.Text)
			}
		default:
			t.Fatalf("unknown kind %q", c.Kind)
		}
	})
}

// fixed is a renderer that gives the same text for every module, and keeps
// what it was given.
type fixed struct {
	text  string
	given []string
}

func (f *fixed) Render(compiled *engine.CompiledTemplate, named string) (string, error) {
	f.given = append(f.given, named+"\n"+compiled.Module)
	return f.text, nil
}

func TestATemplateIsMadeAModuleBeforeItIsEvaluated(t *testing.T) {
	renderer := &fixed{text: "written"}
	got, err := engine.RenderTemplate(renderer, "port <%= cfg.app.port %>\n", templateRoots, "x.otpl")
	if err != nil || got != "written" {
		t.Fatalf("%q %v", got, err)
	}
	want := "x.otpl\n" + templateRoots + "local __parts: Listing<String> = new {\n  \"port \"\n  \"\\(cfg.app.port)\"\n  \"\\n\"\n}\ntext = __parts.join(\"\")\n"
	if len(renderer.given) != 1 || renderer.given[0] != want {
		t.Errorf("the renderer was given %q", renderer.given)
	}
	// a tag that is not closed is said with the template it is in and its
	// line, and nothing is evaluated
	_, err = engine.RenderTemplate(renderer, "a\n<%= open\n", templateRoots, "x.otpl")
	if orbital.CodeOf(err) != "invalid-template" || err.Error() != "invalid template: x.otpl: line 2: a `<%` that is not closed" || len(renderer.given) != 1 {
		t.Errorf("%v", err)
	}
	// with nothing that evaluates one, that is what is said
	if _, err := engine.RenderTemplate(nil, "a", templateRoots, "x.otpl"); orbital.CodeOf(err) != "invalid-request" {
		t.Errorf("%v", err)
	}
}
