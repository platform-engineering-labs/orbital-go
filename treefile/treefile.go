// Package treefile reads with Pkl what a tree is and is to be: a Treefile,
// and a tree's own tree.pkl.
//
// The packages tree and engine evaluate no Pkl, and a program that uses them
// is built with nothing of Pkl in it. This package is where the two files
// are evaluated, for a program that wants them read:
//
//   - [Load] evaluates a Treefile, which engine.Open.WithTreefile and
//     engine.Orbital.ApplyTreefile make a tree be.
//   - [Loader] evaluates a Treefile that takes properties, with the values
//     it is given and those a tree kept: it is what
//     engine.Open.WithTreefileAt is given. [Properties] says what they are.
//   - [Config] is the loader that tree.Open and engine.Open.LoadConfig read
//     a tree's configuration with, and [LoadConfig] is what it does.
//
// So a tree is opened with its file read:
//
//	opened, err := engine.Open{Which: engine.At(root), LoadConfig: treefile.Config(ctx)}.Open(ctx)
//
// A program that gives its tree's configuration as a value, with
// engine.Open.Config or tree.OpenGiven, does not need this package, and
// then needs neither Pkl nor cgo.
//
// Pkl is evaluated by the package schema, which says how a program is built
// to evaluate it in itself: this package, and whatever imports it, is built
// with the tags libpkl and libpkl_static, which need cgo and Pkl's C
// library, libpkl.
package treefile

import (
	"context"
	"os"
	"path/filepath"

	orbital "github.com/platform-engineering-labs/orbital-go"

	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/schema"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Load evaluates the Treefile at path.
//
// It may import the schema, Pkl's own modules and files. It reads nothing:
// not the environment, not a property and not a file.
//
// It fails with [orbital.CodePkl] when it cannot be evaluated, with
// [orbital.CodeInvalidTreefile] when what it evaluates to is not the shape
// of one, and with the error of whichever rule a value breaks.
func Load(ctx context.Context, path string) (*engine.Treefile, error) {
	evaluated, err := schema.Evaluate(ctx, path, schema.Options{What: "the Treefile"})
	if err != nil {
		return nil, err
	}
	return engine.TreefileOf(evaluated)
}

// evaluateBeside evaluates a module that is written here, and reads the
// Treefile.
func evaluateBeside(ctx context.Context, source string) (any, error) {
	dir, err := os.MkdirTemp("", "orbital-treefile-*")
	if err != nil {
		return nil, &orbital.Error{Code: orbital.CodeIO, Message: err.Error(), Err: err}
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "treefile.pkl")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		return nil, &orbital.Error{Code: orbital.CodeIO, Message: path + ": " + err.Error(), Err: err}
	}
	return schema.Evaluate(ctx, path, schema.Options{What: "the Treefile"})
}

// uriOf returns the URI of the file at path, as Pkl names a module.
func uriOf(path string) (string, error) {
	whole, err := filepath.Abs(path)
	if err == nil {
		whole, err = filepath.EvalSymlinks(whole)
	}
	if err != nil {
		return "", &orbital.Error{Code: orbital.CodeIO, Message: path + ": " + err.Error(), Err: err}
	}
	return engine.ModuleURI(whole), nil
}

// Properties returns the properties the Treefile at path takes, in the order
// of their names: none, for one that declares none.
//
// It fails with [orbital.CodePkl] when the Treefile cannot be evaluated.
func Properties(ctx context.Context, path string) ([]engine.Property, error) {
	uri, err := uriOf(path)
	if err != nil {
		return nil, err
	}
	evaluated, err := evaluateBeside(ctx, engine.AskingModule(uri))
	if err != nil {
		return nil, err
	}
	return engine.PropertiesOf(evaluated), nil
}

// LoadWith evaluates the Treefile at path with values for its properties,
// each by the name it is given by. A property that has none is its default.
//
// The values are written into a module that amends the Treefile, each as its
// type is written, so the Treefile's own types say whether a value will do.
// Nothing is read, and nothing that was given is evaluated.
//
// It fails as [Load] does, and with [orbital.CodeInvalidTreefile] for a name
// that is no property of the Treefile and for a value that is not what its
// property is.
func LoadWith(ctx context.Context, path string, values map[string]string) (*engine.Treefile, error) {
	if len(values) == 0 {
		return Load(ctx, path)
	}
	properties, err := Properties(ctx, path)
	if err != nil {
		return nil, err
	}
	uri, err := uriOf(path)
	if err != nil {
		return nil, err
	}
	amending, err := engine.AmendingModule(uri, properties, values)
	if err != nil {
		return nil, err
	}
	evaluated, err := evaluateBeside(ctx, amending)
	if err != nil {
		return nil, err
	}
	return engine.TreefileOf(evaluated)
}

type loader struct{ ctx context.Context }

func (l loader) Properties(path string) ([]engine.Property, error) {
	return Properties(l.ctx, path)
}

func (l loader) LoadWith(path string, values map[string]string) (*engine.Treefile, error) {
	return LoadWith(l.ctx, path, values)
}

// Loader returns what evaluates a Treefile that may take properties, with
// ctx: it is what engine.Open.WithTreefileAt and engine.Orbital.TreefileAt
// are given.
func Loader(ctx context.Context) engine.TreefileLoader { return loader{ctx} }

// LoadConfig evaluates the tree.pkl at path.
//
// It may import the schema, Pkl's own modules and files. It reads nothing:
// not the environment, not a property and not a file.
//
// It fails with [orbital.CodePkl] when it cannot be evaluated, with
// [orbital.CodeInvalidTree] when what it evaluates to is not a tree's
// configuration, and with [orbital.CodeInvalidPlatform] for a platform that
// is not a machine's.
func LoadConfig(ctx context.Context, path string) (tree.Config, error) {
	evaluated, err := schema.Evaluate(ctx, path, schema.Options{What: "tree.pkl"})
	if err != nil {
		return tree.Config{}, err
	}
	return tree.ConfigOf(evaluated)
}

// Config returns the loader that reads a tree's configuration by evaluating
// its tree.pkl with Pkl, as [LoadConfig] does and with ctx: it is what
// tree.Open is given, and engine.Open.LoadConfig.
func Config(ctx context.Context) tree.ConfigLoader {
	return func(path string) (tree.Config, error) { return LoadConfig(ctx, path) }
}
