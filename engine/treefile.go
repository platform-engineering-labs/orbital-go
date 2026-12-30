package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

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
	// Repositories are the tree's repositories: all of them.
	Repositories []tree.TrustEntry
	// Packages are the tree's packages, each with its publisher: these and
	// what they need are all the tree has.
	Packages []orbital.Request
	// Told is what the tree is told, by namespace, each namespace's
	// settings in the order of their names: what a Treefile's config says.
	// A namespace that is here is exactly what is here of it, and one that
	// is not is not this Treefile's.
	Told map[string][]tree.Setting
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
	file, cameTo := &Treefile{}, map[string]any{}
	if err := file.read(evaluated, cameTo); err != nil {
		return nil, nil, err
	}
	return file, cameTo, nil
}

// read makes the file be what evaluated says, and puts what its properties
// came to in cameTo.
func (file *Treefile) read(evaluated any, cameTo map[string]any) error {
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
		entry, err := treefileRepository(value)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(file.Repositories, func(other tree.TrustEntry) bool {
			return other.Repository() == entry.Repository()
		}) {
			return invalidTreefile("repository %s is listed more than once", entry.Repository())
		}
		file.Repositories = append(file.Repositories, entry)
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
	if err := top.finish(); err != nil {
		return err
	}
	return file.Validate()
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
		at := slices.IndexFunc(f.Repositories, func(held tree.TrustEntry) bool {
			return held.Repository() == entry.Repository()
		})
		if at >= 0 {
			f.Repositories[at] = entry
		} else {
			f.Repositories = append(f.Repositories, entry)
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
	for namespace, settings := range over.Told {
		if f.Told == nil {
			f.Told = map[string][]tree.Setting{}
		}
		f.Told[namespace] = laid(f.Told[namespace], settings)
	}
	return nil
}

// clone returns another Treefile that says what this does, which is merged
// into with this left as it is.
func (f *Treefile) clone() *Treefile {
	other := *f
	other.Repositories = slices.Clone(f.Repositories)
	other.Packages = slices.Clone(f.Packages)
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
	one := map[string]any{"address": entry.Address.String()}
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
	for _, entry := range f.Repositories {
		repositories = append(repositories, repositoryValue(entry))
	}
	whole["repositories"] = repositories
	packages := []any{}
	for _, request := range f.Packages {
		packages = append(packages, request.String())
	}
	whole["packages"] = packages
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
	if len(f.Repositories) == 0 {
		out.WriteString("\nrepositories {}\n")
	} else {
		out.WriteString("\nrepositories {\n")
		for _, entry := range f.Repositories {
			out.WriteString("  new {\n")
			out.WriteString("    address = " + quotedPkl(entry.Address.String()) + "\n")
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
