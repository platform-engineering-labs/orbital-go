package orbital_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The packages a program embeds are built with no Pkl in them: with no tags
// and no cgo, nothing that tree and engine are built from, and nothing their
// tests are built from, is the package schema or pkl-go. What evaluates Pkl
// is the packages treefile, template, opkgfile and schema, which a program
// imports where it wants a file read or a template evaluated.
func TestWhatAProgramEmbedsIsBuiltWithoutPkl(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("there is no go to list the packages with")
	}
	for _, arguments := range [][]string{
		// nothing is built, and nothing is asked of the repository
		{"list", "-buildvcs=false", "-deps", "./engine/...", "./tree"},
		{"list", "-buildvcs=false", "-deps", "-test", "./engine/...", "./tree"},
	} {
		list := exec.Command("go", arguments...)
		// as a program that has neither is built: the tags a build with Pkl
		// has are not passed on
		list.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
		list.Stderr = os.Stderr
		listed, err := list.Output()
		if err != nil {
			t.Fatalf("go %s: %v", strings.Join(arguments, " "), err)
		}
		packages := strings.Fields(string(listed))
		if len(packages) == 0 {
			t.Fatalf("go %s listed nothing", strings.Join(arguments, " "))
		}
		for _, name := range packages {
			if strings.Contains(name, "orbital-go/schema") || strings.Contains(name, "github.com/apple/pkl-go") {
				t.Errorf("go %s: %s is built into what a program embeds", strings.Join(arguments, " "), name)
			}
		}
	}
}
