package tree

import (
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// Saying what is being done to a tree, while it is done.
//
// Whoever opened a tree may give it something that listens. What refreshes
// the tree, gets packages for it and does a transaction on it says each
// thing as it happens. What listens only hears: it cannot stop what is being
// done, and nothing depends on it.

// EventKind is the kind of thing that happened. More kinds may be added:
// what listens takes no notice of one it does not know.
type EventKind string

const (
	// EventRefreshing is a repository of the trust list about to be
	// refreshed: Repository says which.
	EventRefreshing EventKind = "refreshing"
	// EventRefreshed is a repository that was refreshed, or could not be:
	// Refreshed says what it gave.
	EventRefreshed EventKind = "refreshed"
	// EventMoved is a repository that was added by its short name and is
	// not where it was last found: its publisher moved it, and the tree
	// follows. Repository says which, From where it was last found, and To
	// where it is now.
	EventMoved EventKind = "moved"
	// EventCached is a package that is to be installed, was in the cache,
	// and verified: ID says which.
	EventCached EventKind = "cached"
	// EventFetching is a package being fetched: ID, Fetched and Size. It is
	// said first with nothing fetched, then as its bytes come, and last
	// with all of them.
	EventFetching EventKind = "fetching"
	// EventVerified is a package that was fetched and verified: ID.
	EventVerified EventKind = "verified"
	// EventDoing is an operation of a transaction about to be done:
	// Operation, Place and Of.
	EventDoing EventKind = "doing"
	// EventDone is an operation of a transaction that was done, and
	// recorded: Operation, Place and Of.
	EventDone EventKind = "done"
)

// Event is something that happened. Which of its fields say something goes
// by its kind.
type Event struct {
	Kind EventKind
	// Repository is which repository.
	Repository repository.RepositoryName
	// Refreshed is what refreshing a repository gave.
	Refreshed *RepositoryRefresh
	// From is where a repository that moved was last found, and To where it
	// is now.
	From, To repository.Address
	// ID is the package.
	ID orbital.ID
	// Fetched is how many bytes have come, and Size the size of the
	// archive, in bytes.
	Fetched, Size uint64
	// Operation is the operation.
	Operation *Operation
	// Place is the operation's place among the transaction's operations,
	// from 1, and Of how many operations the transaction has.
	Place, Of int
}

// Progress is what listens to what is being done to a tree.
type Progress interface {
	Event(Event)
}

// SetProgress says what listens to what is done to the tree from here on: a
// refresh, getting packages, and a transaction. With nil, nothing does.
func (t *Tree) SetProgress(progress Progress) { t.progress = progress }

// Report says something that happened to what listens, if anything does.
func (t *Tree) Report(event Event) {
	if t.progress != nil {
		t.progress.Event(event)
	}
}
