//go:build unix

package tree_test

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// The manifests of these cases say every file is empty, and what a file
// holds is given beside the manifest.

type filesStep struct {
	Op       string            `json:"op"`
	Things   []string          `json:"things"`
	Path     *string           `json:"path"`
	Manifest *string           `json:"manifest"`
	Contents map[string]string `json:"contents"`
	Keep     []string          `json:"keep"`
}

type filesCase struct {
	Name   string      `json:"name"`
	Owned  bool        `json:"owned"`
	Steps  []filesStep `json:"steps"`
	Expect struct {
		Steps []string `json:"steps"`
		Tree  []string `json:"tree"`
	} `json:"expect"`
}

// mine is a machine whose users and groups are all whoever runs this.
type mine struct{}

func (mine) User(name string) (uint32, bool, error) {
	return uint32(os.Getuid()), name == "root" || name == "app", nil
}

func (mine) Group(name string) (uint32, bool, error) {
	return uint32(os.Getgid()), name == "root" || name == "admin" || name == "staff", nil
}

type texts map[string]string

func (t texts) WriteFile(file *orbital.File, out io.Writer) error {
	_, err := io.WriteString(out, t[file.Path.String()])
	return err
}

func (s filesStep) run(t *testing.T, root string, owners tree.Owners) error {
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	manifest := func() (*orbital.Manifest, error) { return orbital.ParseManifest([]byte(*s.Manifest)) }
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
				fatal(os.WriteFile(place, []byte(more), 0o644))
				fatal(os.Chmod(place, 0o644))
			case "l":
				fatal(os.Symlink(more, place))
			}
		}
	case "rm":
		fatal(os.Remove(filepath.Join(root, *s.Path)))
	case "check":
		parsed, err := manifest()
		if err != nil {
			return err
		}
		return tree.CheckFiles(root, parsed, owners)
	case "install":
		parsed, err := manifest()
		if err != nil {
			return err
		}
		return tree.InstallFiles(root, parsed, texts(s.Contents), owners)
	case "remove":
		parsed, err := manifest()
		if err != nil {
			return err
		}
		return tree.RemoveFiles(root, parsed, func(path string) (bool, error) {
			return slices.Contains(s.Keep, path), nil
		})
	default:
		t.Fatalf("unknown step %s", s.Op)
	}
	return nil
}

// listing returns what is in dir, and checks that it is all whoever runs
// this where owned is set.
func listing(t *testing.T, root, dir string, owned bool, lines map[string]string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		place := filepath.Join(dir, entry.Name())
		path, _ := filepath.Rel(root, place)
		info, err := os.Lstat(place)
		if err != nil {
			t.Fatal(err)
		}
		stat := info.Sys().(*syscall.Stat_t)
		if owned && (int(stat.Uid) != os.Getuid() || int(stat.Gid) != os.Getgid()) {
			t.Errorf("%s is %d:%d", path, stat.Uid, stat.Gid)
		}
		mode := uint32(stat.Mode) & 0o7777
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(place)
			lines[path] = "symlink " + path + " -> " + target
		case info.IsDir():
			lines[path] = "dir " + orbital.Mode(mode).String() + " " + path
			// one that cannot be read or written is opened up, to list it
			// and so that it can be deleted
			if err := os.Chmod(place, 0o755); err != nil {
				t.Fatal(err)
			}
			listing(t, root, place, owned, lines)
		default:
			text, err := os.ReadFile(place)
			if err != nil {
				t.Fatal(err)
			}
			lines[path] = "file " + orbital.Mode(mode).String() + " " + path + " " + string(text)
		}
	}
}

func TestTreeFilesVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/tree_files.json", 16,
		func(c filesCase) string { return c.Name },
		func(t *testing.T, c filesCase) {
			root := t.TempDir()
			var owners tree.Owners
			if c.Owned {
				owners = mine{}
			}
			for index, step := range c.Steps {
				got := "ok"
				if err := step.run(t, root, owners); err != nil {
					got = codeOf(err)
				}
				if got != c.Expect.Steps[index] {
					t.Errorf("step %d, %s:\n got %s\nwant %s", index, step.Op, got, c.Expect.Steps[index])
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

func TestOnAMacTheGroupRootIsAdmin(t *testing.T) {
	for _, c := range []struct {
		os         orbital.OS
		name, want string
	}{
		{orbital.Darwin, "root", "admin"},
		{orbital.Linux, "root", "root"},
		{orbital.Darwin, "staff", "staff"},
		{orbital.Darwin, "admin", "admin"},
	} {
		if got := tree.GroupOn(c.os, c.name); got != c.want {
			t.Errorf("%s %s: %s", c.os, c.name, got)
		}
	}
}

func TestTheMachineSaysWhichUsersAndGroupsItHas(t *testing.T) {
	machine := tree.MachineOwners{}
	if id, has, err := machine.User("root"); id != 0 || !has || err != nil {
		t.Errorf("root: %d %v %v", id, has, err)
	}
	if _, has, err := machine.User("no-such-user-here"); has || err != nil {
		t.Errorf("a user it does not have: %v %v", has, err)
	}
	if _, has, err := machine.Group("no-such-group-here"); has || err != nil {
		t.Errorf("a group it does not have: %v %v", has, err)
	}
}

func TestWhatIsPutInIsOwnedWhereOwnersAreApplied(t *testing.T) {
	root := t.TempDir()
	manifest, err := orbital.ParseManifest([]byte(`{"v":1,"name":"app","version":"1.0.0_20261221T093000Z","publisher":"a.example","arch":"arm64","os":"linux","summary":"","description":"","requirements":[],"metadata":{},"actions":[{"type":"Dir","path":"bin","owner":"root","group":"root","mode":"0755"},{"type":"SymLink","path":"bin/l","owner":"app","group":"staff","target":"x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.InstallFiles(root, manifest, texts{}, mine{}); err != nil {
		t.Fatal(err)
	}
	lines := map[string]string{}
	listing(t, root, root, true, lines)
	if len(lines) != 2 {
		t.Errorf("%v", lines)
	}
}
