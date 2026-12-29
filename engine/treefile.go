package engine

import (
	"encoding/json"
	"fmt"
	"slices"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Treefiles: what a tree is to be, written in Pkl.
//
// A Treefile amends orbital:/treefile.pkl, which the schema package carries,
// and is evaluated in the program, as a tree's tree.pkl is. It says the
// tree's platform, how it verifies, its repositories and its packages, and
// it is all of them: applying it makes the tree be what it says.
//
// Nothing is evaluated here: this package has no Pkl in it. The package
// treefile evaluates a Treefile, with treefile.Load, and gives what it
// evaluated to [TreefileOf].

// TreefileName is the name a Treefile has.
const TreefileName = "Treefile"

// Treefile is what a Treefile says.
type Treefile struct {
	// OS is the operating system the tree's packages are for, or "" where
	// it is not said.
	OS orbital.OS
	// Arch is the architecture the tree's packages are for, or "" where it
	// is not said.
	Arch       orbital.Arch
	Security   tree.Security
	Reversible uint16
	// Repositories are the tree's repositories: all of them.
	Repositories []tree.TrustEntry
	// Packages are the tree's packages, each with its publisher: these and
	// what they need are all the tree has.
	Packages []orbital.Request
}

// fields is the fields of an evaluated object, each taken once. One that is
// absent and one that is null are the same.
type fields struct {
	what   string
	fields map[string]any
}

func invalidTreefile(format string, args ...any) error {
	return errorf(orbital.CodeInvalidTreefile, "invalid Treefile: "+format, args...)
}

func fieldsOf(value any, what string) (*fields, error) {
	object, isObject := value.(map[string]any)
	if !isObject {
		return nil, invalidTreefile("%s must be an object", what)
	}
	return &fields{what: what, fields: object}, nil
}

func (f *fields) take(name string) any {
	value := f.fields[name]
	delete(f.fields, name)
	return value
}

func (f *fields) wrong(name, must string) error {
	return invalidTreefile("`%s` in %s must be %s", name, f.what, must)
}

// text takes a field that is text, and says whether it was there.
func (f *fields) text(name string) (string, bool, error) {
	switch value := f.take(name).(type) {
	case nil:
		return "", false, nil
	case string:
		return value, true, nil
	}
	return "", false, f.wrong(name, "a string")
}

func (f *fields) list(name string) ([]any, error) {
	switch value := f.take(name).(type) {
	case nil:
		return nil, nil
	case []any:
		return value, nil
	}
	return nil, f.wrong(name, "a listing")
}

// number takes a field that is a whole number from 0 to most, or gives
// unless where it is not there.
func (f *fields) number(name string, most, unless uint64) (uint64, error) {
	value := f.take(name)
	if value == nil {
		return unless, nil
	}
	if number, isNumber := value.(json.Number); isNumber {
		if whole, err := number.Int64(); err == nil && whole >= 0 && uint64(whole) <= most {
			return uint64(whole), nil
		}
	}
	return 0, f.wrong(name, fmt.Sprintf("an integer from 0 to %d", most))
}

func (f *fields) boolean(name string, unless bool) (bool, error) {
	switch value := f.take(name).(type) {
	case nil:
		return unless, nil
	case bool:
		return value, nil
	}
	return false, f.wrong(name, "true or false")
}

// finish says what is left that was not asked for.
func (f *fields) finish() error {
	for name := range f.fields {
		return invalidTreefile("unknown field %q in %s", name, f.what)
	}
	return nil
}

// TreefileOf returns the Treefile that a file evaluated to: evaluated is the
// file's value as the schema package gives it, an object whose numbers are
// [json.Number]. The package treefile evaluates the file, with
// treefile.Load, and gives what it is here.
//
// It fails with [orbital.CodeInvalidTreefile] when evaluated is not the
// shape of a Treefile, and with the error of whichever rule a value breaks.
func TreefileOf(evaluated any) (*Treefile, error) {
	top, err := fieldsOf(evaluated, "the Treefile")
	if err != nil {
		return nil, err
	}
	file := &Treefile{}
	// what it was given is in what it says by now
	top.take("properties")

	osText, saidOS, err := top.text("os")
	if err != nil {
		return nil, err
	}
	if saidOS {
		if file.OS, err = orbital.ParseOS(osText); err != nil {
			return nil, err
		}
	}
	archText, saidArch, err := top.text("arch")
	if err != nil {
		return nil, err
	}
	if saidArch {
		if file.Arch, err = orbital.ParseArch(archText); err != nil {
			return nil, err
		}
	}
	if file.OS == orbital.OSAll || file.Arch == orbital.ArchAll {
		return nil, invalidTreefile("`os` and `arch` must name a specific operating system and architecture, not `all`")
	}
	if saidOS && saidArch {
		if _, err := orbital.NewPlatform(file.OS, file.Arch); err != nil {
			return nil, err
		}
	}
	security, said, err := top.text("security")
	if err != nil {
		return nil, err
	}
	switch {
	case !said, security == string(tree.SecurityDefault):
		file.Security = tree.SecurityDefault
	case security == string(tree.SecurityOffline):
		file.Security = tree.SecurityOffline
	default:
		return nil, invalidTreefile("`security` must be `default` or `offline`, found %q", security)
	}
	reversible, err := top.number("reversible", 65535, 5)
	if err != nil {
		return nil, err
	}
	file.Reversible = uint16(reversible)

	repositories, err := top.list("repositories")
	if err != nil {
		return nil, err
	}
	for _, value := range repositories {
		entry, err := treefileRepository(value)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(file.Repositories, func(other tree.TrustEntry) bool {
			return other.Repository() == entry.Repository()
		}) {
			return nil, invalidTreefile("repository %s is listed more than once", entry.Repository())
		}
		file.Repositories = append(file.Repositories, entry)
	}

	packages, err := top.list("packages")
	if err != nil {
		return nil, err
	}
	for _, value := range packages {
		text, isText := value.(string)
		if !isText {
			return nil, top.wrong("packages", "a listing of strings")
		}
		request, err := orbital.ParseRequest(text)
		if err != nil {
			return nil, err
		}
		if request.Reference.Publisher.IsZero() {
			return nil, invalidTreefile("package %q must include its publisher, as publisher/name", text)
		}
		if slices.ContainsFunc(file.Packages, func(other orbital.Request) bool {
			return other.Reference == request.Reference
		}) {
			return nil, invalidTreefile("package %s is listed more than once", request.Reference)
		}
		file.Packages = append(file.Packages, request)
	}
	if err := top.finish(); err != nil {
		return nil, err
	}
	if err := file.Validate(); err != nil {
		return nil, err
	}
	return file, nil
}

// treefileRepository reads a repository of a Treefile.
func treefileRepository(value any) (tree.TrustEntry, error) {
	none := tree.TrustEntry{}
	f, err := fieldsOf(value, "a repository")
	if err != nil {
		return none, err
	}
	text, said, err := f.text("address")
	if err != nil {
		return none, err
	}
	if !said {
		return none, invalidTreefile("`address` is required in a repository")
	}
	address, err := repository.ParseAddress(text)
	if err != nil {
		return none, err
	}
	listed, err := f.list("channels")
	if err != nil {
		return none, err
	}
	var channels []repository.Channel
	for _, value := range listed {
		text, isText := value.(string)
		if !isText {
			return none, f.wrong("channels", "a listing of strings")
		}
		channel, err := repository.ParseChannel(text)
		if err != nil {
			return none, err
		}
		if !slices.Contains(channels, channel) {
			channels = append(channels, channel)
		}
	}
	// in order, each once, as the trust list gives them back
	slices.SortFunc(channels, func(a, b repository.Channel) int {
		return compareText(a.String(), b.String())
	})
	entry := tree.NewTrustEntry(address, channels...)
	if text, said, err = f.text("publish"); err != nil {
		return none, err
	} else if said {
		publish, err := repository.ParseAddress(text)
		if err != nil {
			return none, err
		}
		entry.Publish = &publish
	}
	const most = 1<<32 - 1
	priority, err := f.number("priority", most, 0)
	if err != nil {
		return none, err
	}
	prune, err := f.number("prune", most, 0)
	if err != nil {
		return none, err
	}
	entry.Priority, entry.Prune = uint32(priority), uint32(prune)
	if entry.Enabled, err = f.boolean("enabled", true); err != nil {
		return none, err
	}
	if entry.FetchCredential, entry.HasFetchCredential, err = f.text("fetchCredential"); err != nil {
		return none, err
	}
	if entry.PublishCredential, entry.HasPublishCredential, err = f.text("publishCredential"); err != nil {
		return none, err
	}
	if err := f.finish(); err != nil {
		return none, err
	}
	if err := entry.Validate(); err != nil {
		return none, err
	}
	return entry, nil
}

func compareText(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Config returns the configuration of a tree that is made from the file on
// machine: what the file does not say of the platform is the machine's.
//
// It fails with [orbital.CodeInvalidPlatform] where the two are not a
// platform a tree may be for.
func (f *Treefile) Config(machine orbital.Platform) (tree.Config, error) {
	operatingSystem, arch := f.OS, f.Arch
	if operatingSystem == "" {
		operatingSystem = machine.OS
	}
	if arch == "" {
		arch = machine.Arch
	}
	platform, err := orbital.NewPlatform(operatingSystem, arch)
	if err != nil {
		return tree.Config{}, err
	}
	config, err := tree.NewConfig(platform)
	if err != nil {
		return tree.Config{}, err
	}
	config.Security, config.Reversible = f.Security, f.Reversible
	return config, nil
}

// Validate reports whether this is what a Treefile may say, by the rules a
// file is read by. One that was read is; one that a program made may not be,
// and is looked at before anything is done with it.
//
// It fails with [orbital.CodeInvalidTreefile] for a platform that is all, a
// repository or a package that is listed twice, and a package that is named
// without its publisher; with [orbital.CodeInvalidPlatform] for an operating
// system and an architecture that are no platform; and as
// [tree.TrustEntry.Validate] does.
func (f *Treefile) Validate() error {
	if f.OS == orbital.OSAll || f.Arch == orbital.ArchAll {
		return invalidTreefile("`os` and `arch` must name a specific operating system and architecture, not `all`")
	}
	if f.OS != "" && f.Arch != "" {
		if _, err := orbital.NewPlatform(f.OS, f.Arch); err != nil {
			return err
		}
	}
	repositories := map[repository.RepositoryName]bool{}
	for _, entry := range f.Repositories {
		if err := entry.Validate(); err != nil {
			return err
		}
		if repositories[entry.Repository()] {
			return invalidTreefile("repository %s is listed more than once", entry.Repository())
		}
		repositories[entry.Repository()] = true
	}
	packages := map[string]bool{}
	for _, request := range f.Packages {
		if request.Reference.Publisher.IsZero() {
			return invalidTreefile("package %s must include its publisher, as publisher/name", request)
		}
		if packages[request.Reference.String()] {
			return invalidTreefile("package %s is listed more than once", request.Reference)
		}
		packages[request.Reference.String()] = true
	}
	return nil
}

// Requirements returns what the packages are as requirements, in the order
// of the file. It fails as [Treefile.Validate] does: nothing is left out of
// what a Treefile lists, since what is not listed is removed.
func (f *Treefile) Requirements() ([]orbital.Requirement, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	requirements := make([]orbital.Requirement, 0, len(f.Packages))
	for _, request := range f.Packages {
		name := orbital.PackageName{Publisher: request.Reference.Publisher, Name: request.Reference.Name}
		requirements = append(requirements, request.Requirement(name))
	}
	return requirements, nil
}
