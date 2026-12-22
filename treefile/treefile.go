// Package treefile reads a tree's configuration, tree.pkl.
//
// A tree.pkl is written in Pkl, amends orbital:/tree.pkl, which this module
// carries, and says what the tree is: the platform its packages are for, how
// they are verified, and how many transactions can be reversed.
//
// This package is apart from the package tree because it evaluates Pkl, which
// the rest does not need: see the package opkgfile for how a program is built
// to evaluate Pkl in itself.
package treefile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/apple/pkl-go/pkl"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/schema"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

func fail(code orbital.Code, format string, args ...any) error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error {
	return fail(orbital.CodeInvalidTree, "invalid tree: tree.pkl "+format, args...)
}

// reader serves the schema to Pkl.
type reader struct{}

func (reader) Scheme() string                                  { return "orbital" }
func (reader) IsGlobbable() bool                               { return false }
func (reader) HasHierarchicalUris() bool                       { return true }
func (reader) IsLocal() bool                                   { return true }
func (reader) ListElements(url.URL) ([]pkl.PathElement, error) { return nil, nil }

func (reader) Read(module url.URL) (string, error) {
	// a tree's configuration amends the one module, which imports nothing
	if module.Path != "/tree.pkl" {
		return "", fmt.Errorf("the schema of a tree has no module %s", module.String())
	}
	text, err := schema.Files.ReadFile(strings.TrimPrefix(module.Path, "/"))
	return string(text), err
}

// Load evaluates the tree.pkl at path.
//
// It may import the schema, Pkl's own modules and files. It reads nothing:
// not the environment, not a property and not a file.
//
// It fails with [orbital.CodePkl] when it cannot be evaluated, with
// [orbital.CodeInvalidTree] when what it evaluates to is not a tree's
// configuration, and with [orbital.CodeInvalidPlatform] for a platform that
// is not a machine's.
func Load(ctx context.Context, path string) (tree.Config, error) {
	cannot := func(err error) (tree.Config, error) {
		return tree.Config{}, fail(orbital.CodePkl, "tree.pkl cannot be evaluated: %v", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return cannot(err)
	}
	evaluator, err := pkl.NewEvaluator(ctx, func(o *pkl.EvaluatorOptions) {
		o.ModuleReaders = []pkl.ModuleReader{reader{}}
		o.AllowedModules = []string{"orbital:", "pkl:", "file:"}
		// What a tree.pkl reads is nothing. The one thing allowed is what Pkl
		// itself reads to know how to write its answer.
		o.AllowedResources = []string{`prop:pkl\.outputFormat$`}
		o.Env = map[string]string{}
		o.Properties = map[string]string{}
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
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return tree.Config{}, invalid("is not an object")
	}
	take := func(name string) (string, error) {
		value, found := fields[name]
		delete(fields, name)
		text, isText := value.(string)
		switch {
		case !found:
			return "", invalid("has no %s", name)
		case !isText:
			return "", invalid("has a %s that is not text", name)
		}
		return text, nil
	}
	osText, err := take("os")
	if err != nil {
		return tree.Config{}, err
	}
	operatingSystem, err := orbital.ParseOS(osText)
	if err != nil {
		return tree.Config{}, err
	}
	archText, err := take("arch")
	if err != nil {
		return tree.Config{}, err
	}
	arch, err := orbital.ParseArch(archText)
	if err != nil {
		return tree.Config{}, err
	}
	securityText, err := take("security")
	if err != nil {
		return tree.Config{}, err
	}
	security := tree.Security(securityText)
	if security != tree.SecurityDefault && security != tree.SecurityOffline {
		return tree.Config{}, invalid("has the security %q: it is default or offline", securityText)
	}
	number, isNumber := fields["reversible"].(json.Number)
	delete(fields, "reversible")
	if !isNumber {
		return tree.Config{}, invalid("has no reversible that is a number")
	}
	reversible, err := number.Int64()
	if err != nil || reversible < 0 || reversible > 65535 {
		return tree.Config{}, invalid("has a reversible that is not 0 to 65535")
	}
	for name := range fields {
		return tree.Config{}, invalid("has %s, which is not known", name)
	}
	platform, err := orbital.NewPlatform(operatingSystem, arch)
	if err != nil {
		return tree.Config{}, err
	}
	config, err := tree.NewConfig(platform)
	if err != nil {
		return tree.Config{}, err
	}
	config.Security, config.Reversible = security, uint16(reversible)
	return config, nil
}
