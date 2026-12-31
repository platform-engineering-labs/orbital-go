// Package treefile reads with Pkl what a tree is to be: a Treefile.
//
// The packages tree and engine evaluate no Pkl, and a program that uses them
// is built with nothing of Pkl in it. This package is where a Treefile is
// evaluated, for a program that wants one read:
//
//   - [Load] evaluates a Treefile, which engine.Open.WithTreefile and
//     engine.Orbital.ApplyTreefile make a tree be.
//   - [Loader] evaluates a Treefile that takes properties, with the values
//     it is given and those a tree kept: it is what engine.Open.WithIntent
//     is given, which applies Treefiles to a tree and records its intent.
//     [Properties] says what they are.
//
// A tree itself is opened with no Pkl: what it is is in its database, and so
// is its intent.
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
	file, _, _, err := engine.TreefileBeside(evaluated, filepath.Dir(path))
	return file, err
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
	return engine.PropertiesOf(evaluated)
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
	file, _, _, err := EvaluateWith(ctx, path, values)
	return file, err
}

// EvaluateWith is [LoadWith], and returns too what the properties of the
// Treefile came to, each by the name of its member: its default, for one
// that was given nothing. And the files the Treefile named and did not
// import, each where it was beside it and its text: the templates it gives
// by where their files are, which are read from beside it and not by Pkl.
func EvaluateWith(ctx context.Context, path string, values map[string]string) (*engine.Treefile, map[string]any, []tree.IntentFile, error) {
	if len(values) == 0 {
		evaluated, err := schema.Evaluate(ctx, path, schema.Options{What: "the Treefile"})
		if err != nil {
			return nil, nil, nil, err
		}
		return engine.TreefileBeside(evaluated, filepath.Dir(path))
	}
	properties, err := Properties(ctx, path)
	if err != nil {
		return nil, nil, nil, err
	}
	uri, err := uriOf(path)
	if err != nil {
		return nil, nil, nil, err
	}
	amending, err := engine.AmendingModule(uri, properties, values)
	if err != nil {
		return nil, nil, nil, err
	}
	evaluated, err := evaluateBeside(ctx, amending)
	if err != nil {
		return nil, nil, nil, err
	}
	return engine.TreefileBeside(evaluated, filepath.Dir(path))
}

type loader struct{ ctx context.Context }

func (l loader) Properties(path string) ([]engine.Property, error) {
	return Properties(l.ctx, path)
}

func (l loader) LoadWith(path string, values map[string]string) (*engine.Treefile, error) {
	return LoadWith(l.ctx, path, values)
}

func (l loader) EvaluateWith(path string, values map[string]string) (*engine.Treefile, map[string]any, []tree.IntentFile, error) {
	return EvaluateWith(l.ctx, path, values)
}

// Loader returns what evaluates a Treefile that may take properties, with
// ctx: it is what engine.Open.WithIntent, engine.Orbital.PlanIntent and
// engine.WorkOut are given.
func Loader(ctx context.Context) engine.TreefileLoader { return loader{ctx} }
