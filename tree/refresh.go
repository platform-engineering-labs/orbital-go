package tree

import (
	"math"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// Refreshing a tree: bringing its publishers' trust snapshots and the copies
// of its repositories' metadata up to date.

// Remote is what is outside a tree, which a refresh reaches: the publishers'
// trust, and the repositories. Whoever refreshes a tree says how each is
// reached.
type Remote interface {
	// Trust returns the trust of a publisher, looked up now.
	Trust(publisher opki.Domain) (*opki.DomainTrust, error)
	// Source returns the store that the repository of a trust list entry is
	// in, to read.
	Source(entry TrustEntry) (repository.Source, error)
}

// PlatformRefreshed is what refreshing a repository gave for one platform.
type PlatformRefreshed struct {
	Platform orbital.Platform
	*repository.Refreshed
}

// Refreshed is what refreshing one repository of the trust list gave.
type Refreshed struct {
	// Repository is the repository, as publisher/reponame.
	Repository string
	// Platforms is what it gave for each platform the tree takes packages
	// of, in the order the tree takes them. It is nil when Err is set.
	Platforms []PlatformRefreshed
	// Err is why it could not be refreshed, or nil.
	Err error
}

// Snapshot is the trust snapshot a tree has for a publisher.
type Snapshot struct {
	Trust *opki.DomainTrust
	// Stale is whether it has run out: a refresh would fetch another.
	Stale bool
}

// Snapshot returns the trust snapshot the tree has for a publisher, or nil,
// and whether it has run out at now. Nothing is looked up.
func (t *Tree) Snapshot(publisher opki.Domain, now time.Time) (*Snapshot, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	trust, err := state.Trust(publisher)
	if err != nil || trust == nil {
		return nil, err
	}
	return &Snapshot{Trust: trust, Stale: now.After(trust.ExpiresAt)}, nil
}

// VerifyPolicy returns how headers are verified in this tree at now: against
// a snapshot that has not run out, or where the security is offline, against
// the one the tree has, however old it is.
func (t *Tree) VerifyPolicy(now time.Time) opki.VerifyPolicy {
	policy := opki.PolicyAt(now)
	if t.config.Security == SecurityOffline {
		policy.MaxTrustAge = time.Duration(math.MaxInt64)
	}
	return policy
}

// FreshTrust returns the trust to verify a publisher's packages against: the
// tree's snapshot, looked up again and kept if it has run out and the tree's
// security is default. It fails as one repository of [Tree.Refresh] does.
func (t *Tree) FreshTrust(remote Remote, publisher opki.Domain, now time.Time) (*opki.DomainTrust, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	return t.trustOf(state, remote, publisher, now)
}

// trustOf returns the trust to verify a publisher's packages against,
// fetched again if the tree's has run out and its security is default.
func (t *Tree) trustOf(state *State, remote Remote, publisher opki.Domain, now time.Time) (*opki.DomainTrust, error) {
	held, err := state.Trust(publisher)
	if err != nil {
		return nil, err
	}
	if t.config.Security == SecurityOffline {
		if held == nil {
			return nil, errorf(orbital.CodeNoTrust,
				"the tree has no trust snapshot of %s, and its security is `offline`: one is fetched by a refresh with the security `default`", publisher)
		}
		return held, nil
	}
	if held != nil && !now.After(held.ExpiresAt) {
		return held, nil
	}
	lookup := func(why string) error {
		return errorf(orbital.CodeTrustLookup,
			"the trust of %s could not be looked up: %s. A tree whose security is `offline` uses the snapshot it has", publisher, why)
	}
	fetched, err := remote.Trust(publisher)
	if err != nil {
		return nil, lookup(err.Error())
	}
	if fetched.Domain != publisher {
		return nil, lookup("what was found is the trust of " + fetched.Domain.String())
	}
	if err := state.SetTrust(fetched); err != nil {
		return nil, err
	}
	return fetched, nil
}

func (t *Tree) refreshOne(remote Remote, entry TrustEntry, trust *opki.DomainTrust, policy opki.VerifyPolicy) ([]PlatformRefreshed, error) {
	publisher, name := entry.Address.Publisher, entry.Address.Name
	source, err := remote.Source(entry)
	if err != nil {
		return nil, err
	}
	repo := repository.New(source, publisher, name)
	var platforms []PlatformRefreshed
	for _, platform := range t.config.Platform.Accepts() {
		refreshed, err := repo.Refresh(platform, t.MetadataPath(publisher, name, platform), trust, policy)
		if err != nil {
			return nil, err
		}
		platforms = append(platforms, PlatformRefreshed{platform, refreshed})
	}
	return platforms, nil
}

// Refresh refreshes the tree: for each repository of the trust list that is
// used, in the order they come, it brings the publisher's trust snapshot and
// the copies of the repository's metadata up to date.
//
//   - The trust. Where the security is default, a snapshot that has run out
//     at now, or that the tree does not have, is looked up again and kept.
//     Where it is offline, nothing is looked up, and the snapshot the tree
//     has is used however old it is.
//   - The metadata, for each platform the tree takes packages of, as
//     [repository.Repository.Refresh] does it, into the tree's cache.
//
// A repository that cannot be refreshed does not stop the others: what each
// gave, or why it failed, is returned, in the order of the trust list. A
// publisher whose trust could not be had is tried again for the next of its
// repositories.
//
// A refresh is not a transaction, and can be done while one is open.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read, and
// as reading the trust list does. One repository fails with
// [orbital.CodeNoTrust] where the security is offline and the tree has no
// snapshot of the publisher, with [orbital.CodeTrustLookup] where the trust
// could not be looked up, and as [Remote] and
// [repository.Repository.Refresh] do.
func (t *Tree) Refresh(remote Remote, now time.Time) ([]Refreshed, error) {
	if err := t.writable(); err != nil {
		return nil, err
	}
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	entries, err := state.Repositories()
	if err != nil {
		return nil, err
	}
	policy := t.VerifyPolicy(now)
	trusts := map[opki.Domain]*opki.DomainTrust{}
	var all []Refreshed
	for _, entry := range entries {
		if !entry.Enabled {
			continue
		}
		publisher := entry.Address.Publisher
		one := Refreshed{Repository: entry.Repository()}
		trust := trusts[publisher]
		if trust == nil {
			trust, one.Err = t.trustOf(state, remote, publisher, now)
		}
		if one.Err == nil {
			trusts[publisher] = trust
			one.Platforms, one.Err = t.refreshOne(remote, entry, trust, policy)
		}
		all = append(all, one)
	}
	return all, nil
}
