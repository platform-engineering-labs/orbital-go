//go:build unix

package engine

import (
	"context"
	"path/filepath"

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
	var all []tree.NamedSetting
	err := o.state(func(state *tree.State) (err error) {
		all, err = state.Settings()
		return err
	})
	return all, err
}

// Set tells the tree setting in namespace, in place of what it had there of
// that name. In the namespace [tree.PropertiesNamespace] it is the value of a
// property, which the next Treefile that is applied has where it is given
// none.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) Set(namespace string, setting tree.Setting) error {
	if err := writable(o.tree); err != nil {
		return err
	}
	return o.state(func(state *tree.State) error { return state.Set(namespace, setting) })
}

// Unset takes out what the tree was told in namespace by name, and reports
// whether there was anything.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) Unset(namespace, name string) (bool, error) {
	if err := writable(o.tree); err != nil {
		return false, err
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
