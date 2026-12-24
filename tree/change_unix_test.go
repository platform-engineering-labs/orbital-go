//go:build unix

package tree_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.

type changePackage struct {
	Manifest string            `json:"manifest"`
	Contents map[string]string `json:"contents"`
}

type changeStep struct {
	Op         string          `json:"op"`
	Things     []string        `json:"things"`
	By         *string         `json:"by"`
	Operations []string        `json:"operations"`
	Packages   []changePackage `json:"packages"`
	Fail       *string         `json:"fail"`
	Of         *string         `json:"of"`
}

type changeCase struct {
	Name   string       `json:"name"`
	Steps  []changeStep `json:"steps"`
	Expect struct {
		Steps        []string `json:"steps"`
		Tree         []string `json:"tree"`
		Installed    []string `json:"installed"`
		Transactions []string `json:"transactions"`
	} `json:"expect"`
}

// given is the packages of a step, which cannot give the file at fail.
type given struct {
	packages []changePackage
	fail     *string
}

type failingTexts struct {
	texts map[string]string
	fail  *string
}

func (f failingTexts) WriteFile(file *orbital.File, out io.Writer) error {
	if f.fail != nil && *f.fail == file.Path.String() {
		err := errors.New("the contents cannot be had")
		return &orbital.Error{Code: orbital.CodeIO, Message: err.Error(), Err: err}
	}
	_, err := io.WriteString(out, f.texts[file.Path.String()])
	return err
}

func (g given) Package(id orbital.ID) (*orbital.Manifest, tree.Contents, error) {
	for _, one := range g.packages {
		manifest, err := orbital.ParseManifest([]byte(one.Manifest))
		if err != nil {
			return nil, nil, err
		}
		if held, err := manifest.Header().ID(); err == nil && held == id {
			return manifest, failingTexts{one.Contents, g.fail}, nil
		}
	}
	return nil, nil, &orbital.Error{Code: orbital.CodeNoSuchPackage, Message: "no such package: " + id.String()}
}

func (s changeStep) run(t *testing.T, opened *tree.Tree) error {
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	packages := given{s.Packages, s.Fail}
	by := func() (tree.TransactionID, error) { return tree.ParseTransactionID(*s.By) }
	switch s.Op {
	case "put":
		for _, thing := range s.Things {
			kind, rest, _ := strings.Cut(thing, ":")
			path, text, _ := strings.Cut(rest, "=")
			above := opened.Root()
			for _, part := range strings.Split(filepath.Dir(path), "/") {
				above = filepath.Join(above, part)
				if _, err := os.Stat(above); err != nil {
					fatal(os.Mkdir(above, 0o755))
					fatal(os.Chmod(above, 0o755))
				}
			}
			place := filepath.Join(opened.Root(), path)
			if kind == "d" {
				fatal(os.Mkdir(place, 0o755))
				fatal(os.Chmod(place, 0o755))
			} else {
				fatal(os.WriteFile(place, []byte(text), 0o644))
				fatal(os.Chmod(place, 0o644))
			}
		}
		return nil
	case "begin":
		var operations []tree.Operation
		for _, text := range s.Operations {
			words := strings.Split(text, " ")
			id, err := orbital.ParseID(words[1])
			if err != nil {
				return err
			}
			if words[0] == "install" {
				operations = append(operations, tree.InstallOf(id, len(words) > 2 && words[2] == "asked"))
			} else {
				operations = append(operations, tree.RemoveOf(id))
			}
		}
		id, err := by()
		if err != nil {
			return err
		}
		return opened.Begin(id, nil, solve.Updated, nil, operations, packages)
	case "reverse":
		id, err := by()
		if err != nil {
			return err
		}
		of, err := tree.ParseTransactionID(*s.Of)
		if err != nil {
			return err
		}
		return opened.Reverse(id, of, packages)
	case "freeze":
		state, err := opened.State()
		fatal(err)
		defer state.Close()
		for _, text := range s.Things {
			name, err := orbital.ParsePackageName(text)
			if err != nil {
				return err
			}
			if _, err := state.SetFrozen(name, true); err != nil {
				return err
			}
		}
		return nil
	case "resume", "abandon":
		id, err := by()
		if err != nil {
			return err
		}
		if s.Op == "resume" {
			return opened.Resume(id, packages)
		}
		return opened.Abandon(id)
	}
	t.Fatalf("unknown step %s", s.Op)
	return nil
}

func changeListing(t *testing.T, root, dir string, lines map[string]string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		place := filepath.Join(dir, entry.Name())
		path, _ := filepath.Rel(root, place)
		if path == ".ops" {
			continue
		}
		info, err := os.Lstat(place)
		if err != nil {
			t.Fatal(err)
		}
		mode := orbital.Mode(uint32(info.Sys().(*syscall.Stat_t).Mode) & 0o7777).String()
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(place)
			lines[path] = "symlink " + path + " -> " + target
		case info.IsDir():
			lines[path] = "dir " + mode + " " + path
			changeListing(t, root, place, lines)
		default:
			text, err := os.ReadFile(place)
			if err != nil {
				t.Fatal(err)
			}
			lines[path] = "file " + mode + " " + path + " " + string(text)
		}
	}
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if got == nil {
		got = []string{}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestTreeChangesVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/tree_changes.json", 17,
		func(c changeCase) string { return c.Name },
		func(t *testing.T, c changeCase) {
			opened, err := tree.Init(filepath.Join(t.TempDir(), "tree"), linuxConfig(t))
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Close()
			var steps []string
			for _, step := range c.Steps {
				got := "ok"
				if err := step.run(t, opened); err != nil {
					got = codeOf(err)
				}
				steps = append(steps, got)
			}
			same(t, "steps", steps, c.Expect.Steps)

			lines := map[string]string{}
			changeListing(t, opened.Root(), opened.Root(), lines)
			paths := make([]string, 0, len(lines))
			for path := range lines {
				paths = append(paths, path)
			}
			slices.Sort(paths)
			var listed []string
			for _, path := range paths {
				listed = append(listed, lines[path])
			}
			same(t, "tree", listed, c.Expect.Tree)

			state, err := opened.State()
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			packages, err := state.Installed()
			if err != nil {
				t.Fatal(err)
			}
			var installed []string
			for _, one := range packages {
				record, err := state.Get(one.Header.PackageName())
				if err != nil || record == nil {
					t.Fatal(err)
				}
				id, _ := one.Header.ID()
				line := id.String()
				if one.Requested {
					line += " asked"
				}
				installed = append(installed, line+" by "+record.InstalledBy.String())
			}
			same(t, "installed", installed, c.Expect.Installed)

			all, err := state.Transactions()
			if err != nil {
				t.Fatal(err)
			}
			var transactions []string
			for _, one := range all {
				transaction, err := state.Transaction(one.ID)
				if err != nil || transaction == nil {
					t.Fatal(err)
				}
				line := one.ID.String() + " " + string(one.Status)
				if transaction.Reverses != nil {
					line += " reversing " + transaction.Reverses.String()
				}
				for _, operation := range transaction.Operations {
					line += "; " + string(operation.Change) + " " + operation.Package.String()
					if operation.Requested {
						line += " asked"
					}
					if operation.Done {
						line += " done"
					}
				}
				transactions = append(transactions, line)
			}
			same(t, "transactions", transactions, c.Expect.Transactions)
		})
}

func TestATreeThatWasOpenedToReadIsNotChanged(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	made, err := tree.Init(root, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	opened, err := tree.OpenGiven(root, tree.ReadOnly, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	id, _ := tree.ParseTransactionID("3NnzQ7g1lKPBDW6SDpUWZGSOIGd")
	for what, err := range map[string]error{
		"begin":   opened.Begin(id, nil, solve.Updated, nil, nil, given{}),
		"resume":  opened.Resume(id, given{}),
		"abandon": opened.Abandon(id),
	} {
		if codeOf(err) != "read-only" {
			t.Errorf("%s: %v", what, err)
		}
	}
	// and it is read
	state, err := opened.State()
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if installed, err := state.Installed(); err != nil || len(installed) != 0 {
		t.Errorf("%v %v", installed, err)
	}
}
