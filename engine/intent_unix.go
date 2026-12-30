//go:build unix

package engine

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// recordedAt returns the intent the tree at root has, or nil, and the values
// it kept for the properties of its Treefiles, read without opening the
// tree.
func recordedAt(root string) (*Intent, []tree.Setting, error) {
	state, err := tree.OpenState(filepath.Join(root, tree.DataDir, tree.StateFile), tree.ReadOnly)
	if err != nil {
		return nil, nil, err
	}
	defer state.Close()
	intent, err := intentIn(state)
	if err != nil {
		return nil, nil, err
	}
	kept, err := state.Config(tree.PropertiesNamespace)
	if err != nil {
		return nil, nil, err
	}
	return intent, kept, nil
}

// intentIn returns the intent a tree's database has, or nil.
func intentIn(state *tree.State) (*Intent, error) {
	recorded, err := state.Intent()
	if err != nil || recorded == nil {
		return nil, err
	}
	return ReadIntent(recorded)
}

// RecordedProperties returns the properties of the Treefiles the intent of
// the tree at root is from, each once, in the order of their names: what a
// value can be given for where no Treefile is. There are none where there is
// no tree, it has no intent, or a Treefile of it cannot be evaluated again.
func RecordedProperties(loader TreefileLoader, root string) []Property {
	all := []Property{}
	if !tree.IsTree(root) {
		return all
	}
	intent, _, err := recordedAt(root)
	if err != nil || intent == nil {
		return all
	}
	dir, err := os.MkdirTemp("", "orbital-intent-*")
	if err != nil {
		return all
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, TreefileName)
	for _, layer := range intent.Layers {
		if !layer.Replayable {
			continue
		}
		if err := os.WriteFile(path, []byte(layer.Source), 0o600); err != nil {
			return []Property{}
		}
		properties, err := loader.Properties(path)
		if err != nil {
			return []Property{}
		}
		for _, property := range properties {
			if !slices.ContainsFunc(all, func(held Property) bool { return held.Name == property.Name }) {
				all = append(all, property)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b Property) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// saidTime returns a time as it is recorded: as RFC 3339 says it, to the
// second.
func saidTime(now time.Time) string {
	return now.UTC().Format("2006-01-02T15:04:05Z")
}

// WithIntent does what is asked of the tree's intent, and opens the tree to
// be changed: see [WorkOut], which says what comes of what is asked. This is
// the tree itself, its trust list and its intent: its packages are
// [Orbital.ProposeOutcome]. The Treefiles are evaluated by loader.
//
//   - Where there is no tree, one is made, with what the Treefiles say:
//     what they do not say of the platform is the machine's.
//   - Where the tree is to be exactly what its intent says, it is opened to
//     be changed, with the user switched where that was asked for. The
//     platform the intent says is the tree's, or that is an error. Its
//     security and how many transactions keep what they removed are made
//     the intent's, and its trust list is made to be the intent's
//     repositories, whatever repositories were given otherwise.
//   - Where Treefiles are laid over the intent, the tree's security and how
//     many transactions keep what they removed are theirs where they say,
//     and their repositories are added to its trust list, or are in the
//     place of those it has of the same name. No repository is taken away.
//
// What the Treefiles tell the tree, by namespace, is what the tree is told:
// see [Treefile.Told].
//
// The intent that comes of it is the tree's from then on, with the values
// its Treefiles' properties were given.
//
// It fails as [WorkOut], [Open.Init] and [Open.Open] do; with
// [orbital.CodeInvalidPlatform] where the tree is for another platform than
// is said, or the machine's is not one a tree may be for; and with
// [orbital.CodeUnfinishedTransaction] where the tree has a transaction open,
// with nothing changed.
func (o Open) WithIntent(ctx context.Context, loader TreefileLoader, asked Asked) (*Orbital, *Outcome, error) {
	root, err := o.Root()
	if err != nil {
		return nil, nil, err
	}
	there := tree.IsTree(root)
	// what the tree has is read before it is opened, since what comes of it
	// is what it is opened with
	var recorded *Intent
	var kept []tree.Setting
	if there {
		if recorded, kept, err = recordedAt(root); err != nil {
			return nil, nil, err
		}
	}
	clock := o.Clock
	if clock == nil {
		clock = time.Now
	}
	outcome, err := WorkOut(loader, recorded, kept, asked, saidTime(clock()))
	if err != nil {
		return nil, nil, err
	}
	var opened *Orbital
	if outcome.Change.Adding != nil && there {
		opened, err = o.laidOver(ctx, outcome.Change.Adding)
	} else {
		opened, err = o.WithTreefile(ctx, outcome.Intent.Said)
	}
	if err != nil {
		return nil, nil, err
	}
	// said, since nothing else would show it
	for _, name := range outcome.notGiven {
		opened.tree.Logger().Warn(notRemembered, "property", name)
	}
	if err := opened.RecordIntent(outcome); err != nil {
		opened.Close()
		return nil, nil, err
	}
	if err := opened.tell(recorded, outcome); err != nil {
		opened.Close()
		return nil, nil, err
	}
	return opened, outcome, nil
}

// laidOver opens the tree to be changed, and lays over over it: see
// [Open.WithIntent].
func (o Open) laidOver(ctx context.Context, over *Treefile) (*Orbital, error) {
	if err := over.Validate(); err != nil {
		return nil, err
	}
	o.Writable = true
	o.ManagedRepositories, o.Managed = nil, false
	opened, err := o.Open(ctx)
	if err != nil {
		return nil, err
	}
	settle := func() error {
		held := opened.tree.Config()
		if (over.OS != "" && over.OS != held.Platform.OS) || (over.Arch != "" && over.Arch != held.Platform.Arch) {
			return errorf(orbital.CodeInvalidPlatform,
				"invalid platform %q: the tree is for this platform, but the Treefile specifies a different one", held.Platform)
		}
		open, err := opened.Unfinished()
		if err != nil {
			return err
		}
		if open != nil {
			return errorf(orbital.CodeUnfinishedTransaction,
				"transaction %[1]s is unfinished", *open)
		}
		config := held
		if over.Security != "" {
			config.Security = over.Security
		}
		if over.HasHistory {
			config.History = over.History
		}
		if err := opened.tree.SetConfig(config); err != nil {
			return err
		}
		return opened.state(func(state *tree.State) error {
			for _, entry := range over.Repositories {
				has, err := state.Repository(entry.Repository())
				if err != nil {
					return err
				}
				if has != nil {
					if err := state.UpdateRepository(entry); err != nil {
						return err
					}
					opened.tree.Logger().Info("the tree's repositories were changed", "repository", entry.Repository(), "done", tree.TrustChanged)
					continue
				}
				if err := state.AddRepository(entry); err != nil {
					return err
				}
				opened.tree.Logger().Info("the tree's repositories were changed", "repository", entry.Repository(), "done", tree.TrustAdded)
			}
			return nil
		})
	}
	if err := settle(); err != nil {
		opened.Close()
		return nil, err
	}
	return opened, nil
}

// Intent returns the tree's intent, or nil if it has none: what the
// Treefiles that were applied to it said, as one.
func (o *Orbital) Intent() (*Intent, error) {
	var intent *Intent
	err := o.state(func(state *tree.State) (err error) {
		intent, err = intentIn(state)
		return err
	})
	return intent, err
}

// PlanIntent works out what comes of what is asked of this tree's intent,
// and changes nothing: see [WorkOut]. This is to see what applying would do.
func (o *Orbital) PlanIntent(loader TreefileLoader, asked Asked) (*Outcome, error) {
	intent, err := o.Intent()
	if err != nil {
		return nil, err
	}
	kept, err := o.Properties()
	if err != nil {
		return nil, err
	}
	outcome, err := WorkOut(loader, intent, kept, asked, saidTime(o.clock()))
	if err != nil {
		return nil, err
	}
	for _, name := range outcome.notGiven {
		o.tree.Logger().Warn(notRemembered, "property", name)
	}
	return outcome, nil
}

// RecordIntent makes the tree's intent, and the values it keeps for the
// properties of its Treefiles, be what outcome has: what [Open.WithIntent]
// does, for a tree that was made what is said another way.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) RecordIntent(outcome *Outcome) error {
	return o.change(func(state *tree.State) error {
		if err := state.SetIntent(outcome.Intent.Record()); err != nil {
			return err
		}
		return state.SetConfig(tree.PropertiesNamespace, outcome.Keep)
	})
}

// tell tells the tree what the Treefiles of outcome say it is told, by
// namespace: its intent before was before, or nil.
//
//   - Where the tree is made exactly what its intent says, each namespace
//     the intent says is made exactly what it says, and one that the intent
//     said before and says no more is left with nothing.
//   - Where Treefiles are laid over the intent, what they say is added to
//     each namespace, and is in the place of what was said of the same name.
//
// A namespace that no Treefile says is left as it is.
func (o *Orbital) tell(before *Intent, outcome *Outcome) error {
	return o.state(func(state *tree.State) error {
		if over := outcome.Change.Adding; over != nil {
			for _, namespace := range slices.Sorted(maps.Keys(over.Told)) {
				for _, setting := range over.Told[namespace] {
					if err := state.Set(namespace, setting); err != nil {
						return err
					}
				}
			}
			return nil
		}
		said := outcome.Intent.Said.Told
		for _, namespace := range slices.Sorted(maps.Keys(said)) {
			if err := state.SetConfig(namespace, said[namespace]); err != nil {
				return err
			}
		}
		if before == nil {
			return nil
		}
		for _, namespace := range slices.Sorted(maps.Keys(before.Said.Told)) {
			if _, says := said[namespace]; !says {
				if err := state.SetConfig(namespace, nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ClearIntent leaves the tree with no intent, and with nothing kept for the
// properties of its Treefiles. The tree is otherwise as it was. It reports
// whether it had an intent.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read.
func (o *Orbital) ClearIntent() (bool, error) {
	var had bool
	err := o.change(func(state *tree.State) error {
		recorded, err := state.Intent()
		if err != nil {
			return err
		}
		had = recorded != nil
		if err := state.SetIntent(nil); err != nil {
			return err
		}
		return state.SetConfig(tree.PropertiesNamespace, nil)
	})
	return had, err
}

// ProposeOutcome proposes what outcome is to do to the tree's packages.
// Nothing is refreshed.
//
//   - Where the tree is made exactly what its intent says: that it have
//     exactly the packages its intent lists and what they need. See
//     [ProposeExactly].
//   - Where Treefiles were laid over its intent: that it have the packages
//     they list, each as it is asked for there, with nothing removed for not
//     being listed.
func (o *Orbital) ProposeOutcome(outcome *Outcome) (*Proposal, error) {
	over := outcome.Change.Adding
	if over == nil {
		return o.ProposeTreefile(outcome.Intent.Said)
	}
	if err := over.Validate(); err != nil {
		return nil, err
	}
	targets := make([]InstallTarget, 0, len(over.Packages))
	for _, request := range over.Packages {
		targets = append(targets, Package(request))
	}
	return o.ProposeInstall(targets...)
}
