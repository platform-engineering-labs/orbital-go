package opkgfile_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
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
	case archive.DeclaredTemplate:
		out["type"] = "Template"
		out["name"] = action.Name
		out["source"] = action.Source.String()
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
	name := func(c opkgfileCase) string { return c.Name }
	vectortest.Run(t, "../testdata/vectors/opkgfiles.json", 70, name, func(t *testing.T, c opkgfileCase) {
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

func TestAnOpkgfileSaysATemplateAndTheBuildHoldsItToItsRules(t *testing.T) {
	// a directory to build from, with an Opkgfile that has actions and, in
	// dist, each of files
	project := func(actions string, files ...string) string {
		root := t.TempDir()
		check(t, os.MkdirAll(filepath.Join(root, "dist"), 0o755))
		for _, file := range files {
			place := filepath.Join(root, "dist", filepath.FromSlash(file))
			check(t, os.MkdirAll(filepath.Dir(place), 0o755))
			check(t, os.WriteFile(place, []byte("port = <%= cfg.app.port %>\n"), 0o644))
		}
		check(t, os.WriteFile(filepath.Join(root, "Opkgfile"), []byte(smallest+"actions {\n"+actions+"\n}\n"), 0o644))
		return root
	}
	build := func(root string, restrict bool) (*archive.Builder, error) {
		options := opkgfile.Options{Platform: linux(t), BuildTime: buildTime(t)}
		spec, err := opkgfile.Load(context.Background(), filepath.Join(root, "Opkgfile"), options)
		if err != nil {
			return nil, err
		}
		return archive.FromSpec(spec, filepath.Join(root, "dist"), archive.Defaults{Owner: "app", Group: "staff"}, restrict)
	}
	written := func(root string, restrict bool) error {
		builder, err := build(root, restrict)
		if err != nil {
			return err
		}
		_, err = builder.Write(&bytes.Buffer{})
		return err
	}

	root := project(`  new action.Template { path = "etc/app.conf"; name = "app.conf"; source = "share/app.conf.otpl" }
  new action.Template { path = "bin/run"; name = "run"; source = "share/app.conf.otpl"; owner = "root"; group = "wheel"; mode = 0o750 }`,
		"share/app.conf.otpl")
	var data bytes.Buffer
	manifest := must[*orbital.Manifest](t)(must[*archive.Builder](t)(build(root, false)).Write(&data))
	// what is left out is the build's owner and group, and 0644: and no
	// directory is made for what a template writes
	var listed []string
	for _, action := range manifest.Contents() {
		path, _ := orbital.PathOf(action)
		line := action.Type() + " " + path.String()
		if a, is := action.(*orbital.Template); is {
			line += " " + a.Owner.String() + ":" + a.Group.String() + " " + a.Mode.String() + " " + a.Name + " <- " + a.Source.String()
		}
		listed = append(listed, line)
	}
	want := []string{
		"Template bin/run root:wheel 0750 run <- share/app.conf.otpl",
		"Template etc/app.conf app:staff 0644 app.conf <- share/app.conf.otpl",
		"Dir share",
		"File share/app.conf.otpl",
	}
	if !reflect.DeepEqual(listed, want) {
		t.Errorf("got %v, want %v", listed, want)
	}
	opened := must[*archive.Archive](t)(archive.Open(bytes.NewReader(data.Bytes()), int64(data.Len())))
	check(t, opened.CheckContents())
	dest := filepath.Join(t.TempDir(), "out")
	check(t, opened.Extract(dest))
	// nothing is written for a template, nor a directory made for it
	for _, path := range []string{"etc", "bin"} {
		if _, err := os.Lstat(filepath.Join(dest, path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was made: %v", path, err)
		}
	}

	template := func(source string) string {
		return `  new action.Template { path = "etc/app.conf"; name = "app.conf"; source = "` + source + `" }`
	}
	// its source is found in the directory and not declared: and so is not
	// a file of a package of only what is declared, unless it is declared
	found := project(template("share/app.conf.otpl"), "share/app.conf.otpl")
	check(t, written(found, false))
	if err := written(found, true); !errors.Is(err, orbital.CodeInvalidManifest) {
		t.Errorf("got %v, want an error with the code invalid-manifest", err)
	}
	declared := project(template("share/app.conf.otpl")+"\n  new action.File { path = \"share/app.conf.otpl\" }", "share/app.conf.otpl")
	check(t, written(declared, true))
	// not there, a directory, and the path it is written to
	for _, source := range []string{"share/missing.otpl", "share", "etc/app.conf"} {
		if err := written(project(template(source), "share/app.conf.otpl"), false); !errors.Is(err, orbital.CodeInvalidManifest) {
			t.Errorf("%s: got %v, want an error with the code invalid-manifest", source, err)
		}
	}
	// nothing is where it is written to: a file, and a directory
	for _, there := range []string{"etc/app.conf", "etc/app.conf/x"} {
		root := project(template("share/app.conf.otpl"), "share/app.conf.otpl", there)
		for _, restrict := range []bool{false, true} {
			if _, err := build(root, restrict); !errors.Is(err, orbital.CodeInvalidSource) {
				t.Errorf("%s: got %v, want an error with the code invalid-source", there, err)
			}
		}
	}
	// the directory it is in may be there
	must[*archive.Builder](t)(build(project(template("share/app.conf.otpl"), "share/app.conf.otpl", "etc/other.conf"), false))
}

func TestABuildReadsTheEnvironmentOfTheProcess(t *testing.T) {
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
