package opkgfile_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/opkgfile"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The cases are shared with the Rust implementation, which generates them.

// built is when every case is built: 2026-12-21T09:30:00Z.
const built = 1_797_845_400

// outcome is what evaluating an Opkgfile gives: "ok" with the header as JSON
// text and the actions declared, or an error code.
type outcome struct {
	Result  string              `json:"result"`
	Header  *string             `json:"header"`
	Actions []map[string]string `json:"actions"`
}

type opkgfileCase struct {
	Name        string            `json:"name"`
	Source      string            `json:"source"`
	Files       map[string]string `json:"files"`
	Environment map[string]string `json:"environment"`
	OS          string            `json:"os"`
	Arch        string            `json:"arch"`
	Expect      outcome           `json:"expect"`
}

func must[T any](t testing.TB) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// needPkl skips a test that cannot evaluate Pkl: the program was built to
// run the pkl command, and there is none.
func needPkl(t testing.TB) {
	t.Helper()
	if opkgfile.InProcess {
		return
	}
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("built without the tag libpkl, and no pkl is installed")
	}
}

func buildTime(t testing.TB) orbital.BuildTime {
	t.Helper()
	at, ok := orbital.BuildTimeFromUnix(built)
	if !ok {
		t.Fatal("the build time of the cases is not one")
	}
	return at
}

// stated gives an action as a case writes it: its type and path, and what it
// states of the rest.
func stated(action archive.Declared) map[string]string {
	out := map[string]string{"path": action.Path.String()}
	switch action.Kind {
	case archive.DeclaredDir:
		out["type"] = "Dir"
	case archive.DeclaredFile:
		out["type"] = "File"
	case archive.DeclaredSymLink:
		out["type"] = "SymLink"
		out["target"] = action.Target.String()
	}
	if action.Owner != "" {
		out["owner"] = action.Owner.String()
	}
	if action.Group != "" {
		out["group"] = action.Group.String()
	}
	if action.Mode != nil {
		out["mode"] = action.Mode.String()
	}
	return out
}

func TestOpkgfileVectors(t *testing.T) {
	needPkl(t)
	name := func(c opkgfileCase) string { return c.Name }
	vectortest.Run(t, "../testdata/vectors/opkgfiles.json", 55, name, func(t *testing.T, c opkgfileCase) {
		dir := t.TempDir()
		for name, text := range c.Files {
			check(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
		}
		path := filepath.Join(dir, opkgfile.FileName)
		check(t, os.WriteFile(path, []byte(c.Source), 0o600))
		options := opkgfile.Options{
			Platform: must[orbital.Platform](t)(orbital.NewPlatform(
				must[orbital.OS](t)(orbital.ParseOS(c.OS)),
				must[orbital.Arch](t)(orbital.ParseArch(c.Arch)),
			)),
			Environment: c.Environment,
			BuildTime:   buildTime(t),
		}
		spec, err := opkgfile.Load(context.Background(), path, options)
		if err != nil {
			if got := orbital.CodeOf(err); got != c.Expect.Result {
				t.Fatalf("got %s, want %s (error: %v)", got, c.Expect.Result, err)
			}
			return
		}
		if c.Expect.Result != "ok" {
			t.Fatalf("got ok, want %s", c.Expect.Result)
		}
		header := must[[]byte](t)(spec.Header.JSON())
		if string(header) != *c.Expect.Header {
			t.Errorf("header: got %s, want %s", header, *c.Expect.Header)
		}
		actions := []map[string]string{}
		for _, action := range spec.Actions {
			actions = append(actions, stated(action))
		}
		if !reflect.DeepEqual(actions, c.Expect.Actions) {
			got, _ := json.Marshal(actions)
			want, _ := json.Marshal(c.Expect.Actions)
			t.Errorf("actions: got %s, want %s", got, want)
		}
	})
}

const smallest = `amends "orbital:/opkg.pkl"

import "pkl:semver"
import "orbital:/action.pkl"

name = "formae"
version = semver.Version("1.2.3")
publisher = "platform.engineering"
`

func linux(t testing.TB) orbital.Platform {
	t.Helper()
	return must[orbital.Platform](t)(orbital.NewPlatform(orbital.Linux, orbital.X8664))
}

func TestAnOpkgfileAndADirectoryMakeAPackage(t *testing.T) {
	needPkl(t)
	project := t.TempDir()
	at := func(path string) string { return filepath.Join(project, path) }
	check(t, os.MkdirAll(at("dist/bin"), 0o755))
	check(t, os.WriteFile(at("dist/bin/ops"), []byte("#!/bin/sh\necho ops\n"), 0o644))
	check(t, os.WriteFile(at("dist/README"), []byte("Orbital\n"), 0o644))
	check(t, os.WriteFile(at("Opkgfile"), []byte(smallest+`summary = "Infrastructure as code"
actions {
  new action.File { path = "bin/ops"; mode = 0o755 }
  new action.Dir { path = "var/log"; mode = 0o750 }
}
`), 0o644))

	options := opkgfile.Options{Platform: linux(t), BuildTime: buildTime(t)}
	spec := must[archive.Spec](t)(opkgfile.Load(context.Background(), at("Opkgfile"), options))
	builder := must[*archive.Builder](t)(archive.FromSpec(spec, at("dist"), archive.DefaultOwners(), false))
	manifest, path, err := builder.WriteInto(project)
	check(t, err)
	if got := filepath.Base(path); got != "formae@1.2.3_20261221T093000Z-linux-x8664.opkg" {
		t.Errorf("the archive is called %s", got)
	}

	data := must[[]byte](t)(os.ReadFile(path))
	opened := must[*archive.Archive](t)(archive.Open(bytes.NewReader(data), int64(len(data))))
	if !bytes.Equal(opened.Manifest().JSON(), manifest.JSON()) {
		t.Error("the manifest read is not the manifest written")
	}
	check(t, opened.CheckContents())
	var paths []string
	for _, action := range manifest.Contents() {
		switch a := action.(type) {
		case *orbital.Dir:
			paths = append(paths, a.Path.String()+"/ "+a.Mode.String())
		case *orbital.File:
			paths = append(paths, a.Path.String()+" "+a.Mode.String())
		}
	}
	want := []string{"README 0644", "bin/ 0755", "bin/ops 0755", "var/log/ 0750"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("got %v, want %v", paths, want)
	}
}

func TestABuildReadsTheEnvironmentOfTheProcess(t *testing.T) {
	needPkl(t)
	t.Setenv("OPS_LICENSE", "Apache-2.0")
	path := filepath.Join(t.TempDir(), "Opkgfile")
	check(t, os.WriteFile(path, []byte(smallest+`license = read("env:OPS_LICENSE")
originator = read?("env:OPS_NOT_SET")
`), 0o644))

	spec := must[archive.Spec](t)(opkgfile.Load(context.Background(), path, opkgfile.NewOptions(linux(t), buildTime(t))))
	if spec.Header.License != "Apache-2.0" || spec.Header.Originator != "" {
		t.Errorf("license %q, originator %q", spec.Header.License, spec.Header.Originator)
	}

	// and only what it is given, when it is given one
	_, err := opkgfile.Load(context.Background(), path, opkgfile.Options{Platform: linux(t), BuildTime: buildTime(t)})
	if !errors.Is(err, orbital.CodePkl) {
		t.Errorf("got %v, want an error with the code pkl", err)
	}
}
