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
	jobs       []solve.Job
	policy     solve.Policy
	reverses   *tree.TransactionID
	operations []tree.Operation
	fetch      []Fetch
	// asked is the names that are asked for, where exactly: the proposal is
	// of everything a tree is to have, as one made from a Treefile is. Once
	// it is applied, a package that is installed is recorded as asked for
	// when its name is one of these, and as not when it is not.
	asked   []orbital.PackageName
	exactly bool
	marks   []Marked
	// files is the packages it installs that were given as files, and where
	// the archive of each is. They are not fetched.
	files map[orbital.ID]string
}

// Marked is a package that is installed and stays, and is recorded anew as
// asked for or as not.
type Marked struct {
	Name orbital.PackageName
	// Requested is whether it is recorded as asked for from here on.
	Requested bool
}

// Jobs returns what was asked for, as jobs.
func (p *Proposal) Jobs() []solve.Job { return p.jobs }

// Policy returns which candidate of a name was best.
func (p *Proposal) Policy() solve.Policy { return p.policy }

// Reverses returns the transaction it reverses, or nil.
func (p *Proposal) Reverses() *tree.TransactionID { return p.reverses }

// Operations returns what would be done to packages, in order.
func (p *Proposal) Operations() []tree.Operation { return p.operations }

// Changes returns what would be done to each package, in the order of the
// names: the operations, with the removing of one build of a name and the
// installing of another taken together as one change of that name.
func (p *Proposal) Changes() []PackageChange { return ChangesOf(p.operations) }

// Fetch returns the packages that would be fetched, in the order they are
// installed.
func (p *Proposal) Fetch() []Fetch { return p.fetch }

// Marks returns the packages that are installed and stay, and would be
// recorded anew as asked for or as not, in the order of their names. Only a
// proposal of everything a tree is to have, as one made from a Treefile is,
// has any.
func (p *Proposal) Marks() []Marked { return p.marks }

// IsEmpty reports whether no package would be installed or removed. Such a
// proposal may still change which packages are recorded as asked for: see
// [Proposal.IsNoop].
func (p *Proposal) IsEmpty() bool { return len(p.operations) == 0 }

// IsNoop reports whether applying it would change nothing at all: no package
// would be installed or removed, and none recorded anew.
func (p *Proposal) IsNoop() bool { return len(p.operations) == 0 && len(p.marks) == 0 }

// Applied is what applying a proposal did.
type Applied struct {
	// Transaction is the transaction that was made, or nil where no package
	// was installed or removed.
	Transaction *tree.TransactionID
	// Marked is the packages that are installed and stayed, and were
	// recorded anew as asked for or as not, in the order of their names.
	Marked []Marked
	// operations is what the transaction did, in order.
	operations []tree.Operation
}

// Changes returns what was done to each package, in the order of the names:
// the operations of the transaction that was made, folded as
// [Proposal.Changes] folds them. Where no transaction was made there are
// none.
func (a *Applied) Changes() []PackageChange { return ChangesOf(a.operations) }

// IsNoop reports whether nothing at all was changed.
func (a *Applied) IsNoop() bool { return a.Transaction == nil && len(a.Marked) == 0 }

// copies opens the copies of metadata the tree has of a repository, in the
// order of the platforms the tree takes, and gives each to use.
func copies(t *tree.Tree, entry tree.TrustEntry, use func(*repository.Metadata) (bool, error)) error {
	for _, platform := range t.Config().Platform.Accepts() {
		kept := t.MetadataPath(entry.Repository(), platform)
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
// that are used, in the channels it takes from each: see
// [tree.Tree.ChannelsOf]. A repository's place in the trust list is the
// priority of its packages.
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
			listed, err := metadata.Entries(t.ChannelsOf(entry))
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

// Catalog is what a tree has to choose from, read once: the packages there
// are to install, and the packages that are installed. A change that names
// several packages resolves each name and is solved against the one catalog,
// and reads the tree's metadata once for all of it.
type Catalog struct {
	pool      *solve.Pool
	installed []solve.Installed
}

// CatalogOf reads what the tree has to choose from. Nothing is refreshed.
func CatalogOf(t *tree.Tree) (*Catalog, error) {
	pool, err := Pool(t)
	if err != nil {
		return nil, err
	}
	installed, err := installedIn(t)
	if err != nil {
		return nil, err
	}
	return &Catalog{pool: pool, installed: installed}, nil
}

// Pool returns the packages there are to install.
func (c *Catalog) Pool() *solve.Pool { return c.pool }

// Installed returns the packages that are installed.
func (c *Catalog) Installed() []solve.Installed { return c.installed }

// with puts the packages that were given as files ahead of every
// repository's.
func (c *Catalog) with(brought []Brought) error {
	for _, given := range brought {
		preferred, err := c.pool.Prefer(given.Header)
		if err != nil {
			return err
		}
		if !preferred {
			return errorf(orbital.CodeInvalidPlatform,
				"invalid platform %q: the provided package does not run on the tree's platform", given.Header.Platform())
		}
	}
	return nil
}

// cached returns where the archive of a package is in the tree's cache, or
// "" if it is not there.
func cached(t *tree.Tree, id orbital.ID) string {
	dir := t.ArchiveDir(id.Name.Publisher)
	for _, platform := range t.Config().Platform.Accepts() {
		path := filepath.Join(dir, id.ArchiveName(platform))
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
		taken := t.ChannelsOf(entry)
		err := copies(t, entry, func(metadata *repository.Metadata) (bool, error) {
			one, err := metadata.Get(id)
			if err != nil || one == nil {
				return false, err
			}
			if !slices.ContainsFunc(one.Channels, func(held repository.Channel) bool {
				return slices.Contains(taken, held)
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
func Propose(t *tree.Tree, jobs []solve.Job) (*Proposal, error) { return ProposeWith(t, jobs, nil) }

// ProposeWith is [Propose], with packages that were given as files.
//
//   - Each joins what there is to install, ahead of every repository's
//     packages, so that what it needs is found as for any package.
//   - Each is asked for: after jobs there is an install job for that very
//     build of each, in the order given.
//   - None is fetched. The proposal says where the archive of each is, and
//     applying it verifies each like any package and keeps it in the tree's
//     cache.
//
// It fails as [Propose] does, and with [orbital.CodeInvalidPlatform] for a
// file whose package does not run on what the tree is for.
func ProposeWith(t *tree.Tree, jobs []solve.Job, brought []Brought) (*Proposal, error) {
	catalog, err := CatalogOf(t)
	if err != nil {
		return nil, err
	}
	return ProposeFrom(t, catalog, jobs, brought)
}

// ProposeFrom is [ProposeWith], against a catalog that was read already: so
// that what resolved the names of a change and what solves it read the tree
// once. The catalog is used up: the packages that were given are put in it.
func ProposeFrom(t *tree.Tree, catalog *Catalog, jobs []solve.Job, brought []Brought) (*Proposal, error) {
	if err := catalog.with(brought); err != nil {
		return nil, err
	}
	pool, installed := catalog.pool, catalog.installed
	jobs = slices.Clone(jobs)
	for _, given := range brought {
		version := given.ID.Version
		jobs = append(jobs, solve.Install(orbital.Requirement{
			Name: given.ID.Name, Method: orbital.Depends, Operator: orbital.EXQ, Version: &version,
		}))
	}
	options := solve.DefaultOptions()
	options.Policy = solve.KeepInstalled
	solution, err := solve.Solve(pool, installed, jobs, options)
	if err != nil {
		return nil, err
	}
	return proposalOf(t, pool, installed, solution, jobs, nil, false, brought)
}

// afterwards returns the packages a tree has once a solution is done: what
// is installed and stays, and what comes.
func afterwards(pool *solve.Pool, installed []solve.Installed, solution *solve.Solution) ([]*orbital.Header, error) {
	var after []*orbital.Header
	for _, one := range installed {
		id, err := one.Header.ID()
		if err != nil {
			return nil, err
		}
		if !slices.Contains(solution.Remove, id) {
			after = append(after, one.Header)
		}
	}
	for _, id := range solution.Install {
		header := pool.Get(id)
		if header == nil {
			return nil, noSuchPackage(id)
		}
		after = append(after, header)
	}
	return after, nil
}

func meetsOne(header *orbital.Header, requirements []orbital.Requirement) bool {
	return slices.ContainsFunc(requirements, func(requirement orbital.Requirement) bool {
		return solve.Meets(header, requirement)
	})
}

// wanted returns, of after, the packages that are wanted: those that meet
// one of requirements, and those that meet what a wanted package needs.
func wanted(after []*orbital.Header, requirements []orbital.Requirement) []*orbital.Header {
	var wanted []*orbital.Header
	add := func(requirement orbital.Requirement) {
		for _, header := range after {
			if solve.Meets(header, requirement) && !slices.Contains(wanted, header) {
				wanted = append(wanted, header)
			}
		}
	}
	for _, requirement := range requirements {
		add(requirement)
	}
	for next := 0; next < len(wanted); next++ {
		for _, requirement := range wanted[next].Requirements {
			if requirement.Method == orbital.Depends {
				add(requirement)
			}
		}
	}
	return wanted
}

// ProposeExactly proposes that the tree have exactly what requirements ask
// for: a package that meets each, what those need, and nothing else. This is
// what applying a Treefile proposes.
//
//   - It is solved with only what is asked for to be there: an install job
//     for each requirement, in order, and what is installed does not stay
//     because it is installed. So what is missing is installed, and what is
//     installed that nothing asked for needs is removed.
//   - What is installed and needed stays as it is: the policy is
//     [solve.KeepInstalled], and nothing is updated.
//   - A frozen package stays, and has to be wanted: one that neither meets
//     a requirement nor meets what a wanted package needs is
//     [orbital.CodeFrozen]. It is thawed first, or listed.
//   - The jobs of the proposal are those install jobs, and then a remove
//     job for each name that goes, by name, so that the transaction says
//     what was done.
//   - Whether a package is recorded as asked for is whether it meets one of
//     the requirements, whatever it was before. That is so of what is
//     installed already too, once the proposal is applied.
//
// It fails as [Propose] does, and with [orbital.CodeFrozen].
func ProposeExactly(t *tree.Tree, requirements []orbital.Requirement) (*Proposal, error) {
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
	options.Exact = true
	jobs := make([]solve.Job, 0, len(requirements))
	for _, requirement := range requirements {
		jobs = append(jobs, solve.Install(requirement))
	}
	solution, err := solve.Solve(pool, installed, jobs, options)
	if err != nil {
		return nil, err
	}
	after, err := afterwards(pool, installed, solution)
	if err != nil {
		return nil, err
	}
	kept := wanted(after, requirements)
	for _, one := range installed {
		if one.Frozen && !slices.Contains(kept, one.Header) {
			id, err := one.Header.ID()
			if err != nil {
				return nil, err
			}
			return nil, errorf(orbital.CodeFrozen, "%s is frozen: thaw it before changing it", id)
		}
	}
	var going []orbital.PackageName
	for _, id := range solution.Remove {
		comes := slices.ContainsFunc(solution.Install, func(other orbital.ID) bool { return other.Name == id.Name })
		if !comes && !slices.Contains(going, id.Name) {
			going = append(going, id.Name)
		}
	}
	slices.SortFunc(going, compareNames)
	for _, name := range going {
		jobs = append(jobs, solve.Job{Kind: solve.JobRemove, Name: name})
	}
	return proposalOf(t, pool, installed, solution, jobs, requirements, true, nil)
}

// proposalOf returns the proposal of a solution. With exactly, it is of
// everything the tree is to have, and a package is asked for when it meets
// one of requirements.
func proposalOf(
	t *tree.Tree, pool *solve.Pool, installed []solve.Installed, solution *solve.Solution,
	jobs []solve.Job, requirements []orbital.Requirement, exactly bool, brought []Brought,
) (*Proposal, error) {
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
	proposal := &Proposal{jobs: jobs, policy: solve.KeepInstalled, exactly: exactly}
	var ids []orbital.ID
	for _, header := range neededFirst(incoming) {
		id, err := header.ID()
		if err != nil {
			return nil, err
		}
		requested := meetsOne(header, requirements)
		if !exactly {
			requested = wasAsked[id.Name] || slices.ContainsFunc(jobs, func(job solve.Job) bool {
				return job.Kind == solve.JobInstall && solve.Meets(header, job.Requirement)
			})
		}
		proposal.operations = append(proposal.operations, tree.InstallOf(id, requested))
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
		proposal.operations = append(proposal.operations, tree.RemoveOf(id))
	}
	entries, err := used(t)
	if err != nil {
		return nil, err
	}
	// one that was given as a file is not fetched
	for _, given := range brought {
		if slices.Contains(ids, given.ID) {
			if proposal.files == nil {
				proposal.files = map[orbital.ID]string{}
			}
			proposal.files[given.ID] = given.Path
		}
	}
	ids = slices.DeleteFunc(ids, func(id orbital.ID) bool { _, given := proposal.files[id]; return given })
	if proposal.fetch, err = toFetch(t, entries, ids); err != nil {
		return nil, err
	}
	if exactly {
		after, err := afterwards(pool, installed, solution)
		if err != nil {
			return nil, err
		}
		for _, header := range after {
			if meetsOne(header, requirements) {
				proposal.asked = append(proposal.asked, header.PackageName())
			}
		}
		slices.SortFunc(proposal.asked, compareNames)
		// what is installed and stays, and would be recorded anew
		for _, one := range installed {
			name := one.Header.PackageName()
			touched := slices.ContainsFunc(proposal.operations, func(operation tree.Operation) bool {
				return operation.Package.Name == name
			})
			if requested := slices.Contains(proposal.asked, name); !touched && one.Requested != requested {
				proposal.marks = append(proposal.marks, Marked{Name: name, Requested: requested})
			}
		}
		slices.SortFunc(proposal.marks, func(a, b Marked) int { return compareNames(a.Name, b.Name) })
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
		// What is in the cache is taken only if it opens and is the package:
		// one that is spoilt is passed over for what a repository lists, as
		// getting a package passes it over.
		var header *orbital.Header
		if path := cached(t, operation.Package); path != "" {
			if kept, err := headerIn(path); err == nil {
				if id, err := kept.ID(); err == nil && id == operation.Package {
					header = kept
				}
			}
		}
		if header == nil {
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
		jobs: reversal.Jobs, policy: solve.KeepInstalled, reverses: &id,
		operations: reversal.Operations, fetch: fetch,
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
		return errorf(orbital.CodeReadOnly, "%s was opened read-only and cannot be changed", t.Root())
	}
	return nil
}

// Apply applies a proposal: it gets the packages it installs, each verified,
// and then begins a transaction and does it. The transaction's id is
// returned, or nil for a proposal with nothing in it, which records nothing.
//
// A proposal that says the names that are asked for has what is installed
// recorded so once the transaction is done, and where it has nothing to
// install or remove, that is all that is done.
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
func Apply(t *tree.Tree, remote tree.Remote, proposal *Proposal, now time.Time) (*Applied, error) {
	if err := writable(t); err != nil {
		return nil, err
	}
	applied := &Applied{}
	if proposal.IsEmpty() && !proposal.exactly {
		return applied, nil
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
			"transaction %[1]s is unfinished: resume it with `transaction retry %[1]s` or close it with `transaction abandon %[1]s`", *open)
	}
	if !proposal.IsEmpty() {
		id, marked, err := transact(t, remote, proposal, now)
		if err != nil {
			return nil, err
		}
		applied.Transaction, applied.Marked = &id, marked
		// what was done is what the transaction says, which for one that
		// reverses another was worked out again when it began
		state, err := t.State()
		if err != nil {
			return nil, err
		}
		done, err := state.Transaction(id)
		state.Close()
		if err != nil {
			return nil, err
		}
		if done != nil {
			applied.operations = done.Operations
		}
	}
	if proposal.exactly {
		rest, err := recordAsked(t, proposal.asked, func(orbital.PackageName) bool { return true })
		if err != nil {
			return nil, err
		}
		applied.Marked = append(applied.Marked, rest...)
		slices.SortFunc(applied.Marked, func(a, b Marked) int { return compareNames(a.Name, b.Name) })
	}
	return applied, nil
}

// transact gets the packages a proposal installs, and begins and does its
// transaction.
func transact(t *tree.Tree, remote tree.Remote, proposal *Proposal, now time.Time) (tree.TransactionID, []Marked, error) {
	id := tree.NewTransactionIDNow()
	got, err := ObtainWith(t, remote, installs(proposal.operations), proposal.files, now)
	if err != nil {
		return id, nil, err
	}
	archives := NewArchives(got)
	defer archives.Close()
	// What stays is recorded as asked for or as not before the transaction
	// is begun, since nothing of the kind is recorded while one is open: one
	// that stops partway and is finished later has this behind it already.
	// If it is not begun, it is put back.
	var marked []Marked
	if proposal.exactly {
		staying := func(name orbital.PackageName) bool {
			return !slices.ContainsFunc(proposal.operations, func(operation tree.Operation) bool {
				return operation.Change == tree.ChangeRemove && operation.Package.Name == name
			})
		}
		if marked, err = recordAsked(t, proposal.asked, staying); err != nil {
			return id, nil, err
		}
	}
	if proposal.reverses != nil {
		// What reverses a transaction is worked out again here, where the
		// tree is held to be changed: it may not be what was proposed any
		// more, and is then not done.
		err = t.Reverse(id, *proposal.reverses, archives)
	} else {
		err = t.Begin(id, proposal.jobs, proposal.policy, nil, proposal.operations, archives)
	}
	if err != nil {
		if state, opening := t.State(); opening == nil {
			for _, was := range marked {
				state.SetRequested(was.Name, !was.Requested)
			}
			state.Close()
		}
		return id, nil, err
	}
	return id, marked, t.Resume(id, archives)
}

// recordAsked records each installed package as asked for when its name is
// one of asked, and as not when it is not, and returns the ones it recorded
// anew, in the order of their names.
func recordAsked(t *tree.Tree, asked []orbital.PackageName, of func(orbital.PackageName) bool) ([]Marked, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	installed, err := state.Installed()
	if err != nil {
		return nil, err
	}
	var marked []Marked
	for _, one := range installed {
		name := one.Header.PackageName()
		if requested := slices.Contains(asked, name); of(name) && one.Requested != requested {
			if _, err := state.SetRequested(name, requested); err != nil {
				return nil, err
			}
			marked = append(marked, Marked{Name: name, Requested: requested})
		}
	}
	slices.SortFunc(marked, func(a, b Marked) int { return compareNames(a.Name, b.Name) })
	return marked, nil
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
		return errorf(orbital.CodeNoSuchTransaction, "transaction %s not found", id)
	}
	if transaction.Status != tree.StatusOpen {
		return errorf(orbital.CodeInvalidTransaction, "transaction %s: it is already %s and cannot be retried", id, transaction.Status)
	}
	got, err := Obtain(t, remote, installs(transaction.Operations), now)
	if err != nil {
		return err
	}
	archives := NewArchives(got)
	defer archives.Close()
	return t.Resume(id, archives)
}
