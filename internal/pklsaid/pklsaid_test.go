package pklsaid

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// What Pkl 0.31 says, as it says it: of a module at /tmp/t/template.pkl
// whose lines 4 and 6 are from lines 2 and 0 of a template.
const (
	notFound = `–– Pkl Error ––
Cannot find property ` + "`prot`" + ` in object of type ` + "`Dynamic`" + `.

4 | "\(cfg.app.prot)"
       ^^^^^^^^^^^^
at template#__parts[#2] (file:///tmp/t/template.pkl, line 4)

Did you mean any of the following?
port

6 | text = __parts.join("")
           ^^^^^^^^^^^^^^^^
at template#text (file:///tmp/t/template.pkl, line 6)

132 | renderer.renderDocument(value)
      ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^
at pkl.base#Module.output.text (https://github.com/apple/pkl/blob/0.31.0/stdlib/base.pkl#L132)
`
	notClosed = `–– Pkl Error ––
Missing ` + "`}`" + ` delimiter.

6 | text = __parts.join("")
                           ^
at template (file:///tmp/t/template.pkl, line 6)
`
	notText = `–– Pkl Error ––
Expected value of type ` + "`String`" + `, but got type ` + "`Int`" + `.
Value: 5

2 | local __parts: Listing<String> = new {
                           ^^^^^^
at template#__parts (file:///tmp/t/template.pkl, line 2)

4 | 5
    ^
at template#__parts[#2] (file:///tmp/t/template.pkl, line 4)
`
	elsewhere = `–– Pkl Error ––
Cannot find property ` + "`nope`" + `.

9 | x = nope
        ^^^^
at other#x (file:///tmp/t/other.pkl, line 4)

6 | text = __parts.join("")
           ^^^^^^^^^^^^^^^^
at template#text (file:///tmp/t/template.pkl, line 6)
`
	overflow = `–– Pkl Error ––
A stack overflow occurred.

┌─ 2693 repetitions of:
│ 4 | "\(import("template.pkl").text.length)"
│        ^^^^^^^^^^^^^^^^^^^^^^^^^^^
│ at template#__parts[#1] (file:///tmp/t/template.pkl, line 4)
│ 
│ 6 | text = __parts.join("")
│            ^^^^^^^^^^^^^^^^
│ at template#text (file:///tmp/t/template.pkl, line 6)
└─
`
)

// inProgram is what Pkl says as it says it where it is in the program, and
// not run as a command: with no line beside the file.
func inProgram(output string) string {
	return regexp.MustCompile(`, line [0-9]+\)`).ReplaceAllString(output, ")")
}

func TestWhatPklSaysIsSaidWithTheLineOfWhatTheFileWasWrittenFrom(t *testing.T) {
	// the module's lines, and for each the line of the template it is from
	lines := []int{0, 0, 1, 2, 0, 0}
	for what, c := range map[string][2]string{
		"the line of the template, and not the module's": {notFound, "Cannot find property `prot` in object of type `Dynamic`. (line 2)"},
		"a line that is from none is not said":           {notClosed, "Missing `}` delimiter."},
		"the first place that is from a line":            {notText, "Expected value of type `String`, but got type `Int`.\nValue: 5 (line 2)"},
		"a place in another file is not one":             {elsewhere, "Cannot find property `nope`."},
		"places that are said once, in a box":            {overflow, "A stack overflow occurred. (line 2)"},
		"with colour in it": {strings.ReplaceAll(strings.ReplaceAll(notFound, "at template", "\x1b[38;2;97;175;239mat template"), "line 4)", "line 4)\x1b[0m"),
			"Cannot find property `prot` in object of type `Dynamic`. (line 2)"},
		"with the line only before the line that is shown, as Pkl in the program says it": {inProgram(notFound), "Cannot find property `prot` in object of type `Dynamic`. (line 2)"},
		"so too for the first place that is from a line":                                  {inProgram(notText), "Expected value of type `String`, but got type `Int`.\nValue: 5 (line 2)"},
		"and for a place in another file":                                                 {inProgram(elsewhere), "Cannot find property `nope`."},
		"and in a box":                                                                    {inProgram(overflow), "A stack overflow occurred. (line 2)"},
		"what is not as Pkl says an error":                                                {"something else\nand more", "something else\nand more"},
		"a line that names the file is not said":                                          {"cannot read file:///tmp/t/template.pkl\nnor anything", "nor anything"},
		"a line of the module beyond those that are known":                                {strings.ReplaceAll(notFound, "line 4)", "line 40)"), "Cannot find property `prot` in object of type `Dynamic`."},
	} {
		if got := Said(c[0], "/tmp/t/template.pkl", lines); got != c[1] {
			t.Errorf("%s: got %q, want %q", what, got, c[1])
		}
	}
	// and with no line known, none is said
	if got := Said(notFound, "/tmp/t/template.pkl", nil); got != "Cannot find property `prot` in object of type `Dynamic`." {
		t.Errorf("%q", got)
	}
}

func TestAFileThatIsAloneImportsWhatIsBesideItAndPklsOwn(t *testing.T) {
	// a directory that is named through a symlink, as a temporary one is on
	// a Mac, and has in its name what a pattern would take for more
	real := filepath.Join(t.TempDir(), "a dir+(1)é")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(real, linked); err != nil {
		t.Fatal(err)
	}
	allowed := Beside(filepath.Join(linked, "template.pkl"))
	if len(allowed) != 3 || allowed[0] != "pkl:" {
		t.Fatalf("%q", allowed)
	}
	// as Pkl holds a module to them: from the start of its URI
	may := func(uri string) bool {
		for _, pattern := range allowed {
			if at := regexp.MustCompile(pattern).FindStringIndex(uri); at != nil && at[0] == 0 {
				return true
			}
		}
		return false
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	// as Go writes the URI of a file, and as Java does
	asGo := (&url.URL{Scheme: "file", Path: filepath.ToSlash(resolved)}).String()
	asJava := "file://" + strings.NewReplacer(" ", "%20", "é", "%C3%A9").Replace(filepath.ToSlash(resolved))
	for uri, want := range map[string]bool{
		"pkl:math": true,
		"file://" + filepath.ToSlash(linked) + "/template.pkl":               true,
		asGo + "/template.pkl":                                               true,
		asJava + "/other.pkl":                                                true,
		"file://" + filepath.ToSlash(filepath.Dir(linked)) + "/template.pkl": false,
		"file://" + filepath.ToSlash(linked) + "x/template.pkl":              false,
		"file://" + filepath.ToSlash(linked):                                 false,
		"file:///etc/hosts.pkl":                                              false,
		"orbital:/action.pkl":                                                false,
		"https://example.com/template.pkl":                                   false,
		"env:HOME":                                                           false,
	} {
		if may(uri) != want {
			t.Errorf("%s: allowed is %v, by %q", uri, !want, allowed)
		}
	}
}
