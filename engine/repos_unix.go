//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// A repository of a tree's trust list: what it has, and changing it.

// Listed is a package a repository lists, for a platform.
type Listed struct {
	Platform orbital.Platform
	Entry    repository.Entry
}

// trustToRead returns a publisher's trust, to read a repository with and not
// to keep: the tree's snapshot where it has not run out, or is all there may
// be, and otherwise looked up.
func trustToRead(t *tree.Tree, remote tree.Remote, publisher opki.Domain, now time.Time) (*opki.DomainTrust, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	held, err := state.Trust(publisher)
	state.Close()
	if err != nil {
		return nil, err
	}
	offline := t.Security() == tree.SecurityOffline
	switch {
	case held != nil && (offline || !now.After(held.ExpiresAt)):
		return held, nil
	case offline:
		return nil, errorf(orbital.CodeNoTrust,
			"no cached trust data for %s, and the tree's security is `offline`", publisher)
	}
	trust, err := tree.LookedUp(remote, publisher, held)
	if err == nil {
		t.Logger().Debug("looked up a publisher's trust", "publisher", publisher.String())
	}
	return trust, err
}

// copy is a copy of a platform's metadata, and where it is.
type copied struct {
	platform orbital.Platform
	kept     string
}

// fresh fetches copies of a repository's metadata as it is now, for of, into
// dir, verified: each platform that has any, and where its copy is. The
// trust they were verified against is returned.
func fresh(t *tree.Tree, remote tree.Remote, entry tree.TrustEntry, of []orbital.Platform, dir string,
	trust *opki.DomainTrust, policy opki.VerifyPolicy) ([]copied, *opki.DomainTrust, error) {
	offline := t.Security() == tree.SecurityOffline
	at, err := t.Located(remote, entry)
	if err != nil {
		return nil, trust, err
	}
	source, err := remote.Source(at)
	if err != nil {
		return nil, trust, err
	}
	publisher, name := entry.Address.Publisher, entry.Address.Name
	opened := repository.New(source, entry.Repository())
	var copies []copied
	for _, platform := range of {
		kept := filepath.Join(dir, publisher.String()+"-"+name.String()+"-"+platform.String()+".db")
		var covered *opki.DomainTrust
		refreshed, err := opened.RefreshCovering(platform, kept, trust, policy,
			func(signers []opki.KeyID) (*opki.DomainTrust, error) {
				if offline {
					return nil, nil
				}
				var err error
				covered, err = tree.Covering(remote, trust, signers)
				return covered, err
			})
		if err != nil {
			return nil, trust, err
		}
		if covered != nil {
			trust = covered
		}
		for _, unverified := range refreshed.Unverified {
			t.Logger().Warn("a repository lists a package that failed verification",
				"repository", entry.Repository(), "package", unverified.ID.String(), "why", unverified.Why.Error())
		}
		if refreshed.State != repository.RefreshAbsent {
			copies = append(copies, copied{platform, kept})
		}
	}
	return copies, trust, nil
}

// entriesOf reads the packages a copy of metadata lists, in channels, or
// with all in any channel.
func entriesOf(kept string, channels []repository.Channel, all bool) ([]repository.Entry, error) {
	metadata, err := repository.OpenMetadataReadOnly(kept)
	if err != nil {
		return nil, err
	}
	defer metadata.Close()
	if all {
		if channels, err = metadata.Channels(); err != nil {
			return nil, err
		}
		// one with no package left in it has no channel, and lists nothing
		if len(channels) == 0 {
			return nil, nil
		}
	}
	return metadata.Entries(channels)
}

// View is which of what a repository has is listed.
type View int

const (
	// Subscribed is what the tree takes from it: the packages its copies of
	// metadata list, for the platforms the tree takes, in the channels of
	// the entry, or in those every repository is read in where they were
	// said: see [tree.Tree.ChannelsOf]. Nothing is fetched.
	Subscribed View = iota
	// All is everything it has: its metadata is fetched for every platform,
	// as it is now, and every package in any channel is listed. The tree's
	// copies are left as they are.
	All
)

// TrustedRepository is a repository of a tree's trust list: what it has, and
// changing it.
//
// It is read where its entry says it is, and changed where the entry says it
// is published to, which is the same place unless the entry says another.
// The tree is read and never changed, so this is had of a tree that was
// opened to read.
type TrustedRepository struct {
	tree   *tree.Tree
	remote tree.Remote
	entry  tree.TrustEntry
	now    time.Time
	// platforms is the platforms what changes it is done to, where they
	// were said: nil is every platform.
	platforms []orbital.Platform
}

// On returns the same repository, with what changes it done to platforms
// only, and not to every platform that has what the change is about:
// yanking, the channels of a package, pruning and repairing.
func (r *TrustedRepository) On(platforms ...orbital.Platform) *TrustedRepository {
	on := *r
	on.platforms = append([]orbital.Platform{}, platforms...)
	return &on
}

// Pruning returns the same repository, pruned to count versions and not to
// as many as its entry says, when it is published to and when it is pruned.
// 0 is to prune nothing.
func (r *TrustedRepository) Pruning(count uint32) *TrustedRepository {
	pruning := *r
	pruning.entry.Prune = count
	return &pruning
}

// trustedRepository returns the repository name of the tree's trust list. It
// fails with [orbital.CodeNoSuchRepository] where the trust list has none of
// the name.
func trustedRepository(t *tree.Tree, remote tree.Remote, name repository.RepositoryName, now time.Time) (*TrustedRepository, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	entry, err := state.Repository(name)
	state.Close()
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, errorf(orbital.CodeNoSuchRepository, "repository %s not found", name)
	}
	return &TrustedRepository{tree: t, remote: remote, entry: *entry, now: now}, nil
}

// Name returns which repository it is.
func (r *TrustedRepository) Name() repository.RepositoryName { return r.entry.Repository() }

// Entry returns its entry in the trust list, as it was when this was had.
func (r *TrustedRepository) Entry() tree.TrustEntry { return r.entry }

// published returns what changes the repository, where it is published to:
// where its entry says it is published, or else where it is, which of one
// that was added by its short name is where it is found now.
func (r *TrustedRepository) published() (repository.Operations, error) {
	if r.entry.Publish != nil {
		return tree.Operations(r.remote, r.entry)
	}
	entry, err := r.tree.Located(r.remote, r.entry)
	if err != nil {
		return nil, err
	}
	return tree.Operations(r.remote, entry)
}

// Contents returns what it has, in the order of the platforms, and then as
// the metadata lists them. For [All], it fails as looking up the publisher's
// trust and reading the repository do.
func (r *TrustedRepository) Contents(view View) ([]Listed, error) {
	t, entry := r.tree, r.entry
	publisher := entry.Address.Publisher
	listed := []Listed{}
	if view == Subscribed {
		for _, platform := range t.Config().Platform.Accepts() {
			kept := t.MetadataPath(entry.Repository(), platform)
			if !isFile(kept) {
				continue
			}
			entries, err := entriesOf(kept, t.ChannelsOf(entry), false)
			if err != nil {
				return nil, err
			}
			for _, one := range entries {
				listed = append(listed, Listed{Platform: platform, Entry: one})
			}
		}
		return listed, nil
	}
	dir, err := os.MkdirTemp("", "orbital-*")
	if err != nil {
		return nil, ioAt(os.TempDir(), err)
	}
	defer os.RemoveAll(dir)
	trust, err := trustToRead(t, r.remote, publisher, r.now)
	if err != nil {
		return nil, err
	}
	copies, _, err := fresh(t, r.remote, entry, repository.Platforms(), dir, trust, t.VerifyPolicy(r.now))
	if err != nil {
		return nil, err
	}
	for _, one := range copies {
		entries, err := entriesOf(one.kept, nil, true)
		if err != nil {
			return nil, err
		}
		for _, found := range entries {
			listed = append(listed, Listed{Platform: one.platform, Entry: found})
		}
	}
	return listed, nil
}

// Init makes it, in a store that has nothing in it: see
// [repository.Repository.Init].
func (r *TrustedRepository) Init() error {
	opened, err := r.published()
	if err == nil {
		err = opened.Init()
	}
	if err == nil {
		r.tree.Logger().Info("created a repository", "repository", r.Name().String())
	}
	return err
}

// Reset empties it: everything in it is deleted. See
// [repository.Repository.Reset].
func (r *TrustedRepository) Reset() error {
	opened, err := r.published()
	if err == nil {
		err = opened.Reset()
	}
	if err == nil {
		r.tree.Logger().Info("emptied a repository", "repository", r.Name().String())
	}
	return err
}

// Publish publishes archives to it, in channels, and prunes it to as many
// versions as its entry says: see [repository.Repository.Publish].
func (r *TrustedRepository) Publish(archives []string, channels ...repository.Channel) ([]repository.Published, error) {
	opened, err := r.published()
	if err != nil {
		return nil, err
	}
	published, err := opened.Publish(archives, channels, r.entry.Prune)
	for _, one := range published {
		r.tree.Logger().Info("published to a repository", "repository", r.Name().String(),
			"platform", one.Platform.String(), "added", len(one.Added), "had", len(one.Had), "pruned", len(one.Removed))
	}
	return published, err
}

// changed does one thing to the repository where it is published to, and
// logs it.
func (r *TrustedRepository) changed(what string, id orbital.ID, change func(repository.Operations) ([]repository.Changed, error)) ([]repository.Changed, error) {
	opened, err := r.published()
	if err != nil {
		return nil, err
	}
	changed, err := change(opened)
	if err == nil {
		r.tree.Logger().Info(what, "repository", r.Name().String(), "package", id.String())
	}
	return changed, err
}

// Yank yanks a package from it, for every platform that has it.
func (r *TrustedRepository) Yank(id orbital.ID) ([]repository.Changed, error) {
	return r.changed("yanked a package", id, func(opened repository.Operations) ([]repository.Changed, error) {
		return opened.Yank(id, r.platforms)
	})
}

// AddToChannel puts a package of it in a channel, for every platform that
// has it.
func (r *TrustedRepository) AddToChannel(id orbital.ID, channel repository.Channel) ([]repository.Changed, error) {
	return r.changed("added a package to a channel", id, func(opened repository.Operations) ([]repository.Changed, error) {
		return opened.AddToChannel(id, channel, r.platforms)
	})
}

// RemoveFromChannel takes a package of it from a channel, for every platform
// that has it. One that is taken from its last channel is removed.
func (r *TrustedRepository) RemoveFromChannel(id orbital.ID, channel repository.Channel) ([]repository.Changed, error) {
	return r.changed("removed a package from a channel", id, func(opened repository.Operations) ([]repository.Changed, error) {
		return opened.RemoveFromChannel(id, channel, r.platforms)
	})
}

// Prune prunes every platform of it to as many versions as its entry says.
func (r *TrustedRepository) Prune() ([]repository.Changed, error) {
	opened, err := r.published()
	if err != nil {
		return nil, err
	}
	return opened.Prune(r.entry.Prune, r.platforms)
}

// Check compares a platform's archives with its metadata, and changes
// nothing: see [repository.Repository.Check].
func (r *TrustedRepository) Check(platform orbital.Platform) (*repository.Check, error) {
	opened, err := r.published()
	if err != nil {
		return nil, err
	}
	return opened.Check(platform)
}

// Repair makes its metadata say what there is: see
// [repository.Repository.Repair].
func (r *TrustedRepository) Repair() ([]repository.Changed, error) {
	opened, err := r.published()
	if err != nil {
		return nil, err
	}
	return opened.Repair(r.platforms)
}

// GC deletes the archives of a platform that nothing lists and that were
// last written before before: see [repository.Repository.GC].
func (r *TrustedRepository) GC(platform orbital.Platform, before time.Time) ([]ostore.ObjectKey, error) {
	opened, err := r.published()
	if err != nil {
		return nil, err
	}
	return opened.GC(platform, before)
}
