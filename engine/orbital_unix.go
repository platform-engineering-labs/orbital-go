//go:build unix

package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
	ostore "github.com/platform-engineering-labs/ostore-go"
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

// ForProgram is the tree a program acts on when none is named to it: the
// tree it is in, and for a program that is in no tree, the current tree of
// the user's registry.
func ForProgram() Which { return Which{kind: 3} }

// Open is how a tree is opened. Nothing is on unless it is asked for: a tree
// is opened to read, its trust list is left as it is, and nobody is switched
// to.
type Open struct {
	// Which is the tree to open.
	Which Which
	// Remote is what reaches outside the tree: the lookup of a publisher's
	// trust, and the stores repositories are in. It may be nil: what only
	// reads the tree needs none, and what has to reach outside is then
	// [orbital.CodeInvalidRequest], and says that one is to be given.
	// [NewOnline] makes the standard one.
	Remote tree.Remote
	// Writable is to change the tree, and not only to read it.
	Writable bool
	// ManagedRepositories is the repositories of a program that manages the
	// tree's trust list itself, when Managed is set: all of them. Each time
	// the tree is opened to be changed, its trust list is made to be these,
	// whole: what is missing is added, what differs is changed, and what is
	// not among them is removed. ops sets neither, and the list is the
	// user's.
	//
	// For a tree that is made, they are the repositories it begins with,
	// whether Managed is set or not.
	ManagedRepositories []tree.TrustEntry
	Managed             bool
	// Channels is the channels every repository of the trust list is read
	// in, in the place of those of its entry: at least one. With nil, each
	// is read in the channels of its entry. One that is not nil and has
	// none at all is [orbital.CodeInvalidChannel] when the tree is opened.
	//
	// It is of what is opened and not of the tree: nothing is written, and
	// the trust list keeps the channels it has. It holds wherever what the
	// repositories have is read: how a name stands and its releases,
	// searching, resolving a name, proposing and applying a change,
	// fetching, and what a repository has that the tree takes. Publishing is
	// not changed by it, and neither is a refresh: the metadata a tree keeps
	// is of every channel.
	Channels []repository.Channel
	// Security is how publishers' keys are checked, in the place of what
	// the tree's configuration says: [tree.SecurityOffline] to look nothing
	// up and use the trust the tree has, however old it is, or
	// [tree.SecurityDefault] to look up what has run out for a tree that is
	// offline. Empty is as the configuration says.
	//
	// It is of what is opened and not of the tree: nothing is written, and
	// the configuration says what it said.
	Security tree.Security
	// SwitchUser is to switch user where a tree that is opened to be changed
	// is another user's: a user on a tree that root owns runs the program
	// again under sudo, and root on a user's tree becomes that user.
	SwitchUser bool
	// Sudo is the sudo to run, where it is not in one of [SudoPlaces].
	Sudo string
	// NameTree is how the program names a tree before what it was asked, for
	// when it is run again under sudo: what is run again is then told the
	// tree, and does not look for it. It returns the arguments that say the
	// tree at a path. It is left nil where the tree was named to the program
	// already, in what it was asked: that is passed as it was.
	NameTree func(root string) []string
	// Chooser is who chooses when a name without a publisher is more than
	// one package, or nil.
	Chooser Chooser
	// Renderer is what evaluates a package's templates when the tree is
	// configured: the package template gives one, which evaluates with Pkl.
	// It may be nil: what evaluates no template needs none, and evaluating
	// one is then [orbital.CodeInvalidRequest], and says that one is to be
	// given.
	Renderer TemplateRenderer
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
		return "", errorf(orbital.CodeNoTree, "no tree: no current tree is set")
	case 2:
		program, err := os.Executable()
		if err != nil {
			return "", ioAt("the program", err)
		}
		if root, ok := tree.TreeOf(program); ok {
			return root, nil
		}
		return "", errorf(orbital.CodeNoTree, "no tree: %s is not installed in a tree", program)
	case 3:
		// the tree the program is in, which is the same whoever runs it and
		// asks nothing of a registry
		if program, err := os.Executable(); err == nil {
			if root, ok := tree.TreeOf(program); ok {
				return root, nil
			}
		}
		// and for a program in no tree, the current one. What sudo runs for
		// somebody has no registry to ask: the registry is of who asked
		if !OnBehalf() {
			current := Open{Which: Current(), Registry: o.Registry}
			if root, err := current.Root(); err == nil {
				return root, nil
			} else if !errors.Is(err, orbital.CodeNoTree) {
				return "", err
			}
		}
		return "", errorf(orbital.CodeNoTree, "no tree: this program is not installed in a tree and no current tree is set")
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
	opened.SetSecurity(o.Security)
	if len(o.Channels) > 0 {
		// at least one, so it is not refused
		opened.SetChannels(o.Channels)
	}
	remote := o.Remote
	if remote == nil {
		remote = noRemote{}
	}
	return &Orbital{tree: opened, remote: remote, chooser: o.Chooser, renderer: o.Renderer, clock: clock, registry: o.Registry}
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
	// what the tree is to be and to have is looked at before anything is
	// made, or destroyed to make room
	if _, err := tree.NewConfig(config.Platform); err != nil {
		return nil, err
	}
	if err := o.channelsSaid(); err != nil {
		return nil, err
	}
	listed := map[repository.RepositoryName]bool{}
	for _, entry := range o.ManagedRepositories {
		if err := entry.Validate(); err != nil {
			return nil, err
		}
		if listed[entry.Repository()] {
			return nil, errorf(orbital.CodeInvalidRepository, "%s is listed more than once", entry.Repository())
		}
		listed[entry.Repository()] = true
	}
	if o.Force && tree.IsTree(root) {
		// as whoever the tree that is there is to be changed by
		if err := o.switchUser(root); err != nil {
			return nil, err
		}
		there, err := o.treeAt(root, tree.Writable)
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
	opened.SetSecurity(o.Security)
	opened.Logger().Info("created a tree", "tree", root, "platform", config.Platform.String())
	state, err := opened.State()
	if err == nil {
		// all of them, or none
		_, err = state.SetRepositories(o.ManagedRepositories)
		state.Close()
	}
	if err != nil {
		opened.Close()
		return nil, err
	}
	return o.orbital(opened), nil
}

// switchUser switches user, where that was asked for and the tree at root is
// another user's: root on a user's tree becomes that user, and a user on a
// tree that root owns runs the program again under sudo, which does not
// return.
func (o Open) switchUser(root string) error {
	if !o.SwitchUser || !tree.IsTree(root) {
		return nil
	}
	info, err := os.Stat(root)
	if err != nil {
		return ioAt(root, err)
	}
	owner := info.Sys().(*syscall.Stat_t).Uid
	switch {
	case os.Geteuid() == 0:
		if _, err := tree.BecomeOwner(root); err != nil {
			return err
		}
	case owner == 0:
		if o.Logger != nil {
			o.Logger.Info("the tree is owned by root: re-running under sudo", "tree", root)
		}
		return o.runAgain(root)
	}
	return nil
}

// Open opens the tree.
//
// Where the tree is opened to be changed and switching user was asked for,
// that comes first, and may not return: see SwitchUser. Then the tree is
// opened, and where repositories were declared and no transaction is open,
// the trust list is made to be them.
//
// It fails as [Open.Root] and [tree.Open] do: with [orbital.CodePrivileged] and
// [orbital.CodeNotOwner] where the tree is another user's and switching was
// not asked for; with [orbital.CodePrivileged] too where no sudo is found;
// and as changing the trust list does.
func (o Open) Open(ctx context.Context) (*Orbital, error) {
	root, err := o.Root()
	if err != nil {
		return nil, err
	}
	if err := o.channelsSaid(); err != nil {
		return nil, err
	}
	access := tree.ReadOnly
	if o.Writable {
		access = tree.Writable
	}
	if o.Writable {
		if err := o.switchUser(root); err != nil {
			return nil, err
		}
	}
	opened, err := o.treeAt(root, access)
	if err != nil {
		return nil, err
	}
	if o.Writable && o.Managed {
		if err := reconcile(opened, o.ManagedRepositories); err != nil {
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
	// said before a tree is made or anything of one is changed
	if err := file.Validate(); err != nil {
		return nil, err
	}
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
					"invalid platform: a tree cannot be created for this machine's platform: set `os` and `arch` in the Treefile")
			}
			machine = current
		}
		config, err := file.Config(machine)
		if err != nil {
			return nil, err
		}
		// where what is given by its short name is, before a tree is made
		security := config.Security
		if o.Security != "" {
			security = o.Security
		}
		var remote tree.Remote = noRemote{}
		if o.Remote != nil {
			remote = o.Remote
		}
		records := map[opki.Domain][]opki.Repo{}
		found, err := trustEntriesOf(file, nil, security, func(name repository.RepositoryName) (repository.Address, error) {
			if _, looked := records[name.Publisher]; !looked {
				lookedUp, err := tree.RepositoryRecords(remote, name.Publisher)
				if err != nil {
					return repository.Address{}, err
				}
				records[name.Publisher] = lookedUp
			}
			return repository.Find(name, records[name.Publisher])
		})
		if err != nil {
			return nil, err
		}
		o.ManagedRepositories, o.Managed = found, true
		made, err := o.Init(config)
		if err != nil {
			return nil, err
		}
		made.tree.SetRepositoryRecords(records)
		return made, nil
	}
	said := o.Security
	o.ManagedRepositories, o.Managed = nil, false
	opened, err := o.Open(ctx)
	if err != nil {
		return nil, err
	}
	settle := func() error {
		held := opened.tree.Config()
		if (file.OS != "" && file.OS != held.Platform.OS) || (file.Arch != "" && file.Arch != held.Platform.Arch) {
			return errorf(orbital.CodeInvalidPlatform,
				"invalid platform %q: the tree is for this platform, but the Treefile specifies a different one", held.Platform)
		}
		open, err := opened.Unfinished()
		if err != nil {
			return err
		}
		if open != nil {
			return errorf(orbital.CodeUnfinishedTransaction,
				"transaction %[1]s is unfinished", *open)
		}
		config, err := file.Config(held.Platform)
		if err != nil {
			return err
		}
		// where what is given by its short name is, before anything changes
		security := config.Security
		if said != "" {
			security = said
		}
		has, err := opened.Repositories()
		if err != nil {
			return err
		}
		found, err := trustEntriesOf(file, has, security, func(name repository.RepositoryName) (repository.Address, error) {
			return opened.tree.Resolve(opened.remote, name)
		})
		if err != nil {
			return err
		}
		if err := opened.tree.SetConfig(config); err != nil {
			return err
		}
		return reconcile(opened.tree, found)
	}
	if err := settle(); err != nil {
		opened.Close()
		return nil, err
	}
	return opened, nil
}

// treeAt opens the tree at root.
func (o Open) treeAt(root string, access tree.Access) (*tree.Tree, error) {
	return tree.Open(root, access)
}

// channelsSaid says whether the channels to read every repository in, where
// they were said, are at least one: said before anything is opened or made.
func (o Open) channelsSaid() error {
	if o.Channels != nil && len(o.Channels) == 0 {
		return errorf(orbital.CodeInvalidChannel,
			"invalid channel: no channels were given to read the repositories in: at least one is required")
	}
	return nil
}

// runAgain runs the program again under sudo, in the place of this one.
// What is returned is why that could not be done.
func (o Open) runAgain(root string) error {
	sudo := FindSudo(o.Sudo)
	if sudo == "" {
		return errorf(orbital.CodePrivileged, "sudo was not found, and %s is owned by root: root privileges are required to change it", root)
	}
	// its own file, with symlinks followed: what is run by its name through
	// the current tree's symlink is run again as what it is
	program, err := os.Executable()
	if err == nil {
		program, err = filepath.EvalSymlinks(program)
	}
	if err != nil {
		return ioAt("the program", err)
	}
	// where sudo will ask for a password, why it asks is said first
	if exec.Command(sudo, "-n", "true").Run() != nil && o.Logger != nil {
		o.Logger.Warn("the tree is owned by root: root privileges are required to change it, so sudo will ask for a password", "tree", root)
	}
	// what is run again is told the tree, where the program says how
	var arguments []string
	if o.NameTree != nil {
		arguments = o.NameTree(root)
	}
	argv := SudoCommand(sudo, program, append(arguments, os.Args[1:]...))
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

// OnBehalf reports whether this was run by sudo for somebody: it is root, and
// sudo says who asked. The registry of trees is of who asked, so what is run
// for them neither reads one nor writes one.
func OnBehalf() bool {
	asked := os.Getenv("SUDO_UID")
	return os.Geteuid() == 0 && asked != "" && asked != "0"
}

// SudoCommand returns the command that runs program again under sudo with
// the arguments it was run with, as what a program is run with: the first is
// the name it goes by. Nothing of the environment is asked to be carried but
// [NoBanner], and no shell is between.
func SudoCommand(sudo, program string, arguments []string) []string {
	return append([]string{sudo, NoBanner + "=true", program}, arguments...)
}

// reconcile makes the trust list be declared, whole or not at all: see
// [tree.State.SetRepositories]. A tree with a transaction open is left as it
// is.
func reconcile(opened *tree.Tree, declared []tree.TrustEntry) error {
	state, err := opened.State()
	if err != nil {
		return err
	}
	defer state.Close()
	if open, err := state.Unfinished(); err != nil || open != nil {
		return err
	}
	done, err := state.SetRepositories(declared)
	for _, one := range done {
		opened.Logger().Info("the tree's repositories were changed", "repository", one.Repository, "done", one.Done)
	}
	return err
}

// Orbital is Orbital on one tree. Whoever opens one closes it.
type Orbital struct {
	tree    *tree.Tree
	remote  tree.Remote
	chooser Chooser
	// renderer is what evaluates a template, or nil.
	renderer TemplateRenderer
	clock    func() time.Time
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

// bring brings a package that was given as a file or by a URL. One at a URL
// is fetched, and kept until this is closed.
func (o *Orbital) bring(given string) (*Brought, error) {
	if o.fetched == "" {
		dir, err := os.MkdirTemp("", "orbital-*")
		if err != nil {
			return nil, ioAt(os.TempDir(), err)
		}
		o.fetched = dir
	}
	return Bring(o.remote, given, o.fetched)
}

// ProposeInstall proposes installing targets: packages that are asked for by
// name, and packages that are given as a file or by a URL, together. See
// [ProposeWith] for how one that is given takes part.
//
// One that names a version, a release or a build, is installed at that
// version: where another build of the package is installed, it is replaced
// by the one that is named, whether that is newer or older. This is how a
// package is moved to a version that is chosen, and an update is not: an
// update names no version.
//
// One at a URL is fetched now, to a place that is kept until this is closed.
func (o *Orbital) ProposeInstall(targets ...InstallTarget) (*Proposal, error) {
	var requests []orbital.Request
	var brought []Brought
	for _, target := range targets {
		given := target.File
		if given == "" {
			given = target.URL
		}
		if given == "" {
			requests = append(requests, target.Request)
			continue
		}
		one, err := o.bring(given)
		if err != nil {
			return nil, err
		}
		brought = append(brought, *one)
	}
	// read once, for the names and for the solving
	catalog, err := CatalogOf(o.tree)
	if err != nil {
		return nil, err
	}
	jobs, err := InstallJobsIn(catalog, requests, o.chooser)
	if err != nil {
		return nil, err
	}
	return ProposeFrom(o.tree, catalog, jobs, brought)
}

// ProposeRemove proposes removing the packages names name, and with
// [RemoveDependents] what needs each too.
func (o *Orbital) ProposeRemove(dependents Dependents, names ...orbital.Reference) (*Proposal, error) {
	jobs, err := RemoveJobs(o.tree, names, dependents, o.chooser)
	if err != nil {
		return nil, err
	}
	return Propose(o.tree, jobs)
}

// ProposeUpdate proposes updating the packages names name, or with none,
// every installed package: each is moved to the best there is to install of
// it. No version is named, and none can be: a package is moved to a version
// that is chosen by installing that version.
func (o *Orbital) ProposeUpdate(names ...orbital.Reference) (*Proposal, error) {
	jobs, err := UpdateJobs(o.tree, names, o.chooser)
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
	requirements, err := file.Requirements()
	if err != nil {
		return nil, err
	}
	return ProposeExactly(o.tree, requirements)
}

// ApplyTreefile makes the tree's packages be what a Treefile lists:
// refreshed, proposed, and applied. The tree is one that was opened with the
// file: see [Open.WithTreefile].
//
// A repository that cannot be refreshed does not stop it: what the tree has
// of it is used, and a package that cannot be had is the error.
func (o *Orbital) ApplyTreefile(file *Treefile) (*Applied, error) {
	if _, err := o.Refresh(); err != nil {
		return nil, err
	}
	return o.do(o.ProposeTreefile(file))
}

// Apply applies a proposal, and returns the transaction it made, or nil
// where there was nothing to do.
func (o *Orbital) Apply(proposal *Proposal) (*Applied, error) {
	return Apply(o.tree, o.remote, proposal, o.clock())
}

func (o *Orbital) do(proposal *Proposal, err error) (*Applied, error) {
	if err != nil {
		return nil, err
	}
	return o.Apply(proposal)
}

// Install installs what requests ask for: proposed, and applied.
func (o *Orbital) Install(targets ...InstallTarget) (*Applied, error) {
	return o.do(o.ProposeInstall(targets...))
}

// Remove removes the packages names name: proposed, and applied.
func (o *Orbital) Remove(dependents Dependents, names ...orbital.Reference) (*Applied, error) {
	return o.do(o.ProposeRemove(dependents, names...))
}

// Update updates the packages names name, or with none, every installed
// package: proposed, and applied.
func (o *Orbital) Update(names ...orbital.Reference) (*Applied, error) {
	return o.do(o.ProposeUpdate(names...))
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
		err = errorf(orbital.CodeNoSuchTransaction, "transaction %s not found", id)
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

// Snapshot returns the trust snapshot the tree has for a publisher, or nil,
// and whether it has run out: see [tree.Tree.Snapshot]. Nothing is looked up.
func (o *Orbital) Snapshot(publisher opki.Domain) (*tree.Snapshot, error) {
	return o.tree.Snapshot(publisher, o.clock())
}

// SetConfig writes the tree's configuration again, as config: see
// [tree.Tree.SetConfig]. The platform is what a tree is for, and is not
// changed.
func (o *Orbital) SetConfig(config tree.Config) error { return o.tree.SetConfig(config) }

// Available returns how every name stands.
func (o *Orbital) Available() ([]PackageStatus, error) { return Available(o.tree) }

// Status returns how the name a request names stands.
func (o *Orbital) Status(request orbital.Reference) (*PackageStatus, error) {
	name, err := Resolve(o.tree, request, o.chooser)
	if err != nil {
		return nil, err
	}
	return Status(o.tree, name)
}

// Releases returns the releases of the name a request names: what is
// installed of it and what there is to install, with the builds of one
// release taken together. The name is resolved as [Orbital.Status] resolves
// it.
//
// It fails with [orbital.CodeNoSuchPackage] where nothing of the name is
// installed and no repository of the trust list has it.
func (o *Orbital) Releases(request orbital.Reference) (*Releases, error) {
	name, err := Resolve(o.tree, request, o.chooser)
	if err != nil {
		return nil, err
	}
	return ReleasesIn(o.tree, name)
}

// Search returns the releases of every name that is installed or that there
// is to install and is what query asks for, in the order of the names: see
// [Search].
func (o *Orbital) Search(query Query) ([]Releases, error) { return Search(o.tree, query) }

// InstalledMatching returns the installed packages that are what query asks
// for, in the order of the names.
func (o *Orbital) InstalledMatching(query Query) ([]solve.Installed, error) {
	return InstalledMatching(o.tree, query)
}

// OwnerOf returns the installed package that has the file at path, or nil
// where the path is not in this tree or no package has a file there: see
// [OwnerOf].
func (o *Orbital) OwnerOf(path string) (*orbital.PackageName, error) { return OwnerOf(o.tree, path) }

// OwnPackage returns the installed package the program that is running
// belongs to: the one that has the program's own file, with symlinks
// followed. It is nil where the program is not in this tree, or is a file no
// package put there.
func (o *Orbital) OwnPackage() (*orbital.PackageName, error) {
	program, err := os.Executable()
	if err != nil {
		return nil, ioAt("the program", err)
	}
	return o.OwnerOf(program)
}

// Info returns the header of the package a request names.
func (o *Orbital) Info(request orbital.Reference) (*orbital.Header, error) {
	name, err := Resolve(o.tree, request, o.chooser)
	if err != nil {
		return nil, err
	}
	return Info(o.tree, name)
}

// Contents returns what the installed package a request names has in the
// tree.
func (o *Orbital) Contents(request orbital.Reference) (*orbital.Manifest, error) {
	name, err := ResolveInstalled(o.tree, request, o.chooser)
	if err != nil {
		return nil, err
	}
	return Contents(o.tree, name)
}

// Refresh refreshes the tree.
func (o *Orbital) Refresh() (*tree.RefreshReport, error) { return o.tree.Refresh(o.remote, o.clock()) }

// Freeze freezes the installed packages names name, so that each stays as it
// is, and returns whether each was changed by this.
func (o *Orbital) Freeze(names ...orbital.Reference) ([]bool, error) { return o.frozen(true, names) }

// Thaw thaws the installed packages names name, and returns whether each was
// changed by this.
func (o *Orbital) Thaw(names ...orbital.Reference) ([]bool, error) { return o.frozen(false, names) }

func (o *Orbital) frozen(frozen bool, requests []orbital.Reference) ([]bool, error) {
	if err := writable(o.tree); err != nil {
		return nil, err
	}
	var changed []bool
	// what is installed is read once, and the state opened once
	installed := &held{tree: o.tree}
	err := o.state(func(state *tree.State) error {
		for _, request := range requests {
			name, err := installed.resolve(request, o.chooser)
			if err != nil {
				return err
			}
			was, err := state.SetFrozen(name, frozen)
			if err != nil {
				return err
			}
			changed = append(changed, was)
		}
		return nil
	})
	if err != nil {
		return nil, err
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

// ResolveRepository returns where the repository named is, by the records
// its publisher has in DNS, looked up now: see [tree.Tree.Resolve]. It is
// how a repository is added by its short name: what is found is the address
// of a [tree.NamedTrustEntry]. It fails as [tree.Tree.Resolve] does, and
// with [orbital.CodeInvalidRequest] where the tree's security is offline,
// which looks nothing up.
func (o *Orbital) ResolveRepository(named repository.RepositoryName) (repository.Address, error) {
	if o.tree.Security() == tree.SecurityOffline {
		return repository.Address{}, errorf(orbital.CodeInvalidRequest,
			"%s: a repository is added by its short name by looking up where it is, which is not done with "+
				"the security `offline`: give its address instead", named)
	}
	return o.tree.Resolve(o.remote, named)
}

// UpdateRepository changes a repository of the trust list.
func (o *Orbital) UpdateRepository(entry tree.TrustEntry) error {
	return o.change(func(state *tree.State) error { return state.UpdateRepository(entry) })
}

// RemoveRepository takes a repository out of the trust list.
func (o *Orbital) RemoveRepository(name repository.RepositoryName) (removed *tree.TrustEntry, err error) {
	err = o.change(func(state *tree.State) error {
		removed, err = state.RemoveRepository(name)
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
func (o *Orbital) destroyed(may func() error, destroy func() error) (failed error) {
	// whether the tree may be destroyed, and forgotten, is said before
	// anything is deleted
	if err := may(); err != nil {
		return err
	}
	// the registry is of who asked: what sudo runs for them leaves it, and
	// the tree is then listed there as one that is gone
	if OnBehalf() && o.registry == "" {
		if o.fetched != "" {
			os.RemoveAll(o.fetched)
			o.fetched = ""
		}
		return destroy()
	}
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
			if err := registry.MayForget(found.Name); err != nil {
				return err
			}
			logger := o.tree.Logger()
			// once it is gone, so that one that could not be destroyed is
			// still known
			defer func() {
				if failed != nil {
					return
				}
				if _, failed = registry.Forget(found.Name); failed == nil {
					logger.Info("unregistered a tree", "name", found.Name.String())
				}
			}()
		}
	}
	if o.fetched != "" {
		os.RemoveAll(o.fetched)
		o.fetched = ""
	}
	return destroy()
}

// Destroy destroys the tree: see [tree.Tree.Destroy]. A tree that the
// registry has is then forgotten there, as [tree.Registry.Forget] does it:
// where it is the current tree, the first of the rest is made current, and
// the current tree that is the only one is not destroyed, which is
// [orbital.CodeInvalidRequest], with nothing deleted. It is closed.
func (o *Orbital) Destroy() error { return o.destroyed(o.tree.MayDestroy, o.tree.Destroy) }

// Purge destroys the tree and everything in its directory: see
// [tree.Tree.Purge]. It is forgotten in the registry as [Orbital.Destroy]
// forgets it. It is closed.
func (o *Orbital) Purge() error { return o.destroyed(o.tree.MayPurge, o.tree.Purge) }

// Fetch fetches the package each of requests asks for into dir, for
// platform, or with nil for what the tree is for: see [FetchPackages]. A name
// without a publisher is resolved among what the tree has to install.
func (o *Orbital) Fetch(dir string, platform *orbital.Platform, requests ...orbital.Request) ([]string, error) {
	var requirements []orbital.Requirement
	// read once, and only if a name has to be looked for
	var catalog *Catalog
	for _, request := range requests {
		if catalog == nil && request.Reference.Publisher.IsZero() {
			read, err := CatalogOf(o.tree)
			if err != nil {
				return nil, err
			}
			catalog = read
		}
		name, err := ResolveIn(catalog, request.Reference, o.chooser)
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

// Repository returns a repository of the trust list, to read what it has
// and to change it: see [TrustedRepository]. It fails with
// [orbital.CodeNoSuchRepository] where the trust list has none of the name.
func (o *Orbital) Repository(name repository.RepositoryName) (*TrustedRepository, error) {
	return trustedRepository(o.tree, o.remote, name, o.clock())
}

// trustEntriesOf returns the entries of a trust list that file says: those it
// gives by where they are, and then those it gives by their short names,
// each as one that was added by its short name is, with where it is.
//
//   - One that the tree has by its short name already, among held, is where
//     the tree last found it: nothing is looked up for it, and where it is
//     now is found when the tree next reaches it.
//   - Any other is found now, by find, which looks up its publisher's
//     records: as adding one by its short name does.
//
// It fails as find does, and with [orbital.CodeInvalidRequest] where one is
// to be found and the security is offline, which looks nothing up.
func trustEntriesOf(file *Treefile, held []tree.TrustEntry, security tree.Security,
	find func(repository.RepositoryName) (repository.Address, error)) ([]tree.TrustEntry, error) {
	entries := slices.Clone(file.Repositories)
	for _, named := range file.Named {
		at := slices.IndexFunc(held, func(entry tree.TrustEntry) bool {
			return entry.Shorthand && entry.Repository() == named.Name
		})
		var address repository.Address
		switch {
		case at >= 0:
			address = held[at].Address
		case security == tree.SecurityOffline:
			return nil, errorf(orbital.CodeInvalidRequest,
				"%s: a repository is added by its short name by looking up where it is, which is not done with "+
					"the security `offline`: give its address instead", named.Name)
		default:
			var err error
			if address, err = find(named.Name); err != nil {
				return nil, err
			}
		}
		entries = append(entries, named.At(address))
	}
	return entries, nil
}

// noRemote is what reaches outside a tree where nothing was given to: it
// reaches nothing, and says so.
type noRemote struct{}

func (noRemote) none() error {
	return errorf(orbital.CodeInvalidRequest,
		"network access: no remote was provided when the tree was opened. Use NewOnline to create the default one")
}

func (n noRemote) Trust(opki.Domain, *opki.DomainTrust) (*opki.DomainTrust, error) {
	return nil, n.none()
}

func (n noRemote) Chain(opki.Domain, opki.KeyID) (*opki.DomainTrust, error) { return nil, n.none() }

func (n noRemote) Repositories(opki.Domain) ([]opki.Repo, error) { return nil, n.none() }

func (n noRemote) Source(tree.TrustEntry) (ostore.Source, error) { return nil, n.none() }

func (n noRemote) Store(tree.TrustEntry) (ostore.Store, error) { return nil, n.none() }

func (n noRemote) Fetch(string, io.Writer) error { return n.none() }
