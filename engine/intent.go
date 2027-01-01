package engine

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// A tree's intent: what the Treefiles that were applied to it said, as one.
//
// A Treefile is applied to a tree in one of two ways. Applied exactly, it is
// the whole of the intent, in the place of what the intent was, and the tree
// is made to be exactly what it says. Applied as a layer, it is laid over
// the intent: what it says is added to what was said and is what holds where
// both say, and the tree is added to and changed with nothing taken away.
//
// The intent is what the Treefiles evaluated to, and it is kept in the
// tree's database: so a tree is made again what it is to be with nothing but
// the tree at hand. The Treefiles themselves are kept beside it as they were
// written, so that they are evaluated again with other values for their
// properties.

const (
	// IntentExact is the mode of a Treefile the intent was made anew from.
	IntentExact = "exact"
	// IntentLayer is the mode of a Treefile that was laid over the intent.
	IntentLayer = "layer"
)

// Intent is a tree's intent.
type Intent struct {
	// Said is what the Treefiles said, as one.
	Said *Treefile
	// Properties are what the properties of the Treefiles came to, in the
	// order of their names: all but what is sensitive.
	Properties []tree.Setting
	// Layers are the Treefiles it is from, in the order they were applied.
	Layers []tree.IntentLayer
}

// Record returns the intent as a tree's database has it.
func (i *Intent) Record() *tree.RecordedIntent {
	rows := []tree.IntentRow{}
	row := func(kind, name, written, value string) {
		rows = append(rows, tree.IntentRow{Kind: kind, Name: name, Written: written, Value: value})
	}
	said := i.Said.Value()
	for _, name := range []string{"os", "arch", "security", "history"} {
		switch value := said[name].(type) {
		case nil:
		case string:
			row("setting", name, "", value)
		default:
			row("setting", name, "", compactJSON(value))
		}
	}
	// as they are written: those given by where they are, and then those
	// given by their short names
	for _, entry := range i.Said.Repositories {
		row("repository", entry.Repository().String(), "", compactJSON(repositoryValue(entry)))
	}
	for _, named := range i.Said.Named {
		row("repository", named.Name.String(), "", compactJSON(namedValue(named)))
	}
	for _, request := range i.Said.Packages {
		row("package", request.Reference.String(), "", request.String())
	}
	for _, template := range i.Said.Templates {
		// which it is is its name, and is not said twice
		value := templateValue(template)
		delete(value, "package")
		delete(value, "name")
		row("template", template.Package.String()+":"+template.Name, "", toldJSON(value))
	}
	// a namespace is said, and then each setting of it: so that one with
	// nothing said of it is there still
	for _, namespace := range slices.Sorted(maps.Keys(i.Said.Told)) {
		row("config", namespace, "namespace", "")
		for _, setting := range i.Said.Told[namespace] {
			row("config", namespace+"."+setting.Name, setting.Kind, setting.Value)
		}
	}
	for _, property := range i.Properties {
		row("property", property.Name, property.Kind, property.Value)
	}
	return &tree.RecordedIntent{Rows: rows, Layers: slices.Clone(i.Layers)}
}

// ReadIntent returns the intent a tree's database has.
//
// It fails with [orbital.CodeInvalidTreefile] where what is recorded is not
// what a Treefile may say, and with the error of whichever rule a value
// breaks.
func ReadIntent(recorded *tree.RecordedIntent) (*Intent, error) {
	bad := func(format string, args ...any) error {
		return invalidTreefile("the tree's intent: "+format, args...)
	}
	whole := map[string]any{}
	repositories, packages, templates := []any{}, []any{}, []any{}
	properties := []tree.Setting{}
	decoded := func(text string) (any, error) {
		decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
		decoder.UseNumber()
		var value any
		err := decoder.Decode(&value)
		if err == nil {
			if _, more := decoder.Token(); more != io.EOF {
				err = errors.New("trailing characters")
			}
		}
		return value, err
	}
	var told map[string][]tree.Setting
	for _, row := range recorded.Rows {
		switch row.Kind {
		case "setting":
			if row.Name != "history" {
				whole[row.Name] = row.Value
				break
			}
			count, err := strconv.ParseUint(strings.TrimPrefix(row.Value, "+"), 10, 64)
			if err != nil {
				return nil, bad("history is %q", row.Value)
			}
			whole[row.Name] = numberOf(count)
		case "repository":
			value, err := decoded(row.Value)
			if err != nil {
				return nil, bad("repository %s: %v", row.Name, err)
			}
			repositories = append(repositories, value)
		case "package":
			packages = append(packages, row.Value)
		case "template":
			at := strings.LastIndex(row.Name, ":")
			value, err := decoded(row.Value)
			one, isObject := value.(map[string]any)
			if at < 0 || err != nil || !isObject {
				return nil, bad("template %s", row.Name)
			}
			one["package"], one["name"] = row.Name[:at], row.Name[at+1:]
			templates = append(templates, one)
		case "config":
			if told == nil {
				told = map[string][]tree.Setting{}
			}
			namespace, name, isSetting := strings.Cut(row.Name, ".")
			settings := told[namespace]
			if isSetting {
				settings = append(settings, tree.Setting{Name: name, Kind: row.Written, Value: row.Value})
			}
			told[namespace] = settings
		case "property":
			properties = append(properties, tree.Setting{Name: row.Name, Kind: row.Written, Value: row.Value})
		default:
			return nil, bad("unknown kind %q", row.Kind)
		}
	}
	whole["repositories"], whole["packages"] = repositories, packages
	if len(templates) > 0 {
		whole["templates"] = templates
	}
	inOrder := func(a, b tree.Setting) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Value, b.Value))
	}
	slices.SortFunc(properties, inOrder)
	said, err := TreefileOf(whole)
	if err != nil {
		return nil, err
	}
	// as it was recorded, and not as it would be read again: a value that
	// is JSON is kept as the text it was
	for _, settings := range told {
		slices.SortFunc(settings, inOrder)
	}
	said.Told = told
	if err := said.Validate(); err != nil {
		return nil, err
	}
	return &Intent{Said: said, Properties: properties, Layers: slices.Clone(recorded.Layers)}, nil
}

// TreefileAt is a Treefile that is applied: where it is, and what it is
// called in what is recorded and said of it, which for one that was read
// from standard input is not where it is.
type TreefileAt struct {
	Path   string
	Origin string
}

// NewTreefileAt returns a Treefile at path, called by its path.
func NewTreefileAt(path string) TreefileAt { return TreefileAt{Path: path, Origin: path} }

// Asked is what is asked of a tree's intent.
type Asked struct {
	// Files are the Treefiles to apply, in order. With none, the intent the
	// tree has is applied again.
	Files []TreefileAt
	// Layer is whether they are laid over the intent, and are not in its
	// place.
	Layer bool
	// Given are values for the properties of the Treefiles, each by the name
	// it is given by. Each Treefile takes those that are its own.
	Given map[string]string
	// Forget is whether the values the tree kept from before are left out.
	Forget bool
}

// Change is what is done to the tree for what was asked.
//
// With Adding nil, the tree is made exactly what the intent says: what the
// intent does not have is taken away. Otherwise the tree is given what
// Adding says, which is what the Treefiles that were laid over the intent
// said, as one, and nothing is taken away.
type Change struct {
	Adding *Treefile
}

// Exactly reports whether the tree is made exactly what the intent says.
func (c Change) Exactly() bool { return c.Adding == nil }

// Outcome is what comes of what was asked: see [WorkOut].
type Outcome struct {
	// Intent is the intent the tree is to have.
	Intent *Intent
	Change Change
	// Keep is the values the tree is to keep for the next time: what the
	// properties were given.
	Keep []tree.Setting
	// AsRecorded is whether nothing was evaluated: the intent is the one the
	// tree had.
	AsRecorded bool
	// notGiven is the properties that are sensitive and were given nothing,
	// which is said when the outcome is used.
	notGiven []string
}

// noLoader is a Treefile that is to be evaluated, and nothing to evaluate it.
func noLoader() error {
	return errorf(orbital.CodeInvalidRequest,
		"invalid request: a Treefile is to be evaluated, and no loader was given: package treefile has one")
}

// laid returns one set of settings laid over another, by name, in the order
// of the names.
func laid(under, over []tree.Setting) []tree.Setting {
	all := map[string]tree.Setting{}
	for _, setting := range under {
		all[setting.Name] = setting
	}
	for _, setting := range over {
		all[setting.Name] = setting
	}
	settings := []tree.Setting{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		settings = append(settings, all[name])
	}
	return settings
}

// evaluateAll evaluates each of paths with the values given and kept: each
// takes those that are its own.
//
// It fails as [ResolveTreefile] does, and with [orbital.CodeInvalidTreefile]
// for a value that was given by a name that is no property of any of them.
func evaluateAll(loader TreefileLoader, paths []string, kept []tree.Setting, given map[string]string) ([]*Evaluated, error) {
	var all []*Evaluated
	for _, path := range paths {
		one, err := ResolveTreefile(loader, path, kept, given)
		if err != nil {
			return nil, err
		}
		all = append(all, one)
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		known := func(one *Evaluated) bool {
			return slices.ContainsFunc(one.Properties, func(property Property) bool { return property.Name == name })
		}
		if !slices.ContainsFunc(all, known) {
			var every []Property
			for _, one := range all {
				every = append(every, one.Properties...)
			}
			return nil, UnknownProperty(name, every)
		}
	}
	return all, nil
}

// writtenAsKept writes a Treefile in dir as a tree keeps one: its text, and
// beside it the files it named and did not import, each where it was. It
// returns where the Treefile is.
func writtenAsKept(dir, source string, files []tree.IntentFile) (string, error) {
	path := filepath.Join(dir, TreefileName)
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		return "", ioAt(path, err)
	}
	for _, file := range files {
		// Where a file was is what was recorded of it, and is held to what
		// it was held to when it was read: beside the Treefile, or beneath
		// where it is. A tree's database is not taken at its word for where
		// to write.
		if !besideTreefile(file.Path) {
			return "", errorf(orbital.CodeInvalidTree,
				"invalid tree: the tree's intent has a file of a Treefile at %q, which is not beside the Treefile", file.Path)
		}
		at := filepath.Join(dir, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			return "", ioAt(filepath.Dir(at), err)
		}
		if err := os.WriteFile(at, []byte(file.Text), 0o600); err != nil {
			return "", ioAt(at, err)
		}
	}
	return path, nil
}

// keptIn writes each Treefile an intent is from in a directory of its own
// beneath dir, as a tree keeps one, and returns where they are, in order.
func keptIn(dir string, intent *Intent) ([]string, error) {
	var paths []string
	for index, layer := range intent.Layers {
		at := filepath.Join(dir, strconv.Itoa(index))
		if err := os.Mkdir(at, 0o700); err != nil {
			return nil, ioAt(at, err)
		}
		path, err := writtenAsKept(at, layer.Source, layer.Files)
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// IntentProperties returns the properties of the Treefiles an intent is
// from, each once, in the order of their names: the first Treefile that has
// one says what it is. The Treefiles are evaluated by loader, from what the
// tree has of them.
//
// It fails with [orbital.CodeInvalidRequest] with no loader, with
// [orbital.CodeNotReplayable] where a Treefile of it cannot be evaluated
// again from what the tree has of it, with [orbital.CodeInvalidTree] where
// a file that is recorded of one is not beside it, and as evaluating one
// does.
func IntentProperties(loader TreefileLoader, intent *Intent) ([]Property, error) {
	if loader == nil {
		return nil, noLoader()
	}
	if err := notReplayable(intent); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "orbital-intent-*")
	if err != nil {
		return nil, ioAt(os.TempDir(), err)
	}
	defer os.RemoveAll(dir)
	paths, err := keptIn(dir, intent)
	if err != nil {
		return nil, err
	}
	all := []Property{}
	for _, path := range paths {
		properties, err := loader.Properties(path)
		if err != nil {
			return nil, err
		}
		for _, property := range properties {
			if !slices.ContainsFunc(all, func(held Property) bool { return held.Name == property.Name }) {
				all = append(all, property)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b Property) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

// notReplayable is the error where a Treefile of the intent cannot be
// evaluated again, or nil.
func notReplayable(intent *Intent) error {
	for _, layer := range intent.Layers {
		if !layer.Replayable {
			return errorf(orbital.CodeNotReplayable,
				"the intent cannot be evaluated again: the tree does not have all of the Treefile %s, which imports other files", layer.Origin)
		}
	}
	return nil
}

// replayable reports whether the Treefile whose text is source says, alone
// with the files it named and with the values it was evaluated with, what
// evaluated says: one that imports files beside it does not, and cannot be
// evaluated again from what a tree keeps of it.
func replayable(loader TreefileLoader, source string, evaluated *Evaluated) bool {
	dir, err := os.MkdirTemp("", "orbital-intent-*")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	path, err := writtenAsKept(dir, source, evaluated.Files)
	if err != nil {
		return false
	}
	again, err := ResolveTreefile(loader, path, nil, evaluated.Values)
	return err == nil && again.File.Equal(evaluated.File) && slices.Equal(again.Resolved, evaluated.Resolved)
}

// asOne returns what Treefiles that were evaluated say as one, each laid
// over those before it: what they say, what their properties came to, and
// what their properties were given.
func asOne(evaluated []*Evaluated) (said *Treefile, properties, keep []tree.Setting, err error) {
	said, properties, keep = &Treefile{}, []tree.Setting{}, []tree.Setting{}
	for _, one := range evaluated {
		if err := said.Merge(one.File); err != nil {
			return nil, nil, nil, err
		}
		properties = laid(properties, one.Resolved)
		keep = laid(keep, one.Given)
	}
	return said, properties, keep, nil
}

// notGivenIn returns the properties of evaluated that are sensitive and were
// given nothing, each once.
func notGivenIn(evaluated []*Evaluated) []string {
	var names []string
	for _, one := range evaluated {
		for _, name := range one.NotGiven {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// WorkOut works out what comes of what is asked of a tree whose intent is
// recorded, or nil where it has none, and which kept kept for the properties
// of its Treefiles. Nothing is changed: the Treefiles are evaluated, by
// loader, and that is all.
//
//   - With Treefiles, and not as layers, the intent is what they say, the
//     first and each after it laid over it, in the place of what it was: and
//     the tree is made exactly that.
//   - With Treefiles as layers, they are laid over the intent, in order, and
//     the tree is given what they say.
//   - With none, the intent is as it was, and the tree is made exactly that.
//     Where values are given, or those kept are left out, every Treefile the
//     intent is from is evaluated again with them, and the intent is what
//     they say now.
//
// now is the time, as it is recorded for a Treefile that is applied.
//
// With no Treefile and no values, and nothing left out, nothing is
// evaluated, and loader may be nil: one that is nil where a Treefile is to
// be evaluated is [orbital.CodeInvalidRequest].
//
// It fails with [orbital.CodeNoIntent] with no Treefile and no intent; with
// [orbital.CodeNotReplayable] where the intent is to be evaluated again and
// a Treefile it is from cannot be; as evaluating a Treefile does; and with
// [orbital.CodeInvalidPlatform] for Treefiles that are not for one platform.
func WorkOut(loader TreefileLoader, recorded *Intent, kept []tree.Setting, asked Asked, now string) (*Outcome, error) {
	keptUsed := kept
	if asked.Forget {
		keptUsed = nil
	}
	if len(asked.Files) == 0 {
		if recorded == nil {
			return nil, errorf(orbital.CodeNoIntent, "no intent is recorded: no Treefile has been applied to the tree")
		}
		if len(asked.Given) == 0 && !asked.Forget {
			return &Outcome{Intent: recorded, Keep: slices.Clone(kept), AsRecorded: true}, nil
		}
		if loader == nil {
			return nil, noLoader()
		}
		if err := notReplayable(recorded); err != nil {
			return nil, err
		}
		dir, err := os.MkdirTemp("", "orbital-intent-*")
		if err != nil {
			return nil, ioAt(os.TempDir(), err)
		}
		defer os.RemoveAll(dir)
		paths, err := keptIn(dir, recorded)
		if err != nil {
			return nil, err
		}
		evaluated, err := evaluateAll(loader, paths, keptUsed, asked.Given)
		if err != nil {
			return nil, err
		}
		said, properties, keep, err := asOne(evaluated)
		if err != nil {
			return nil, err
		}
		return &Outcome{
			Intent:   &Intent{Said: said, Properties: properties, Layers: slices.Clone(recorded.Layers)},
			Keep:     keep,
			notGiven: notGivenIn(evaluated),
		}, nil
	}

	if loader == nil {
		return nil, noLoader()
	}
	var paths []string
	for _, file := range asked.Files {
		paths = append(paths, file.Path)
	}
	evaluated, err := evaluateAll(loader, paths, keptUsed, asked.Given)
	if err != nil {
		return nil, err
	}
	said, properties, keep, err := asOne(evaluated)
	if err != nil {
		return nil, err
	}
	var layers []tree.IntentLayer
	for index, file := range asked.Files {
		source, err := os.ReadFile(file.Path)
		if err != nil {
			return nil, ioAt(file.Path, err)
		}
		mode := IntentExact
		if asked.Layer || index > 0 {
			mode = IntentLayer
		}
		layers = append(layers, tree.IntentLayer{
			Mode: mode, Origin: file.Origin, Applied: now,
			Source: string(source), Replayable: replayable(loader, string(source), evaluated[index]),
			Files: evaluated[index].Files,
		})
	}
	if !asked.Layer {
		return &Outcome{
			Intent:   &Intent{Said: said, Properties: properties, Layers: layers},
			Keep:     keep,
			notGiven: notGivenIn(evaluated),
		}, nil
	}
	intent := &Intent{Said: &Treefile{}}
	if recorded != nil {
		intent = &Intent{Said: recorded.Said.clone(), Properties: recorded.Properties, Layers: slices.Clone(recorded.Layers)}
	}
	if err := intent.Said.Merge(said); err != nil {
		return nil, err
	}
	intent.Properties = laid(intent.Properties, properties)
	// A Treefile that is laid over itself is there once: the same one
	// applied again and again does not make the intent longer. Only one
	// that follows itself is so, since laid over another it is what holds.
	for _, layer := range layers {
		if last := len(intent.Layers) - 1; last >= 0 && intent.Layers[last].Source == layer.Source {
			layer.Mode = intent.Layers[last].Mode
			intent.Layers[last] = layer
			continue
		}
		intent.Layers = append(intent.Layers, layer)
	}
	// what was kept for a property of these Treefiles is left out with the
	// rest, where it is to be: what other Treefiles were given stays
	theirs := func(setting tree.Setting) bool {
		return slices.ContainsFunc(evaluated, func(one *Evaluated) bool {
			return slices.ContainsFunc(one.Properties, func(property Property) bool { return property.Name == setting.Name })
		})
	}
	var under []tree.Setting
	for _, setting := range kept {
		if !(asked.Forget && theirs(setting)) {
			under = append(under, setting)
		}
	}
	return &Outcome{
		Intent:   intent,
		Change:   Change{Adding: said},
		Keep:     laid(under, keep),
		notGiven: notGivenIn(evaluated),
	}, nil
}
