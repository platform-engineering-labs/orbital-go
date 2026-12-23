//go:build unix

package engine

import (
	"context"
	"log/slog"
	"os"
	"reflect"
	"syscall"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Orbital on one tree: what a program that embeds the library opens, and
// what ops opens.

// NoBanner is the variable that tells a program not to print its banner,
// which is set for a program that is run again under sudo: it printed one
// already.
const NoBanner = "PEL_NO_BANNER"

// SudoPlaces is where sudo is looked for. It is not looked for on PATH: the
// user types a password into what is found.
var SudoPlaces = []string{
	"/usr/bin/sudo",
	"/bin/sudo",
	"/usr/local/bin/sudo",
	"/opt/homebrew/bin/sudo",
	"/run/wrappers/bin/sudo",
}

// Which says which tree to open: the tree at a path, [Current] or
// [OfProgram].
type Which struct {
	path string
	kind int
}

// At is the tree at a path.
func At(path string) Which { return Which{path: path} }

// Current is the current tree of the user's registry.
func Current() Which { return Which{kind: 1} }

// OfProgram is the tree the program that is running is in: its file is
// <root>/bin/<name>.
func OfProgram() Which { return Which{kind: 2} }

// Open is how a tree is opened. Nothing is on unless it is asked for: a tree
// is opened to read, its trust list is left as it is, and nobody is switched
// to.
type Open struct {
	// Which is the tree to open.
	Which Which
	// Remote is what reaches outside the tree.
	Remote tree.Remote
	// Writable is to change the tree, and not only to read it.
	Writable bool
	// Repositories is the repositories of the program that embeds the
	// library, when Declared is set. Each time the tree is opened to be
	// changed, its trust list is made to be these: what is missing is added,
	// what differs is changed, and what is not among them is removed. ops
	// declares none, and the list is the user's.
	Repositories []tree.TrustEntry
	Declared     bool
	// SwitchUser is to switch user where a tree that is opened to be changed
	// is another user's: a user on a tree that root owns runs the program
	// again under sudo, and root on a user's tree becomes that user.
	SwitchUser bool
	// Sudo is the sudo to run, where it is not in one of [SudoPlaces].
	Sudo string
	// Chooser is who chooses when a name without a publisher is more than
	// one package, or nil.
	Chooser Chooser
	// Registry is where the registry of trees is, where it is not the
	// user's: it says which tree is current, and a tree that is destroyed is
	// forgotten there.
	Registry string
	// Force is to make a tree where there is one already: the one that is
	// there is destroyed first, as [tree.Tree.Destroy] does it.
	Force bool
	// Logger is where what is done is logged. Nil is nowhere.
	Logger *slog.Logger
	// Progress is what listens to what is done to the tree: a refresh,
	// getting packages, and a transaction. It only hears, and cannot stop
	// any of it. Nil is nothing.
	Progress tree.Progress
	// Clock is what the time is, where it is not the machine's.
	Clock func() time.Time
}

// Root returns where the tree is. It fails with [orbital.CodeNoTree] where
// there is no current tree, or the program is in none.
func (o Open) Root() (string, error) {
	switch o.Which.kind {
	case 1:
		dir, err := registryDir(o.Registry)
		if err != nil {
			return "", err
		}
		registry, err := tree.OpenRegistry(dir)
		if err != nil {
			return "", err
		}
		if registry != nil {
			defer registry.Close()
			current, err := registry.Current()
			if err != nil {
				return "", err
			}
			if current != nil {
				return current.Path, nil
			}
		}
		return "", errorf(orbital.CodeNoTree, "there is no current tree")
	case 2:
		program, err := os.Executable()
		if err != nil {
			return "", ioAt("the program", err)
		}
		if root, ok := tree.TreeOf(program); ok {
			return root, nil
		}
		return "", errorf(orbital.CodeNoTree, "%s is in no tree", program)
	}
	return o.Which.path, nil
}

// Ready reports whether there is a tree where this would open one.
func (o Open) Ready() bool {
	root, err := o.Root()
	return err == nil && tree.IsTree(root)
}

func (o Open) orbital(opened *tree.Tree) *Orbital {
	clock := o.Clock
	if clock == nil {
		clock = time.Now
	}
	opened.SetProgress(o.Progress)
	opened.SetLogger(o.Logger)
	return &Orbital{tree: opened, remote: o.Remote, chooser: o.Chooser, clock: clock, registry: o.Registry}
}

// Init makes the tree, with config, and opens it to be changed. The
// repositories that were given are its trust list: this is where ops gives a
// new tree the default ones. It fails as [tree.Init] does, and as adding a
// repository does.
func (o Open) Init(config tree.Config) (*Orbital, error) {
	root, err := o.Root()
	if err != nil {
		return nil, err
	}
	if o.Force && tree.IsTree(root) {
		there, err := tree.Open(context.Background(), root, tree.Writable)
		if err != nil {
			return nil, err
		}
		there.SetLogger(o.Logger)
		if err := there.Destroy(); err != nil {
			there.Close()
			return nil, err
		}
	}
	opened, err := tree.Init(root, config)
	if err != nil {
		return nil, err
	}
	opened.SetLogger(o.Logger)
	opened.Logger().Info("made a tree", "tree", root, "platform", config.Platform.String())
	state, err := opened.State()
	if err == nil {
		for _, entry := range o.Repositories {
			if err = state.AddRepository(entry); err != nil {
				break
			}
		}
		state.Close()
	}
	if err != nil {
		opened.Close()
		return nil, err
	}
	return o.orbital(opened), nil
}

// Open opens the tree.
//
// Where the tree is opened to be changed and switching user was asked for,
// that comes first, and may not return: see SwitchUser. Then the tree is
// opened, and where repositories were declared and no transaction is open,
// the trust list is made to be them.
//
// It fails as [Open.Root] and [tree.Open] do: with [orbital.CodePrivileged]
// and [orbital.CodeNotOwner] where the tree is another user's and switching
// was not asked for; with [orbital.CodePrivileged] too where no sudo is
// found; and as changing the trust list does.
func (o Open) Open(ctx context.Context) (*Orbital, error) {
	root, err := o.Root()
	if err != nil {
		return nil, err
	}
	access := tree.ReadOnly
	if o.Writable {
		access = tree.Writable
	}
	if o.Writable && o.SwitchUser && tree.IsTree(root) {
		info, err := os.Stat(root)
		if err != nil {
			return nil, ioAt(root, err)
		}
		owner := info.Sys().(*syscall.Stat_t).Uid
		switch {
		case os.Geteuid() == 0:
			if _, err := tree.BecomeOwner(root); err != nil {
				return nil, err
			}
		case owner == 0:
			if o.Logger != nil {
				o.Logger.Info("the tree is root's: running again under sudo", "tree", root)
			}
			return nil, o.runAgain(root)
		}
	}
	opened, err := tree.Open(ctx, root, access)
	if err != nil {
		return nil, err
	}
	if o.Writable && o.Declared {
		if err := reconcile(opened, o.Repositories); err != nil {
			opened.Close()
			return nil, err
		}
	}
	return o.orbital(opened), nil
}

// WithTreefile makes the tree be what a Treefile says of it, and opens it to
// be changed. This is the tree itself and its trust list: its packages are
// [Orbital.ProposeTreefile].
//
//   - Where there is no tree, one is made, with the file's configuration:
//     what it does not say of the platform is the machine's.
//   - Where there is one, it is opened to be changed, with the user switched
//     where that was asked for. The platform the file says is the tree's, or
//     that is an error: what it does not say is the tree's own. Its security
//     and how many transactions can be reversed are made to be the file's.
//   - The trust list is made to be the file's repositories, whatever
//     repositories were given otherwise.
//
// It fails as [Open.Init] and [Open.Open] do; with
// [orbital.CodeInvalidPlatform] where the tree is for another platform than
// the file says, or the machine's is not one a tree may be for; and with
// [orbital.CodeUnfinishedTransaction] where the tree has a transaction open,
// with nothing changed.
func (o Open) WithTreefile(ctx context.Context, file *Treefile) (*Orbital, error) {
	root, err := o.Root()
	if err != nil {
		return nil, err
	}
	o.Writable = true
	if !tree.IsTree(root) {
		machine := orbital.Platform{OS: file.OS, Arch: file.Arch}
		if file.OS == "" || file.Arch == "" {
			current, known := orbital.CurrentPlatform()
			if !known {
				return nil, errorf(orbital.CodeInvalidPlatform,
					"invalid platform: this machine's is not one a tree may be for: the Treefile has to say")
			}
			machine = current
		}
		config, err := file.Config(machine)
		if err != nil {
			return nil, err
		}
		o.Repositories, o.Declared = file.Repositories, true
		return o.Init(config)
	}
	o.Repositories, o.Declared = nil, false
	opened, err := o.Open(ctx)
	if err != nil {
		return nil, err
	}
	settle := func() error {
		held := opened.tree.Config()
		if (file.OS != "" && file.OS != held.Platform.OS) || (file.Arch != "" && file.Arch != held.Platform.Arch) {
			return errorf(orbital.CodeInvalidPlatform,
				"invalid platform %q: the tree is for this, and the Treefile for another", held.Platform)
		}
		open, err := opened.Unfinished()
		if err != nil {
			return err
		}
		if open != nil {
			return errorf(orbital.CodeUnfinishedTransaction,
				"the transaction %[1]s did not finish: `transaction retry %[1]s` takes it up, and `transaction abandon %[1]s` closes it", *open)
		}
		config, err := file.Config(held.Platform)
		if err != nil {
			return err
		}
		if err := opened.tree.SetConfig(config); err != nil {
			return err
		}
		return reconcile(opened.tree, file.Repositories)
	}
	if err := settle(); err != nil {
		opened.Close()
		return nil, err
	}
	return opened, nil
}

// runAgain runs the program again under sudo, in the place of this one.
// What is returned is why that could not be done.
func (o Open) runAgain(root string) error {
	sudo := FindSudo(o.Sudo)
	if sudo == "" {
		return errorf(orbital.CodePrivileged, "%s is root's: changing it needs root, and no sudo was found to run it with", root)
	}
	program, err := os.Executable()
	if err != nil {
		return ioAt("the program", err)
	}
	argv := SudoCommand(sudo, program, os.Args[1:])
	return ioAt(sudo, syscall.Exec(sudo, argv, os.Environ()))
}

// FindSudo returns the sudo to run: the one that was named, or the first
// there is of [SudoPlaces]. It is "" where there is none.
func FindSudo(named string) string {
	places := SudoPlaces
	if named != "" {
		places = []string{named}
	}
	for _, place := range places {
		if isFile(place) {
			return place
		}
	}
	return ""
}

// SudoCommand returns the command that runs program again under sudo with
// the arguments it was run with, as what a program is run with: the first is
// the name it goes by. Nothing of the environment is asked to be carried but
// [NoBanner], and no shell is between.
func SudoCommand(sudo, program string, arguments []string) []string {
	return append([]string{sudo, NoBanner + "=true", program}, arguments...)
}

// reconcile makes the trust list be declared, unless a transaction is open.
func reconcile(opened *tree.Tree, declared []tree.TrustEntry) error {
	state, err := opened.State()
	if err != nil {
		return err
	}
	defer state.Close()
	if open, err := state.Unfinished(); err != nil || open != nil {
		return err
	}
	held, err := state.Repositories()
	if err != nil {
		return err
	}
	same := func(a, b tree.TrustEntry) bool {
		return a.Address.Publisher == b.Address.Publisher && a.Address.Name == b.Address.Name
	}
	for _, entry := range held {
		stays := false
		for _, other := range declared {
			stays = stays || same(entry, other)
		}
		if !stays {
			if _, err := state.RemoveRepository(entry.Address.Publisher, entry.Address.Name); err != nil {
				return err
			}
			opened.Logger().Info("took a repository out of the trust list", "repository", entry.Repository())
		}
	}
	for _, entry := range declared {
		var was *tree.TrustEntry
		for index := range held {
			if same(held[index], entry) {
				was = &held[index]
			}
		}
		switch {
		case was == nil:
			err = state.AddRepository(entry)
			opened.Logger().Info("added a repository to the trust list", "repository", entry.Repository())
		case !reflect.DeepEqual(*was, entry):
			err = state.UpdateRepository(entry)
			opened.Logger().Info("changed a repository in the trust list", "repository", entry.Repository())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Orbital is Orbital on one tree. Whoever opens one closes it.
type Orbital struct {
	tree    *tree.Tree
	remote  tree.Remote
	chooser Chooser
	clock   func() time.Time
	// registry is where the registry of trees is, or "" for the user's.
	registry string
	// fetched is where packages that were given by a URL are fetched to, or
	// "". It goes when this is closed.
	fetched string
}

// Close closes the tree.
func (o *Orbital) Close() error {
	if o.fetched != "" {
		os.RemoveAll(o.fetched)
		o.fetched = ""
	}
	return o.tree.Close()
}

// Bring brings the package that given is, where what was asked for is a
// file and not a name: see [IsFile] and [Bring]. One at a URL is fetched,
// and kept until this is closed.
func (o *Orbital) Bring(given string) (*Brought, error) {
	if o.fetched == "" {
		dir, err := os.MkdirTemp("", "orbital-*")
		if err != nil {
			return nil, ioAt(os.TempDir(), err)
		}
		o.fetched = dir
	}
	return Bring(o.remote, given, o.fetched)
}

// ProposeInstallWith proposes installing what requests ask for and the
// packages that were given as files: see [ProposeWith].
func (o *Orbital) ProposeInstallWith(brought []Brought, requests ...orbital.Request) (*Proposal, error) {
	jobs, err := InstallJobs(o.tree, requests, o.chooser)
	if err != nil {
		return nil, err
	}
	return ProposeWith(o.tree, jobs, brought)
}

// InstallWith installs what requests ask for and the packages that were
// given as files: proposed, and applied.
func (o *Orbital) InstallWith(brought []Brought, requests ...orbital.Request) (*tree.TransactionID, error) {
	return o.do(o.ProposeInstallWith(brought, requests...))
}

// Tree returns the tree.
func (o *Orbital) Tree() *tree.Tree { return o.tree }

// Path returns where the tree is.
func (o *Orbital) Path() string { return o.tree.Root() }

func (o *Orbital) state(use func(*tree.State) error) error {
	state, err := o.tree.State()
	if err != nil {
		return err
	}
	defer state.Close()
	return use(state)
}

// ProposeInstall proposes installing what requests ask for.
func (o *Orbital) ProposeInstall(requests ...orbital.Request) (*Proposal, error) {
	jobs, err := InstallJobs(o.tree, requests, o.chooser)
	if err != nil {
		return nil, err
	}
	return Propose(o.tree, jobs)
}

// ProposeRemove proposes removing what requests name: with dependents, what
// needs each too.
func (o *Orbital) ProposeRemove(dependents bool, requests ...orbital.Request) (*Proposal, error) {
	jobs, err := RemoveJobs(o.tree, requests, dependents, o.chooser)
	if err != nil {
		return nil, err
	}
	return Propose(o.tree, jobs)
}

// ProposeUpdate proposes updating what requests name, or with none, every
// installed package.
func (o *Orbital) ProposeUpdate(requests ...orbital.Request) (*Proposal, error) {
	jobs, err := UpdateJobs(o.tree, requests, o.chooser)
	if err != nil {
		return nil, err
	}
	return Propose(o.tree, jobs)
}

// ProposeReversal proposes reversing a transaction.
func (o *Orbital) ProposeReversal(id tree.TransactionID) (*Proposal, error) {
	return ProposeReversal(o.tree, id)
}

// ProposeTreefile proposes that the tree have exactly the packages a
// Treefile lists and what they need: see [ProposeExactly]. Nothing is
// refreshed.
func (o *Orbital) ProposeTreefile(file *Treefile) (*Proposal, error) {
	return ProposeExactly(o.tree, file.Requirements())
}

// ApplyTreefile makes the tree's packages be what a Treefile lists:
// refreshed, proposed, and applied. The tree is one that was opened with the
// file: see [Open.WithTreefile].
//
// A repository that cannot be refreshed does not stop it: what the tree has
// of it is used, and a package that cannot be had is the error.
func (o *Orbital) ApplyTreefile(file *Treefile) (*tree.TransactionID, error) {
	if _, err := o.Refresh(); err != nil {
		return nil, err
	}
	return o.do(o.ProposeTreefile(file))
}

// Apply applies a proposal, and returns the transaction it made, or nil
// where there was nothing to do.
func (o *Orbital) Apply(proposal *Proposal) (*tree.TransactionID, error) {
	return Apply(o.tree, o.remote, proposal, o.clock())
}

func (o *Orbital) do(proposal *Proposal, err error) (*tree.TransactionID, error) {
	if err != nil {
		return nil, err
	}
	return o.Apply(proposal)
}

// Install installs what requests ask for: proposed, and applied.
func (o *Orbital) Install(requests ...orbital.Request) (*tree.TransactionID, error) {
	return o.do(o.ProposeInstall(requests...))
}

// Remove removes what requests name: proposed, and applied.
func (o *Orbital) Remove(dependents bool, requests ...orbital.Request) (*tree.TransactionID, error) {
	return o.do(o.ProposeRemove(dependents, requests...))
}

// Update updates what requests name, or with none, every installed package:
// proposed, and applied.
func (o *Orbital) Update(requests ...orbital.Request) (*tree.TransactionID, error) {
	return o.do(o.ProposeUpdate(requests...))
}

// Transactions returns the transactions, oldest first, and how each stands.
func (o *Orbital) Transactions() (all []tree.TransactionStatus, err error) {
	err = o.state(func(state *tree.State) error {
		all, err = state.Transactions()
		return err
	})
	return all, err
}

// Transaction returns a transaction. It fails with
// [orbital.CodeNoSuchTransaction] if there is none of the id.
func (o *Orbital) Transaction(id tree.TransactionID) (found *tree.Transaction, err error) {
	err = o.state(func(state *tree.State) error {
		found, err = state.Transaction(id)
		return err
	})
	if err == nil && found == nil {
		err = errorf(orbital.CodeNoSuchTransaction, "there is no transaction %s", id)
	}
	return found, err
}

// Unfinished returns the transaction that is open, or nil.
func (o *Orbital) Unfinished() (open *tree.TransactionID, err error) {
	err = o.state(func(state *tree.State) error {
		open, err = state.Unfinished()
		return err
	})
	return open, err
}

// Retry takes an open transaction up again.
func (o *Orbital) Retry(id tree.TransactionID) error {
	return Retry(o.tree, o.remote, id, o.clock())
}

// Abandon closes an open transaction as it stands.
func (o *Orbital) Abandon(id tree.TransactionID) error { return o.tree.Abandon(id) }

// Installed returns what is installed, in the order of the names.
func (o *Orbital) Installed() ([]solve.Installed, error) { return installedIn(o.tree) }

// Available returns how every name stands.
func (o *Orbital) Available() ([]PackageStatus, error) { return Available(o.tree) }

// Status returns how the name a request names stands.
func (o *Orbital) Status(request orbital.Request) (*PackageStatus, error) {
	name, err := Resolve(o.tree, request, o.chooser)
	if err != nil {
		return nil, err
	}
	return Status(o.tree, name)
}

// Info returns the header of the package a request names.
func (o *Orbital) Info(request orbital.Request) (*orbital.Header, error) {
	name, err := Resolve(o.tree, request, o.chooser)
	if err != nil {
		return nil, err
	}
	return Info(o.tree, name)
}

// Contents returns what the installed package a request names has in the
// tree.
func (o *Orbital) Contents(request orbital.Request) (*orbital.Manifest, error) {
	name, err := ResolveInstalled(o.tree, request, o.chooser)
	if err != nil {
		return nil, err
	}
	return Contents(o.tree, name)
}

// Refresh refreshes the tree.
func (o *Orbital) Refresh() ([]tree.Refreshed, error) { return o.tree.Refresh(o.remote, o.clock()) }

// SetFrozen freezes what requests name, or thaws it, and returns whether
// each was changed.
func (o *Orbital) SetFrozen(frozen bool, requests ...orbital.Request) ([]bool, error) {
	if err := writable(o.tree); err != nil {
		return nil, err
	}
	var changed []bool
	for _, request := range requests {
		name, err := ResolveInstalled(o.tree, request, o.chooser)
		if err != nil {
			return nil, err
		}
		err = o.state(func(state *tree.State) error {
			was, err := state.SetFrozen(name, frozen)
			changed = append(changed, was)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return changed, nil
}

// CacheClean deletes from the cache what the tree has no more use for.
func (o *Orbital) CacheClean() (tree.Cleaned, error) { return o.tree.CacheClean() }

// CacheClear deletes everything in the cache.
func (o *Orbital) CacheClear() (tree.Cleaned, error) { return o.tree.CacheClear() }

// Repositories returns the trust list, in the order the repositories come.
func (o *Orbital) Repositories() (entries []tree.TrustEntry, err error) {
	err = o.state(func(state *tree.State) error {
		entries, err = state.Repositories()
		return err
	})
	return entries, err
}

func (o *Orbital) change(use func(*tree.State) error) error {
	if err := writable(o.tree); err != nil {
		return err
	}
	return o.state(use)
}

// AddRepository adds a repository to the trust list.
func (o *Orbital) AddRepository(entry tree.TrustEntry) error {
	return o.change(func(state *tree.State) error { return state.AddRepository(entry) })
}

// UpdateRepository changes a repository of the trust list.
func (o *Orbital) UpdateRepository(entry tree.TrustEntry) error {
	return o.change(func(state *tree.State) error { return state.UpdateRepository(entry) })
}

// RemoveRepository takes a repository out of the trust list.
func (o *Orbital) RemoveRepository(publisher opki.Domain, name orbital.Name) (removed *tree.TrustEntry, err error) {
	err = o.change(func(state *tree.State) error {
		removed, err = state.RemoveRepository(publisher, name)
		return err
	})
	return removed, err
}

// registryDir returns where the registry of trees is: where it was said to
// be, or the user's.
func registryDir(said string) (string, error) {
	if said != "" {
		return said, nil
	}
	return tree.UserDir()
}

// destroyed forgets the tree in the registry, where the registry has it,
// and then destroys it with destroy. It is forgotten while it is there, so
// that which tree is current is known and another can be made current.
func (o *Orbital) destroyed(destroy func() error) error {
	dir, err := registryDir(o.registry)
	if err != nil {
		return err
	}
	registry, err := tree.OpenRegistry(dir)
	if err != nil {
		return err
	}
	if registry != nil {
		defer registry.Close()
		found, err := registry.Find(o.tree.Root())
		if err != nil {
			return err
		}
		if found != nil {
			// said before anything is deleted
			if _, err := registry.Forget(found.Name); err != nil {
				return err
			}
			o.tree.Logger().Info("forgot a tree", "name", found.Name.String())
		}
	}
	if o.fetched != "" {
		os.RemoveAll(o.fetched)
		o.fetched = ""
	}
	return destroy()
}

// Destroy destroys the tree: see [tree.Tree.Destroy]. A tree that the
// registry has is first forgotten there, as [tree.Registry.Forget] does it:
// where it is the current tree, the first of the rest is made current, and
// the current tree that is the only one is not destroyed, which is
// [orbital.CodeInvalidRequest], with nothing deleted. It is closed.
func (o *Orbital) Destroy() error { return o.destroyed(o.tree.Destroy) }

// Nuke destroys the tree and everything in its directory: see
// [tree.Tree.Nuke]. It is forgotten in the registry as [Orbital.Destroy]
// forgets it. It is closed.
func (o *Orbital) Nuke() error { return o.destroyed(o.tree.Nuke) }

// Fetch fetches the package each of requests asks for into dir, for
// platform, or with nil for what the tree is for: see [FetchPackages]. A name
// without a publisher is resolved among what the tree has to install.
func (o *Orbital) Fetch(dir string, platform *orbital.Platform, requests ...orbital.Request) ([]string, error) {
	var requirements []orbital.Requirement
	for _, request := range requests {
		name, err := Resolve(o.tree, request, o.chooser)
		if err != nil {
			return nil, err
		}
		requirements = append(requirements, request.Requirement(name))
	}
	of := o.tree.Config().Platform
	if platform != nil {
		of = *platform
	}
	return FetchPackages(o.tree, o.remote, requirements, of, dir, o.clock())
}

// Validate checks an archive that is in no tree: see [Validate].
func (o *Orbital) Validate(path string) (orbital.ID, error) {
	return Validate(o.remote, path, o.clock())
}

// RepositoryContents returns what a repository of the trust list has: see
// [RepositoryContents].
func (o *Orbital) RepositoryContents(named string, all bool) ([]Listed, error) {
	entry, err := RepositoryNamed(o.tree, named)
	if err != nil {
		return nil, err
	}
	return RepositoryContents(o.tree, o.remote, *entry, all, o.clock())
}

// InitRepository makes a repository of the trust list, where it is published
// to.
func (o *Orbital) InitRepository(named string) error {
	entry, err := RepositoryNamed(o.tree, named)
	if err != nil {
		return err
	}
	if err := InitRepository(o.remote, *entry); err != nil {
		return err
	}
	o.tree.Logger().Info("made a repository", "repository", entry.Repository())
	return nil
}

// Publish publishes archives to a repository of the trust list: see
// [Publish].
func (o *Orbital) Publish(named string, archives []string, channels ...repository.Channel) ([]repository.Published, error) {
	entry, err := RepositoryNamed(o.tree, named)
	if err != nil {
		return nil, err
	}
	published, err := Publish(o.remote, *entry, archives, channels)
	for _, one := range published {
		o.tree.Logger().Info("published to a repository", "repository", entry.Repository(),
			"platform", one.Platform.String(), "added", len(one.Added), "had", len(one.Had), "pruned", len(one.Removed))
	}
	return published, err
}

// Yank yanks a package from a repository of the trust list.
func (o *Orbital) Yank(named string, id orbital.ID) ([]repository.Changed, error) {
	entry, err := RepositoryNamed(o.tree, named)
	if err != nil {
		return nil, err
	}
	changed, err := Yank(o.remote, *entry, id)
	if err == nil {
		o.tree.Logger().Info("yanked a package", "repository", entry.Repository(), "package", id.String())
	}
	return changed, err
}

// SetChannel puts a package of a repository of the trust list in a channel,
// or with add false takes it from one.
func (o *Orbital) SetChannel(named string, id orbital.ID, channel repository.Channel, add bool) ([]repository.Changed, error) {
	entry, err := RepositoryNamed(o.tree, named)
	if err != nil {
		return nil, err
	}
	changed, err := SetChannel(o.remote, *entry, id, channel, add)
	if err == nil {
		o.tree.Logger().Info("changed a package's channel", "repository", entry.Repository(),
			"package", id.String(), "channel", channel.String(), "in", add)
	}
	return changed, err
}
