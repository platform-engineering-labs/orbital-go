package tree_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// Each case is done in a directory of its own, in which the paths of its
// steps are.

type registryStep struct {
	Op   string  `json:"op"`
	Path *string `json:"path"`
	To   *string `json:"to"`
	Name *string `json:"name"`
}

type registryTree struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Current bool   `json:"current"`
	Missing bool   `json:"missing"`
}

type registryCase struct {
	Name   string         `json:"name"`
	Steps  []registryStep `json:"steps"`
	Expect struct {
		Steps []string        `json:"steps"`
		Trees *[]registryTree `json:"trees"`
	} `json:"expect"`
}

func (s registryStep) run(t *testing.T, root, user string) (string, error) {
	at := func(path *string) string { return filepath.Join(root, *path) }
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// the registry, for a step that needs one to be there
	registry := func() (*tree.Registry, error) {
		registry, err := tree.OpenRegistry(user)
		if registry == nil && err == nil {
			err = &orbital.Error{Code: orbital.CodeNoTree, Message: "no registry"}
		}
		return registry, err
	}
	name := func() (orbital.Name, error) { return orbital.ParseName(*s.Name) }
	switch s.Op {
	case "mktree":
		fatal(os.MkdirAll(filepath.Join(at(s.Path), tree.DataDir), 0o755))
		fatal(os.WriteFile(filepath.Join(at(s.Path), tree.DataDir, tree.TreeFile), nil, 0o644))
		fatal(os.MkdirAll(filepath.Join(at(s.Path), "bin"), 0o755))
		fatal(os.WriteFile(filepath.Join(at(s.Path), "bin", "ops"), nil, 0o755))
	case "rmtree":
		fatal(os.RemoveAll(at(s.Path)))
	case "symlink":
		fatal(os.MkdirAll(filepath.Dir(at(s.Path)), 0o755))
		fatal(os.Symlink(at(s.To), at(s.Path)))
	case "run":
		program := ""
		if s.Path != nil {
			program = at(s.Path)
		}
		opened, err := tree.OpenOrAdoptRegistry(user, program)
		if err != nil {
			return "", err
		}
		opened.Close()
	case "add":
		opened, err := tree.OpenOrCreateRegistry(user)
		if err != nil {
			return "", err
		}
		defer opened.Close()
		named, err := name()
		if err != nil {
			return "", err
		}
		if err := opened.Add(named, at(s.Path)); err != nil {
			return "", err
		}
	case "forget", "switch":
		opened, err := registry()
		if err != nil {
			return "", err
		}
		defer opened.Close()
		named, err := name()
		if err != nil {
			return "", err
		}
		if s.Op == "forget" {
			_, err = opened.Forget(named)
		} else {
			err = opened.Switch(named)
		}
		if err != nil {
			return "", err
		}
	case "resolve":
		opened, err := registry()
		if err != nil {
			return "", err
		}
		defer opened.Close()
		named := ""
		switch {
		case s.Name != nil:
			named = *s.Name
		case s.Path != nil:
			named = at(s.Path)
		}
		found, err := opened.Resolve(named)
		if err != nil {
			return "", err
		}
		return "ok " + found.Name.String(), nil
	default:
		t.Fatalf("unknown step %s", s.Op)
	}
	return "ok", nil
}

func TestRegistryVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/registry.json", 18,
		func(c registryCase) string { return c.Name },
		func(t *testing.T, c registryCase) {
			// the directory as it is, since a tree is found through symlinks
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			user := filepath.Join(root, "home", ".config", "orbital")
			var steps []string
			for _, step := range c.Steps {
				gave, err := step.run(t, root, user)
				if err != nil {
					if gave = orbital.CodeOf(err); gave == "" {
						t.Fatalf("an error with no code: %v", err)
					}
				}
				steps = append(steps, gave)
			}
			if !slices.Equal(steps, c.Expect.Steps) {
				t.Errorf("steps: got %q, want %q", steps, c.Expect.Steps)
			}
			registry, err := tree.OpenRegistry(user)
			if err != nil {
				t.Fatal(err)
			}
			if registry == nil {
				if c.Expect.Trees != nil {
					t.Errorf("there is no registry, and one was expected with %v", *c.Expect.Trees)
				}
				return
			}
			defer registry.Close()
			if c.Expect.Trees == nil {
				t.Fatal("there is a registry, and none was expected")
			}
			listed, err := registry.List()
			if err != nil {
				t.Fatal(err)
			}
			got := []registryTree{}
			for _, entry := range listed {
				path, err := filepath.Rel(root, entry.Path)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, registryTree{Name: entry.Name.String(), Path: filepath.ToSlash(path), Current: entry.Current, Missing: entry.Missing})
			}
			if !slices.Equal(got, *c.Expect.Trees) {
				t.Errorf("trees: got %+v, want %+v", got, *c.Expect.Trees)
			}
		})
}

func TestTheUsersDirectoryIsTheUsersAlone(t *testing.T) {
	user := filepath.Join(t.TempDir(), "config", "orbital")
	registry, err := tree.OpenOrCreateRegistry(user)
	if err != nil {
		t.Fatal(err)
	}
	registry.Close()
	if info, _ := os.Stat(user); info.Mode().Perm() != 0o700 {
		t.Errorf("the directory is %v", info.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(user, ".tmp-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	// a file that is not a registry is not taken for one
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, tree.RegistryFile), []byte("not a database, and long enough to be read"), 0o644)
	if _, err := tree.OpenRegistry(other); orbital.CodeOf(err) != "invalid-tree" {
		t.Errorf("got %v", err)
	}
}
