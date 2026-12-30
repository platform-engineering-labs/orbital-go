//go:build unix

package engine

import (
	"slices"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Settings returns everything the tree was told that is no package and no
// repository, each with its namespace, in the order of the namespaces and
// then of the names: see [tree.State.Settings]. What the machine is, the
// namespace [tree.SysNamespace], is found as this is asked, and is not what
// the tree's database has.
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
		if one.Namespace != tree.TreeNamespace && one.Namespace != tree.SysNamespace {
			all = append(all, one)
		}
	}
	for _, setting := range o.tree.Config().Settings() {
		all = append(all, tree.NamedSetting{Namespace: tree.TreeNamespace, Setting: setting})
	}
	// what the machine is is found, and is not what was kept
	for _, setting := range tree.GatherFacts().Settings() {
		all = append(all, tree.NamedSetting{Namespace: tree.SysNamespace, Setting: setting})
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

// notSet is the error for setting or unsetting what the machine is.
func notSet() error {
	return errorf(orbital.CodeInvalidTree,
		"invalid tree: the namespace `sys` is what the machine is: it is found, and is not set")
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
// The namespace [tree.SysNamespace] is what the machine is, which is found
// and is not set: it is [orbital.CodeInvalidTree].
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) Set(namespace string, setting tree.Setting) error {
	if err := writable(o.tree); err != nil {
		return err
	}
	if namespace == tree.SysNamespace {
		return notSet()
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
// to unset. The namespace [tree.SysNamespace] is what the machine is, and is
// [orbital.CodeInvalidTree] to unset.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) Unset(namespace, name string) (bool, error) {
	if err := writable(o.tree); err != nil {
		return false, err
	}
	if namespace == tree.SysNamespace {
		return false, notSet()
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

// Properties returns the values the tree kept for the properties of its
// Treefiles: what they were given, in the order of their names.
func (o *Orbital) Properties() ([]tree.Setting, error) {
	var kept []tree.Setting
	err := o.state(func(state *tree.State) (err error) {
		kept, err = state.Config(tree.PropertiesNamespace)
		return err
	})
	return kept, err
}
