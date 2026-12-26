// Package solve says which packages a tree is to hold.
//
// Given what is installed, what there is to install and what is asked for,
// [Solve] says what to install and what to remove. The search is osat's,
// which gives one answer: the best in an order that the rules in Design.md of
// the Rust repository lay out, under Solving. Everything here follows those
// rules step by step, so that it gives the answer the Rust implementation
// does.
package solve

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	osat "github.com/platform-engineering-labs/osat-go"
)

// DefaultMaxDecisions is how many decisions a search may make unless another
// limit is given.
const DefaultMaxDecisions uint64 = 100_000

func errorf(code orbital.Code, format string, args ...any) *orbital.Error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// offered is the one header the pool has for an id, with its priority and the
// place of its platform among those the host takes.
type offered struct {
	priority uint32
	place    int
	header   *orbital.Header
}

// Pool is the packages there are to install, for one host.
type Pool struct {
	host orbital.Platform
	// the packages of a name, from the oldest version to the newest
	packages map[orbital.PackageName][]offered
}

// NewPool returns an empty pool for host. It fails with
// [orbital.CodeInvalidPlatform] if host is not a machine's platform: one of
// its parts is all.
func NewPool(host orbital.Platform) (*Pool, error) {
	if err := host.Validate(); err != nil {
		return nil, err
	}
	if !host.IsHost() {
		return nil, errorf(orbital.CodeInvalidPlatform,
			"invalid platform %q: a host platform must name a specific operating system and architecture, not all", host)
	}
	return &Pool{host: host, packages: map[orbital.PackageName][]offered{}}, nil
}

// Host returns the platform the pool is for.
func (p *Pool) Host() orbital.Platform { return p.host }

// find returns where a version of a name is among its versions, or where it
// would go, and whether it is there.
func find(versions []offered, version orbital.Version) (int, bool) {
	return slices.BinarySearchFunc(versions, version, func(held offered, version orbital.Version) int {
		return held.header.Version.Compare(version)
	})
}

// Add adds a package, with the priority of the repository it is from: the
// place of that repository among the ones that are used, where 0 is the
// first. It reports whether the package is now the one the pool has for its
// id. The pool keeps the header, which is not to be changed afterwards.
//
// It is not when its platform does not run on the host. Nor is it when the
// pool already has a header for the id that comes before it: one of a
// repository that comes first, then one whose platform the host takes first,
// then the one that was added first.
//
// A package of a repository that comes first is preferred to a newer one of a
// repository that comes later, and the later one is installed only when the
// first cannot be.
//
// It fails with whatever rule the header breaks.
func (p *Pool) Add(header *orbital.Header, priority uint32) (bool, error) {
	if err := header.Validate(); err != nil {
		return false, err
	}
	place := slices.Index(sliceOf(p.host.Accepts()), header.Platform())
	if place < 0 {
		return false, nil
	}
	name := header.PackageName()
	versions := p.packages[name]
	index, found := find(versions, header.Version)
	entry := offered{priority: priority, place: place, header: header}
	if !found {
		p.packages[name] = slices.Insert(versions, index, entry)
		return true, nil
	}
	held := versions[index]
	if held.priority < priority || (held.priority == priority && held.place <= place) {
		return false, nil
	}
	versions[index] = entry
	return true, nil
}

// Prefer puts a package ahead of every other of its id, whichever repository
// has one: a package that was given as a file. It reports whether it is now
// the one the pool has for its id, which it is unless its platform does not
// run on the host. It fails with whatever rule the header breaks.
func (p *Pool) Prefer(header *orbital.Header) (bool, error) {
	if err := header.Validate(); err != nil {
		return false, err
	}
	place := slices.Index(sliceOf(p.host.Accepts()), header.Platform())
	if place < 0 {
		return false, nil
	}
	name := header.PackageName()
	versions := p.packages[name]
	index, found := find(versions, header.Version)
	entry := offered{priority: 0, place: place, header: header}
	if found {
		versions[index] = entry
	} else {
		p.packages[name] = slices.Insert(versions, index, entry)
	}
	return true, nil
}

func sliceOf(platforms []orbital.Platform) []orbital.Platform { return platforms }

// priority returns the priority the pool has for a package, and the last of
// all for one it does not have.
func (p *Pool) priority(name orbital.PackageName, version orbital.Version) uint32 {
	versions := p.packages[name]
	if index, found := find(versions, version); found {
		return versions[index].priority
	}
	return math.MaxUint32
}

// Names returns the names the pool has packages of, in order.
func (p *Pool) Names() []orbital.PackageName {
	names := make([]orbital.PackageName, 0, len(p.packages))
	for name := range p.packages {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b orbital.PackageName) int {
		return cmp.Or(cmp.Compare(a.Publisher.String(), b.Publisher.String()), cmp.Compare(a.Name.String(), b.Name.String()))
	})
	return names
}

// Candidates returns the packages the pool has of a name, the best first as
// the policy [Updated] has it: one of a repository that comes first, and of
// those of one repository a newer version.
func (p *Pool) Candidates(name orbital.PackageName) []*orbital.Header {
	found := slices.Clone(p.packages[name])
	slices.SortStableFunc(found, func(a, b offered) int {
		return cmp.Or(cmp.Compare(a.priority, b.priority), b.header.Version.Compare(a.header.Version))
	})
	headers := make([]*orbital.Header, len(found))
	for index, one := range found {
		headers[index] = one.header
	}
	return headers
}

// Get returns the header the pool has for id, or nil.
func (p *Pool) Get(id orbital.ID) *orbital.Header {
	versions := p.packages[id.Name]
	if index, found := find(versions, id.Version); found {
		return versions[index].header
	}
	return nil
}

// Len returns how many packages the pool has.
func (p *Pool) Len() int {
	total := 0
	for _, versions := range p.packages {
		total += len(versions)
	}
	return total
}

// Installed is a package that is in the tree.
type Installed struct {
	Header *orbital.Header
	// Frozen: a frozen package stays as it is.
	Frozen bool
	// Requested is whether it was asked for, as opposed to brought in by
	// something that needs it.
	Requested bool
}

// JobKind is which thing a [Job] asks for.
type JobKind int

const (
	// JobInstall asks for a package that meets the requirement, whose method
	// is not looked at.
	JobInstall JobKind = iota + 1
	// JobRemove asks that no version of the name be installed.
	JobRemove
	// JobUpdate asks that an installed name be as new as it can.
	JobUpdate
	// JobUpgrade asks that every installed name be as new as it can.
	JobUpgrade
)

// Job is one thing that is asked for. [Install], [Remove], [Update] and
// [Upgrade] make one.
type Job struct {
	Kind JobKind
	// Requirement is what to install, for JobInstall.
	Requirement orbital.Requirement
	// Name is what to remove or update.
	Name orbital.PackageName
	// Dependents, for JobRemove, is whether what needs the package is taken
	// too.
	Dependents Dependents
}

// Dependents is whether removing a package takes what needs it too.
type Dependents bool

const (
	// KeepDependents is that what needs it stays, so a package that
	// something needs is not removed: that has no solution.
	KeepDependents Dependents = false
	// RemoveDependents is that what needs it is removed with it.
	RemoveDependents Dependents = true
)

// Install asks for a package that meets the requirement.
func Install(requirement orbital.Requirement) Job {
	return Job{Kind: JobInstall, Requirement: requirement}
}

// Remove asks that no version of name be installed, and with
// [RemoveDependents], nothing that needs it either.
func Remove(name orbital.PackageName, dependents Dependents) Job {
	return Job{Kind: JobRemove, Name: name, Dependents: dependents}
}

// Update asks that the installed name be as new as it can.
func Update(name orbital.PackageName) Job { return Job{Kind: JobUpdate, Name: name} }

// Upgrade asks that every installed name be as new as it can.
func Upgrade() Job { return Job{Kind: JobUpgrade} }

// Policy is which candidate of a name is the best one, among those of the
// repository that comes first.
type Policy int

const (
	// Updated: one of a repository that comes first is better, and of those
	// a newer version.
	Updated Policy = iota
	// KeepInstalled: the installed version is best, and the rest are as for
	// Updated.
	KeepInstalled
)

// Options is how to solve. The zero value is the policy [Updated] with no
// limit; [DefaultOptions] has the limit.
type Options struct {
	Policy Policy
	// MaxDecisions is the most decisions the search may make. Nil is no
	// limit.
	MaxDecisions *uint64
	// Exact is that the tree have only what the jobs ask for and what that
	// needs: what is installed does not stay because it is installed, and
	// is removed unless something needs it. A frozen package stays.
	Exact bool
}

// DefaultOptions returns the policy [Updated] and [DefaultMaxDecisions].
func DefaultOptions() Options {
	limit := DefaultMaxDecisions
	return Options{Policy: Updated, MaxDecisions: &limit}
}

// Solution is what to do to a tree: the packages to install and the packages
// to remove, each in order. A newer version of a name in place of an older
// one is one of each.
type Solution struct {
	Install []orbital.ID
	Remove  []orbital.ID
}

// IsEmpty reports whether there is nothing to do.
func (s *Solution) IsEmpty() bool { return len(s.Install) == 0 && len(s.Remove) == 0 }

// Meets reports whether the package candidate meets requirement: by its own
// name and version, or by a name or a release that it provides.
func Meets(candidate *orbital.Header, requirement orbital.Requirement) bool {
	if candidate.PackageName() == requirement.Name && requirement.IsMetBy(candidate.Version) {
		return true
	}
	for _, provided := range candidate.Requirements {
		if provided.Method != orbital.Provides || provided.Name != requirement.Name {
			continue
		}
		switch {
		case provided.Operator == orbital.Any:
			if requirement.Operator == orbital.Any {
				return true
			}
		case provided.Operator == orbital.EQ && provided.Version != nil:
			if requirement.IsMetBy(*provided.Version) {
				return true
			}
		}
	}
	return false
}

// candidate is a package that may be in the tree afterwards.
type candidate struct {
	id     orbital.ID
	header *orbital.Header
	v      osat.Var
	// priority is the place of the repository it is from, and the last of
	// all for an installed package that no repository has.
	priority uint32
	// installed is whether it is in the tree now.
	installed bool
}

// said returns what a job asks, in words, for what is said where it cannot
// be done.
func said(job Job) string {
	switch job.Kind {
	case JobInstall:
		if job.Requirement.Version != nil {
			return fmt.Sprintf("%s %s %s was requested for install", job.Requirement.Name, job.Requirement.Operator, job.Requirement.Version)
		}
		return job.Requirement.Name.String() + " was requested for install"
	case JobRemove:
		return job.Name.String() + " was requested for removal"
	case JobUpdate:
		return job.Name.String() + " was requested for update"
	}
	return "an upgrade of all packages was requested"
}

// Solve says what to install and what to remove, so that the jobs are done.
//
// It fails with:
//   - [orbital.CodeNotInstalled] and [orbital.CodeFrozen] for a job that
//     cannot be asked of what is installed.
//   - [orbital.CodeUnsolvable] when no set of packages does the jobs. The
//     error's Reasons say why.
//   - [orbital.CodeTooHard] when the search is stopped at its limit.
//   - [orbital.CodeInvalidHeader] when two installed packages have one name,
//     and whatever rule an installed header breaks.
func Solve(pool *Pool, installed []Installed, jobs []Job, options Options) (*Solution, error) {
	held := map[orbital.PackageName]*Installed{}
	for index := range installed {
		pkg := &installed[index]
		if err := pkg.Header.Validate(); err != nil {
			return nil, err
		}
		name := pkg.Header.PackageName()
		if _, twice := held[name]; twice {
			return nil, errorf(orbital.CodeInvalidHeader,
				"invalid header: two installed packages have the same name %s", name)
		}
		held[name] = pkg
	}
	for _, job := range jobs {
		if job.Kind == JobInstall {
			// its method is not looked at, and the rest of it is
			asked := job.Requirement
			asked.Method = orbital.Depends
			if err := asked.Validate(); err != nil {
				return nil, err
			}
		}
	}
	heldNames := sortedNames(held)
	world := newWorld(pool, held)
	removed, err := removals(held, heldNames, jobs)
	if err != nil {
		return nil, err
	}

	// --- the names that matter, and so the candidates ---
	matters := map[orbital.PackageName]bool{}
	var todo []orbital.PackageName
	matter := func(name orbital.PackageName) {
		if !matters[name] {
			matters[name] = true
			todo = append(todo, name)
		}
	}
	for _, name := range heldNames {
		matter(name)
	}
	for _, job := range jobs {
		switch job.Kind {
		case JobInstall:
			matter(job.Requirement.Name)
			for _, header := range world.meeting(job.Requirement) {
				matter(header.PackageName())
			}
		case JobRemove, JobUpdate:
			matter(job.Name)
		}
	}
	for len(todo) > 0 {
		name := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, header := range world.packages[name] {
			for _, requirement := range depends(header) {
				matter(requirement.Name)
				for _, meeting := range world.meeting(requirement) {
					matter(meeting.PackageName())
				}
			}
		}
	}
	names := sortedNames(matters)

	// --- a variable for each candidate, in candidate order ---
	problem := osat.NewProblem()
	var candidates []candidate
	vars := map[*orbital.Header]osat.Var{}
	// where the candidates of each name are, since they are together
	spans := map[orbital.PackageName][2]int{}
	for _, name := range names {
		start := len(candidates)
		for _, header := range world.packages[name] {
			v := problem.NewVar()
			vars[header] = v
			pkg, isHeld := held[name]
			candidates = append(candidates, candidate{
				id:        orbital.ID{Name: name, Version: header.Version},
				header:    header,
				v:         v,
				priority:  pool.priority(name, header.Version),
				installed: isHeld && pkg.Header.Version.Compare(header.Version) == 0,
			})
		}
		spans[name] = [2]int{start, len(candidates)}
	}
	// the candidates that meet a requirement, in candidate order
	meeting := func(requirement orbital.Requirement) []osat.Var {
		var met []osat.Var
		for _, header := range world.meeting(requirement) {
			if v, ok := vars[header]; ok {
				met = append(met, v)
			}
		}
		return met
	}
	ofName := func(name orbital.PackageName) []candidate {
		span := spans[name]
		return candidates[span[0]:span[1]]
	}

	// --- the clauses, each with its reason ---
	var reasons []orbital.Reason
	clause := func(reason orbital.Reason, literals ...osat.Lit) {
		problem.AddClause(literals...)
		reasons = append(reasons, reason)
	}
	removedNames := sortedNames(removed)
	// 1. the jobs
	for place, job := range jobs {
		reason := orbital.Reason{Kind: orbital.ReasonJob, Job: place, Asked: said(job)}
		switch job.Kind {
		case JobInstall:
			var any []osat.Lit
			for _, v := range meeting(job.Requirement) {
				any = append(any, v.Positive())
			}
			clause(reason, any...)
		case JobRemove:
			for _, name := range removedNames {
				if removed[name] != place {
					continue
				}
				for _, c := range ofName(name) {
					clause(reason, c.v.Negative())
				}
			}
		}
	}
	// 2. what is frozen stays as it is
	for _, c := range candidates {
		if c.installed && held[c.id.Name].Frozen {
			clause(orbital.Reason{Kind: orbital.ReasonFrozen, ID: c.id}, c.v.Positive())
		}
	}
	// 3. what is installed stays, at some version, unless it is removed,
	// or only what is asked for is to be there
	for _, name := range heldNames {
		if options.Exact {
			break
		}
		if _, gone := removed[name]; gone {
			continue
		}
		var any []osat.Lit
		for _, c := range ofName(name) {
			any = append(any, c.v.Positive())
		}
		clause(orbital.Reason{Kind: orbital.ReasonInstalled, Name: name}, any...)
	}
	// 4. what each candidate requires
	for _, c := range candidates {
		for _, requirement := range c.header.Requirements {
			switch requirement.Method {
			case orbital.Depends:
				literals := []osat.Lit{c.v.Negative()}
				for _, v := range meeting(requirement) {
					literals = append(literals, v.Positive())
				}
				clause(orbital.Reason{Kind: orbital.ReasonDepends, ID: c.id, Requirement: requirement}, literals...)
			case orbital.Conflicts:
				for _, other := range meeting(requirement) {
					if other == c.v {
						continue
					}
					clause(orbital.Reason{Kind: orbital.ReasonConflicts, ID: c.id, Other: candidates[other].id},
						c.v.Negative(), other.Negative())
				}
			}
		}
	}
	// 5. one version of a name
	for _, name := range names {
		versions := ofName(name)
		for index, older := range versions {
			for _, newer := range versions[index+1:] {
				clause(orbital.Reason{Kind: orbital.ReasonOneVersion, ID: older.id, Other: newer.id},
					older.v.Negative(), newer.v.Negative())
			}
		}
	}

	// --- which answer is best: the names in rank order ---
	upgrade := slices.ContainsFunc(jobs, func(job Job) bool { return job.Kind == JobUpgrade })
	ranking := &ranking{names: matters, seen: map[orbital.PackageName]bool{}}
	askedFor := func() {
		for _, name := range heldNames {
			if held[name].Requested {
				ranking.rank(name)
			}
		}
	}
	newestFirst := map[orbital.PackageName]bool{}
	for _, job := range jobs {
		switch job.Kind {
		case JobInstall:
			ranking.requirement(world, job.Requirement)
		case JobUpdate:
			ranking.rank(job.Name)
			newestFirst[job.Name] = true
		case JobUpgrade:
			askedFor()
		}
	}
	askedFor()
	for next := 0; next < len(ranking.ranked); next++ {
		versions := world.packages[ranking.ranked[next]]
		for index := len(versions) - 1; index >= 0; index-- {
			for _, requirement := range depends(versions[index]) {
				ranking.requirement(world, requirement)
			}
		}
	}
	for _, name := range names {
		ranking.rank(name)
	}

	// For each name, its candidates from the worst to the best, each
	// preferred absent.
	for _, name := range ranking.ranked {
		versions := slices.Clone(ofName(name))
		// the worst is of the repository that comes last, and of those the
		// oldest
		sort.SliceStable(versions, func(a, b int) bool {
			if versions[a].priority != versions[b].priority {
				return versions[a].priority > versions[b].priority
			}
			return versions[a].id.Version.Compare(versions[b].id.Version) < 0
		})
		// What is older than the installed package of the name is worse
		// than everything that is not, the installed one among it: so
		// nothing moves a package back that was not asked to by its version.
		// And of what is not older, only the first repository that has the
		// name is better than the installed package: where that repository
		// has nothing newer, the package stays, whatever a later one has.
		if place := slices.IndexFunc(versions, func(c candidate) bool { return c.installed }); place >= 0 {
			held := versions[place].id.Version
			older := make([]candidate, 0, len(versions))
			rest := make([]candidate, 0, len(versions))
			for _, c := range versions {
				if c.id.Version.Compare(held) < 0 {
					older = append(older, c)
				} else {
					rest = append(rest, c)
				}
			}
			first := versions[0].priority
			for _, c := range versions {
				first = min(first, c.priority)
			}
			if at := slices.IndexFunc(rest, func(c candidate) bool { return c.installed }); at >= 0 && rest[at].priority != first {
				kept := rest[at]
				rest = slices.Delete(rest, at, at+1)
				below := slices.IndexFunc(rest, func(c candidate) bool { return c.priority == first })
				if below < 0 {
					below = len(rest)
				}
				rest = slices.Insert(rest, below, kept)
			}
			versions = append(older, rest...)
		}
		if options.Policy == KeepInstalled && !upgrade && !newestFirst[name] {
			place := slices.IndexFunc(versions, func(c candidate) bool { return c.installed })
			if place >= 0 {
				kept := versions[place]
				versions = append(slices.Delete(versions, place, place+1), kept)
			}
		}
		for _, c := range versions {
			problem.Prefer(c.v.Negative())
		}
	}

	// --- the search, and what it gives ---
	report, err := problem.SolveWith(osat.Limits{MaxDecisions: options.MaxDecisions})
	if err != nil {
		// every clause and preference names a variable of the problem, once
		panic(err)
	}
	switch report.Result {
	case osat.Sat:
		solution := &Solution{Install: []orbital.ID{}, Remove: []orbital.ID{}}
		for _, c := range candidates {
			switch chosen := report.Model.Value(c.v); {
			case chosen && !c.installed:
				solution.Install = append(solution.Install, c.id)
			case !chosen && c.installed:
				solution.Remove = append(solution.Remove, c.id)
			}
		}
		return solution, nil
	case osat.Unsat:
		why := make([]orbital.Reason, len(report.Core.Clauses))
		texts := make([]string, len(why))
		for index, at := range report.Core.Clauses {
			why[index] = reasons[at]
			texts[index] = why[index].Explain()
		}
		more := ""
		if !report.Core.Minimal {
			more = " (some of these reasons may not be needed)"
		}
		// where the one reason is a job, there is nothing that does it
		told := strings.Join(texts, "; ")
		if len(why) == 1 && why[0].Kind == orbital.ReasonJob {
			told += ", but no available package satisfies that"
		}
		failure := errorf(orbital.CodeUnsolvable, "cannot resolve dependencies%s: %s", more, told)
		failure.Reasons, failure.Minimal = why, report.Core.Minimal
		return nil, failure
	default:
		limit := uint64(math.MaxUint64)
		if options.MaxDecisions != nil {
			limit = *options.MaxDecisions
		}
		return nil, errorf(orbital.CodeTooHard,
			"dependency resolution gave up after %d decisions: the request is too complex to solve", limit)
	}
}

// sortedNames returns the keys of a map in the order of names.
func sortedNames[V any](names map[orbital.PackageName]V) []orbital.PackageName {
	sorted := make([]orbital.PackageName, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	slices.SortFunc(sorted, orbital.PackageName.Compare)
	return sorted
}

// ranking is the names in the order they are ranked, each where it first
// comes up.
type ranking struct {
	names  map[orbital.PackageName]bool
	seen   map[orbital.PackageName]bool
	ranked []orbital.PackageName
}

func (r *ranking) rank(name orbital.PackageName) {
	// only a name that matters has candidates to rank
	if r.names[name] && !r.seen[name] {
		r.seen[name] = true
		r.ranked = append(r.ranked, name)
	}
}

// requirement ranks the names a requirement brings up: the names of the other
// packages that meet it, from the last by name to the first, and then its
// own.
//
// Of the names that can meet a requirement, the one ranked last is the one
// that is chosen, since those before it are avoided first. So the
// requirement's own name is chosen before a package that provides it, and of
// those that provide it, the first by name.
func (r *ranking) requirement(world *world, requirement orbital.Requirement) {
	meeting := world.meeting(requirement)
	for index := len(meeting) - 1; index >= 0; index-- {
		if name := meeting[index].PackageName(); name != requirement.Name {
			r.rank(name)
		}
	}
	r.rank(requirement.Name)
}

// depends returns the depends requirements of a package, in the order of its
// header.
func depends(header *orbital.Header) []orbital.Requirement {
	var needed []orbital.Requirement
	for _, requirement := range header.Requirements {
		if requirement.Method == orbital.Depends {
			needed = append(needed, requirement)
		}
	}
	return needed
}

// world is every package there is: the pool's, and the installed ones, whose
// headers stand for their ids whatever the pool has under them.
type world struct {
	// the packages of a name, from the oldest version to the newest
	packages map[orbital.PackageName][]*orbital.Header
	// for a name, the packages that provide it, in order
	providers map[orbital.PackageName][]*orbital.Header
}

// before is the order of packages: by name, then from the oldest version to
// the newest.
func before(a, b *orbital.Header) int {
	if order := a.PackageName().Compare(b.PackageName()); order != 0 {
		return order
	}
	return a.Version.Compare(b.Version)
}

func newWorld(pool *Pool, held map[orbital.PackageName]*Installed) *world {
	w := &world{
		packages:  map[orbital.PackageName][]*orbital.Header{},
		providers: map[orbital.PackageName][]*orbital.Header{},
	}
	for name, versions := range pool.packages {
		known := make([]*orbital.Header, len(versions))
		for index, entry := range versions {
			known[index] = entry.header
		}
		w.packages[name] = known
	}
	for name, pkg := range held {
		known := w.packages[name]
		index, found := slices.BinarySearchFunc(known, pkg.Header, before)
		if found {
			known = slices.Clone(known)
			known[index] = pkg.Header
		} else {
			known = slices.Insert(known, index, pkg.Header)
		}
		w.packages[name] = known
	}
	for _, versions := range w.packages {
		for _, header := range versions {
			seen := map[orbital.PackageName]bool{}
			for _, provided := range header.Requirements {
				if provided.Method == orbital.Provides && !seen[provided.Name] {
					seen[provided.Name] = true
					w.providers[provided.Name] = append(w.providers[provided.Name], header)
				}
			}
		}
	}
	for _, providing := range w.providers {
		slices.SortFunc(providing, before)
	}
	return w
}

// meeting returns the packages that meet requirement, in order: by name, then
// from the oldest version to the newest.
func (w *world) meeting(requirement orbital.Requirement) []*orbital.Header {
	var found []*orbital.Header
	for _, header := range w.packages[requirement.Name] {
		if Meets(header, requirement) {
			found = append(found, header)
		}
	}
	own := len(found)
	for _, header := range w.providers[requirement.Name] {
		// a package of the name that also provides it is found already
		if header.PackageName() != requirement.Name && Meets(header, requirement) {
			found = append(found, header)
		}
	}
	if len(found) > own && own > 0 {
		slices.SortFunc(found, before)
	}
	return found
}

// removals returns the names the jobs remove, each with the place of the job
// that removes it, after the jobs have been looked at for what cannot be
// asked. Only what is installed is looked at: the pool takes no part.
func removals(held map[orbital.PackageName]*Installed, heldNames []orbital.PackageName, jobs []Job) (map[orbital.PackageName]int, error) {
	removed := map[orbital.PackageName]int{}
	for place, job := range jobs {
		switch job.Kind {
		case JobUpdate:
			if _, ok := held[job.Name]; !ok {
				return nil, errorf(orbital.CodeNotInstalled, "%s is not installed", job.Name)
			}
		case JobRemove:
			pkg, ok := held[job.Name]
			if !ok {
				return nil, errorf(orbital.CodeNotInstalled, "%s is not installed", job.Name)
			}
			if pkg.Frozen {
				return nil, errorf(orbital.CodeFrozen, "%s is frozen: thaw it before changing it", job.Name)
			}
			if _, already := removed[job.Name]; !already {
				removed[job.Name] = place
			}
			if job.Dependents == KeepDependents {
				continue
			}
			// Whatever has a requirement that only what is removed meets
			// goes too, and then whatever needed that.
			for {
				taken := slices.IndexFunc(heldNames, func(name orbital.PackageName) bool {
					if _, gone := removed[name]; gone {
						return false
					}
					for _, requirement := range depends(held[name].Header) {
						byRemoved, byStaying := false, false
						for _, other := range heldNames {
							if Meets(held[other].Header, requirement) {
								if _, gone := removed[other]; gone {
									byRemoved = true
								} else {
									byStaying = true
								}
							}
						}
						if byRemoved && !byStaying {
							return true
						}
					}
					return false
				})
				if taken < 0 {
					break
				}
				name := heldNames[taken]
				if held[name].Frozen {
					return nil, errorf(orbital.CodeFrozen, "%s is frozen: thaw it before changing it", name)
				}
				removed[name] = place
			}
		}
	}
	return removed, nil
}
