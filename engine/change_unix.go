//go:build unix

package engine

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Changing a tree's packages: a change is proposed, and then applied.

// Fetch is a package a proposal installs that is not in the tree's cache.
type Fetch struct {
	ID orbital.ID
	// Size is the size of its archive, in bytes.
	Size uint64
}

// Proposal is a change that is proposed: what was asked for, and what would
// be done. It is in no database and has no id; applying it makes a
// transaction.
type Proposal struct {
	Jobs   []solve.Job
	Policy solve.Policy
	// Reverses is the transaction it reverses, or nil.
	Reverses *tree.TransactionID
	// Operations is what would be done, in order.
	Operations []tree.Operation
	// Fetch is the packages that would be fetched, in the order they are
	// installed.
	Fetch []Fetch
}

// IsEmpty reports whether there is nothing to do.
func (p *Proposal) IsEmpty() bool { return len(p.Operations) == 0 }

// copies opens the copies of metadata the tree has of a repository, in the
// order of the platforms the tree takes, and gives each to use.
func copies(t *tree.Tree, entry tree.TrustEntry, use func(*repository.Metadata) (bool, error)) error {
	for _, platform := range t.Config().Platform.Accepts() {
		kept := t.MetadataPath(entry.Address.Publisher, entry.Address.Name, platform)
		if !isFile(kept) {
			continue
		}
		metadata, err := repository.OpenMetadataReadOnly(kept)
		if err != nil {
			return err
		}
		done, err := use(metadata)
		metadata.Close()
		if err != nil || done {
			return err
		}
	}
	return nil
}

// used returns the trust list entries that are used, in the order they come.
func used(t *tree.Tree) ([]tree.TrustEntry, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	entries, err := state.Repositories()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(entries, func(entry tree.TrustEntry) bool { return !entry.Enabled }), nil
}

func installedIn(t *tree.Tree) ([]solve.Installed, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	return state.Installed()
}

// Pool returns the packages there are for the tree to install: those that
// the copies of metadata it has list, of the repositories of its trust list
// that are used, in the channels it takes from each. A repository's place in
// the trust list is the priority of its packages.
//
// Nothing is refreshed: the pool is of what the last refresh brought.
func Pool(t *tree.Tree) (*solve.Pool, error) {
	pool, err := solve.NewPool(t.Config().Platform)
	if err != nil {
		return nil, err
	}
	entries, err := used(t)
	if err != nil {
		return nil, err
	}
	for place, entry := range entries {
		err := copies(t, entry, func(metadata *repository.Metadata) (bool, error) {
			listed, err := metadata.Entries(entry.Channels)
			if err != nil {
				return false, err
			}
			for _, one := range listed {
				if _, err := pool.Add(one.Header, uint32(place)); err != nil {
					return false, err
				}
			}
			return false, nil
		})
		if err != nil {
			return nil, err
		}
	}
	return pool, nil
}

// cached returns where the archive of a package is in the tree's cache, or
// "" if it is not there.
func cached(t *tree.Tree, id orbital.ID) string {
	dir := t.ArchiveDir(id.Name.Publisher)
	for _, platform := range t.Config().Platform.Accepts() {
		path := filepath.Join(dir, id.Name.Name.String()+"@"+id.Version.String()+"-"+platform.String()+".opkg")
		if isFile(path) {
			return path
		}
	}
	return ""
}

// listed returns the package id as a repository of the trust list has it, or
// nil.
func listed(t *tree.Tree, entries []tree.TrustEntry, id orbital.ID) (*repository.Entry, error) {
	var found *repository.Entry
	for _, entry := range entries {
		if entry.Address.Publisher != id.Name.Publisher {
			continue
		}
		err := copies(t, entry, func(metadata *repository.Metadata) (bool, error) {
			one, err := metadata.Get(id)
			if err != nil || one == nil {
				return false, err
			}
			if !slices.ContainsFunc(one.Channels, func(held repository.Channel) bool {
				return slices.Contains(entry.Channels, held)
			}) {
				return false, nil
			}
			found = one
			return true, nil
		})
		if err != nil || found != nil {
			return found, err
		}
	}
	return nil, nil
}

// toFetch returns what a proposal that installs ids would fetch.
func toFetch(t *tree.Tree, entries []tree.TrustEntry, ids []orbital.ID) ([]Fetch, error) {
	var fetch []Fetch
	for _, id := range ids {
		if cached(t, id) != "" {
			continue
		}
		found, err := listed(t, entries, id)
		if err != nil {
			return nil, err
		}
		if found == nil {
			return nil, noSuchPackage(id)
		}
		fetch = append(fetch, Fetch{ID: id, Size: found.Size})
	}
	return fetch, nil
}

func compareNames(a, b orbital.PackageName) int {
	return cmp.Or(cmp.Compare(a.Publisher.String(), b.Publisher.String()), cmp.Compare(a.Name.String(), b.Name.String()))
}

// neededFirst puts headers in order so that what a package needs comes
// before it, and otherwise by name. Packages that need each other are by
// name.
func neededFirst(headers []*orbital.Header) []*orbital.Header {
	left := slices.Clone(headers)
	slices.SortFunc(left, func(a, b *orbital.Header) int { return compareNames(a.PackageName(), b.PackageName()) })
	var ordered []*orbital.Header
	for len(left) > 0 {
		// one of a ring of packages that need each other: the first by name
		ready := 0
		for index, header := range left {
			waits := slices.ContainsFunc(header.Requirements, func(requirement orbital.Requirement) bool {
				return requirement.Method == orbital.Depends &&
					slices.ContainsFunc(left, func(other *orbital.Header) bool {
						return other != header && solve.Meets(other, requirement)
					})
			})
			if !waits {
				ready = index
				break
			}
		}
		ordered = append(ordered, left[ready])
		left = slices.Delete(left, ready, ready+1)
	}
	return ordered
}

// Propose proposes a change: what would be installed and removed so that
// jobs are done, in the order it would be done, and what would be fetched.
//
//   - What there is to install is [Pool]: nothing is refreshed.
//   - What is installed stays as it is unless a job says otherwise: the
//     policy is [solve.KeepInstalled].
//   - The order. What is installed comes first, each package after what it
//     needs, and then what is removed, each package before what it needs.
//     Otherwise they are by name.
//   - Whether a package is recorded as asked for. One that meets the
//     requirement of an install job is. One that takes the place of an
//     installed version is as that one was.
//
// A proposal with nothing in it is not an error: there is nothing to do.
//
// It fails as [solve.Solve] does, and with [orbital.CodeNoSuchPackage] for a
// package to install that is neither in the cache nor in a repository's
// metadata.
func Propose(t *tree.Tree, jobs []solve.Job) (*Proposal, error) {
	pool, err := Pool(t)
	if err != nil {
		return nil, err
	}
	installed, err := installedIn(t)
	if err != nil {
		return nil, err
	}
	options := solve.DefaultOptions()
	options.Policy = solve.KeepInstalled
	solution, err := solve.Solve(pool, installed, jobs, options)
	if err != nil {
		return nil, err
	}
	wasAsked := map[orbital.PackageName]bool{}
	for _, one := range installed {
		wasAsked[one.Header.PackageName()] = one.Requested
	}
	var incoming []*orbital.Header
	for _, id := range solution.Install {
		header := pool.Get(id)
		if header == nil {
			return nil, noSuchPackage(id)
		}
		incoming = append(incoming, header)
	}
	proposal := &Proposal{Jobs: jobs, Policy: options.Policy}
	var ids []orbital.ID
	for _, header := range neededFirst(incoming) {
		id, err := header.ID()
		if err != nil {
			return nil, err
		}
		requested := wasAsked[id.Name] || slices.ContainsFunc(jobs, func(job solve.Job) bool {
			return job.Kind == solve.JobInstall && solve.Meets(header, job.Requirement)
		})
		proposal.Operations = append(proposal.Operations, tree.InstallOf(id, requested))
		ids = append(ids, id)
	}
	var outgoing []*orbital.Header
	for _, one := range installed {
		id, err := one.Header.ID()
		if err != nil {
			return nil, err
		}
		if slices.Contains(solution.Remove, id) {
			outgoing = append(outgoing, one.Header)
		}
	}
	outgoing = neededFirst(outgoing)
	slices.Reverse(outgoing)
	for _, header := range outgoing {
		id, err := header.ID()
		if err != nil {
			return nil, err
		}
		proposal.Operations = append(proposal.Operations, tree.RemoveOf(id))
	}
	entries, err := used(t)
	if err != nil {
		return nil, err
	}
	if proposal.Fetch, err = toFetch(t, entries, ids); err != nil {
		return nil, err
	}
	return proposal, nil
}

// headerIn returns the header of the package whose archive is at path.
func headerIn(path string) (*orbital.Header, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, ioAt(path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, ioAt(path, err)
	}
	opened, err := archive.Open(file, info.Size())
	if err != nil {
		return nil, err
	}
	return opened.Manifest().Header(), nil
}

// ProposeReversal proposes reversing the transaction id: see
// [tree.State.Reversal]. Whether the packages that stay allow it is looked
// at here, with the headers of what is put back, from the cache or from a
// repository's metadata.
//
// It fails as [tree.State.Reversal] does; with [orbital.CodeNoSuchPackage]
// for a package to put back that is neither in the cache nor in a
// repository's metadata; and with [orbital.CodeFrozen],
// [orbital.CodeUnsolvable] and [orbital.CodeNotReversible] where the
// packages that are installed do not allow it.
func ProposeReversal(t *tree.Tree, id tree.TransactionID) (*Proposal, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	reversal, err := state.Reversal(id)
	state.Close()
	if err != nil {
		return nil, err
	}
	entries, err := used(t)
	if err != nil {
		return nil, err
	}
	var headers []*orbital.Header
	var ids []orbital.ID
	for _, operation := range reversal.Operations {
		if operation.Change != tree.ChangeInstall {
			continue
		}
		var header *orbital.Header
		if path := cached(t, operation.Package); path != "" {
			if header, err = headerIn(path); err != nil {
				return nil, err
			}
		} else {
			found, err := listed(t, entries, operation.Package)
			if err != nil {
				return nil, err
			}
			if found == nil {
				return nil, noSuchPackage(operation.Package)
			}
			header = found.Header
		}
		headers = append(headers, header)
		ids = append(ids, operation.Package)
	}
	if err := t.AllowsReversal(id, reversal, headers); err != nil {
		return nil, err
	}
	fetch, err := toFetch(t, entries, ids)
	if err != nil {
		return nil, err
	}
	return &Proposal{
		Jobs: reversal.Jobs, Policy: solve.KeepInstalled, Reverses: &id,
		Operations: reversal.Operations, Fetch: fetch,
	}, nil
}

// installs returns the packages that the operations which are not done
// install.
func installs(operations []tree.Operation) []orbital.ID {
	var ids []orbital.ID
	for _, operation := range operations {
		if operation.Change == tree.ChangeInstall && !operation.Done {
			ids = append(ids, operation.Package)
		}
	}
	return ids
}

func writable(t *tree.Tree) error {
	if t.Access() != tree.Writable {
		return errorf(orbital.CodeReadOnly, "%s was opened to read, and not to change", t.Root())
	}
	return nil
}

// Apply applies a proposal: it gets the packages it installs, each verified,
// and then begins a transaction and does it. The transaction's id is
// returned, or nil for a proposal with nothing in it, which records nothing.
//
// Nothing is recorded and nothing is written to the tree until every package
// is got. What the tree has become since the proposal was made is looked at
// when the transaction begins, which refuses what no longer holds.
//
// It fails as [Obtain] does, and then as [tree.Tree.Begin] does, before
// anything is recorded. After that it fails as [tree.Tree.Resume] does, with
// the transaction left open: it is taken up again with [Retry], or closed
// with [tree.Tree.Abandon]. The id of the open transaction is what
// [tree.State.Unfinished] gives.
func Apply(t *tree.Tree, remote tree.Remote, proposal *Proposal, now time.Time) (*tree.TransactionID, error) {
	if err := writable(t); err != nil {
		return nil, err
	}
	if proposal.IsEmpty() {
		return nil, nil
	}
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	open, err := state.Unfinished()
	state.Close()
	if err != nil {
		return nil, err
	}
	if open != nil {
		return nil, errorf(orbital.CodeUnfinishedTransaction,
			"the transaction %[1]s did not finish: `transaction retry %[1]s` takes it up, and `transaction abandon %[1]s` closes it", *open)
	}
	got, err := Obtain(t, remote, installs(proposal.Operations), now)
	if err != nil {
		return nil, err
	}
	archives := NewArchives(got)
	defer archives.Close()
	id := tree.NewTransactionIDNow()
	if err := t.Begin(id, proposal.Jobs, proposal.Policy, proposal.Reverses, proposal.Operations, archives); err != nil {
		return nil, err
	}
	if err := t.Resume(id, archives); err != nil {
		return nil, err
	}
	return &id, nil
}

// Retry takes up the open transaction id again: it gets the packages that
// its operations which are not done install, and does them.
//
// It fails with [orbital.CodeNoSuchTransaction], with
// [orbital.CodeInvalidTransaction] if it is not open, and as [Obtain] and
// [tree.Tree.Resume] do.
func Retry(t *tree.Tree, remote tree.Remote, id tree.TransactionID, now time.Time) error {
	if err := writable(t); err != nil {
		return err
	}
	state, err := t.State()
	if err != nil {
		return err
	}
	transaction, err := state.Transaction(id)
	state.Close()
	if err != nil {
		return err
	}
	if transaction == nil {
		return errorf(orbital.CodeNoSuchTransaction, "there is no transaction %s", id)
	}
	if transaction.Status != tree.StatusOpen {
		return errorf(orbital.CodeInvalidTransaction, "the transaction %s: it is %s, and not open", id, transaction.Status)
	}
	got, err := Obtain(t, remote, installs(transaction.Operations), now)
	if err != nil {
		return err
	}
	archives := NewArchives(got)
	defer archives.Close()
	return t.Resume(id, archives)
}
