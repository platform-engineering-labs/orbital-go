package tree_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

type accessCase struct {
	Name   string `json:"name"`
	Owner  uint32 `json:"owner"`
	User   uint32 `json:"user"`
	Expect string `json:"expect"`
}

func codeOf(err error) string {
	if err == nil {
		return "ok"
	}
	return orbital.CodeOf(err)
}

func TestTreeAccessVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/tree_access.json", 5,
		func(c accessCase) string { return c.Name },
		func(t *testing.T, c accessCase) {
			if got := codeOf(tree.MayWrite("/opt/pel", c.Owner, c.User)); got != c.Expect {
				t.Errorf("got %s, want %s", got, c.Expect)
			}
		})
}

func linuxConfig(t testing.TB) tree.Config {
	platform, _ := orbital.ParsePlatform("linux-arm64")
	config, err := tree.NewConfig(platform)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func TestATreeIsMadeWithWhatEverybodyMayRead(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "opt", "pel")
	made, err := tree.Init(root, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if made.Access() != tree.Writable || made.Config() != linuxConfig(t) || made.Root() != root {
		t.Errorf("made: %+v", made)
	}
	if privileged, _ := made.IsPrivileged(); privileged {
		t.Error("a tree that is not root's is privileged")
	}
	made.Close()
	for path, want := range map[string]os.FileMode{".ops": 0o755, ".ops/cache": 0o755, ".ops/tree.pkl": 0o644, ".ops/.lock": 0o644, ".ops/state.db": 0o644} {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v %v", path, info.Mode().Perm(), err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(root, ".ops"))
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{".lock", "cache", "state.db", "tree.pkl"}) {
		t.Errorf("in .ops: %q", names)
	}
	if text, _ := os.ReadFile(filepath.Join(root, ".ops", "tree.pkl")); string(text) != linuxConfig(t).PKL() {
		t.Errorf("tree.pkl: %q", text)
	}
	// a tree is made once
	if _, err := tree.Init(root, linuxConfig(t)); codeOf(err) != "tree-exists" {
		t.Errorf("made twice: %v", err)
	}
	other := filepath.Join(dir, "other")
	os.MkdirAll(filepath.Join(other, ".ops"), 0o755)
	if _, err := tree.Init(other, linuxConfig(t)); codeOf(err) != "tree-exists" {
		t.Errorf("made over a .ops: %v", err)
	}
	// a directory that is there and has other things in it is made a tree
	full := filepath.Join(dir, "full")
	os.MkdirAll(filepath.Join(full, "bin"), 0o755)
	second, err := tree.Init(full, linuxConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

func TestATreeIsOpenedToReadOrToChange(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "tree")
	config := linuxConfig(t)
	for _, access := range []tree.Access{tree.ReadOnly, tree.Writable} {
		if _, err := tree.Open(ctx, root, access); codeOf(err) != "invalid-tree" {
			t.Errorf("where there is none: %v", err)
		}
	}
	made, err := tree.Init(root, config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	// any number read at once, and while a change is made
	reader, err := tree.Open(ctx, root, tree.ReadOnly)
	if err != nil || reader.Config() != config || reader.StatePath() != filepath.Join(root, ".ops", "state.db") || reader.CacheDir() != filepath.Join(root, ".ops", "cache") {
		t.Fatalf("to read: %v", err)
	}
	writer, err := tree.Open(ctx, root, tree.Writable)
	if err != nil {
		t.Fatal(err)
	}
	another, err := tree.Open(ctx, root, tree.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	another.Close()
	writer.Close()
}

func TestATreeHasOneChangeAtATime(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	config := linuxConfig(t)
	first, err := tree.Init(root, config)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan error, 1)
	go func() {
		second, err := tree.Open(context.Background(), root, tree.Writable)
		if err == nil {
			second.Close()
		}
		opened <- err
	}()
	// the second waits for as long as the first is open
	select {
	case err := <-opened:
		t.Fatalf("opened while the first was: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	first.Close()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("never opened")
	}
	// the file the lock is on stays
	if _, err := os.Stat(filepath.Join(root, ".ops", ".lock")); err != nil {
		t.Error(err)
	}
}

func TestAUserStaysWhoTheyAre(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as root")
	}
	// not root, so nothing is become, whoever owns the tree
	for _, root := range []string{t.TempDir(), "/"} {
		if became, err := tree.BecomeOwner(root); became || err != nil {
			t.Errorf("%s: %v %v", root, became, err)
		}
	}
	if _, err := tree.BecomeOwner(filepath.Join(t.TempDir(), "none")); codeOf(err) != "io" {
		t.Errorf("where there is nothing: %v", err)
	}
}

// Run as root, by the workflow, which has sudo: root on a user's tree becomes
// the tree's owner, and what it then writes is the owner's.
//
//	sudo -E <the test program> -test.run TestRootBecomesTheOwnerOfAUsersTree
func TestRootBecomesTheOwnerOfAUsersTree(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not run as root")
	}
	owner, _ := strconv.Atoi(os.Getenv("SUDO_UID"))
	group, _ := strconv.Atoi(os.Getenv("SUDO_GID"))
	if owner == 0 {
		t.Fatal("SUDO_UID does not say whose tree to make")
	}
	ctx := context.Background()
	config := linuxConfig(t)
	// made here and not by the test's own means, which would delete it as a
	// user who cannot
	dir, err := os.MkdirTemp("", "orbital-root-*")
	if err != nil {
		t.Fatal(err)
	}

	// a tree that root owns is root's to change, and nothing is become
	roots := filepath.Join(dir, "roots")
	made, err := tree.Init(roots, config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	if became, err := tree.BecomeOwner(roots); became || err != nil {
		t.Fatalf("root's tree: %v %v", became, err)
	}

	// a user's tree, made here as root and given to the user
	users := filepath.Join(dir, "users")
	made, err = tree.Init(users, config)
	if err != nil {
		t.Fatal(err)
	}
	made.Close()
	for _, path := range []string{dir, users, filepath.Join(users, ".ops"), filepath.Join(users, ".ops", "cache")} {
		if err := os.Chown(path, owner, group); err != nil {
			t.Fatal(err)
		}
		os.Chmod(path, 0o755)
	}
	os.Chown(filepath.Join(users, ".ops", "tree.pkl"), owner, group)
	os.Chown(filepath.Join(users, ".ops", ".lock"), owner, group)
	os.Chown(filepath.Join(users, ".ops", "state.db"), owner, group)
	// root does not change it as root
	if _, err := tree.Open(ctx, users, tree.Writable); codeOf(err) != "not-owner" {
		t.Fatalf("as root: %v", err)
	}

	if became, err := tree.BecomeOwner(users); !became || err != nil {
		t.Fatalf("a user's tree: %v %v", became, err)
	}
	if os.Geteuid() != owner {
		t.Fatalf("is now %d", os.Geteuid())
	}
	// and now changes it as its owner, and what it writes is the owner's
	opened, err := tree.Open(ctx, users, tree.Writable)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	written := filepath.Join(opened.CacheDir(), "written")
	if err := os.WriteFile(written, []byte("by the owner"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(written)
	if stat := info.Sys().(*syscall.Stat_t); int(stat.Uid) != owner || int(stat.Gid) != group {
		t.Errorf("written as %d:%d", stat.Uid, stat.Gid)
	}
	// it is not root for anything else either
	if _, err := tree.Open(ctx, roots, tree.Writable); codeOf(err) != "privileged" {
		t.Errorf("root's tree, as the user: %v", err)
	}
}
