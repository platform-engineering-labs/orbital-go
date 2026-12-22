// Package opkgfile reads Opkgfiles: what a package is, written in Pkl.
//
// An Opkgfile amends orbital:/opkg.pkl, which this package carries and serves
// itself. Pkl gives defaults and catches a mistake early. Every rule is
// checked here again, on what the evaluation gives.
//
//	spec, err := opkgfile.Load(ctx, "Opkgfile", opkgfile.NewOptions(platform, buildTime))
//	builder, err := archive.FromSpec(spec, "dist", archive.DefaultOwners(), false)
//
// # How Pkl is evaluated
//
// Pkl is evaluated by pkl-go, which does it in one of two ways, chosen when
// the program is built:
//
//   - Built with the tag libpkl, it calls Pkl's C library in the program
//     itself, and no pkl has to be installed. With libpkl_static as well, the
//     library is part of the program. Both need cgo, and libpkl where
//     pkg-config finds it.
//   - Without the tag, it runs the pkl command, which has to be installed.
//
// [InProcess] says which a program was built with. An Opkgfile is held to the
// same limits either way.
//
// The rules are in Design.md in the Rust repository, under Opkgfiles, and
// both implementations pass the same test vectors.
package opkgfile

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apple/pkl-go/pkl"
	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
)

// FileName is the name an Opkgfile has.
const FileName = "Opkgfile"

// scheme is what the schema is served under: an Opkgfile starts with
// amends "orbital:/opkg.pkl".
const scheme = "orbital"

// The schema, which is the Rust repository's: the two hold the same files.
//
//go:embed schema/*.pkl
var schema embed.FS

// Options is what an Opkgfile is evaluated with.
type Options struct {
	// Platform is what the package is built for. An Opkgfile reads it as
	// prop:os and prop:arch, and may state another.
	Platform orbital.Platform
	// Environment is what an Opkgfile reads with read("env:NAME"): exactly
	// this, whatever the process's own is. [NewOptions] gives the process's.
	Environment map[string]string
	// BuildTime is when the package is built, which completes its version.
	BuildTime orbital.BuildTime
}

// NewOptions returns options for a build in this process: an Opkgfile reads
// the environment the process has, which is where a build's version and
// metadata are usually found.
func NewOptions(platform orbital.Platform, buildTime orbital.BuildTime) Options {
	environment := map[string]string{}
	for _, pair := range os.Environ() {
		if name, value, found := strings.Cut(pair, "="); found && name != "" {
			environment[name] = value
		}
	}
	return Options{Platform: platform, Environment: environment, BuildTime: buildTime}
}

func fail(code orbital.Code, format string, args ...any) error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error {
	return fail(orbital.CodeInvalidOpkgfile, "invalid Opkgfile: "+format, args...)
}

// reader serves the schema to Pkl.
type reader struct{}

func (reader) Scheme() string                                  { return scheme }
func (reader) IsGlobbable() bool                               { return false }
func (reader) HasHierarchicalUris() bool                       { return true }
func (reader) IsLocal() bool                                   { return true }
func (reader) ListElements(url.URL) ([]pkl.PathElement, error) { return nil, nil }

func (reader) Read(module url.URL) (string, error) {
	text, err := schema.ReadFile("schema" + module.Path)
	if err != nil {
		return "", fmt.Errorf("the schema has no module %s", module.String())
	}
	return string(text), nil
}

// Load evaluates the Opkgfile at path.
//
// It fails with [orbital.CodePkl] when it cannot be evaluated, with
// [orbital.CodeInvalidOpkgfile] when what it evaluates to is not the shape of
// one, and with the error of whichever rule of the model a value breaks.
func Load(ctx context.Context, path string, options Options) (archive.Spec, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return archive.Spec{}, fail(orbital.CodePkl, "the Opkgfile cannot be evaluated: %v", err)
	}
	evaluator, err := pkl.NewEvaluator(ctx, func(o *pkl.EvaluatorOptions) {
		o.ModuleReaders = []pkl.ModuleReader{reader{}}
		// the schema, Pkl's own modules, and files: nothing is fetched
		o.AllowedModules = []string{"orbital:", "pkl:", "file:"}
		// what read may name: the environment given, the platform, and
		// files. Stated here, and not left to what Pkl allows by default.
		o.AllowedResources = []string{"env:", "prop:", "file:"}
		o.Env = options.Environment
		if o.Env == nil {
			o.Env = map[string]string{}
		}
		o.Properties = map[string]string{
			"os":   options.Platform.OS.String(),
			"arch": options.Platform.Arch.String(),
		}
		o.OutputFormat = "json"
	})
	if err != nil {
		return archive.Spec{}, fail(orbital.CodePkl, "the Opkgfile cannot be evaluated: %v", err)
	}
	defer evaluator.Close()
	text, err := evaluator.EvaluateOutputText(ctx, pkl.FileSource(absolute))
	if err != nil {
		return archive.Spec{}, fail(orbital.CodePkl, "the Opkgfile cannot be evaluated: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	// a number stays as it is written, so that a mode is not read as a float
	decoder.UseNumber()
	var evaluated any
	if err := decoder.Decode(&evaluated); err != nil {
		return archive.Spec{}, fail(orbital.CodePkl, "the Opkgfile cannot be evaluated: it did not give JSON: %v", err)
	}
	return spec(evaluated, options.BuildTime)
}

// spec returns the spec that an evaluated Opkgfile states.
func spec(evaluated any, buildTime orbital.BuildTime) (archive.Spec, error) {
	none := archive.Spec{}
	top, err := newFields(evaluated, "the Opkgfile")
	if err != nil {
		return none, err
	}
	header := &orbital.Header{}
	var text string
	if text, err = top.text("name"); err != nil {
		return none, err
	}
	if header.Name, err = orbital.ParseName(text); err != nil {
		return none, err
	}
	if text, err = top.text("version"); err != nil {
		return none, err
	}
	if header.Version, err = orbital.ParseVersion(text); err != nil {
		return none, err
	}
	header.Version.BuildTime = buildTime
	if text, err = top.text("publisher"); err != nil {
		return none, err
	}
	if header.Publisher, err = opki.ParseDomain(text); err != nil {
		return none, err
	}
	// One that is stated and empty is refused, as it is in a header that is
	// read: here an empty one would be taken for none.
	for _, line := range []struct {
		name string
		into *string
	}{{"originator", &header.Originator}, {"license", &header.License}} {
		text, stated, err := top.optionalText(line.name)
		if err != nil {
			return none, err
		}
		if stated && text == "" {
			return none, fail(orbital.CodeInvalidHeader, "invalid header: %s must be 1 to 255 characters", line.name)
		}
		*line.into = text
	}
	if text, err = top.text("os"); err != nil {
		return none, err
	}
	if header.OS, err = orbital.ParseOS(text); err != nil {
		return none, err
	}
	if text, err = top.text("arch"); err != nil {
		return none, err
	}
	if header.Arch, err = orbital.ParseArch(text); err != nil {
		return none, err
	}
	if header.Summary, err = top.text("summary"); err != nil {
		return none, err
	}
	if header.Description, err = top.text("description"); err != nil {
		return none, err
	}

	values, err := top.optionalArray("requirements")
	if err != nil {
		return none, err
	}
	for _, value := range values {
		requirement, err := requirementOf(value, header.Publisher)
		if err != nil {
			return none, err
		}
		header.Requirements = append(header.Requirements, requirement)
	}

	namespaces, err := top.optionalObject("metadata")
	if err != nil {
		return none, err
	}
	header.Metadata = orbital.Metadata{}
	for namespace, value := range namespaces {
		entries, ok := value.(map[string]any)
		if !ok {
			return none, invalid("the metadata namespace %q must be a mapping", namespace)
		}
		header.Metadata[namespace] = map[string]string{}
		for key, value := range entries {
			text, ok := value.(string)
			if !ok {
				return none, invalid("the metadata value %q.%q must be a string", namespace, key)
			}
			header.Metadata[namespace][key] = text
		}
	}

	values, err = top.optionalArray("actions")
	if err != nil {
		return none, err
	}
	var actions []archive.Declared
	for _, value := range values {
		action, err := actionOf(value)
		if err != nil {
			return none, err
		}
		actions = append(actions, action)
	}
	if err := top.finish(); err != nil {
		return none, err
	}
	if err := header.Validate(); err != nil {
		return none, err
	}
	return archive.Spec{Header: header, Actions: actions}, nil
}

func requirementOf(value any, publisher opki.Domain) (orbital.Requirement, error) {
	none := orbital.Requirement{}
	fields, err := newFields(value, "a requirement")
	if err != nil {
		return none, err
	}
	text, err := fields.text("name")
	if err != nil {
		return none, err
	}
	// a name without a publisher is a package of this one's publisher
	reference, err := orbital.ParseReference(text)
	if err != nil {
		return none, err
	}
	requirement := orbital.Requirement{Name: orbital.PackageName{Publisher: publisher, Name: reference.Name}}
	if !reference.Publisher.IsZero() {
		requirement.Name.Publisher = reference.Publisher
	}
	if text, err = fields.text("method"); err != nil {
		return none, err
	}
	if requirement.Method, err = orbital.ParseMethod(text); err != nil {
		return none, err
	}
	if text, err = fields.text("operator"); err != nil {
		return none, err
	}
	if requirement.Operator, err = orbital.ParseOperator(text); err != nil {
		return none, err
	}
	text, stated, err := fields.optionalText("version")
	if err != nil {
		return none, err
	}
	if stated {
		version, err := orbital.ParseVersion(text)
		if err != nil {
			return none, err
		}
		requirement.Version = &version
	}
	return requirement, fields.finish()
}

func actionOf(value any) (archive.Declared, error) {
	none := archive.Declared{}
	fields, err := newFields(value, "an action")
	if err != nil {
		return none, err
	}
	kind, err := fields.text("type")
	if err != nil {
		return none, err
	}
	var action archive.Declared
	text, err := fields.text("path")
	if err != nil {
		return none, err
	}
	if action.Path, err = orbital.ParseTreePath(text); err != nil {
		return none, err
	}
	for _, who := range []struct {
		name string
		into *orbital.Owner
	}{{"owner", &action.Owner}, {"group", &action.Group}} {
		text, stated, err := fields.optionalText(who.name)
		if err != nil {
			return none, err
		}
		if stated {
			if *who.into, err = orbital.ParseOwner(text); err != nil {
				return none, err
			}
		}
	}
	switch kind {
	case "Dir", "File":
		action.Kind = archive.DeclaredDir
		if kind == "File" {
			action.Kind = archive.DeclaredFile
		}
		if action.Mode, err = fields.optionalMode("mode"); err != nil {
			return none, err
		}
	case "SymLink":
		action.Kind = archive.DeclaredSymLink
		if text, err = fields.text("target"); err != nil {
			return none, err
		}
		if action.Target, err = orbital.ParseTarget(text); err != nil {
			return none, err
		}
	default:
		return none, invalid("an action has the type %q, which is not Dir, File or SymLink", kind)
	}
	return action, fields.finish()
}

// fields is the fields of an evaluated object, each taken once.
type fields struct {
	what string
	left map[string]any
}

func newFields(value any, what string) (*fields, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, invalid("%s must be an object", what)
	}
	// a copy, so that taking a field leaves what was evaluated as it was
	left := make(map[string]any, len(object))
	for name, value := range object {
		left[name] = value
	}
	return &fields{what: what, left: left}, nil
}

// take returns the field name, with an absent one and a null one the same.
func (f *fields) take(name string) (any, bool) {
	value, ok := f.left[name]
	delete(f.left, name)
	return value, ok && value != nil
}

func (f *fields) wrong(name, must string) error {
	return invalid("%s of %s must be %s", name, f.what, must)
}

func (f *fields) text(name string) (string, error) {
	text, stated, err := f.optionalText(name)
	if err == nil && !stated {
		err = invalid("%s has no %s", f.what, name)
	}
	return text, err
}

func (f *fields) optionalText(name string) (string, bool, error) {
	value, ok := f.take(name)
	if !ok {
		return "", false, nil
	}
	text, ok := value.(string)
	if !ok {
		return "", false, f.wrong(name, "a string")
	}
	return text, true, nil
}

func (f *fields) optionalArray(name string) ([]any, error) {
	value, ok := f.take(name)
	if !ok {
		return nil, nil
	}
	values, ok := value.([]any)
	if !ok {
		return nil, f.wrong(name, "a listing")
	}
	return values, nil
}

func (f *fields) optionalObject(name string) (map[string]any, error) {
	value, ok := f.take(name)
	if !ok {
		return nil, nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, f.wrong(name, "a mapping")
	}
	return object, nil
}

// optionalMode reads a mode, which an Opkgfile writes as a number: 0o755.
func (f *fields) optionalMode(name string) (*orbital.Mode, error) {
	value, ok := f.take(name)
	if !ok {
		return nil, nil
	}
	if number, ok := value.(json.Number); ok {
		if bits, err := strconv.ParseUint(number.String(), 10, 16); err == nil && bits <= 0o7777 {
			mode := orbital.Mode(bits)
			return &mode, nil
		}
	}
	return nil, f.wrong(name, "a whole number from 0 to 0o7777")
}

// finish checks that nothing is left that was not asked for.
func (f *fields) finish() error {
	for name := range f.left {
		return invalid("%s has the unknown field %q", f.what, name)
	}
	return nil
}
