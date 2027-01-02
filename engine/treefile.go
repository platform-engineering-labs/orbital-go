package engine

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Treefiles: what a tree is to be, written in Pkl.
//
// A Treefile amends orbital:/treefile.pkl, which the schema package carries,
// and is evaluated in the program, as a tree's tree.pkl is. It says the
// tree's platform, how it verifies, its repositories, its packages and what
// it is told, by namespace.
// Applied exactly it is all of them, and the tree is made what it says: laid
// over a tree's intent, it is added to what was said. See [WorkOut].
//
// Nothing is evaluated here: this package has no Pkl in it. The package
// treefile evaluates a Treefile, with treefile.Load, and gives what it
// evaluated to [TreefileOf].

// TreefileName is the name a Treefile has.
const TreefileName = "Treefile"

// DefaultHistory is how many transactions keep what they removed, where a
// Treefile does not say.
const DefaultHistory uint16 = 5

// Treefile is what a Treefile says. One that is its zero value says
// nothing.
type Treefile struct {
	// OS is the operating system the tree's packages are for, or "" where
	// it is not said.
	OS orbital.OS
	// Arch is the architecture the tree's packages are for, or "" where it
	// is not said.
	Arch orbital.Arch
	// Security is how what is installed is verified, or "" where it is not
	// said: it is then [tree.SecurityDefault].
	Security tree.Security
	// History is how many transactions keep what they removed, if
	// HasHistory: where it is not said, it is [DefaultHistory].
	History    uint16
	HasHistory bool
	// Repositories are the tree's repositories that are given by where
	// they are. With Named they are all of the tree's repositories.
	Repositories []tree.TrustEntry
	// Named are the tree's repositories that are given by their short
	// names, publisher/reponame: where each is is found when the Treefile
	// is applied, and again each time the tree reaches it.
	Named []NamedRepository
	// Packages are the tree's packages, each with its publisher: these and
	// what they need are all the tree has.
	Packages []orbital.Request
	// Told is what the tree is told, by namespace, each namespace's
	// settings in the order of their names: what a Treefile's config says.
	// A namespace that is here is exactly what is here of it, and one that
	// is not is not this Treefile's.
	Told map[string][]tree.Setting
	// Templates are the tree's own templates, each of a package and by a
	// name: in the order of the packages and then of the names.
	Templates []TreeTemplate
}

// TreeTemplate is a template a tree has of its own, for a package: see
// [Treefile.Templates].
//
// One of a name the package has a template of is in that one's place: its
// text is this one's, and where it is written and how are the package's but
// for what is said here. One of another name is the tree's alone, and says
// where it is written.
type TreeTemplate struct {
	// Package is the package it is of.
	Package orbital.PackageName
	// Name is what it is called.
	Name string
	// Text is the template itself.
	Text string
	// Path is where what it writes goes in a tree, or "" where that is not
	// said.
	Path orbital.TreePath
	// Mode is the permission bits of what it writes, or nil where they are
	// not said: no more than 0777, since the set-user-id, set-group-id and
	// sticky bits are not a tree's own template's to set.
	Mode *orbital.Mode
	// Owner and Group are who owns what it writes, or "" where that is not
	// said.
	Owner, Group orbital.Owner
}

// compare orders templates by their packages and then by their names.
func (t TreeTemplate) compare(other TreeTemplate) int {
	return cmp.Or(t.Package.Compare(other.Package), strings.Compare(t.Name, other.Name))
}

// readTemplate reads a template of a tree's own from what a Treefile
// evaluates to.
//
//   - Its text is said, as text, or is in a file beside the Treefile, at
//     source: one of the two. A file is read from beside, and what was read
//     is put with files. Where it is has no ".." in it and does not begin at
//     the root, so that it is beside the Treefile and is kept with it. With
//     beside "", there is nowhere to read one from.
//   - Its package is said with its publisher.
func readTemplate(value any, beside string, files *[]tree.IntentFile) (TreeTemplate, error) {
	none := TreeTemplate{}
	f, err := fieldsOf(value, "a template")
	if err != nil {
		return none, err
	}
	// a copy, so that taking a field leaves what was evaluated as it was
	f.fields = maps.Clone(f.fields)
	said, has, err := f.text("package")
	if err != nil {
		return none, err
	}
	if !has {
		return none, invalidTreefile("`package` is required in a template")
	}
	one := TreeTemplate{}
	if one.Package, err = orbital.ParsePackageName(said); err != nil {
		return none, invalidTreefile("the package %q of a template must be said with its publisher, as publisher/name", said)
	}
	if one.Name, has, err = f.text("name"); err != nil {
		return none, err
	}
	if !has {
		return none, invalidTreefile("`name` is required in a template")
	}
	if err := orbital.CheckTemplateName(one.Name); err != nil {
		return none, invalidTreefile("%s", err.Error())
	}
	what := "the template " + one.Name + " of " + one.Package.String()
	text, hasText, err := f.text("text")
	if err != nil {
		return none, err
	}
	source, hasSource, err := f.text("source")
	if err != nil {
		return none, err
	}
	switch {
	case hasText && hasSource:
		return none, invalidTreefile("%s says both `text` and `source`: it is to say one", what)
	case !hasText && !hasSource:
		return none, invalidTreefile("%s says neither `text` nor `source`: it is to say one", what)
	case hasText:
		one.Text = text
	default:
		if !besideTreefile(source) {
			return none, invalidTreefile("the `source` of %s, %q, must be a file beside the Treefile or beneath where it is", what, source)
		}
		if beside == "" {
			return none, invalidTreefile("%s is given by where its file is, %q, and there is nowhere to read it from", what, source)
		}
		at := filepath.Join(beside, filepath.FromSlash(source))
		read, err := os.ReadFile(at)
		if err == nil && !utf8.Valid(read) {
			err = errors.New("it is not valid UTF-8")
		}
		if err != nil {
			return none, invalidTreefile("the file of %s, %s, cannot be read: %v", what, at, err)
		}
		one.Text = string(read)
		*files = append(*files, tree.IntentFile{Path: source, Text: one.Text})
	}
	if said, has, err = f.text("path"); err != nil {
		return none, err
	} else if has {
		if one.Path, err = orbital.ParseTreePath(said); err != nil {
			return none, err
		}
	}
	// The bits that make what is written run as its owner, and the like,
	// are a package's to say, which is signed: a Treefile is not, and what
	// it writes in a tree that root owns would be root's.
	bits, has, err := f.number("mode", 0o777)
	if err != nil {
		return none, err
	}
	if has {
		mode := orbital.Mode(bits)
		one.Mode = &mode
	}
	if said, has, err = f.text("owner"); err != nil {
		return none, err
	} else if has {
		if one.Owner, err = orbital.ParseOwner(said); err != nil {
			return none, err
		}
	}
	if said, has, err = f.text("group"); err != nil {
		return none, err
	} else if has {
		if one.Group, err = orbital.ParseOwner(said); err != nil {
			return none, err
		}
	}
	if err := f.finish(); err != nil {
		return none, err
	}
	return one, nil
}

// besideTreefile reports whether source is where a file is beside a
// Treefile or beneath where it is: it does not begin at the root, and has no
// "." before it and no ".." in it.
func besideTreefile(source string) bool {
	if source == "" || strings.HasPrefix(source, "/") {
		return false
	}
	for index, part := range strings.Split(source, "/") {
		if part == ".." || (part == "." && index == 0) {
			return false
		}
	}
	return true
}

// templateValue is a template of a tree's own as a Treefile evaluates to
// one, with its text said.
func templateValue(template TreeTemplate) map[string]any {
	one := map[string]any{"package": template.Package.String(), "name": template.Name, "text": template.Text}
	if template.Path != "" {
		one["path"] = template.Path.String()
	}
	if template.Mode != nil {
		one["mode"] = numberOf(uint64(*template.Mode))
	}
	if template.Owner != "" {
		one["owner"] = template.Owner.String()
	}
	if template.Group != "" {
		one["group"] = template.Group.String()
	}
	return one
}

// ReservedNamespaces are the namespaces a Treefile does not say: they are
// the tree's own.
var ReservedNamespaces = []string{tree.TreeNamespace, tree.PropertiesNamespace, tree.SysNamespace}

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

// number takes a field that is a whole number from 0 to most, and says
// whether it was there.
func (f *fields) number(name string, most uint64) (uint64, bool, error) {
	value := f.take(name)
	if value == nil {
		return 0, false, nil
	}
	if number, isNumber := value.(json.Number); isNumber {
		if whole, err := number.Int64(); err == nil && whole >= 0 && uint64(whole) <= most {
			return uint64(whole), true, nil
		}
	}
	return 0, false, f.wrong(name, fmt.Sprintf("an integer from 0 to %d", most))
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
// treefile.Load, and gives what it is here. What [Treefile.Value] gives is
// read too, by the same rules.
//
// It fails with [orbital.CodeInvalidTreefile] when evaluated is not the
// shape of a Treefile, and with the error of whichever rule a value breaks.
func TreefileOf(evaluated any) (*Treefile, error) {
	file, _, err := TreefileWhole(evaluated)
	return file, err
}

// TreefileWhole is [TreefileOf], and returns too what the Treefile's
// properties came to, each by the name of its member: none, for one that
// has none.
func TreefileWhole(evaluated any) (*Treefile, map[string]any, error) {
	file, cameTo, _, err := TreefileBeside(evaluated, "")
	return file, cameTo, err
}

// TreefileBeside is [TreefileWhole] for a Treefile that is in the directory
// beside.
//
// A template that is given by where its file is has its text read from
// there, and not by Pkl: what was read is returned too, each where it was
// and its text, in the order of where they were. With beside "", there is
// nowhere to read from, and one that is given so is
// [orbital.CodeInvalidTreefile].
func TreefileBeside(evaluated any, beside string) (*Treefile, map[string]any, []tree.IntentFile, error) {
	file, cameTo := &Treefile{}, map[string]any{}
	files, err := file.read(evaluated, cameTo, beside)
	if err != nil {
		return nil, nil, nil, err
	}
	return file, cameTo, files, nil
}

// read makes the file be what evaluated says, and puts what its properties
// came to in cameTo. It returns the files that were read from beside.
func (file *Treefile) read(evaluated any, cameTo map[string]any, beside string) (files []tree.IntentFile, err error) {
	return files, file.readInto(evaluated, cameTo, beside, &files)
}

func (file *Treefile) readInto(evaluated any, cameTo map[string]any, beside string, files *[]tree.IntentFile) error {
	top, err := fieldsOf(evaluated, "the Treefile")
	if err != nil {
		return err
	}
	// what it was given is in what it says by now
	if members, isObject := top.take("properties").(map[string]any); isObject {
		for name, value := range members {
			cameTo[name] = value
		}
	}

	osText, saidOS, err := top.text("os")
	if err != nil {
		return err
	}
	if saidOS {
		if file.OS, err = orbital.ParseOS(osText); err != nil {
			return err
		}
	}
	archText, saidArch, err := top.text("arch")
	if err != nil {
		return err
	}
	if saidArch {
		if file.Arch, err = orbital.ParseArch(archText); err != nil {
			return err
		}
	}
	if file.OS == orbital.OSAll || file.Arch == orbital.ArchAll {
		return invalidTreefile("`os` and `arch` must name a specific operating system and architecture, not `all`")
	}
	if saidOS && saidArch {
		if _, err := orbital.NewPlatform(file.OS, file.Arch); err != nil {
			return err
		}
	}
	security, said, err := top.text("security")
	if err != nil {
		return err
	}
	switch {
	case !said:
	case security == string(tree.SecurityDefault):
		file.Security = tree.SecurityDefault
	case security == string(tree.SecurityOffline):
		file.Security = tree.SecurityOffline
	default:
		return invalidTreefile("`security` must be `default` or `offline`, found %q", security)
	}
	history, saidHistory, err := top.number("history", 65535)
	if err != nil {
		return err
	}
	file.History, file.HasHistory = uint16(history), saidHistory

	repositories, err := top.list("repositories")
	if err != nil {
		return err
	}
	for _, value := range repositories {
		entry, byName, err := treefileRepository(value)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(file.Repositories, func(other tree.TrustEntry) bool {
			return other.Repository() == entry.Repository()
		}) || slices.ContainsFunc(file.Named, func(other NamedRepository) bool {
			return other.Name == entry.Repository()
		}) {
			return invalidTreefile("repository %s is listed more than once", entry.Repository())
		}
		if byName {
			file.Named = append(file.Named, namedOf(entry))
		} else {
			file.Repositories = append(file.Repositories, entry)
		}
	}

	packages, err := top.list("packages")
	if err != nil {
		return err
	}
	for _, value := range packages {
		text, isText := value.(string)
		if !isText {
			return top.wrong("packages", "a listing of strings")
		}
		request, err := orbital.ParseRequest(text)
		if err != nil {
			return err
		}
		if request.Reference.Publisher.IsZero() {
			return invalidTreefile("package %q must include its publisher, as publisher/name", text)
		}
		if slices.ContainsFunc(file.Packages, func(other orbital.Request) bool {
			return other.Reference == request.Reference
		}) {
			return invalidTreefile("package %s is listed more than once", request.Reference)
		}
		file.Packages = append(file.Packages, request)
	}
	if file.Told, err = readTold(top.take("config")); err != nil {
		return err
	}
	templates, err := top.list("templates")
	if err != nil {
		return err
	}
	for _, value := range templates {
		template, err := readTemplate(value, beside, files)
		if err != nil {
			return err
		}
		file.Templates = append(file.Templates, template)
	}
	slices.SortStableFunc(file.Templates, TreeTemplate.compare)
	slices.SortFunc(*files, func(a, b tree.IntentFile) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Text, b.Text))
	})
	*files = slices.Compact(*files)
	if err := top.finish(); err != nil {
		return err
	}
	return file.Validate()
}

// NamedRepository is a repository a Treefile gives by its short name,
// publisher/reponame, and not by where it is: everything an entry of the
// trust list has but its address, which is found when the Treefile is
// applied.
type NamedRepository struct {
	// Name is which repository.
	Name repository.RepositoryName
	// Publish is where to publish to, if that is somewhere else than where
	// it is found, or nil.
	Publish *repository.Address
	// Channels are the channels the tree takes packages from, at least one.
	Channels []repository.Channel
	// Priority is which repository comes first: a lower number does.
	Priority uint32
	// Prune is how many versions of a package a publish keeps. 0 keeps them
	// all.
	Prune uint32
	// Enabled is whether the tree uses it.
	Enabled bool
	// FetchCredential is the name of the credential to fetch with, if
	// HasFetchCredential.
	FetchCredential    string
	HasFetchCredential bool
	// PublishCredential is the name of the credential to publish with, if
	// HasPublishCredential.
	PublishCredential    string
	HasPublishCredential bool
}

// At returns its entry in a trust list, found at address: one that was
// added by its short name, as [tree.NamedTrustEntry] is.
func (n NamedRepository) At(address repository.Address) tree.TrustEntry {
	return tree.TrustEntry{
		Address: address, Shorthand: true, Publish: n.Publish, Channels: n.Channels,
		Priority: n.Priority, Prune: n.Prune, Enabled: n.Enabled,
		FetchCredential: n.FetchCredential, HasFetchCredential: n.HasFetchCredential,
		PublishCredential: n.PublishCredential, HasPublishCredential: n.HasPublishCredential,
	}
}

// Validate fails as [tree.TrustEntry.Validate] does.
func (n NamedRepository) Validate() error { return n.At(nowhere(n.Name)).Validate() }

// nowhere is an address that stands for where a repository that is given by
// its short name is, for as long as only the rest of its entry is wanted.
// It is never kept and never opened.
func nowhere(name repository.RepositoryName) repository.Address {
	return repository.Address{
		Kind: repository.KindFile, URI: "file:///" + name.String(),
		Publisher: name.Publisher, Name: name.Name,
	}
}

// namedOf returns the repository an entry is of, as one given by its short
// name: the entry without where it is.
func namedOf(entry tree.TrustEntry) NamedRepository {
	return NamedRepository{
		Name: entry.Repository(), Publish: entry.Publish, Channels: entry.Channels,
		Priority: entry.Priority, Prune: entry.Prune, Enabled: entry.Enabled,
		FetchCredential: entry.FetchCredential, HasFetchCredential: entry.HasFetchCredential,
		PublishCredential: entry.PublishCredential, HasPublishCredential: entry.HasPublishCredential,
	}
}

// treefileRepository reads a repository of a Treefile: its entry, and
// whether it is given by its short name, when the entry's address stands
// for where it is and is not it.
func treefileRepository(value any) (tree.TrustEntry, bool, error) {
	entry, byName, err := readRepository(value)
	return entry, byName, err
}

func readRepository(value any) (none tree.TrustEntry, byName bool, err error) {
	f, err := fieldsOf(value, "a repository")
	if err != nil {
		return none, false, err
	}
	text, said, err := f.text("address")
	if err != nil {
		return none, false, err
	}
	short, named, err := f.text("name")
	if err != nil {
		return none, false, err
	}
	// by where it is or by its short name: one of the two
	var address repository.Address
	switch {
	case said && named:
		return none, false, invalidTreefile("repository %s is given both an `address` and a `name`: a repository is given by where it is or by its short name, and not both", short)
	case !said && !named:
		return none, false, invalidTreefile("a repository is given an `address`, where it is, or a `name`, its short name `publisher/reponame`")
	case named:
		name, err := repository.ParseRepositoryName(short)
		if err != nil {
			return none, false, invalidTreefile("the `name` of a repository is its short name, `publisher/reponame`: %q is not one", short)
		}
		address, byName = nowhere(name), true
	default:
		if address, err = repository.ParseAddress(text); err != nil {
			return none, false, err
		}
	}
	entry, err := restOfRepository(f, address)
	return entry, byName, err
}

// restOfRepository reads what a repository of a Treefile has besides where
// it is or what it is called.
func restOfRepository(f *fields, address repository.Address) (tree.TrustEntry, error) {
	none := tree.TrustEntry{}
	var text string
	var said bool
	var err error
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
	priority, _, err := f.number("priority", most)
	if err != nil {
		return none, err
	}
	prune, _, err := f.number("prune", most)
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
	if f.Security != "" {
		config.Security = f.Security
	}
	config.History = DefaultHistory
	if f.HasHistory {
		config.History = f.History
	}
	return config, nil
}

// Merge lays over over this: what a Treefile that is applied as a layer does
// to what was said before it.
//
//   - A package this has not is added after those it has, and one it has is
//     asked for as over asks.
//   - A repository this has not is added after those it has, and one it has
//     is replaced whole.
//   - Security and History are over's where it says them.
//   - OS and Arch are over's where this does not say them.
//   - A template of the tree's own is added, and is in the place of one of
//     the same package and name, whole.
//   - A namespace of what the tree is told that this has not is added, and
//     in one it has, a setting is added or is in the place of the one of its
//     name.
//
// Nothing is taken away.
//
// It fails with [orbital.CodeInvalidPlatform] where both say an operating
// system or an architecture, and not the same one, with nothing changed.
func (f *Treefile) Merge(over *Treefile) error {
	if (f.OS != "" && over.OS != "" && f.OS != over.OS) || (f.Arch != "" && over.Arch != "" && f.Arch != over.Arch) {
		text := func(one string) string {
			if one == "" {
				return "any"
			}
			return one
		}
		return errorf(orbital.CodeInvalidPlatform,
			"invalid platform %q: a Treefile that is laid over another must be for the same platform",
			text(over.OS.String())+"-"+text(over.Arch.String()))
	}
	if f.OS == "" {
		f.OS = over.OS
	}
	if f.Arch == "" {
		f.Arch = over.Arch
	}
	if over.Security != "" {
		f.Security = over.Security
	}
	if over.HasHistory {
		f.History, f.HasHistory = over.History, true
	}
	for _, entry := range over.Repositories {
		// however it was given before, it is given by where it is now
		f.Named = slices.DeleteFunc(f.Named, func(held NamedRepository) bool {
			return held.Name == entry.Repository()
		})
		at := slices.IndexFunc(f.Repositories, func(held tree.TrustEntry) bool {
			return held.Repository() == entry.Repository()
		})
		if at >= 0 {
			f.Repositories[at] = entry
		} else {
			f.Repositories = append(f.Repositories, entry)
		}
	}
	for _, named := range over.Named {
		f.Repositories = slices.DeleteFunc(f.Repositories, func(held tree.TrustEntry) bool {
			return held.Repository() == named.Name
		})
		at := slices.IndexFunc(f.Named, func(held NamedRepository) bool { return held.Name == named.Name })
		if at >= 0 {
			f.Named[at] = named
		} else {
			f.Named = append(f.Named, named)
		}
	}
	for _, request := range over.Packages {
		at := slices.IndexFunc(f.Packages, func(held orbital.Request) bool {
			return held.Reference == request.Reference
		})
		if at >= 0 {
			f.Packages[at] = request
		} else {
			f.Packages = append(f.Packages, request)
		}
	}
	for _, template := range over.Templates {
		f.Templates = slices.DeleteFunc(f.Templates, func(held TreeTemplate) bool { return held.compare(template) == 0 })
		f.Templates = append(f.Templates, template)
	}
	slices.SortStableFunc(f.Templates, TreeTemplate.compare)
	for namespace, settings := range over.Told {
		if f.Told == nil {
			f.Told = map[string][]tree.Setting{}
		}
		f.Told[namespace] = laid(f.Told[namespace], settings)
	}
	return nil
}

// Entries returns the entries of a trust list that this says: those it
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
// to be found and security is offline, which looks nothing up.
func (f *Treefile) Entries(held []tree.TrustEntry, security tree.Security,
	find func(repository.RepositoryName) (repository.Address, error)) ([]tree.TrustEntry, error) {
	entries := slices.Clone(f.Repositories)
	for _, named := range f.Named {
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

// FoundEntries returns the entries of a trust list that this says, for a
// tree that is not there yet: as [Treefile.Entries], with each repository
// that is given by its short name found through remote. With them are the
// records that were looked up, each publisher's once, which the tree is
// given when it is made: [tree.Tree.SetRepositoryRecords].
func (f *Treefile) FoundEntries(remote tree.Remote, security tree.Security) ([]tree.TrustEntry, map[opki.Domain][]opki.Repo, error) {
	records := map[opki.Domain][]opki.Repo{}
	entries, err := f.Entries(nil, security, func(name repository.RepositoryName) (repository.Address, error) {
		if _, looked := records[name.Publisher]; !looked {
			lookedUp, err := tree.RepositoryRecords(remote, name.Publisher)
			if err != nil {
				return repository.Address{}, err
			}
			records[name.Publisher] = lookedUp
		}
		return repository.Find(name, records[name.Publisher])
	})
	return entries, records, err
}

// clone returns another Treefile that says what this does, which is merged
// into with this left as it is.
func (f *Treefile) clone() *Treefile {
	other := *f
	other.Repositories = slices.Clone(f.Repositories)
	other.Named = slices.Clone(f.Named)
	other.Packages = slices.Clone(f.Packages)
	other.Templates = slices.Clone(f.Templates)
	if f.Told != nil {
		other.Told = make(map[string][]tree.Setting, len(f.Told))
		for namespace, settings := range f.Told {
			other.Told[namespace] = slices.Clone(settings)
		}
	}
	return &other
}

// channelsOf returns the channels of an entry as text, in order, each once.
func channelsOf(entry tree.TrustEntry) []string {
	channels := make([]string, 0, len(entry.Channels))
	for _, channel := range entry.Channels {
		channels = append(channels, channel.String())
	}
	slices.Sort(channels)
	return slices.Compact(channels)
}

func numberOf(count uint64) json.Number { return json.Number(strconv.FormatUint(count, 10)) }

// repositoryValue is a repository as a Treefile evaluates to one, with what
// is as it is where it is not said left out.
func repositoryValue(entry tree.TrustEntry) map[string]any {
	one := restOfValue(entry)
	one["address"] = entry.Address.String()
	return one
}

// namedValue is a repository that is given by its short name as a Treefile
// evaluates to one: its name, and no address.
func namedValue(named NamedRepository) map[string]any {
	// where it is is not said, and is not written
	one := restOfValue(named.At(nowhere(named.Name)))
	one["name"] = named.Name.String()
	return one
}

// restOfValue is what a repository has besides where it is or what it is
// called.
func restOfValue(entry tree.TrustEntry) map[string]any {
	one := map[string]any{}
	if entry.Publish != nil {
		one["publish"] = entry.Publish.String()
	}
	channels := []any{}
	for _, channel := range channelsOf(entry) {
		channels = append(channels, channel)
	}
	one["channels"] = channels
	if entry.Priority != 0 {
		one["priority"] = numberOf(uint64(entry.Priority))
	}
	if entry.Prune != 0 {
		one["prune"] = numberOf(uint64(entry.Prune))
	}
	if !entry.Enabled {
		one["enabled"] = false
	}
	if entry.HasFetchCredential {
		one["fetchCredential"] = entry.FetchCredential
	}
	if entry.HasPublishCredential {
		one["publishCredential"] = entry.PublishCredential
	}
	return one
}

// Value returns this as a Treefile evaluates to: what [TreefileOf] reads,
// an object whose numbers are [json.Number]. What is not said, and what a
// repository has that is as it is where it is not said, is left out.
func (f *Treefile) Value() map[string]any {
	whole := map[string]any{}
	if f.OS != "" {
		whole["os"] = f.OS.String()
	}
	if f.Arch != "" {
		whole["arch"] = f.Arch.String()
	}
	if f.Security != "" {
		whole["security"] = string(f.Security)
	}
	if f.HasHistory {
		whole["history"] = numberOf(uint64(f.History))
	}
	repositories := []any{}
	// those that are given by where they are, and then those that are
	// given by their short names: their order says nothing
	for _, entry := range f.Repositories {
		repositories = append(repositories, repositoryValue(entry))
	}
	for _, named := range f.Named {
		repositories = append(repositories, namedValue(named))
	}
	whole["repositories"] = repositories
	packages := []any{}
	for _, request := range f.Packages {
		packages = append(packages, request.String())
	}
	whole["packages"] = packages
	if len(f.Templates) > 0 {
		templates := []any{}
		for _, template := range f.Templates {
			templates = append(templates, templateValue(template))
		}
		whole["templates"] = templates
	}
	if len(f.Told) > 0 {
		told := map[string]any{}
		for namespace, settings := range f.Told {
			said := map[string]any{}
			for _, setting := range settings {
				said[setting.Name] = settingValue(setting)
			}
			told[namespace] = said
		}
		whole["config"] = told
	}
	return whole
}

// compactJSON returns value as JSON with no space in it, the keys of an
// object in the order of their names, and every character as it is.
func compactJSON(value any) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(out.String(), "\n")
}

// Equal reports whether this says what other says.
func (f *Treefile) Equal(other *Treefile) bool {
	// what the tree is told is as it is kept: a setting's kind and its text
	return compactJSON(f.Value()) == compactJSON(other.Value()) &&
		maps.EqualFunc(f.Told, other.Told, func(a, b []tree.Setting) bool { return slices.Equal(a, b) })
}

// Pkl returns this as a Treefile is written: one that amends the schema and
// says each thing outright, which evaluates to this. properties are what the
// properties of the Treefiles this is from came to, and are said in a
// comment: nothing in what is written reads them.
func (f *Treefile) Pkl(properties []tree.Setting) string {
	var out strings.Builder
	out.WriteString("amends \"orbital:/treefile.pkl\"\n")
	if len(properties) > 0 {
		out.WriteString("\n// What the properties of the Treefiles this is from came to:\n")
		for _, property := range properties {
			value := property.Value
			if property.Kind == string(PropertyString) {
				value = quotedPkl(value)
			}
			out.WriteString("//   " + property.Name + " = " + value + "\n")
		}
	}
	var settings []string
	if f.OS != "" {
		settings = append(settings, "os = "+quotedPkl(f.OS.String()))
	}
	if f.Arch != "" {
		settings = append(settings, "arch = "+quotedPkl(f.Arch.String()))
	}
	if f.Security != "" {
		settings = append(settings, "security = "+quotedPkl(string(f.Security)))
	}
	if f.HasHistory {
		settings = append(settings, "history = "+strconv.FormatUint(uint64(f.History), 10))
	}
	if len(settings) > 0 {
		out.WriteString("\n" + strings.Join(settings, "\n") + "\n")
	}
	// each as it was given, and the rest of what its entry has
	type given struct {
		said  string
		entry tree.TrustEntry
	}
	var all []given
	for _, entry := range f.Repositories {
		all = append(all, given{"    address = " + quotedPkl(entry.Address.String()) + "\n", entry})
	}
	for _, named := range f.Named {
		all = append(all, given{"    name = " + quotedPkl(named.Name.String()) + "\n", named.At(nowhere(named.Name))})
	}
	if len(all) == 0 {
		out.WriteString("\nrepositories {}\n")
	} else {
		out.WriteString("\nrepositories {\n")
		for _, one := range all {
			entry := one.entry
			out.WriteString("  new {\n")
			out.WriteString(one.said)
			if entry.Publish != nil {
				out.WriteString("    publish = " + quotedPkl(entry.Publish.String()) + "\n")
			}
			out.WriteString("    channels {\n")
			for _, channel := range channelsOf(entry) {
				out.WriteString("      " + quotedPkl(channel) + "\n")
			}
			out.WriteString("    }\n")
			if entry.Priority != 0 {
				fmt.Fprintf(&out, "    priority = %d\n", entry.Priority)
			}
			if entry.Prune != 0 {
				fmt.Fprintf(&out, "    prune = %d\n", entry.Prune)
			}
			if !entry.Enabled {
				out.WriteString("    enabled = false\n")
			}
			if entry.HasFetchCredential {
				out.WriteString("    fetchCredential = " + quotedPkl(entry.FetchCredential) + "\n")
			}
			if entry.HasPublishCredential {
				out.WriteString("    publishCredential = " + quotedPkl(entry.PublishCredential) + "\n")
			}
			out.WriteString("  }\n")
		}
		out.WriteString("}\n")
	}
	if len(f.Packages) == 0 {
		out.WriteString("\npackages {}\n")
	} else {
		out.WriteString("\npackages {\n")
		for _, request := range f.Packages {
			out.WriteString("  " + quotedPkl(request.String()) + "\n")
		}
		out.WriteString("}\n")
	}
	if len(f.Templates) > 0 {
		out.WriteString("\ntemplates {\n")
		for _, template := range f.Templates {
			out.WriteString("  new {\n")
			out.WriteString("    package = " + quotedPkl(template.Package.String()) + "\n")
			out.WriteString("    name = " + quotedPkl(template.Name) + "\n")
			if template.Path != "" {
				out.WriteString("    path = " + quotedPkl(template.Path.String()) + "\n")
			}
			if template.Mode != nil {
				fmt.Fprintf(&out, "    mode = 0o%o\n", uint16(*template.Mode))
			}
			if template.Owner != "" {
				out.WriteString("    owner = " + quotedPkl(template.Owner.String()) + "\n")
			}
			if template.Group != "" {
				out.WriteString("    group = " + quotedPkl(template.Group.String()) + "\n")
			}
			out.WriteString("    text = " + quotedPkl(template.Text) + "\n")
			out.WriteString("  }\n")
		}
		out.WriteString("}\n")
	}
	if len(f.Told) > 0 {
		out.WriteString("\nconfig {\n")
		for _, namespace := range slices.Sorted(maps.Keys(f.Told)) {
			settings := f.Told[namespace]
			if len(settings) == 0 {
				out.WriteString("  [" + quotedPkl(namespace) + "] {}\n")
				continue
			}
			out.WriteString("  [" + quotedPkl(namespace) + "] {\n")
			for _, setting := range settings {
				out.WriteString("    " + member(setting.Name) + " = " + writtenPkl(settingValue(setting)) + "\n")
			}
			out.WriteString("  }\n")
		}
		out.WriteString("}\n")
	}
	return out.String()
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
	for _, named := range f.Named {
		if err := named.Validate(); err != nil {
			return err
		}
		if repositories[named.Name] {
			return invalidTreefile("repository %s is listed more than once: a repository is given once, by where it is or by its short name", named.Name)
		}
		repositories[named.Name] = true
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
	named := map[string]bool{}
	for _, template := range f.Templates {
		if err := orbital.CheckTemplateName(template.Name); err != nil {
			return invalidTreefile("%s", err.Error())
		}
		if template.Mode != nil && *template.Mode > 0o777 {
			return invalidTreefile("the template %s of %s has a mode over 0o777: a tree's own template does not set the set-user-id, set-group-id or sticky bits", template.Name, template.Package)
		}
		pair := template.Package.String() + ":" + template.Name
		if named[pair] {
			return invalidTreefile("the template %s of %s is said more than once", template.Name, template.Package)
		}
		named[pair] = true
	}
	// what the tree is told is held to what a Treefile may say of it
	for _, namespace := range slices.Sorted(maps.Keys(f.Told)) {
		if !plainName(namespace, false) {
			return invalidTreefile("%q is not a namespace: letters, digits, `-` and `_`", namespace)
		}
		if slices.Contains(ReservedNamespaces, namespace) {
			return invalidTreefile("the namespace `%s` is the tree's own, and is not said in a Treefile", namespace)
		}
		names := map[string]bool{}
		for _, setting := range f.Told[namespace] {
			if !plainName(setting.Name, true) {
				return invalidTreefile("%q in the namespace `%s` is not a name: letters, digits, `-`, `_` and `.`", setting.Name, namespace)
			}
			if names[setting.Name] {
				return invalidTreefile("%s is said more than once in the namespace `%s`", setting.Name, namespace)
			}
			names[setting.Name] = true
		}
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
