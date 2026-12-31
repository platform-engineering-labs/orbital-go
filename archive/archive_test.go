package archive_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/opki-go/ca"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The format cases are shared with the Rust implementation, which generates
// them. Their archives are put together byte by byte, with compressed data
// that no compressor made, so they do not change when a compressor does.

// outcome is what opening an archive and reading every file gives: "ok" with
// the manifest as JSON text and the contents of each file as hex, or an error
// code.
type outcome struct {
	Result   string            `json:"result"`
	Manifest *string           `json:"manifest"`
	Files    map[string]string `json:"files"`
}

type formatCase struct {
	Name    string  `json:"name"`
	Archive string  `json:"archive"`
	Expect  outcome `json:"expect"`
}

func read(data []byte) (outcome, error) {
	opened, err := archive.Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return outcome{}, err
	}
	files := map[string]string{}
	for _, action := range opened.Manifest().Contents() {
		if file, ok := action.(*orbital.File); ok {
			var contents bytes.Buffer
			if err := opened.ReadFile(file.Path, &contents); err != nil {
				return outcome{}, err
			}
			files[file.Path.String()] = hex.EncodeToString(contents.Bytes())
		}
	}
	// checking the contents agrees with reading them
	if err := opened.CheckContents(); err != nil {
		return outcome{}, err
	}
	manifest := string(opened.Manifest().JSON())
	return outcome{Result: "ok", Manifest: &manifest, Files: files}, nil
}

func TestFormatVectors(t *testing.T) {
	name := func(c formatCase) string { return c.Name }
	vectortest.Run(t, "../testdata/vectors/archives.json", 62, name, func(t *testing.T, c formatCase) {
		data, err := hex.DecodeString(c.Archive)
		if err != nil {
			t.Fatal(err)
		}
		got, err := read(data)
		if err != nil {
			got = outcome{Result: orbital.CodeOf(err)}
		}
		if got.Result != c.Expect.Result {
			t.Fatalf("got %s, want %s (error: %v)", got.Result, c.Expect.Result, err)
		}
		if got.Result != "ok" {
			return
		}
		if *got.Manifest != *c.Expect.Manifest {
			t.Errorf("manifest: got %s, want %s", *got.Manifest, *c.Expect.Manifest)
		}
		if !reflect.DeepEqual(got.Files, c.Expect.Files) {
			t.Errorf("files: got %v, want %v", got.Files, c.Expect.Files)
		}
	})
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

func wantCode(t testing.TB, err error, code orbital.Code) {
	t.Helper()
	if !errors.Is(err, code) {
		t.Fatalf("got %v, want an error with the code %s", err, code)
	}
}

func header(t testing.TB) *orbital.Header {
	t.Helper()
	return &orbital.Header{
		Name:      "formae",
		Version:   must[orbital.Version](t)(orbital.ParseVersion("1.2.3_20261221T093000Z")),
		Publisher: opki.MustParseDomain("platform.engineering"),
		Arch:      orbital.Arm64,
		OS:        orbital.Darwin,
		Summary:   "Infrastructure as code",
	}
}

var (
	ops    = []byte("#!/bin/sh\necho ops\n")
	readme = bytes.Repeat([]byte("Orbital\n"), 4096)
)

// tree makes a directory to build from: a script, a readme, an empty file, an
// empty directory and a symlink.
func tree(t testing.TB) string {
	t.Helper()
	root := t.TempDir()
	at := func(path string) string { return filepath.Join(root, path) }
	for _, dir := range []string{"bin", "share/doc", "var/empty"} {
		check(t, os.MkdirAll(at(dir), 0o755))
	}
	check(t, os.WriteFile(at("bin/ops"), ops, 0o600))
	check(t, os.WriteFile(at("share/doc/README"), readme, 0o600))
	check(t, os.WriteFile(at("share/empty"), nil, 0o600))
	check(t, os.Symlink("ops", at("bin/orbital")))
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{
		{"bin", 0o755}, {"bin/ops", 0o755}, {"share", 0o755}, {"share/doc", 0o750},
		{"share/doc/README", 0o640}, {"share/empty", 0o644}, {"var", 0o755}, {"var/empty", 0o700},
	} {
		check(t, os.Chmod(at(item.path), item.mode))
	}
	// so that the test's directory can be removed
	t.Cleanup(func() { _ = os.Chmod(at("var/empty"), 0o755) })
	return root
}

// listing gives each action as one line: its type, path, and what else it
// says.
func listing(manifest *orbital.Manifest) []string {
	var out []string
	for _, action := range manifest.Contents() {
		switch a := action.(type) {
		case *orbital.Dir:
			out = append(out, fmt.Sprintf("Dir %s %s:%s %s", a.Path, a.Owner, a.Group, a.Mode))
		case *orbital.File:
			out = append(out, fmt.Sprintf("File %s %s:%s %s %d", a.Path, a.Owner, a.Group, a.Mode, a.Size))
		case *orbital.SymLink:
			out = append(out, fmt.Sprintf("SymLink %s %s:%s -> %s", a.Path, a.Owner, a.Group, a.Target))
		case *orbital.Template:
			out = append(out, fmt.Sprintf("Template %s %s:%s %s %s <- %s", a.Path, a.Owner, a.Group, a.Mode, a.Name, a.Source))
		}
	}
	return out
}

func built(t testing.TB, builder *archive.Builder) (*orbital.Manifest, []byte) {
	t.Helper()
	var out bytes.Buffer
	manifest := must[*orbital.Manifest](t)(builder.Write(&out))
	return manifest, out.Bytes()
}

func open(t testing.TB, data []byte) *archive.Archive {
	t.Helper()
	return must[*archive.Archive](t)(archive.Open(bytes.NewReader(data), int64(len(data))))
}

func fromTree(t testing.TB, root string) *archive.Builder {
	t.Helper()
	builder := archive.NewBuilder(header(t))
	check(t, builder.AddTree(root, archive.DefaultOwners()))
	return builder
}

func modeAt(t testing.TB, path string) os.FileMode {
	t.Helper()
	return must[os.FileInfo](t)(os.Lstat(path)).Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
}

func TestADirectoryIsBuiltIntoAnArchiveThatReadsBack(t *testing.T) {
	root := tree(t)
	manifest, data := built(t, fromTree(t, root))
	want := []string{
		"Dir bin root:root 0755",
		"File bin/ops root:root 0755 19",
		"SymLink bin/orbital root:root -> ops",
		"Dir share root:root 0755",
		"Dir share/doc root:root 0750",
		"File share/doc/README root:root 0640 32768",
		"File share/empty root:root 0644 0",
		"Dir var root:root 0755",
		"Dir var/empty root:root 0700",
	}
	if got := listing(manifest); !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	opened := open(t, data)
	if !bytes.Equal(opened.Manifest().JSON(), manifest.JSON()) {
		t.Fatal("the manifest read is not the manifest written")
	}
	check(t, opened.CheckContents())
	// the readme is 32 KiB of one line
	if len(data) >= 4096 {
		t.Fatalf("the archive is %d bytes", len(data))
	}

	dest := filepath.Join(t.TempDir(), "out")
	check(t, opened.Extract(dest))
	at := func(path string) string { return filepath.Join(dest, path) }
	t.Cleanup(func() { _ = os.Chmod(at("var/empty"), 0o755) })
	if got := must[[]byte](t)(os.ReadFile(at("bin/ops"))); !bytes.Equal(got, ops) {
		t.Errorf("bin/ops holds %q", got)
	}
	if got := must[[]byte](t)(os.ReadFile(at("share/doc/README"))); !bytes.Equal(got, readme) {
		t.Error("share/doc/README is not what went in")
	}
	if got := must[[]byte](t)(os.ReadFile(at("share/empty"))); len(got) != 0 {
		t.Errorf("share/empty holds %q", got)
	}
	if got := must[string](t)(os.Readlink(at("bin/orbital"))); got != "ops" {
		t.Errorf("bin/orbital points to %q", got)
	}
	if !must[os.FileInfo](t)(os.Stat(at("var/empty"))).IsDir() {
		t.Error("var/empty is not a directory")
	}
	for path, mode := range map[string]os.FileMode{
		"bin/ops": 0o755, "share/doc": 0o750, "share/doc/README": 0o640, "var/empty": 0o700,
	} {
		if got := modeAt(t, at(path)); got != mode {
			t.Errorf("%s has the mode %04o, want %04o", path, got, mode)
		}
	}

	// the same directory gives the same archive
	if _, again := built(t, fromTree(t, root)); !bytes.Equal(again, data) {
		t.Error("building again gave another archive")
	}
}

func TestTheLevelChangesTheSizeAndNotWhatIsRead(t *testing.T) {
	// text that a compressor can do more with at a higher level
	var contents []byte
	for i := range 4000 {
		contents = fmt.Appendf(contents, "package %d depends on package %d\n", i*7919%1000, i*104729%997)
	}
	build := func(level int) []byte {
		builder := archive.NewBuilder(header(t)).Level(level)
		check(t, builder.FileBytes("share/list", "root", "root", 0o644, contents))
		_, data := built(t, builder)
		return data
	}
	fast, small := build(1), build(19)
	if len(small) >= len(fast) {
		t.Errorf("level 19 gave %d bytes and level 1 gave %d", len(small), len(fast))
	}
	for _, data := range [][]byte{fast, small, build(0), build(99)} {
		opened := open(t, data)
		var got bytes.Buffer
		file := opened.Manifest().Contents()[0].(*orbital.File)
		check(t, opened.ReadFile(file.Path, &got))
		if !bytes.Equal(got.Bytes(), contents) {
			t.Error("the contents read are not the contents written")
		}
	}
}

func TestAnArchiveIsWrittenUnderItsName(t *testing.T) {
	out := t.TempDir()
	manifest, path, err := fromTree(t, tree(t)).WriteInto(out)
	check(t, err)
	if got := filepath.Base(path); got != "formae@1.2.3_20261221T093000Z-darwin-arm64.opkg" {
		t.Errorf("the archive is called %s", got)
	}
	if got := archive.FileName(header(t)); got != filepath.Base(path) {
		t.Errorf("FileName gives %s", got)
	}
	if got := modeAt(t, path); got != 0o644 {
		t.Errorf("the archive has the mode %04o", got)
	}
	data := must[[]byte](t)(os.ReadFile(path))
	if !bytes.Equal(open(t, data).Manifest().JSON(), manifest.JSON()) {
		t.Error("the manifest read is not the manifest written")
	}
	// nothing is left beside it
	if listed := must[[]os.DirEntry](t)(os.ReadDir(out)); len(listed) != 1 {
		t.Errorf("%d files are in the directory", len(listed))
	}
}

func TestAPathIsAddedOnce(t *testing.T) {
	builder := archive.NewBuilder(header(t))
	check(t, builder.Dir("bin", "root", "root", 0o755))
	if !builder.Contains("bin") || builder.Contains("lib") {
		t.Error("Contains does not say what was added")
	}
	wantCode(t, builder.SymLink("bin", "root", "root", "sbin"), orbital.CodeInvalidManifest)
}

func TestWhatIsNotAFileADirectoryOrASymlinkIsRefused(t *testing.T) {
	root := tree(t)
	check(t, mkfifo(filepath.Join(root, "bin", "pipe")))
	wantCode(t, archive.NewBuilder(header(t)).AddTree(root, archive.DefaultOwners()), orbital.CodeInvalidSource)

	missing := filepath.Join(t.TempDir(), "nothing")
	wantCode(t, archive.NewBuilder(header(t)).AddTree(missing, archive.DefaultOwners()), orbital.CodeInvalidSource)
}

func TestATemplateIsAddedWithTheFileItIsMadeFrom(t *testing.T) {
	template := func(builder *archive.Builder, path orbital.TreePath, name string, source orbital.TreePath) error {
		return builder.Template(path, "root", "root", 0o640, name, source)
	}
	file := func(builder *archive.Builder, path orbital.TreePath) {
		t.Helper()
		check(t, builder.FileBytes(path, "root", "root", 0o640, []byte("port = <%= cfg.ops.port %>\n")))
	}

	// the file may be added after the template that names it
	builder := archive.NewBuilder(header(t))
	check(t, template(builder, "etc/ops.conf", "ops.conf", "share/ops.conf.otpl"))
	file(builder, "share/ops.conf.otpl")
	manifest, data := built(t, builder)
	want := []string{
		"Template etc/ops.conf root:root 0640 ops.conf <- share/ops.conf.otpl",
		"File share/ops.conf.otpl root:root 0640 27",
	}
	if got := listing(manifest); !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	opened := open(t, data)
	if !bytes.Equal(opened.Manifest().JSON(), manifest.JSON()) {
		t.Error("the manifest read is not the manifest written")
	}
	check(t, opened.CheckContents())
	// it has no contents to read
	wantCode(t, opened.ReadFile("etc/ops.conf", io.Discard), orbital.CodeNoSuchFile)

	// a name that is not one
	for _, name := range []string{"", "etc/ops.conf", "ops conf", strings.Repeat("a", 65)} {
		wantCode(t, template(archive.NewBuilder(header(t)), "etc/ops.conf", name, "share/ops.conf.otpl"), orbital.CodeInvalidAction)
	}
	// a path that something is at
	builder = archive.NewBuilder(header(t))
	file(builder, "etc/ops.conf")
	wantCode(t, template(builder, "etc/ops.conf", "ops.conf", "etc/ops.conf"), orbital.CodeInvalidManifest)
	// a source that is no file of the package, said before anything is written
	builder = archive.NewBuilder(header(t))
	check(t, template(builder, "etc/ops.conf", "ops.conf", "share/ops.conf.otpl"))
	var out bytes.Buffer
	_, err := builder.Write(&out)
	wantCode(t, err, orbital.CodeInvalidManifest)
	if out.Len() != 0 {
		t.Errorf("%d bytes were written", out.Len())
	}
	// two of one name
	builder = archive.NewBuilder(header(t))
	file(builder, "share/ops.conf.otpl")
	check(t, template(builder, "etc/a.conf", "ops.conf", "share/ops.conf.otpl"))
	check(t, template(builder, "etc/b.conf", "ops.conf", "share/ops.conf.otpl"))
	_, err = builder.Write(io.Discard)
	wantCode(t, err, orbital.CodeInvalidManifest)

	// a directory that has something where a template is written to
	builder = archive.NewBuilder(header(t))
	check(t, template(builder, "share/empty", "empty", "bin/ops"))
	wantCode(t, builder.AddTree(tree(t), archive.DefaultOwners()), orbital.CodeInvalidSource)
}

// project makes a directory to build from, with each of files in it, a
// template each.
func project(t testing.TB, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, file := range files {
		place := filepath.Join(root, filepath.FromSlash(file))
		check(t, os.MkdirAll(filepath.Dir(place), 0o755))
		check(t, os.WriteFile(place, []byte("port = <%= cfg.app.port %>\n"), 0o644))
	}
	return root
}

func declaredTemplate(path orbital.TreePath, name string, source orbital.TreePath) archive.Declared {
	return archive.Declared{Kind: archive.DeclaredTemplate, Path: path, Name: name, Source: source}
}

// payloadStart is where the payload starts in an archive: after the preamble
// and the manifest's frame, whose size the preamble states.
func payloadStart(data []byte) int {
	return 16 + int(binary.LittleEndian.Uint32(data[8:12]))
}

func TestATemplateIsInTheManifestAndNowhereElse(t *testing.T) {
	root := project(t, "share/app.conf.otpl")
	run := declaredTemplate("bin/run", "run", "share/app.conf.otpl")
	run.Owner, run.Group, run.Mode = "root", "wheel", mode(0o750)
	declared := spec(t, declaredTemplate("etc/app.conf", "app.conf", "share/app.conf.otpl"), run)
	defaults := archive.Defaults{Owner: "app", Group: "staff"}
	manifest, data := built(t, must[*archive.Builder](t)(archive.FromSpec(declared, root, defaults, false)))

	// what is left out is the build's owner and group, and 0644: and no
	// directory is made for what a template writes
	want := []string{
		"Template bin/run root:wheel 0750 run <- share/app.conf.otpl",
		"Template etc/app.conf app:staff 0644 app.conf <- share/app.conf.otpl",
		"Dir share app:staff 0755",
		"File share/app.conf.otpl app:staff 0644 27",
	}
	if got := listing(manifest); !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// the payload is the one file's, and nothing follows it
	found, _ := manifest.At("share/app.conf.otpl")
	file, isFile := found.(*orbital.File)
	if !isFile || file.Offset != 0 {
		t.Fatalf("the template's source is %+v", found)
	}
	if got := len(data) - payloadStart(data); got != int(file.Csize) {
		t.Errorf("the payload is %d bytes, and the one file takes %d", got, file.Csize)
	}

	opened := open(t, data)
	if !bytes.Equal(opened.Manifest().JSON(), manifest.JSON()) {
		t.Error("the manifest read is not the manifest written")
	}
	check(t, opened.CheckContents())
	dest := filepath.Join(t.TempDir(), "out")
	check(t, opened.Extract(dest))
	if found, err := os.Lstat(filepath.Join(dest, "share/app.conf.otpl")); err != nil || !found.Mode().IsRegular() {
		t.Errorf("the template's source was not extracted: %v", err)
	}
	// nothing is written for a template, nor a directory made for it
	for _, path := range []string{"etc", "bin"} {
		if _, err := os.Lstat(filepath.Join(dest, path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was made: %v", path, err)
		}
	}
}

func TestATemplateIsMadeFromAFileOfThePackage(t *testing.T) {
	written := func(root string, restrict bool, actions ...archive.Declared) error {
		builder, err := archive.FromSpec(spec(t, actions...), root, archive.DefaultOwners(), restrict)
		if err != nil {
			return err
		}
		_, err = builder.Write(io.Discard)
		return err
	}
	root := project(t, "share/app.conf.otpl")
	template := declaredTemplate("etc/app.conf", "app.conf", "share/app.conf.otpl")

	// found in the directory and not declared
	check(t, written(root, false, template))
	// and so not a file of a package of only what is declared
	wantCode(t, written(root, true, template), orbital.CodeInvalidManifest)
	// declared
	check(t, written(root, true, template, archive.Declared{Kind: archive.DeclaredFile, Path: "share/app.conf.otpl"}))

	// not there, a directory, and the path it is written to
	for _, source := range []orbital.TreePath{"share/missing.otpl", "share", "etc/app.conf"} {
		err := written(root, false, declaredTemplate("etc/app.conf", "app.conf", source))
		if !errors.Is(err, orbital.CodeInvalidManifest) {
			t.Errorf("%s: got %v, want an error with the code invalid-manifest", source, err)
		}
	}
}

func TestNothingIsWhereATemplateIsWrittenTo(t *testing.T) {
	template := declaredTemplate("etc/app.conf", "app.conf", "share/app.conf.otpl")
	// a file, and a directory
	for _, there := range []string{"etc/app.conf", "etc/app.conf/x"} {
		root := project(t, "share/app.conf.otpl", there)
		for _, restrict := range []bool{false, true} {
			_, err := archive.FromSpec(spec(t, template), root, archive.DefaultOwners(), restrict)
			if !errors.Is(err, orbital.CodeInvalidSource) {
				t.Errorf("%s: got %v, want an error with the code invalid-source", there, err)
			}
		}
	}
	// the directory it is in may be there
	root := project(t, "share/app.conf.otpl", "etc/other.conf")
	must[*archive.Builder](t)(archive.FromSpec(spec(t, template), root, archive.DefaultOwners(), false))
}

func TestATemplateKeepsTheRulesOfAManifest(t *testing.T) {
	for what, actions := range map[string][]archive.Declared{
		"two of one name": {
			declaredTemplate("etc/a.conf", "app.conf", "share/a.otpl"),
			declaredTemplate("etc/b.conf", "app.conf", "share/b.otpl"),
		},
		"two written to one path": {
			declaredTemplate("etc/app.conf", "a", "share/a.otpl"),
			declaredTemplate("etc/app.conf", "b", "share/b.otpl"),
		},
		"written to the path of a directory": {
			declaredTemplate("etc", "a", "share/a.otpl"),
			{Kind: archive.DeclaredDir, Path: "etc"},
		},
		"something inside what is written": {
			declaredTemplate("etc", "a", "share/a.otpl"),
			{Kind: archive.DeclaredDir, Path: "etc/conf.d"},
		},
		"made from another template": {
			declaredTemplate("etc/a.conf", "a", "etc/b.conf"),
			declaredTemplate("etc/b.conf", "b", "share/b.otpl"),
		},
	} {
		root := project(t, "share/a.otpl", "share/b.otpl")
		builder, err := archive.FromSpec(spec(t, actions...), root, archive.DefaultOwners(), false)
		if err == nil {
			_, err = builder.Write(io.Discard)
		}
		if !errors.Is(err, orbital.CodeInvalidManifest) {
			t.Errorf("%s: got %v, want an error with the code invalid-manifest", what, err)
		}
	}
}

func spec(t testing.TB, actions ...archive.Declared) archive.Spec {
	return archive.Spec{Header: header(t), Actions: actions}
}

func mode(bits orbital.Mode) *orbital.Mode { return &bits }

func TestWhatIsDeclaredOverridesWhatIsFound(t *testing.T) {
	root := tree(t)
	declared := spec(t,
		// a file: its owner, and a mode with a bit a directory does not give
		archive.Declared{Kind: archive.DeclaredFile, Path: "bin/ops", Owner: "ops", Mode: mode(0o4755)},
		// a directory that is there: its group, and the mode it has
		archive.Declared{Kind: archive.DeclaredDir, Path: "share/doc", Group: "docs"},
		// a directory and a symlink that are not there
		archive.Declared{Kind: archive.DeclaredDir, Path: "var/log", Mode: mode(0o1777)},
		archive.Declared{Kind: archive.DeclaredDir, Path: "var/run"},
		archive.Declared{Kind: archive.DeclaredSymLink, Path: "bin/o", Owner: "ops", Target: "ops"},
	)
	defaults := archive.Defaults{Owner: "root", Group: "admin"}
	builder := must[*archive.Builder](t)(archive.FromSpec(declared, root, defaults, false))
	manifest, _ := built(t, builder)
	want := []string{
		"Dir bin root:admin 0755",
		"SymLink bin/o ops:admin -> ops",
		"File bin/ops ops:admin 4755 19",
		"SymLink bin/orbital root:admin -> ops",
		"Dir share root:admin 0755",
		"Dir share/doc root:docs 0750",
		"File share/doc/README root:admin 0640 32768",
		"File share/empty root:admin 0644 0",
		"Dir var root:admin 0755",
		"Dir var/empty root:admin 0700",
		"Dir var/log root:admin 1777",
		"Dir var/run root:admin 0755",
	}
	if got := listing(manifest); !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// restricted: only what is declared
	builder = must[*archive.Builder](t)(archive.FromSpec(declared, root, defaults, true))
	manifest, data := built(t, builder)
	want = []string{
		"SymLink bin/o ops:admin -> ops",
		"File bin/ops ops:admin 4755 19",
		"Dir share/doc root:docs 0750",
		"Dir var/log root:admin 1777",
		"Dir var/run root:admin 0755",
	}
	if got := listing(manifest); !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	check(t, open(t, data).CheckContents())
}

func TestADeclaredFileHasToBeThere(t *testing.T) {
	root := tree(t)
	// not there, a directory, and a symlink
	for _, path := range []orbital.TreePath{"bin/missing", "share/doc", "bin/orbital"} {
		declared := spec(t, archive.Declared{Kind: archive.DeclaredFile, Path: path})
		_, err := archive.FromSpec(declared, root, archive.DefaultOwners(), false)
		wantCode(t, err, orbital.CodeInvalidSource)
	}
	// declared twice
	twice := spec(t,
		archive.Declared{Kind: archive.DeclaredFile, Path: "bin/ops"},
		archive.Declared{Kind: archive.DeclaredDir, Path: "bin/ops"},
	)
	_, err := archive.FromSpec(twice, root, archive.DefaultOwners(), false)
	wantCode(t, err, orbital.CodeInvalidManifest)
}

func TestASignedArchiveVerifiesAndKeepsItsPayload(t *testing.T) {
	issued := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	signedAt := issued.Add(24 * time.Hour)
	now := issued.Add(48 * time.Hour)
	domain := opki.MustParseDomain("platform.engineering")
	key := func() *opki.PrivateKey { return must[*opki.PrivateKey](t)(opki.GenerateKey(opki.Ed25519)) }
	rootKey, issuerKey, signerKey := key(), key(), key()
	at := func(name string) ca.Params { return ca.Params{Name: name, NotBefore: issued} }
	root := must[*opki.Certificate](t)(ca.Root(domain, rootKey, at("root")))
	issuer := must[*opki.Certificate](t)(ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer")))
	signer := must[*opki.Certificate](t)(ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release")))
	trust := &opki.DomainTrust{
		Domain:    domain,
		Authority: domain,
		Roots:     []opki.KeyID{root.KeyID()},
		Certs:     []*opki.Certificate{root, issuer, signer},
		FetchedAt: now.Add(-time.Hour),
		ExpiresAt: now.Add(time.Hour),
	}
	policy := opki.PolicyAt(now)

	unsigned, data := built(t, fromTree(t, tree(t)))
	opened := open(t, data)
	_, err := opened.Manifest().Verify(trust, policy)
	wantCode(t, err, orbital.CodeNoSignature)

	var signed bytes.Buffer
	manifest := must[*orbital.Manifest](t)(opened.Sign(signerKey, signedAt, &signed))
	if len(opened.Manifest().Signatures()) != 0 {
		t.Error("signing changed the manifest of the archive it read")
	}
	opened = open(t, signed.Bytes())
	if !bytes.Equal(opened.Manifest().JSON(), manifest.JSON()) {
		t.Error("the manifest read is not the manifest signed")
	}
	if !bytes.Equal(manifest.SigningJSON(), unsigned.JSON()) {
		t.Error("signing changed more than the signatures")
	}
	must[*opki.Verified](t)(opened.Manifest().Verify(trust, policy))
	check(t, opened.CheckContents())
	// a file is found among the contents, which the signature comes after
	var read bytes.Buffer
	check(t, opened.ReadFile("bin/ops", &read))
	if !bytes.Equal(read.Bytes(), ops) {
		t.Errorf("bin/ops holds %q", read.Bytes())
	}

	// signing again with the same key replaces the signature
	var again bytes.Buffer
	resigned := must[*orbital.Manifest](t)(opened.Sign(signerKey, signedAt.Add(time.Hour), &again))
	if count := len(resigned.Signatures()); count != 1 {
		t.Errorf("the package has %d signatures", count)
	}
	check(t, open(t, again.Bytes()).CheckContents())

	// a manifest that differs in more than signatures is not written
	other := must[*orbital.Manifest](t)(orbital.NewManifest(header(t), []orbital.Action{
		&orbital.Dir{Path: "bin", Owner: "root", Group: "admin", Mode: 0o755},
	}))
	var out bytes.Buffer
	wantCode(t, opened.WriteWith(other, &out), orbital.CodeInvalidManifest)
	if out.Len() != 0 {
		t.Error("something was written")
	}
}

func TestExtractingNeedsAnEmptyPlace(t *testing.T) {
	_, data := built(t, fromTree(t, tree(t)))
	opened := open(t, data)

	// an empty directory will do
	empty := t.TempDir()
	check(t, opened.Extract(empty))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(empty, "var/empty"), 0o755) })
	if got := must[[]byte](t)(os.ReadFile(filepath.Join(empty, "bin/ops"))); !bytes.Equal(got, ops) {
		t.Errorf("bin/ops holds %q", got)
	}
	// one with something in it will not, and nor will a file
	wantCode(t, opened.Extract(empty), orbital.CodeInvalidSource)
	wantCode(t, opened.Extract(filepath.Join(empty, "bin/ops")), orbital.CodeInvalidSource)
}

func TestExtractingChecksEveryFile(t *testing.T) {
	_, data := built(t, fromTree(t, tree(t)))
	// the last byte of the payload is in the last file's contents
	data[len(data)-1] ^= 0xff
	opened := open(t, data)
	dest := filepath.Join(t.TempDir(), "out")
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dest, "var/empty"), 0o755) })
	wantCode(t, opened.Extract(dest), orbital.CodeContentsMismatch)
}

func TestADirectoryThatCannotBeWrittenToStillGetsItsContents(t *testing.T) {
	builder := archive.NewBuilder(header(t))
	check(t, builder.Dir("bin", "root", "root", 0o555))
	check(t, builder.FileBytes("bin/ops", "root", "root", 0o755, ops))
	_, data := built(t, builder)
	dest := filepath.Join(t.TempDir(), "out")
	bin := filepath.Join(dest, "bin")
	t.Cleanup(func() { _ = os.Chmod(bin, 0o755) })
	check(t, open(t, data).Extract(dest))
	if got := must[[]byte](t)(os.ReadFile(filepath.Join(bin, "ops"))); !bytes.Equal(got, ops) {
		t.Errorf("bin/ops holds %q", got)
	}
	if got := modeAt(t, bin); got != 0o555 {
		t.Errorf("bin has the mode %04o", got)
	}
}

func TestExtractingLeavesOutTheBitsThatChangeWhoAFileRunsAs(t *testing.T) {
	builder := archive.NewBuilder(header(t))
	check(t, builder.FileBytes("bin/ops", "root", "root", 0o6755, ops))
	check(t, builder.Dir("tmp", "root", "root", 0o1777))
	_, data := built(t, builder)
	dest := filepath.Join(t.TempDir(), "out")
	check(t, open(t, data).Extract(dest))
	if got := modeAt(t, filepath.Join(dest, "bin/ops")); got != 0o755 {
		t.Errorf("bin/ops has the mode %v", got)
	}
	if got := modeAt(t, filepath.Join(dest, "tmp")); got != 0o777 {
		t.Errorf("tmp has the mode %v", got)
	}
}

// FuzzOpen opens whatever it is given and reads every file of what opens.
// Whatever an archive holds, it is read or it is refused for what is wrong
// with it: it never panics, and never fails as a read of the file itself
// would, which would mean a length in it was followed past the end.
//
// A plain go test runs it over the shared format cases.
func FuzzOpen(f *testing.F) {
	for _, c := range vectortest.Load[formatCase](f, "../testdata/vectors/archives.json", 55) {
		data, err := hex.DecodeString(c.Archive)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, err := read(data); errors.Is(err, orbital.CodeIO) {
			t.Fatalf("a read failed: %v", err)
		}
	})
}

// many returns a builder of count files of many sizes, some of them empty,
// half held in memory and half on disk under root, and what each holds.
func many(t testing.TB, count int, root string) (*archive.Builder, map[string][]byte) {
	t.Helper()
	builder := archive.NewBuilder(header(t))
	holds := map[string][]byte{}
	for index := range count {
		size := index * 97 % 5000
		switch index % 7 {
		case 0:
			size = 0
		case 1:
			size = 1
		case 2:
			size = 70_000
		}
		contents := make([]byte, size)
		for at := range contents {
			contents[at] = byte(at * (index + 3) % 251)
		}
		path := orbital.TreePath(fmt.Sprintf("files/%03d/%d", index%10, index))
		holds[path.String()] = contents
		if index%2 == 0 {
			check(t, builder.FileBytes(path, "root", "root", 0o644, contents))
		} else {
			place := filepath.Join(root, fmt.Sprint(index))
			check(t, os.WriteFile(place, contents, 0o600))
			check(t, builder.File(path, "root", "root", 0o644, place))
		}
	}
	return builder, holds
}

func TestHowManyFilesAreCompressedAtOnceDoesNotChangeTheArchive(t *testing.T) {
	builder, holds := many(t, 240, t.TempDir())
	manifest, data := built(t, builder.Jobs(1))
	for _, jobs := range []int{2, 3, 8, 64, 1000} {
		again, same := built(t, builder.Jobs(jobs))
		if !bytes.Equal(again.JSON(), manifest.JSON()) || !bytes.Equal(same, data) {
			t.Fatalf("%d at once gave another archive", jobs)
		}
	}

	// what was written is what went in
	opened := open(t, data)
	check(t, opened.CheckContents())
	read := 0
	for _, action := range opened.Manifest().Contents() {
		file, ok := action.(*orbital.File)
		if !ok {
			continue
		}
		var contents bytes.Buffer
		check(t, opened.ReadFile(file.Path, &contents))
		if !bytes.Equal(contents.Bytes(), holds[file.Path.String()]) {
			t.Errorf("%s does not hold what went in", file.Path)
		}
		read++
	}
	if read != 240 {
		t.Errorf("%d files were read", read)
	}
}

func TestTheFirstFileThatFailsIsTheOneReported(t *testing.T) {
	root := t.TempDir()
	builder, _ := many(t, 240, root)
	// all three are in files/001, where 141 comes first: paths are in the
	// order of their text
	for _, gone := range []string{"211", "141", "41"} {
		check(t, os.Remove(filepath.Join(root, gone)))
	}
	for _, jobs := range []int{1, 2, 8, 64} {
		_, err := builder.Jobs(jobs).Write(&bytes.Buffer{})
		wantCode(t, err, orbital.CodeIO)
		if named := filepath.Join(root, "141"); !strings.Contains(err.Error(), named) {
			t.Errorf("%d at once: %v", jobs, err)
		}
	}

}

// Building and reading leave nothing running and nothing behind: every
// compressor and decompressor that was started is closed, and every scratch
// file removed.
func TestBuildingAndReadingLeaveNothingBehind(t *testing.T) {
	scratch := t.TempDir()
	builder, _ := many(t, 120, t.TempDir())
	builder.Scratch(scratch)
	before := runtime.NumGoroutine()
	for range 5 {
		_, data := built(t, builder.Jobs(8))
		opened := open(t, data)
		check(t, opened.CheckContents())
		dest := filepath.Join(t.TempDir(), "out")
		check(t, opened.Extract(dest))
		for _, action := range opened.Manifest().Contents() {
			if file, ok := action.(*orbital.File); ok {
				check(t, opened.ReadFile(file.Path, io.Discard))
			}
		}
		// a build that fails cleans up as well
		missing := archive.NewBuilder(header(t)).Scratch(scratch)
		check(t, missing.File("a", "root", "root", 0o644, filepath.Join(scratch, "not-there")))
		_, err := missing.Write(io.Discard)
		wantCode(t, err, orbital.CodeIO)
	}
	// goroutines that are on their way out are given a moment to go
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Errorf("%d goroutines were running before and %d after", before, after)
	}
	if listed := must[[]os.DirEntry](t)(os.ReadDir(scratch)); len(listed) != 0 {
		t.Errorf("%d scratch files are left", len(listed))
	}
}

func TestAFileIsReadByItsPath(t *testing.T) {
	manifest, data := built(t, fromTree(t, tree(t)))
	opened := open(t, data)

	var contents bytes.Buffer
	check(t, opened.ReadFile("bin/ops", &contents))
	if !bytes.Equal(contents.Bytes(), ops) {
		t.Errorf("bin/ops holds %q", contents.Bytes())
	}
	var empty bytes.Buffer
	check(t, opened.ReadFile("share/empty", &empty))
	if empty.Len() != 0 {
		t.Errorf("share/empty holds %q", empty.Bytes())
	}

	// nothing there, a directory, a symlink, and what is beneath a file
	for _, missing := range []orbital.TreePath{"bin/opsx", "bi", "share/doc", "bin/orbital", "bin/ops/x", "zz"} {
		var out bytes.Buffer
		wantCode(t, opened.ReadFile(missing, &out), orbital.CodeNoSuchFile)
		if out.Len() != 0 {
			t.Errorf("%s: something was written", missing)
		}
	}

	// the manifest finds each thing it holds, and nothing else
	for _, action := range manifest.Contents() {
		path, _ := orbital.PathOf(action)
		found, ok := manifest.At(path)
		if !ok || !reflect.DeepEqual(found, action) {
			t.Errorf("%s is not found", path)
		}
	}
	for _, missing := range []orbital.TreePath{"bin/opsx", "a", "zz"} {
		if _, ok := manifest.At(missing); ok {
			t.Errorf("%s is found", missing)
		}
	}
}

func TestEveryLevelWritesWhatAReaderAllows(t *testing.T) {
	contents := make([]byte, 300_000)
	for at := range contents {
		contents[at] = byte(at * at % 251)
	}
	for level := 1; level <= 22; level++ {
		builder := archive.NewBuilder(header(t)).Level(level).Jobs(1)
		check(t, builder.FileBytes("share/data", "root", "root", 0o644, contents))
		_, data := built(t, builder)
		var read bytes.Buffer
		check(t, open(t, data).ReadFile("share/data", &read))
		if !bytes.Equal(read.Bytes(), contents) {
			t.Errorf("level %d: the contents read are not the contents written", level)
		}
	}

	// a level above the highest is taken for the highest, and one below the
	// lowest for the lowest
	at := func(level int) []byte {
		builder := archive.NewBuilder(header(t)).Level(level).Jobs(1)
		check(t, builder.FileBytes("share/data", "root", "root", 0o644, contents))
		_, data := built(t, builder)
		return data
	}
	if !bytes.Equal(at(22), at(archive.MaxLevel)) || !bytes.Equal(at(99), at(archive.MaxLevel)) {
		t.Error("a level above the highest is not taken for the highest")
	}
	if !bytes.Equal(at(0), at(1)) || !bytes.Equal(at(-5), at(1)) {
		t.Error("a level below the lowest is not taken for the lowest")
	}
}
