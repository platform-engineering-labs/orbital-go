//go:build unix

package engine

import (
	"context"
	"path/filepath"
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

// WithTreefileAt makes the tree, or opens it, and makes it be what the
// Treefile at path says: see [Open.WithTreefile].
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
	// what the tree kept is read before it is opened, since what the
	// Treefile says is what it is opened with
	var kept []tree.Setting
	if tree.IsTree(root) && !forget {
		if kept, err = keptProperties(root); err != nil {
			return nil, nil, err
		}
	}
	file, keep, err := ResolveTreefile(loader, path, kept, given)
	if err != nil {
		return nil, nil, err
	}
	opened, err := o.WithTreefile(ctx, file)
	if err != nil {
		return nil, nil, err
	}
	if err := opened.KeepProperties(keep); err != nil {
		opened.Close()
		return nil, nil, err
	}
	return opened, file, nil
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
		"invalid tree: the tree's configuration has no setting `%s`: it has os, arch, security and reversible", name)
}

// Set tells the tree setting in namespace, in place of what it had there of
// that name. In the namespace [tree.PropertiesNamespace] it is the value of a
// property, which the next Treefile that is applied has where it is given
// none.
//
// The namespace [tree.TreeNamespace] is what the tree itself is, and is held
// to what a tree may be: security is default or offline, and reversible a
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
	case "reversible":
		config.Reversible, err = tree.ReversibleOf(setting.Value)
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
		case "reversible":
			config.Reversible = fresh.Reversible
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

// TreefileAt evaluates the Treefile at path as applying it to this tree
// would, with the values given and those the tree kept, and keeps nothing:
// see [ResolveTreefile]. This is to see what applying it would do.
func (o *Orbital) TreefileAt(loader TreefileLoader, path string, given map[string]string, forget bool) (*Treefile, error) {
	var kept []tree.Setting
	if !forget {
		var err error
		if kept, err = o.Properties(); err != nil {
			return nil, err
		}
	}
	file, _, err := ResolveTreefile(loader, path, kept, given)
	return file, err
}
