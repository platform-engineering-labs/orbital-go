package tree

import (
	"errors"
	"io/fs"
	"os"
	"sync"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// Where a repository that was added by its short name is: found again by
// its publisher's records each time the tree is opened and reaches it.

// RepositoryLookup is what a [TrustLookup] also is where it looks up where
// a publisher's repositories are. This is how a repository that was added
// by its short name, publisher/reponame, is found.
type RepositoryLookup interface {
	// Repositories returns the records a publisher has of where its
	// repositories are, looked up now: one for each repository, with its
	// name and its URI. A publisher that has none gives none.
	Repositories(publisher opki.Domain) ([]opki.Repo, error)
}

// Repositories returns what the trust lookup of a [Provided] finds of where
// a publisher's repositories are, where it is a [RepositoryLookup].
func (p Provided) Repositories(publisher opki.Domain) ([]opki.Repo, error) {
	return repositoriesOf(p.TrustLookup, publisher)
}

// repositoriesOf returns the records a publisher has of where its
// repositories are, by what looks up trust. What does not say how fails
// with [orbital.CodeInvalidRequest]: it looks up trust and nothing else, and
// a repository is not found by its short name through it.
func repositoriesOf(lookup any, publisher opki.Domain) ([]opki.Repo, error) {
	if finds, is := lookup.(RepositoryLookup); is {
		return finds.Repositories(publisher)
	}
	return nil, errorf(orbital.CodeInvalidRequest,
		"the repositories of %s: what looks up trust for this tree does not look up where a publisher's "+
			"repositories are: a repository is found by its short name through one that does, or is given by its address",
		publisher)
}

// RepositoryRecords returns the records a publisher has of where its
// repositories are, looked up now through what reaches outside a tree. It
// fails with [orbital.CodeTrustLookup] where they could not be looked up,
// and with [orbital.CodeInvalidRequest] where what reaches outside does not
// look them up.
func RepositoryRecords(remote Remote, publisher opki.Domain) ([]opki.Repo, error) {
	found, err := repositoriesOf(remote, publisher)
	if errors.Is(err, orbital.CodeInvalidRequest) {
		// nothing was looked up: there is nothing to look up with
		return nil, err
	}
	if err != nil {
		return nil, lookupFailed(publisher, "its repository records could not be looked up: "+err.Error())
	}
	return found, nil
}

// SetRepositoryRecords gives the tree records that were looked up before
// there was a tree, so that it does not look them up again while it is
// open.
func (t *Tree) SetRepositoryRecords(records map[opki.Domain][]opki.Repo) {
	t.located.mu.Lock()
	defer t.located.mu.Unlock()
	if t.located.records == nil {
		t.located.records = map[opki.Domain][]opki.Repo{}
	}
	for publisher, found := range records {
		t.located.records[publisher] = found
	}
}

// located is what was found while a tree is open: a publisher's records are
// looked up once, and a repository is found once.
type located struct {
	mu      sync.Mutex
	records map[opki.Domain][]opki.Repo
	found   map[repository.RepositoryName]repository.Address
}

// Resolve returns where the repository named is, by the records its
// publisher has, looked up now: once for a publisher while the tree is
// open. Nothing of the tree is read or changed, and its security is not
// asked: this is what adds a repository by its short name.
//
// It fails with [orbital.CodeTrustLookup] where the records could not be
// looked up, with [orbital.CodeInvalidRequest] where what reaches outside
// the tree does not look them up, with [orbital.CodeNoSuchRepository] where
// the publisher has no record of that name, and with
// [orbital.CodeInvalidRepository] where its record is no address, or is the
// address of another repository.
func (t *Tree) Resolve(remote Remote, named repository.RepositoryName) (repository.Address, error) {
	t.located.mu.Lock()
	defer t.located.mu.Unlock()
	return t.resolve(remote, named)
}

func (t *Tree) resolve(remote Remote, named repository.RepositoryName) (repository.Address, error) {
	publisher := named.Publisher
	records, looked := t.located.records[publisher]
	if !looked {
		found, err := RepositoryRecords(remote, publisher)
		if err != nil {
			return repository.Address{}, err
		}
		t.Logger().Debug("fetched the repository records of a publisher", "publisher", publisher.String())
		if t.located.records == nil {
			t.located.records = map[opki.Domain][]opki.Repo{}
		}
		t.located.records[publisher] = found
		records = found
	}
	return repository.Find(named, records)
}

// Located returns the entry of a repository with where the repository is
// now, to open its store by.
//
//   - One that was added by its address is where its entry says, and
//     nothing is looked up.
//   - One that was added by its short name is where its publisher's records
//     say, looked up as [Tree.Resolve] does it, once while the tree is
//     open. Where the security is offline nothing is looked up, and it is
//     where it was last found, which is what its entry has.
//   - One that has moved, which is where the entry does not say, is said to
//     have: [EventMoved], and a warning in the log. A tree that was opened
//     to change it then keeps the new address in the entry and forgets
//     which version of the repository's metadata its copies are, so that
//     the metadata is read whole from the new place. A tree that was opened
//     to read keeps nothing, and the next that is opened to change it does.
//
// It fails as [Tree.Resolve] does, and the entry stays as it was.
func (t *Tree) Located(remote Remote, entry TrustEntry) (TrustEntry, error) {
	if !entry.Shorthand || t.Security() == SecurityOffline {
		return entry, nil
	}
	t.located.mu.Lock()
	defer t.located.mu.Unlock()
	named := entry.Repository()
	address, known := t.located.found[named]
	if !known {
		var err error
		if address, err = t.resolve(remote, named); err != nil {
			return entry, err
		}
		if address != entry.Address {
			if err := t.moved(named, entry.Address, address); err != nil {
				return entry, err
			}
		}
		if t.located.found == nil {
			t.located.found = map[repository.RepositoryName]repository.Address{}
		}
		t.located.found[named] = address
	}
	entry.Address = address
	return entry, nil
}

// moved says that a repository has moved, and keeps where it is now.
func (t *Tree) moved(named repository.RepositoryName, from, to repository.Address) error {
	t.Logger().Warn("repository has moved", "repository", named.String(), "now at", to.URI, "was at", from.URI)
	t.Report(Event{Kind: EventMoved, Repository: named, From: from, To: to})
	if t.access != Writable {
		return nil
	}
	// what the copies of its metadata are versions of is the old place's to
	// say: without it they are read whole
	for _, platform := range t.config.Platform.Accepts() {
		tag := t.MetadataPath(named, platform) + ".tag"
		if err := os.Remove(tag); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return ioAt(tag, err)
		}
	}
	state, err := t.State()
	if err != nil {
		return err
	}
	defer state.Close()
	return state.moveRepository(named, to)
}
