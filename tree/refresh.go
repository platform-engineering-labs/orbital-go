package tree

import (
	"errors"
	"io"
	"log/slog"
	"math"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// Refreshing a tree: bringing its publishers' trust snapshots and the copies
// of its repositories' metadata up to date.

// TrustLookup is what looks up a publisher's trust. A publisher's roots are
// found by its name. The certificate of a key that signs, and of the key
// that issued that one, are found by the key, which a signature names.
type TrustLookup interface {
	// Trust returns the trust of a publisher, looked up now: its roots, and
	// everything held, the snapshot there is of it or nil, has, looked up
	// again. What is no longer published is not in what is returned.
	Trust(publisher opki.Domain, held *opki.DomainTrust) (*opki.DomainTrust, error)
	// Chain returns the certificates from the key signer of a publisher up
	// to its root, looked up now. It fails with opki's
	// certificate-not-found where the publisher has no certificate for the
	// key: that is not a failure to look it up.
	Chain(publisher opki.Domain, signer opki.KeyID) (*opki.DomainTrust, error)
}

// Backends is what opens the stores that repositories are in.
type Backends interface {
	// Source returns the store that the repository of a trust list entry is
	// in, to read.
	Source(entry TrustEntry) (ostore.Source, error)
	// Store returns the store that the repository of a trust list entry is
	// published to, to change: where the entry says it publishes, or where
	// it is.
	Store(entry TrustEntry) (ostore.Store, error)
}

// Operator is what a [Backends] also is where a repository of its is not
// in a store, as one behind a server is not: it says what changes the
// repository and keeps it in order itself, and has no store to give.
type Operator interface {
	// Operations returns what changes the repository of a trust list entry
	// and keeps it in order, as operations.
	Operations(entry TrustEntry) (repository.Operations, error)
}

// Operations returns what changes the repository of a trust list entry and
// keeps it in order, as operations: what backends says, where it is an
// [Operator], and otherwise the repository in the store it is published to.
func Operations(backends Backends, entry TrustEntry) (repository.Operations, error) {
	if operator, is := backends.(Operator); is {
		return operator.Operations(entry)
	}
	store, err := backends.Store(entry)
	if err != nil {
		return nil, err
	}
	return repository.New(store, entry.Repository()), nil
}

// Fetcher is what fetches a file that is in no repository, by where it is.
type Fetcher interface {
	// Fetch writes the file at a URL to to: a package that was given by
	// where it is.
	Fetch(url string, to io.Writer) error
}

// Remote is what reaches outside a tree: all three of what looks up trust,
// what opens the stores of repositories, and what fetches a file by its URL.
// Whatever is all three is this, and [Provided] makes one of three that are
// apart, so that a program can give its own of one and keep the standard
// ones of the rest.
type Remote interface {
	TrustLookup
	Backends
	Fetcher
}

// Provided is what reaches outside a tree, put together from three that are
// apart.
type Provided struct {
	TrustLookup
	Backends
	Fetcher
}

// Operations returns what its backends say changes the repository: see
// [Operations].
func (p Provided) Operations(entry TrustEntry) (repository.Operations, error) {
	return Operations(p.Backends, entry)
}

// hasChain reports whether a trust has the certificates from a key that
// signs up to a root.
func hasChain(trust *opki.DomainTrust, signer opki.KeyID) bool {
	leaf := trust.Cert(signer)
	if leaf == nil {
		return false
	}
	issuer := trust.Cert(leaf.IssuerKeyID())
	return issuer != nil && trust.Cert(issuer.IssuerKeyID()) != nil
}

// Covering returns a trust that has the certificates of more of signers
// than trust has, looked up, or nil where there is nothing to add: trust has
// them all, or the publisher has none for those it lacks. Nothing is kept.
func Covering(remote Remote, trust *opki.DomainTrust, signers []opki.KeyID) (*opki.DomainTrust, error) {
	return covering(nil, remote, trust, signers)
}

func covering(logger *slog.Logger, remote Remote, trust *opki.DomainTrust, signers []opki.KeyID) (*opki.DomainTrust, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	more, added := trust.Clone(), false
	for _, signer := range signers {
		if hasChain(more, signer) {
			continue
		}
		chain, err := remote.Chain(trust.Domain, signer)
		if err != nil {
			// the publisher has no such key: what it signed does not verify
			if errors.Is(err, opki.CodeCertificateNotFound) || orbital.CodeOf(err) == string(opki.CodeCertificateNotFound) {
				logger.Debug("publisher has no certificate for key", "publisher", trust.Domain.String(), "key", signer.String())
				continue
			}
			return nil, lookupFailed(trust.Domain, err.Error())
		}
		if err := more.Merge(chain); err != nil {
			return nil, lookupFailed(trust.Domain, err.Error())
		}
		logger.Debug("fetched the certificate chain for key", "publisher", trust.Domain.String(), "key", signer.String())
		added = true
	}
	if !added {
		return nil, nil
	}
	return more, nil
}

// LookedUp returns a publisher's trust, looked up now and not kept: all of
// what held has looked up again, or with nil the roots alone.
func LookedUp(remote Remote, publisher opki.Domain, held *opki.DomainTrust) (*opki.DomainTrust, error) {
	fetched, err := remote.Trust(publisher, held)
	if err != nil {
		return nil, lookupFailed(publisher, err.Error())
	}
	if fetched.Domain != publisher {
		return nil, lookupFailed(publisher, "received trust data for "+fetched.Domain.String()+" instead")
	}
	return fetched, nil
}

func lookupFailed(publisher opki.Domain, why string) error {
	return errorf(orbital.CodeTrustLookup,
		"failed to look up trust data for %s: %s", publisher, why)
}

// Cover returns a trust that has the certificates of more of signers than
// trust has, looked up and kept, or nil where there is nothing to add: trust
// has them all, the publisher has none for those it lacks, or the tree's
// security is offline, which looks nothing up. It fails with
// [orbital.CodeTrustLookup] where a lookup fails.
func (t *Tree) Cover(remote Remote, trust *opki.DomainTrust, signers []opki.KeyID) (*opki.DomainTrust, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	return t.cover(state, remote, trust, signers)
}

func (t *Tree) cover(state *State, remote Remote, trust *opki.DomainTrust, signers []opki.KeyID) (*opki.DomainTrust, error) {
	if t.Security() == SecurityOffline {
		return nil, nil
	}
	more, err := covering(t.Logger(), remote, trust, signers)
	if err != nil || more == nil {
		return nil, err
	}
	if err := state.SetTrust(more); err != nil {
		return nil, err
	}
	return more, nil
}

// PlatformRefreshed is what refreshing a repository gave for one platform.
type PlatformRefreshed struct {
	Platform orbital.Platform
	*repository.PlatformRefresh
}

// RepositoryRefresh is what refreshing one repository of the trust list
// gave.
type RepositoryRefresh struct {
	// Repository is which repository.
	Repository repository.RepositoryName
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
	if t.Security() == SecurityOffline {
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
	if t.Security() == SecurityOffline {
		if held == nil {
			return nil, errorf(orbital.CodeNoTrust,
				"no cached trust data for %s, and the tree's security is `offline`", publisher)
		}
		return held, nil
	}
	if held != nil && !now.After(held.ExpiresAt) {
		return held, nil
	}
	lookup := func(why string) error { return lookupFailed(publisher, why) }
	fetched, err := remote.Trust(publisher, held)
	if err != nil {
		return nil, lookup(err.Error())
	}
	if fetched.Domain != publisher {
		return nil, lookup("received trust data for " + fetched.Domain.String() + " instead")
	}
	if err := state.SetTrust(fetched); err != nil {
		return nil, err
	}
	return fetched, nil
}

// refreshOne refreshes the copies of one repository's metadata, and returns
// with them the trust they were verified against.
func (t *Tree) refreshOne(state *State, remote Remote, entry TrustEntry, trust *opki.DomainTrust,
	policy opki.VerifyPolicy) ([]PlatformRefreshed, *opki.DomainTrust, error) {
	source, err := remote.Source(entry)
	if err != nil {
		return nil, trust, err
	}
	repo := repository.New(source, entry.Repository())
	var platforms []PlatformRefreshed
	for _, platform := range t.config.Platform.Accepts() {
		kept := t.MetadataPath(entry.Repository(), platform)
		refreshed, err := repo.RefreshCovering(platform, kept, trust, policy, func(signers []opki.KeyID) (*opki.DomainTrust, error) {
			more, err := t.cover(state, remote, trust, signers)
			if more != nil {
				trust = more
			}
			return more, err
		})
		if err != nil {
			return nil, trust, err
		}
		platforms = append(platforms, PlatformRefreshed{platform, refreshed})
	}
	return platforms, trust, nil
}

// Refresh refreshes the tree: for each repository of the trust list that is
// used, in the order they come, it brings the publisher's trust snapshot and
// the copies of the repository's metadata up to date.
//
//   - The trust. Where the security is default, a snapshot that has run out
//     at now, or that the tree does not have, is looked up again and kept.
//     Where it is offline, nothing is looked up, and the snapshot the tree
//     has is used however old it is.
//   - Where it is. A repository that was added by its short name is found
//     again by its publisher's records, as [Tree.Located] does it, and one
//     that has moved is read whole from where it is now.
//   - The signers. Before what a repository lists is verified, the
//     certificates of the keys that signed it, which the snapshot does not
//     have, are looked up and kept with it.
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
// could not be looked up, or the records of where a repository is, with
// [orbital.CodeNoSuchRepository] and [orbital.CodeInvalidRepository] where
// the publisher's records no longer say where a repository that was added by
// its short name is, and as [Remote] and
// [repository.Repository.Refresh] do.
func (t *Tree) Refresh(remote Remote, now time.Time) (*RefreshReport, error) {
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
	var all []RepositoryRefresh
	for _, entry := range entries {
		if !entry.Enabled {
			continue
		}
		publisher := entry.Address.Publisher
		one := RepositoryRefresh{Repository: entry.Repository()}
		t.Report(Event{Kind: EventRefreshing, Repository: one.Repository})
		trust := trusts[publisher]
		if trust == nil {
			trust, one.Err = t.trustOf(state, remote, publisher, now)
		}
		if one.Err == nil {
			trusts[publisher] = trust
			// where it is now, before anything is read from there
			entry, one.Err = t.Located(remote, entry)
		}
		if one.Err == nil {
			one.Platforms, trust, one.Err = t.refreshOne(state, remote, entry, trust, policy)
			trusts[publisher] = trust
		}
		if one.Err != nil {
			t.Logger().Warn("failed to refresh repository", "repository", one.Repository, "error", one.Err.Error())
		}
		for _, platform := range one.Platforms {
			t.Logger().Debug("refreshed repository", "repository", one.Repository,
				"platform", platform.Platform.String(), "state", platform.State,
				"left out", len(platform.Unverified))
			for _, unverified := range platform.Unverified {
				t.Logger().Warn("repository lists a package that failed verification",
					"repository", one.Repository, "package", unverified.ID.String(), "why", unverified.Why.Error())
			}
		}
		t.Report(Event{Kind: EventRefreshed, Repository: one.Repository, Refreshed: &one})
		all = append(all, one)
	}
	return &RefreshReport{Repositories: all}, nil
}

// RefreshReport is what refreshing a tree gave: what each repository of the
// trust list that is used gave, in the order they come. A repository that
// could not be refreshed does not stop the others, so a refresh that returns
// may not be whole: [RefreshReport.IsComplete] says whether it is.
type RefreshReport struct {
	// Repositories is what each repository gave, in the order they come.
	Repositories []RepositoryRefresh
}

// Failure is a repository that could not be refreshed, and why.
type Failure struct {
	Repository repository.RepositoryName
	Err        error
}

// Failures returns the repositories that could not be refreshed, each with
// why, in the order they come.
func (r *RefreshReport) Failures() []Failure {
	var failures []Failure
	for _, one := range r.Repositories {
		if one.Err != nil {
			failures = append(failures, Failure{Repository: one.Repository, Err: one.Err})
		}
	}
	return failures
}

// LeftOut is a package that a repository lists and that did not verify.
type LeftOut struct {
	Repository repository.RepositoryName
	repository.Unverified
}

// Unverified returns the packages that repositories list and that did not
// verify, each with the repository that lists it. They are left out of what
// the tree has to install.
func (r *RefreshReport) Unverified() []LeftOut {
	var left []LeftOut
	for _, one := range r.Repositories {
		for _, platform := range one.Platforms {
			for _, unverified := range platform.Unverified {
				left = append(left, LeftOut{Repository: one.Repository, Unverified: unverified})
			}
		}
	}
	return left
}

// IsComplete reports whether every repository was refreshed.
func (r *RefreshReport) IsComplete() bool { return len(r.Failures()) == 0 }
