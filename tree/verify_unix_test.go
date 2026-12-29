//go:build unix

package tree_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// Here a file's size and digest are those of its text.

type verifyStep struct {
	Op        string            `json:"op"`
	Things    []string          `json:"things"`
	Path      *string           `json:"path"`
	Mode      *string           `json:"mode"`
	Manifests []string          `json:"manifests"`
	Contents  map[string]string `json:"contents"`
	Archive   *bool             `json:"archive"`
}

type verifyCase struct {
	Name   string       `json:"name"`
	Owned  bool         `json:"owned"`
	Steps  []verifyStep `json:"steps"`
	Expect struct {
		Steps [][]string `json:"steps"`
		Tree  []string   `json:"tree"`
	} `json:"expect"`
}

// issueLine is an issue as the vectors write one. What an owner was found to be
// is a machine's own, and is not said.
func issueLine(issue tree.Issue) string {
	line := issue.Package.Name.String() + " " + issue.Path + " " + string(issue.Fault.Code)
	if issue.Fault.Expected != "" {
		line += " expected=" + issue.Fault.Expected
	}
	if issue.Fault.Found != "" && issue.Fault.Code != tree.FaultOwner && issue.Fault.Code != tree.FaultUnreadable {
		line += " found=" + issue.Fault.Found
	}
	return line
}

func (s verifyStep) run(t *testing.T, root string, owners tree.Owners) []string {
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var manifests []*orbital.Manifest
	for _, text := range s.Manifests {
		manifest, err := orbital.ParseManifest([]byte(text))
		fatal(err)
		manifests = append(manifests, manifest)
	}
	verify := func() []tree.Issue {
		listed := tree.DirectoriesOf(manifests...)
		var issues []tree.Issue
		for _, manifest := range manifests {
			issues = append(issues, tree.VerifyFiles(root, manifest, owners, listed)...)
		}
		return issues
	}
	lines := []string{}
	switch s.Op {
	case "put":
		for _, thing := range s.Things {
			kind, rest, _ := strings.Cut(thing, ":")
			path, more := rest, ""
			switch kind {
			case "f":
				path, more, _ = strings.Cut(rest, "=")
			case "l":
				path, more, _ = strings.Cut(rest, ">")
			}
			place := filepath.Join(root, path)
			above := root
			for _, part := range strings.Split(filepath.Dir(path), "/") {
				above = filepath.Join(above, part)
				if _, err := os.Stat(above); err != nil {
					fatal(os.Mkdir(above, 0o755))
					fatal(os.Chmod(above, 0o755))
				}
			}
			switch kind {
			case "d":
				fatal(os.Mkdir(place, 0o755))
				fatal(os.Chmod(place, 0o755))
			case "f":
				os.Remove(place)
				fatal(os.WriteFile(place, []byte(more), 0o644))
				fatal(os.Chmod(place, 0o644))
			case "l":
				fatal(os.Symlink(more, place))
			}
		}
	case "rm":
		fatal(os.Remove(filepath.Join(root, *s.Path)))
	case "mode":
		mode, err := strconv.ParseUint(*s.Mode, 8, 32)
		fatal(err)
		fatal(os.Chmod(filepath.Join(root, *s.Path), os.FileMode(mode)))
	case "install":
		for _, manifest := range manifests {
			fatal(tree.InstallFiles(root, manifest, texts(s.Contents), owners))
		}
	case "verify":
		for _, issue := range verify() {
			lines = append(lines, issueLine(issue))
		}
	case "repair":
		issues := verify()
		for _, manifest := range manifests {
			name := manifest.Header().PackageName()
			var of []tree.Issue
			for _, issue := range issues {
				if issue.Package == name {
					of = append(of, issue)
				}
			}
			done := tree.RepairFiles(root, manifest, of, func() (tree.Contents, error) {
				if s.Archive != nil && !*s.Archive {
					return nil, errors.New("no archive")
				}
				return texts(s.Contents), nil
			}, owners)
			for _, issue := range done.Repaired {
				lines = append(lines, "repaired "+issueLine(issue))
			}
			for _, left := range done.Unrepaired {
				lines = append(lines, "unrepaired "+issueLine(left.Issue))
			}
		}
		slices.Sort(lines)
	default:
		t.Fatalf("unknown step %s", s.Op)
	}
	return lines
}

func TestTreeVerifyVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/tree_verify.json", 18,
		func(c verifyCase) string { return c.Name },
		func(t *testing.T, c verifyCase) {
			root := t.TempDir()
			var owners tree.Owners
			if c.Owned {
				owners = mine{}
			}
			for index, step := range c.Steps {
				got := step.run(t, root, owners)
				want := c.Expect.Steps[index]
				if !slices.Equal(got, want) {
					t.Errorf("step %d, %s:\n got %q\nwant %q", index, step.Op, got, want)
				}
			}
			lines := map[string]string{}
			listing(t, root, root, false, lines)
			paths := make([]string, 0, len(lines))
			for path := range lines {
				paths = append(paths, path)
			}
			slices.Sort(paths)
			got := []string{}
			for _, path := range paths {
				got = append(got, lines[path])
			}
			if !slices.Equal(got, c.Expect.Tree) {
				t.Errorf("tree:\n got %q\nwant %q", got, c.Expect.Tree)
			}
		})
}
