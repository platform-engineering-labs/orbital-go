// Package schema is where this module uses Pkl: the modules that an Opkgfile
// and a Treefile amend, and the evaluation of a file against them. Nothing
// else in the module imports pkl-go, and three packages import this one:
// opkgfile, which reads an Opkgfile, treefile, which reads a Treefile, and
// template, which evaluates a template.
// The packages a program embeds, tree and engine, import neither, and are
// built with no Pkl.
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
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/apple/pkl-go/pkl"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/internal/pklsaid"
)

// Files is the modules, each by its name: opkg.pkl, treefile.pkl and what
// they import.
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
	// Lines is for a file that was written here from another, a template
	// say: for each of its lines, the line of what it was written from, or
	// 0. An error in it is then said with that line, "message (line 12)",
	// and with no place in the file itself, which is no file of anyone's.
	Lines []int
	// Alone is whether the file may import no file but itself: Pkl's own
	// modules, and nothing of the machine's. Otherwise it may import files,
	// and the modules here.
	Alone bool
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

// overNetwork is the schemes Pkl reads over the network by: a module at a
// URL, and a package, which is fetched from one.
var overNetwork = []string{"http", "https", "package", "projectpackage"}

// unreachable is a proxy that nothing reaches: on this machine, at a port
// that nothing can listen on.
const unreachable = "http://127.0.0.1:0"

// refused stands where Pkl's own reader of a scheme would be, and reads
// nothing: see [offline].
type refused struct{ scheme string }

func (r refused) Scheme() string          { return r.scheme }
func (refused) IsGlobbable() bool         { return false }
func (refused) HasHierarchicalUris() bool { return true }
func (refused) IsLocal() bool             { return false }
func (r refused) refuse(what url.URL) error {
	return fmt.Errorf("nothing is read over the network: %s", what.String())
}

func (r refused) ListElements(what url.URL) ([]pkl.PathElement, error) { return nil, r.refuse(what) }

// refusedModule is [refused] for a module, and refusedResource for what
// read names.
type (
	refusedModule   struct{ refused }
	refusedResource struct{ refused }
)

func (r refusedModule) Read(what url.URL) (string, error)   { return "", r.refuse(what) }
func (r refusedResource) Read(what url.URL) ([]byte, error) { return nil, r.refuse(what) }

// offline makes an evaluation one that sends nothing over the network,
// whatever the file it evaluates says.
//
// Pkl holds a module to what is allowed only after it has asked for it: an
// import of a module at a URL that is not allowed is refused, and the
// request for it was sent by then. So what is allowed does not keep an
// evaluation off the network, and two things here do.
//
//   - The schemes that are read over the network are given readers of this
//     program's, which Pkl asks in the place of its own, and which read
//     nothing. So nothing of Pkl's that sends a request is reached.
//   - Whatever Pkl sends even so is sent to a proxy, with no host that is
//     reached without it, and the proxy is one that nothing reaches. Port 0
//     is no port a program listens on, so a connection to it is refused at
//     once, and the address is this machine's own, so nothing leaves it to
//     find that out.
func offline(o *pkl.EvaluatorOptions) {
	for _, scheme := range overNetwork {
		o.ModuleReaders = append(o.ModuleReaders, refusedModule{refused{scheme}})
		o.ResourceReaders = append(o.ResourceReaders, refusedResource{refused{scheme}})
	}
	o.Http = &pkl.Http{Proxy: &pkl.Proxy{Address: unreachable}}
}

// Evaluate evaluates the Pkl file at path and returns what it gives, as JSON
// is decoded: objects as map[string]any, lists as []any, and a number as a
// json.Number, so that it stays as it is written.
//
// A file may import the modules here, Pkl's own and files. It reads what the
// options allow and nothing else, and nothing is fetched: no evaluation
// sends anything over the network, whatever the file says.
//
// It fails with [orbital.CodePkl] when the file cannot be evaluated.
func Evaluate(ctx context.Context, path string, options Options) (any, error) {
	what := options.What
	if what == "" {
		what = "the file"
	}
	absolute, err := filepath.Abs(path)
	cannot := func(err error) (any, error) {
		why := err.Error()
		var failed *pkl.EvalError
		if options.Lines != nil && errors.As(err, &failed) {
			why = pklsaid.Said(failed.ErrorOutput, absolute, options.Lines)
		}
		return nil, &orbital.Error{Code: orbital.CodePkl, Message: fmt.Sprintf("%s cannot be evaluated: %s", what, why)}
	}
	if err != nil {
		return cannot(err)
	}
	evaluator, err := pkl.NewEvaluator(ctx, func(o *pkl.EvaluatorOptions) {
		offline(o)
		if options.Alone {
			o.AllowedModules = pklsaid.Beside(absolute)
		} else {
			o.ModuleReaders = append(o.ModuleReaders, reader{})
			o.AllowedModules = []string{"orbital:", "pkl:", "file:"}
		}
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
