// Package treefile reads with Pkl what a tree is and is to be: a Treefile,
// and a tree's own tree.pkl.
//
// The packages tree and engine evaluate no Pkl, and a program that uses them
// is built with nothing of Pkl in it. This package is where the two files
// are evaluated, for a program that wants them read:
//
//   - [Load] evaluates a Treefile, which engine.Open.WithTreefile and
//     engine.Orbital.ApplyTreefile make a tree be.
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
