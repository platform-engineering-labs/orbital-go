package engine

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/platform-engineering-labs/orbital-go/tree"
)

// A Treefile may take properties: values it is given when it is applied. It
// declares them as the members of a class of its own, and still reads
// nothing: whoever applies it asks it what its properties are, and writes
// the values into a module that amends it. This file is what is written;
// evaluating it is package treefile's, which has Pkl.

// PropertyKind is what a value of a property is written as.
type PropertyKind string

const (
	PropertyString  PropertyKind = "String"
	PropertyInt     PropertyKind = "Int"
	PropertyFloat   PropertyKind = "Float"
	PropertyBoolean PropertyKind = "Boolean"
	// PropertyOther: it is none of them, a listing say. The property has
	// the value the Treefile gives it, and cannot be given one.
	PropertyOther PropertyKind = "other"
)

func propertyKindOf(text string) PropertyKind {
	switch kind := PropertyKind(text); kind {
	case PropertyString, PropertyInt, PropertyFloat, PropertyBoolean:
		return kind
	}
	return PropertyOther
}

// Property is a property a Treefile takes: a member of the class its
// properties is of.
type Property struct {
	// Name is the name it is given by: the member's, or the one its @Flag
	// says.
	Name string
	// Member is the member of the class it is.
	Member string
	Kind   PropertyKind
	// Default is what it is where no value is given, as text, and
	// HasDefault whether it has one.
	Default    string
	HasDefault bool
	// Sensitive is whether its value is not to be shown, and is not kept by
	// a tree.
	Sensitive bool
	// Runtime is whether it may be given when a tree is configured, and not
	// only when a Treefile is applied.
	Runtime bool
	// About is what the Treefile says of it: the member's doc comment.
	About string
}

// quotedPkl returns a string as Pkl writes one.
func quotedPkl(text string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, c := range text {
		switch {
		case c == '\\':
			out.WriteString(`\\`)
		case c == '"':
			out.WriteString(`\"`)
		case c == '\n':
			out.WriteString(`\n`)
		case c == '\r':
			out.WriteString(`\r`)
		case c == '\t':
			out.WriteString(`\t`)
		case unicode.IsControl(c):
			fmt.Fprintf(&out, `\u{%x}`, c)
		default:
			out.WriteRune(c)
		}
	}
	out.WriteByte('"')
	return out.String()
}

func isDigits(text string) bool {
	if text == "" {
		return false
	}
	for index := range len(text) {
		if text[index] < '0' || text[index] > '9' {
			return false
		}
	}
	return true
}

// intLiteral returns value as an integer is written, where it is one: digits,
// with a - before them where it is less than nothing.
func intLiteral(value string) (string, bool) {
	if !isDigits(strings.TrimPrefix(value, "-")) {
		return "", false
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return "", false
	}
	return strconv.FormatInt(number, 10), true
}

// floatLiteral returns value as a number that is no integer is written,
// where it is a number: digits, a fraction after a ., and an exponent after
// an e. It is written in full, with no exponent, and with its fraction.
func floatLiteral(value string) (string, bool) {
	unsigned := strings.TrimPrefix(value, "-")
	mantissa, exponent, hasExponent := unsigned, "", false
	if at := strings.IndexAny(unsigned, "eE"); at >= 0 {
		mantissa, exponent, hasExponent = unsigned[:at], unsigned[at+1:], true
	}
	whole, fraction, hasFraction := strings.Cut(mantissa, ".")
	if !isDigits(whole) || hasFraction && !isDigits(fraction) {
		return "", false
	}
	if hasExponent {
		digits := strings.TrimPrefix(strings.TrimPrefix(exponent, "+"), "-")
		if len(exponent)-len(digits) > 1 || !isDigits(digits) {
			return "", false
		}
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || number != number || number > 1.7976931348623157e308 || number < -1.7976931348623157e308 {
		return "", false
	}
	return fullFloat(number), true
}

func booleanLiteral(value string) (string, bool) {
	return value, value == "true" || value == "false"
}

// Literal returns value as it is written in Pkl for this property. A number
// and a Boolean are written as they are, so they are held to be exactly
// that: nothing that was given is ever evaluated.
//
// It fails with [orbital.CodeInvalidTreefile] for a value that is not what
// the property is.
func (p Property) Literal(value string) (string, error) {
	not := func(what string) (string, error) {
		return "", invalidTreefile("property %s: %q is not %s", p.Name, value, what)
	}
	switch p.Kind {
	case PropertyString:
		return quotedPkl(value), nil
	case PropertyInt:
		if written, is := intLiteral(value); is {
			return written, nil
		}
		return not("an integer")
	case PropertyFloat:
		if written, is := floatLiteral(value); is {
			return written, nil
		}
		return not("a number")
	case PropertyBoolean:
		if written, is := booleanLiteral(value); is {
			return written, nil
		}
		return not("true or false")
	}
	return "", invalidTreefile("property %s cannot be given a value: it is not a String, an Int, a Float or a Boolean", p.Name)
}

// ModuleURI returns the URI of a file whose whole path is path, as Pkl names
// a module: every byte that is not a letter, a digit or one of /-_.~ is
// written %XX.
func ModuleURI(path string) string {
	var uri strings.Builder
	uri.WriteString("file://")
	for index := range len(path) {
		switch b := path[index]; {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9',
			b == '/', b == '-', b == '_', b == '.', b == '~':
			uri.WriteByte(b)
		default:
			fmt.Fprintf(&uri, "%%%02X", b)
		}
	}
	return uri.String()
}

// AskingModule returns the module that asks the Treefile at uri what its
// properties are. It evaluates to properties, a mapping from each property's
// name to what is said of it, which [PropertiesOf] reads.
func AskingModule(uri string) string {
	// The class is the one the Treefile's properties is of, whatever it is
	// named. A Treefile that does not amend the schema has no properties at
	// all, and takes none.
	return "import \"pkl:reflect\"\nimport " + quotedPkl(uri) +
		" as t\n\nproperties = if (t.toMap().getOrNull(\"properties\") == null) new Mapping {} else t.described(reflect.Class(t.properties.getClass()))\n"
}

// AmendingModule returns the module that is the Treefile at uri with values
// for its properties, each by the name it is given by, in the order of the
// names.
//
// It fails with [orbital.CodeInvalidTreefile] for a name that is none of
// properties, and for a value that is not what its property is.
func AmendingModule(uri string, properties []Property, values map[string]string) (string, error) {
	var lines strings.Builder
	for _, name := range slices.Sorted(maps.Keys(values)) {
		at := slices.IndexFunc(properties, func(one Property) bool { return one.Name == name })
		if at < 0 {
			return "", UnknownProperty(name, properties)
		}
		written, err := properties[at].Literal(values[name])
		if err != nil {
			return "", err
		}
		lines.WriteString("  " + properties[at].Member + " = " + written + "\n")
	}
	return "amends " + quotedPkl(uri) + "\n\nproperties {\n" + lines.String() + "}\n", nil
}

// PropertiesOf returns the properties that the evaluated [AskingModule] of a
// Treefile says it takes, in the order of their names.
//
// It fails with [orbital.CodeInvalidTreefile] for a property that is marked
// both @Runtime and @Sensitive. A value that is given when a tree is
// configured is an option of a command that is run where the tree is, and
// is seen by whoever lists what runs there: so one that is not to be shown
// is not given so.
func PropertiesOf(evaluated any) ([]Property, error) {
	top, _ := evaluated.(map[string]any)
	described, _ := top["properties"].(map[string]any)
	properties := []Property{}
	for _, name := range slices.Sorted(maps.Keys(described)) {
		about, _ := described[name].(map[string]any)
		text := func(field string) string {
			said, _ := about[field].(string)
			return said
		}
		one := Property{Name: name, Member: text("name"), Kind: propertyKindOf(text("type")), About: strings.TrimSpace(text("about"))}
		if one.Member == "" {
			one.Member = name
		}
		one.Sensitive, _ = about["sensitive"].(bool)
		one.Runtime, _ = about["runtime"].(bool)
		switch fallback := about["fallback"].(type) {
		case nil:
		case string:
			one.Default, one.HasDefault = fallback, true
		case float64:
			one.Default, one.HasDefault = strconv.FormatFloat(fallback, 'f', -1, 64), true
		case bool:
			one.Default, one.HasDefault = strconv.FormatBool(fallback), true
		default:
			// what is none of them, a listing say, is said as JSON
			if written, err := json.Marshal(fallback); err == nil {
				one.Default, one.HasDefault = string(written), true
			}
		}
		properties = append(properties, one)
	}
	for _, both := range properties {
		if both.Runtime && both.Sensitive {
			return nil, invalidTreefile("the property %s is marked both @Runtime and @Sensitive: one that is sensitive is not given when a tree is configured", both.Name)
		}
	}
	return properties, nil
}

// Said returns what an evaluated value of this property is said as: a string
// as it is, a number that is no integer in full and with its fraction, and
// what is none of the four as JSON. It says nothing, for null.
func (p Property) Said(value any) (string, bool) {
	switch value := value.(type) {
	case nil:
		return "", false
	case string:
		return value, true
	case json.Number:
		if p.Kind == PropertyFloat {
			number, err := value.Float64()
			if err != nil {
				return "", false
			}
			return fullFloat(number), true
		}
	case float64:
		if p.Kind == PropertyFloat {
			return fullFloat(value), true
		}
	}
	return compactJSON(value), true
}

// fullFloat returns a number as it is written in full, with no exponent, and
// with its fraction.
func fullFloat(number float64) string {
	written := strconv.FormatFloat(number, 'f', -1, 64)
	if !strings.Contains(written, ".") {
		written += ".0"
	}
	return written
}

// UnknownProperty returns the error for a value that was given by a name
// that is no property of any of the Treefiles whose properties are known.
func UnknownProperty(name string, known []Property) error {
	var has []string
	for _, one := range known {
		has = append(has, one.Name)
	}
	slices.Sort(has)
	has = slices.Compact(has)
	if len(has) == 0 {
		return invalidTreefile("the Treefile takes no properties, and was given %s", name)
	}
	return invalidTreefile("the Treefile has no property %s: it has %s", name, strings.Join(has, ", "))
}

// TreefileLoader evaluates a Treefile that may take properties. Package
// treefile gives one, which evaluates with Pkl.
type TreefileLoader interface {
	// Properties returns the properties the Treefile at path takes, in the
	// order of their names: none, for one that declares none.
	Properties(path string) ([]Property, error)
	// LoadWith evaluates the Treefile at path with values for its
	// properties, each by the name it is given by.
	LoadWith(path string, values map[string]string) (*Treefile, error)
	// EvaluateWith is LoadWith, and returns too what the properties of the
	// Treefile came to, each by the name of its member, and the files the
	// Treefile named and did not import, as [TreefileBeside] gives them for
	// the directory the Treefile is in.
	EvaluateWith(path string, values map[string]string) (*Treefile, map[string]any, []tree.IntentFile, error)
}

// Evaluated is a Treefile as it was evaluated for a tree: see
// [ResolveTreefile].
type Evaluated struct {
	// File is what it says.
	File *Treefile
	// Properties are the properties it takes.
	Properties []Property
	// Values are what it was evaluated with, each by the name it is given
	// by: what was given, and what the tree kept.
	Values map[string]string
	// Given is, of Values, what the tree is to keep: all but what is
	// sensitive.
	Given []tree.Setting
	// Resolved is what each property came to, its default where it was
	// given nothing: all but what is sensitive, and what came to nothing.
	Resolved []tree.Setting
	// NotGiven is the names of the properties that are sensitive and were
	// given nothing: each is its default, whatever it was the last time,
	// since a sensitive value is not kept.
	NotGiven []string
	// Files is the files it named and did not import, each where it was
	// beside the Treefile and its text: the templates it gave by where
	// their files are.
	Files []tree.IntentFile
}

// ResolveTreefile evaluates the Treefile at path for a tree that kept kept
// from the last time one was applied to it, with given now, each by the name
// it is given by.
//
//   - A property has the value that is given. Where none is, it has the one
//     the tree kept, and where the tree kept none, its default.
//   - What is given or kept for a property the Treefile does not have is not
//     used, and is not kept again: so the same values are given to each of
//     several Treefiles, and each takes its own.
//   - The value of a property that is sensitive is not kept: it is given
//     each time, or is its default.
//
// It fails as the loader does, but that a name that is no property of the
// Treefile is no error here: see [UnknownProperty].
func ResolveTreefile(loader TreefileLoader, path string, kept []tree.Setting, given map[string]string) (*Evaluated, error) {
	properties, err := loader.Properties(path)
	if err != nil {
		return nil, err
	}
	one := &Evaluated{Properties: properties, Values: map[string]string{}, Given: []tree.Setting{}, Resolved: []tree.Setting{}}
	for _, property := range properties {
		if value, said := given[property.Name]; said {
			one.Values[property.Name] = value
		} else if at := slices.IndexFunc(kept, func(held tree.Setting) bool { return held.Name == property.Name }); at >= 0 {
			one.Values[property.Name] = kept[at].Value
		}
	}
	for _, property := range properties {
		if _, said := one.Values[property.Name]; property.Sensitive && !said {
			one.NotGiven = append(one.NotGiven, property.Name)
		}
	}
	file, cameTo, files, err := loader.EvaluateWith(path, one.Values)
	if err != nil {
		return nil, err
	}
	one.File, one.Files = file, files
	for _, property := range properties {
		if property.Sensitive {
			continue
		}
		if value, has := one.Values[property.Name]; has {
			one.Given = append(one.Given, tree.Setting{Name: property.Name, Kind: string(property.Kind), Value: value})
		}
		if value, has := cameTo[property.Member]; has {
			if said, is := property.Said(value); is {
				one.Resolved = append(one.Resolved, tree.Setting{Name: property.Name, Kind: string(property.Kind), Value: said})
			}
		}
	}
	return one, nil
}

// notRemembered is what is said of a sensitive property that was not given.
const notRemembered = "the Treefile's property is sensitive, and is not remembered by the tree: it was not given, so its default is used"
