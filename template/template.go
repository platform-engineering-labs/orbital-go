// Package template evaluates with Pkl the templates of a package: the files
// from which a tree's configuration is written when it is configured.
//
// The packages tree and engine evaluate no Pkl, and a program that uses them
// is built with nothing of Pkl in it. The package engine makes a template a
// Pkl module, text for text, and says what it reads: this package is where
// that module is evaluated, for a program that configures a tree.
//
//   - [Renderer] is what engine.Open.Renderer is given, so that
//     engine.Orbital.Configure, PlanConfigure and Repair evaluate templates.
//   - [Render] evaluates one template.
//
// Pkl is evaluated by the package schema, which says how a program is built
// to evaluate it in itself: this package, and whatever imports it, is built
// with the tags libpkl and libpkl_static, which need cgo and Pkl's C
// library, libpkl.
package template

import (
	"context"
	"os"
	"path/filepath"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/engine"
	"github.com/platform-engineering-labs/orbital-go/schema"
)

// Render evaluates the template source with what it reads, roots, which
// engine.TemplateRoots writes: what it writes. named is what the template is
// called where it cannot be evaluated: its path, say.
//
// It reads nothing: not the environment, and no file.
//
// It fails with [orbital.CodeInvalidTemplate] for a tag that is not closed,
// and with [orbital.CodePkl] where it cannot be evaluated, with the line of
// the template where the evaluator says it.
func Render(ctx context.Context, source, roots, named string) (string, error) {
	return engine.RenderTemplate(Renderer(ctx), source, roots, named)
}

type renderer struct{ ctx context.Context }

// Render evaluates the module a template was made: see
// [engine.TemplateRenderer].
func (r renderer) Render(compiled *engine.CompiledTemplate, named string) (string, error) {
	// in a directory that is made for it and has nothing else: what is in
	// it is all the module may import
	dir, err := os.MkdirTemp("", "orbital-template-*")
	if err != nil {
		return "", &orbital.Error{Code: orbital.CodeIO, Message: err.Error(), Err: err}
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "template.pkl")
	if err := os.WriteFile(path, []byte(compiled.Module), 0o600); err != nil {
		return "", &orbital.Error{Code: orbital.CodeIO, Message: path + ": " + err.Error(), Err: err}
	}
	// which template it is is said, since many are evaluated together
	evaluated, err := schema.Evaluate(r.ctx, path, schema.Options{
		What:  "the template " + named,
		Lines: compiled.Lines,
		Alone: true,
	})
	if err != nil {
		return "", err
	}
	if object, isObject := evaluated.(map[string]any); isObject {
		if text, isText := object["text"].(string); isText {
			return text, nil
		}
	}
	return "", &orbital.Error{Code: orbital.CodePkl, Message: "the template " + named + " cannot be evaluated: it did not come to text"}
}

// Renderer returns what evaluates a template, with ctx: it is what
// engine.Open.Renderer is given.
func Renderer(ctx context.Context) engine.TemplateRenderer { return renderer{ctx} }
