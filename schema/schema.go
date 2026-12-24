// Package schema is where this module uses Pkl: the modules that an Opkgfile,
// a tree's tree.pkl and a Treefile amend, and the evaluation of a file against them.
// Nothing else in the module imports pkl-go, and two packages import this
// one: opkgfile, which reads an Opkgfile, and treefile, which reads a
// Treefile and a tree's tree.pkl. The packages a program embeds, tree and
// engine, import neither, and are built with no Pkl.
//
// The modules are the Rust repository's: the two hold the same files.
//
// # How Pkl is evaluated
//
// Pkl is evaluated in the program itself, by Pkl's C library, libpkl, through
// pkl-go: no pkl has to be installed where the program runs. So this package,
// and whatever imports it, is built with the tags libpkl and libpkl_static,
// which need cgo and libpkl where pkg-config finds it:
//
//	PKG_CONFIG_PATH=/path/to/libpkl/lib/pkgconfig go build -tags libpkl,libpkl_static ./...
//
// Without the tags it does not build, and says so. There is no other way: a
// program does not run a pkl command.
//
// Pkl publishes no libpkl. It is built from Pkl's source, at the version that
// the pkl-go in go.mod is tested against.
package schema

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/apple/pkl-go/pkl"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Files is the modules, each by its name: opkg.pkl, tree.pkl and what they
// import.
//
//go:embed *.pkl
var Files embed.FS

// scheme is what the modules are served under: a file starts with
// amends "orbital:/opkg.pkl".
const scheme = "orbital"

// Options is what a file is evaluated with. The zero value lets a file read
// nothing.
type Options struct {
	// What is the file, for what is said when it cannot be evaluated: "the
	// Opkgfile".
	What string
	// Resources is what read may name, by scheme: "env:", "prop:", "file:".
	// With none, a file reads nothing.
	Resources []string
	// Environment is what read("env:NAME") gives: exactly this, whatever the
	// process's own is.
	Environment map[string]string
	// Properties is what read("prop:name") gives.
	Properties map[string]string
}

// reader serves the modules to Pkl.
type reader struct{}

func (reader) Scheme() string                                  { return scheme }
func (reader) IsGlobbable() bool                               { return false }
func (reader) HasHierarchicalUris() bool                       { return true }
func (reader) IsLocal() bool                                   { return true }
func (reader) ListElements(url.URL) ([]pkl.PathElement, error) { return nil, nil }

func (reader) Read(module url.URL) (string, error) {
	text, err := Files.ReadFile(strings.TrimPrefix(module.Path, "/"))
	if err != nil {
		return "", fmt.Errorf("module %s not found in the schema", module.String())
	}
	return string(text), nil
}

// Evaluate evaluates the Pkl file at path and returns what it gives, as JSON
// is decoded: objects as map[string]any, lists as []any, and a number as a
// json.Number, so that it stays as it is written.
//
// A file may import the modules here, Pkl's own and files: nothing is
// fetched. It reads what the options allow and nothing else.
//
// It fails with [orbital.CodePkl] when the file cannot be evaluated.
func Evaluate(ctx context.Context, path string, options Options) (any, error) {
	what := options.What
	if what == "" {
		what = "the file"
	}
	cannot := func(err error) (any, error) {
		return nil, &orbital.Error{Code: orbital.CodePkl, Message: fmt.Sprintf("%s cannot be evaluated: %v", what, err)}
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return cannot(err)
	}
	evaluator, err := pkl.NewEvaluator(ctx, func(o *pkl.EvaluatorOptions) {
		o.ModuleReaders = []pkl.ModuleReader{reader{}}
		o.AllowedModules = []string{"orbital:", "pkl:", "file:"}
		// What read may name is stated here, and not left to what Pkl allows
		// by default. Beside it is the one thing Pkl itself reads, to know
		// how to write its answer.
		o.AllowedResources = append([]string{`prop:pkl\.outputFormat$`}, options.Resources...)
		o.Env = options.Environment
		if o.Env == nil {
			o.Env = map[string]string{}
		}
		o.Properties = options.Properties
		if o.Properties == nil {
			o.Properties = map[string]string{}
		}
		o.OutputFormat = "json"
	})
	if err != nil {
		return cannot(err)
	}
	defer evaluator.Close()
	text, err := evaluator.EvaluateOutputText(ctx, pkl.FileSource(absolute))
	if err != nil {
		return cannot(err)
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.UseNumber()
	var evaluated any
	if err := decoder.Decode(&evaluated); err != nil {
		return cannot(fmt.Errorf("the output is not valid JSON: %w", err))
	}
	return evaluated, nil
}
