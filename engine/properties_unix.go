//go:build unix

package engine

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// keptProperties returns the values the tree at root kept from the last
// Treefile that was applied to it, read without opening the tree.
func keptProperties(root string) ([]tree.Setting, error) {
	state, err := tree.OpenState(filepath.Join(root, tree.DataDir, tree.StateFile), tree.ReadOnly)
	if err != nil {
		return nil, err
	}
	defer state.Close()
	return state.Config(tree.PropertiesNamespace)
}

// keptTreefile returns where the tree at root keeps its Treefile, where
// there is a tree and it keeps one.
func keptTreefile(root string, there bool) (string, error) {
	path := filepath.Join(root, tree.DataDir, tree.TreefileName)
	info, err := os.Stat(path)
	switch {
	case there && err == nil && info.Mode().IsRegular():
		return path, nil
	case there:
		return "", errorf(orbital.CodeNoTreefile, "no Treefile: none was given, and the tree at %s keeps none", root)
	}
	return "", errorf(orbital.CodeNoTreefile, "no Treefile: none was given, and there is no tree at %s that keeps one", root)
}

// WithTreefileAt makes the tree, or opens it, and makes it be what the
// Treefile at path says: see [Open.WithTreefile].
//
// With no path, the Treefile is the one the tree keeps: the one that was
// last applied to it, at .ops/Treefile. Where there is no tree, or it keeps
// none, that is [orbital.CodeNoTreefile], with nothing made or changed.
// With a path, that Treefile is applied, and is the one the tree keeps from
// then on: see [Orbital.KeepTreefile].
//
// The Treefile is evaluated by loader with the values of its properties:
// those given, each by the name it is given by, and for the rest those the
// tree kept from the last time, or with forget none of those. What it was
// evaluated with is kept by the tree, in place of what it kept: see
// [ResolveTreefile].
func (o Open) WithTreefileAt(ctx context.Context, loader TreefileLoader, path string, given map[string]string, forget bool) (*Orbital, *Treefile, error) {
	root, err := o.Root()
	if err != nil {
		return nil, nil, err
	}
	there := tree.IsTree(root)
	source := path
	if source == "" {
		if source, err = keptTreefile(root, there); err != nil {
			return nil, nil, err
		}
	}
	// what the tree kept is read before it is opened, since what the
	// Treefile says is what it is opened with
	var kept []tree.Setting
	if there && !forget {
		if kept, err = keptProperties(root); err != nil {
			return nil, nil, err
		}
	}
	file, keep, notGiven, err := resolveTreefile(loader, source, kept, given)
	if err != nil {
		return nil, nil, err
	}
	opened, err := o.WithTreefile(ctx, file)
	if err != nil {
		return nil, nil, err
	}
	// said, since nothing else would show it
	for _, name := range notGiven {
		opened.tree.Logger().Warn(notRemembered, "property", name)
	}
	if err := opened.KeepProperties(keep); err != nil {
		opened.Close()
		return nil, nil, err
	}
	if path != "" {
		if _, err := opened.KeepTreefile(loader, path); err != nil {
			opened.Close()
			return nil, nil, err
		}
	}
	return opened, file, nil
}

// KeptTreefile returns where the tree keeps the Treefile that was last
// applied to it, and whether it keeps one.
func (o *Orbital) KeptTreefile() (string, bool) {
	path := filepath.Join(o.tree.DataDir(), tree.TreefileName)
	info, err := os.Stat(path)
	return path, err == nil && info.Mode().IsRegular()
}

// KeepTreefile keeps the Treefile at path as the tree's own, at
// .ops/Treefile, in the place of the one it kept: so that it is applied
// again with none given. It reports whether it was kept.
//
// It is kept only where the copy says what the Treefile says. A Treefile may
// import files beside it, which a copy of it alone does not have: the copy
// is evaluated where it is kept, with the values the tree keeps, and where
// that is not what the Treefile at path evaluates to with them, nothing is
// kept, and what the tree kept before is taken away too, so that an old one
// is not applied in its place.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read, and
// as evaluating the Treefile at path does.
func (o *Orbital) KeepTreefile(loader TreefileLoader, path string) (bool, error) {
	if err := writable(o.tree); err != nil {
		return false, err
	}
	data := o.tree.DataDir()
	kept := filepath.Join(data, tree.TreefileName)
	// the one the tree keeps, applied again, is kept already
	if here, err := filepath.EvalSymlinks(path); err == nil {
		if there, err := filepath.EvalSymlinks(kept); err == nil {
			hereAbs, _ := filepath.Abs(here)
			thereAbs, _ := filepath.Abs(there)
			if hereAbs == thereAbs {
				return true, nil
			}
		}
	}
	settings, err := o.Properties()
	if err != nil {
		return false, err
	}
	properties, err := loader.Properties(path)
	if err != nil {
		return false, err
	}
	// sensitive values are not kept, so both are evaluated without
	values := map[string]string{}
	for _, setting := range settings {
		if slices.ContainsFunc(properties, func(one Property) bool { return one.Name == setting.Name }) {
			values[setting.Name] = setting.Value
		}
	}
	said, err := loader.LoadWith(path, values)
	if err != nil {
		return false, err
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return false, ioAt(path, err)
	}
	staged, err := os.CreateTemp(data, ".tmp-*")
	if err != nil {
		return false, ioAt(data, err)
	}
	defer os.Remove(staged.Name())
	_, err = staged.Write(text)
	if closing := staged.Close(); err == nil {
		err = closing
	}
	if err == nil {
		err = os.Chmod(staged.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(staged.Name(), kept)
	}
	if err != nil {
		return false, ioAt(kept, err)
	}
	if copied, err := loader.LoadWith(kept, values); err == nil && reflect.DeepEqual(copied, said) {
		return true, nil
	}
	os.Remove(kept)
	o.tree.Logger().Warn("the Treefile is not kept by the tree: a copy of it alone does not say what it says, as one that imports files beside it does not")
	return false, nil
}

// Settings returns everything the tree was told that is no package and no
// repository, each with its namespace, in the order of the namespaces and
// then of the names: see [tree.State.Settings].
func (o *Orbital) Settings() ([]tree.NamedSetting, error) {
	var stored []tree.NamedSetting
	err := o.state(func(state *tree.State) (err error) {
		stored, err = state.Settings()
		return err
	})
	if err != nil {
		return nil, err
	}
	// the namespace tree is what the tree is opened with, whether or not
	// its database says all of it yet
	all := []tree.NamedSetting{}
	for _, one := range stored {
		if one.Namespace != tree.TreeNamespace {
			all = append(all, one)
		}
	}
	for _, setting := range o.tree.Config().Settings() {
		all = append(all, tree.NamedSetting{Namespace: tree.TreeNamespace, Setting: setting})
	}
	slices.SortFunc(all, func(a, b tree.NamedSetting) int {
		if by := strings.Compare(a.Namespace, b.Namespace); by != 0 {
			return by
		}
		return strings.Compare(a.Name, b.Name)
	})
	return all, nil
}

// noSuchSetting is a name that the tree's configuration does not have.
func noSuchSetting(name string) error {
	return errorf(orbital.CodeInvalidTree,
		"invalid tree: the tree's configuration has no setting `%s`: it has os, arch, security and history", name)
}

// Set tells the tree setting in namespace, in place of what it had there of
// that name. In the namespace [tree.PropertiesNamespace] it is the value of a
// property, which the next Treefile that is applied has where it is given
// none.
//
// The namespace [tree.TreeNamespace] is what the tree itself is, and is held
// to what a tree may be: security is default or offline, and history a
// number from 0 to 65535, or it is [orbital.CodeInvalidTree]. os and arch
// are what a tree is for, and are not changed: either is
// [orbital.CodeInvalidPlatform] unless it is what the tree is already. Any
// other name is [orbital.CodeInvalidTree].
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) Set(namespace string, setting tree.Setting) error {
	if err := writable(o.tree); err != nil {
		return err
	}
	if namespace != tree.TreeNamespace {
		return o.state(func(state *tree.State) error { return state.Set(namespace, setting) })
	}
	config := o.tree.Config()
	var err error
	switch setting.Name {
	case "security":
		config.Security, err = tree.SecurityOf(setting.Value)
	case "history":
		config.History, err = tree.HistoryOf(setting.Value)
	case "os", "arch":
		held := config.Platform.OS.String()
		if setting.Name == "arch" {
			held = config.Platform.Arch.String()
		}
		if held != setting.Value {
			err = errorf(orbital.CodeInvalidPlatform,
				"invalid platform %q: the tree was created for a different platform, which cannot be changed", setting.Value)
		}
	default:
		err = noSuchSetting(setting.Name)
	}
	if err != nil {
		return err
	}
	return o.tree.SetConfig(config)
}

// Unset takes out what the tree was told in namespace by name, and reports
// whether there was anything.
//
// In the namespace [tree.TreeNamespace] a setting is not taken out: it is
// made what a new tree has, and whether that changed it is what is reported.
// os and arch are what a tree is for, and are [orbital.CodeInvalidPlatform]
// to unset.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) Unset(namespace, name string) (bool, error) {
	if err := writable(o.tree); err != nil {
		return false, err
	}
	if namespace == tree.TreeNamespace {
		was := o.tree.Config()
		fresh, err := tree.NewConfig(was.Platform)
		if err != nil {
			return false, err
		}
		config := was
		switch name {
		case "security":
			config.Security = fresh.Security
		case "history":
			config.History = fresh.History
		case "os", "arch":
			return false, errorf(orbital.CodeInvalidPlatform,
				"invalid platform %q: the platform a tree was created for cannot be unset", was.Platform)
		default:
			return false, noSuchSetting(name)
		}
		if err := o.tree.SetConfig(config); err != nil {
			return false, err
		}
		return config != was, nil
	}
	var gone bool
	err := o.state(func(state *tree.State) (err error) {
		gone, err = state.Unset(namespace, name)
		return err
	})
	return gone, err
}

// Properties returns the values the tree kept from the last Treefile that
// was applied to it, in the order of their names.
func (o *Orbital) Properties() ([]tree.Setting, error) {
	var kept []tree.Setting
	err := o.state(func(state *tree.State) (err error) {
		kept, err = state.Config(tree.PropertiesNamespace)
		return err
	})
	return kept, err
}

// KeepProperties makes the values the tree keeps be settings, and nothing
// else: what [Open.WithTreefileAt] does, for a Treefile that was evaluated by
// [ResolveTreefile] and applied another way.
func (o *Orbital) KeepProperties(settings []tree.Setting) error {
	if err := writable(o.tree); err != nil {
		return err
	}
	return o.state(func(state *tree.State) error {
		return state.SetConfig(tree.PropertiesNamespace, settings)
	})
}

// TreefileAt evaluates the Treefile at path, or with no path the one the
// tree keeps, as applying it to this tree would, with the values given and those the tree kept, and keeps nothing:
// see [ResolveTreefile]. This is to see what applying it would do.
func (o *Orbital) TreefileAt(loader TreefileLoader, path string, given map[string]string, forget bool) (*Treefile, error) {
	if path == "" {
		var err error
		if path, err = keptTreefile(o.tree.Root(), true); err != nil {
			return nil, err
		}
	}
	var kept []tree.Setting
	if !forget {
		var err error
		if kept, err = o.Properties(); err != nil {
			return nil, err
		}
	}
	file, _, notGiven, err := resolveTreefile(loader, path, kept, given)
	for _, name := range notGiven {
		o.tree.Logger().Warn(notRemembered, "property", name)
	}
	return file, err
}
