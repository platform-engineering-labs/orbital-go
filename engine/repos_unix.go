//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// A repository of a tree's trust list, by its name: what it has, and
// changing it. Publishing reads the trust list and changes nothing of the
// tree, so it is done on a tree that was opened to read.

// RepositoryNamed returns the trust list entry of the repository named, as
// publisher/reponame.
//
// It fails with [orbital.CodeNoSuchRepository] where the trust list has
// none of the name, and with [orbital.CodeInvalidRepository] for what is not
// a publisher and a repository's name.
func RepositoryNamed(t *tree.Tree, named string) (*tree.TrustEntry, error) {
	bad := errorf(orbital.CodeInvalidRepository, "%q is not a repository's name: it is publisher/reponame", named)
	before, after, has := strings.Cut(named, "/")
	if !has {
		return nil, bad
	}
	publisher, err := opki.ParseDomain(before)
	if err != nil {
		return nil, bad
	}
	name, err := orbital.ParseName(after)
	if err != nil {
		return nil, bad
	}
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	entries, err := state.Repositories()
	state.Close()
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Address.Name == name && entry.Address.Publisher == publisher {
			return &entry, nil
		}
	}
	return nil, errorf(orbital.CodeNoSuchRepository, "there is no repository %s", named)
}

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
	offline := t.Config().Security == tree.SecurityOffline
	switch {
	case held != nil && (offline || !now.After(held.ExpiresAt)):
		return held, nil
	case offline:
		return nil, errorf(orbital.CodeNoTrust,
			"the tree has no trust snapshot of %s, and its security is `offline`", publisher)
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
	offline := t.Config().Security == tree.SecurityOffline
	source, err := remote.Source(entry)
	if err != nil {
		return nil, trust, err
	}
	publisher, name := entry.Address.Publisher, entry.Address.Name
	opened := repository.New(source, publisher, name)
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
			t.Logger().Warn("a repository lists a package that does not verify",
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
	}
	return metadata.Entries(channels)
}

// RepositoryContents returns what a repository of the trust list has.
//
//   - Without all, what the tree takes from it: the packages its copies of
//     metadata list, for the platforms the tree takes, in the channels of
//     the entry. Nothing is fetched.
//   - With all, everything it has: its metadata is fetched for every
//     platform, as it is now, and every package in any channel is listed.
//     The tree's copies are left as they are.
//
// They are in the order of the platforms, and then as the metadata lists
// them. With all, it fails as looking up the publisher's trust and reading
// the repository do.
func RepositoryContents(t *tree.Tree, remote tree.Remote, entry tree.TrustEntry, all bool, now time.Time) ([]Listed, error) {
	publisher, name := entry.Address.Publisher, entry.Address.Name
	listed := []Listed{}
	if !all {
		for _, platform := range t.Config().Platform.Accepts() {
			kept := t.MetadataPath(publisher, name, platform)
			if !isFile(kept) {
				continue
			}
			entries, err := entriesOf(kept, entry.Channels, false)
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
	trust, err := trustToRead(t, remote, publisher, now)
	if err != nil {
		return nil, err
	}
	copies, _, err := fresh(t, remote, entry, repository.Platforms(), dir, trust, t.VerifyPolicy(now))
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

// storeOf opens the repository of a trust list entry where it is published
// to.
func storeOf(remote tree.Remote, entry tree.TrustEntry) (*repository.Repository, error) {
	store, err := remote.Store(entry)
	if err != nil {
		return nil, err
	}
	return repository.New(store, entry.Address.Publisher, entry.Address.Name), nil
}

// InitRepository makes the repository of a trust list entry, where it is
// published to. It fails as [tree.Remote] does to give the store, and as
// [repository.Repository.Init] does.
func InitRepository(remote tree.Remote, entry tree.TrustEntry) error {
	opened, err := storeOf(remote, entry)
	if err != nil {
		return err
	}
	return opened.Init()
}

// ResetRepository empties the repository of a trust list entry, where it is
// published to: everything in it is deleted. A store that has no repository
// is left as it is.
func ResetRepository(remote tree.Remote, entry tree.TrustEntry) error {
	opened, err := storeOf(remote, entry)
	if err != nil {
		return err
	}
	return opened.Reset()
}

// Publish publishes archives to the repository of a trust list entry, in
// channels, and prunes it to as many versions as the entry says. It fails as
// [tree.Remote] does to give the store, and as
// [repository.Repository.Publish] does.
func Publish(remote tree.Remote, entry tree.TrustEntry, archives []string, channels []repository.Channel) ([]repository.Published, error) {
	opened, err := storeOf(remote, entry)
	if err != nil {
		return nil, err
	}
	return opened.Publish(archives, channels, entry.Prune)
}

// Yank yanks a package from the repository of a trust list entry, for every
// platform that has it.
func Yank(remote tree.Remote, entry tree.TrustEntry, id orbital.ID) ([]repository.Changed, error) {
	opened, err := storeOf(remote, entry)
	if err != nil {
		return nil, err
	}
	return opened.Yank(id, nil)
}

// SetChannel puts a package of the repository of a trust list entry in a
// channel, or with add false takes it from one, for every platform that has
// it.
func SetChannel(remote tree.Remote, entry tree.TrustEntry, id orbital.ID, channel repository.Channel, add bool) ([]repository.Changed, error) {
	opened, err := storeOf(remote, entry)
	if err != nil {
		return nil, err
	}
	if add {
		return opened.AddToChannel(id, channel, nil)
	}
	return opened.RemoveFromChannel(id, channel, nil)
}
