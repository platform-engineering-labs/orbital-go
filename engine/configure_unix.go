//go:build unix

package engine

import (
	"bytes"
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Configuring a tree: making what was built ready to run.
//
// Applying builds the base: packages are fetched, verified and unpacked.
// Configuring does each package's actions of the second phase, which are its
// templates: each is evaluated with what the tree was told, the package, the
// tree and the machine, and what it comes to is written where it says.
//
// It needs the tree and the machine, and nothing else: no repository is read
// and nothing is fetched. So a tree is built on one machine and configured
// on another.

// Written is a file a template writes when a tree is configured.
type Written struct {
	// Package is the package whose template it is.
	Package orbital.PackageName
	// Name is the name of the template.
	Name string
	// Path is where it is written, in the tree.
	Path string
	// Changed is whether what is there now is not what is written: it is
	// not there, or is something else.
	Changed bool
}

// renderedPackage is what the templates of one package came to.
type renderedPackage struct {
	name    orbital.PackageName
	written []tree.Rendering
}

// rendered evaluates the templates of the installed packages names name, or
// of every one where none is named: what each comes to, with nothing
// written. Packages are in the order of their names.
//
// anew is the intent the tree would have with what is given now, which is
// not recorded yet, or nil: then each namespace it says is what it says, in
// the place of what the tree has of it, and its templates and what its
// properties came to are the ones that are used.
//
// Everything is evaluated, so one template that cannot be is the error,
// whatever the others came to.
func (o *Orbital) rendered(names []orbital.Reference, anew *Intent) ([]renderedPackage, error) {
	var all []renderedPackage
	err := o.state(func(state *tree.State) error {
		var packages []orbital.PackageName
		if len(names) == 0 {
			installed, err := state.Installed()
			if err != nil {
				return err
			}
			for _, one := range installed {
				packages = append(packages, one.Header.PackageName())
			}
		} else {
			installed := &held{tree: o.tree}
			for _, request := range names {
				name, err := installed.resolve(request, o.chooser)
				if err != nil {
					return err
				}
				packages = append(packages, name)
			}
		}
		slices.SortFunc(packages, compareNames)
		packages = slices.Compact(packages)

		// what a template reads, but for the package it is of: found once
		settings, err := state.Settings()
		if err != nil {
			return err
		}
		told := slices.DeleteFunc(settings, func(one tree.NamedSetting) bool {
			return slices.Contains(ReservedNamespaces, one.Namespace)
		})
		intent := anew
		if anew != nil {
			told = slices.DeleteFunc(told, func(one tree.NamedSetting) bool {
				_, says := anew.Said.Told[one.Namespace]
				return says
			})
			for namespace, settings := range anew.Said.Told {
				for _, setting := range settings {
					told = append(told, tree.NamedSetting{Namespace: namespace, Setting: setting})
				}
			}
			slices.SortFunc(told, func(a, b tree.NamedSetting) int {
				return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
			})
		} else if intent, err = intentIn(state); err != nil {
			return err
		}
		platform := o.tree.Config().Platform
		within := TemplateIn{Root: o.tree.Root(), OS: platform.OS.String(), Arch: platform.Arch.String()}
		// the tree's own templates, which its Treefiles said
		var own []TreeTemplate
		if intent != nil {
			within.Properties, own = intent.Properties, intent.Said.Templates
		}
		machine := tree.GatherFacts().Settings()
		if len(names) == 0 {
			for _, template := range own {
				if !slices.Contains(packages, template.Package) {
					o.tree.Logger().Warn("the template is of a package that is not installed: it is passed over",
						"template", template.Name, "package", template.Package.String())
				}
			}
		}

		for _, name := range packages {
			record, err := state.Get(name)
			if err != nil {
				return err
			}
			if record == nil {
				return errorf(orbital.CodeNotInstalled, "%s is not installed", name)
			}
			header := record.Manifest.Header()
			of := TemplateOf{
				Name:      header.Name.String(),
				Publisher: header.Publisher.String(),
				// the release, without when it was built
				Version: header.Version.Release().String(),
			}
			reads := TemplateRoots(told, of, within, machine)
			theirs := map[string]TreeTemplate{}
			for _, template := range own {
				if template.Package == name {
					theirs[template.Name] = template
				}
			}
			var written []tree.Rendering
			render := func(template *orbital.Template, source, named string) error {
				text, err := RenderTemplate(o.renderer, source, reads, named)
				if err != nil {
					return err
				}
				written = append(written, tree.Rendering{Template: template, Text: []byte(text)})
				return nil
			}
			has := map[string]bool{}
			for _, action := range record.Manifest.Contents() {
				template, is := action.(*orbital.Template)
				if !is {
					continue
				}
				has[template.Name] = true
				// One of the tree's own of this name is in its place: its
				// text, and where it is written and how where it says.
				if own, is := theirs[template.Name]; is {
					if err := render(inPlaceOf(template, own), own.Text, own.Name+" of "+name.String()+", which is the tree's own"); err != nil {
						return err
					}
					continue
				}
				cannot := func(why string) error {
					return errorf(orbital.CodeInvalidTree,
						"invalid tree: the template %s of %s cannot be read: %s. Run `ops tree repair`", template.Source, name, why)
				}
				source, err := os.ReadFile(filepath.Join(o.tree.Root(), filepath.FromSlash(template.Source.String())))
				if err != nil {
					return cannot(err.Error())
				}
				if !utf8.Valid(source) {
					return cannot("it is not valid UTF-8")
				}
				if err := render(template, string(source), template.Source.String()+" of "+name.String()); err != nil {
					return err
				}
			}
			// and those of the tree's own that the package has none of
			for _, called := range slices.Sorted(maps.Keys(theirs)) {
				own := theirs[called]
				if has[called] {
					continue
				}
				if own.Path == "" {
					return invalidTreefile("the template %s of %s does not say where it is written, and %s has no template of that name to say it", own.Name, name, name)
				}
				// it has no file of the package's: it is its own
				template := &orbital.Template{Path: own.Path, Source: own.Path, Name: own.Name, Owner: "root", Group: "root", Mode: 0o644}
				if own.Owner != "" {
					template.Owner = own.Owner
				}
				if own.Group != "" {
					template.Group = own.Group
				}
				if own.Mode != nil {
					template.Mode = *own.Mode
				}
				if err := render(template, own.Text, own.Name+" of "+name.String()+", which is the tree's own"); err != nil {
					return err
				}
			}
			// in the order of where they are written, whichever they are
			slices.SortStableFunc(written, func(a, b tree.Rendering) int {
				return strings.Compare(a.Template.Path.String(), b.Template.Path.String())
			})
			if len(written) > 0 {
				all = append(all, renderedPackage{name, written})
			}
		}
		return nil
	})
	return all, err
}

// inPlaceOf returns the template that is written where one of the tree's
// own, own, is in the place of a package's of its name, template: where it
// is written and how are the package's but for what the tree's says.
//
// Its mode, where the tree's says none, is the package's without the bits
// that make what is written run as its owner: those are for what the
// package wrote, which is signed, and this text is not.
func inPlaceOf(template *orbital.Template, own TreeTemplate) *orbital.Template {
	in := *template
	in.Mode &= 0o777
	if own.Path != "" {
		in.Path = own.Path
	}
	if own.Owner != "" {
		in.Owner = own.Owner
	}
	if own.Group != "" {
		in.Group = own.Group
	}
	if own.Mode != nil {
		in.Mode = *own.Mode
	}
	return &in
}

// checkRendered looks for what would stop any of rendered being written,
// with nothing written: see [tree.Tree.CheckRendered]. And two packages'
// templates do not write one path: neither has written yet, so it is found
// here, of all of them together.
func (o *Orbital) checkRendered(rendered []renderedPackage) error {
	writes := map[orbital.TreePath]orbital.PackageName{}
	for _, one := range rendered {
		for _, written := range one.written {
			// two of one package's are found with the rest of what is
			// looked for of it
			path := written.Template.Path
			if other, has := writes[path]; has && other != one.name {
				return errorf(orbital.CodeInvalidTree, "invalid tree: %s cannot be written: templates of %s and of %s both write it", path, other, one.name)
			}
			writes[path] = one.name
		}
	}
	for _, one := range rendered {
		templates := make([]*orbital.Template, 0, len(one.written))
		for _, written := range one.written {
			templates = append(templates, written.Template)
		}
		if err := o.tree.CheckRendered(one.name, templates); err != nil {
			return err
		}
	}
	return nil
}

// toldAnew returns the intent the tree would have with given for the
// properties that are given when a tree is configured, and what it would
// keep of what its properties were given: nil, where nothing is given.
// Nothing is recorded. The Treefiles are evaluated by loader.
func (o *Orbital) toldAnew(loader TreefileLoader, given map[string]string) (*Intent, []tree.Setting, error) {
	if len(given) == 0 {
		return nil, nil, nil
	}
	recorded, err := o.Intent()
	if err != nil {
		return nil, nil, err
	}
	if recorded == nil {
		return nil, nil, errorf(orbital.CodeNoIntent,
			"no intent is recorded: no Treefile has been applied to the tree, so it has no property to give")
	}
	properties, err := IntentProperties(loader, recorded)
	if err != nil {
		return nil, nil, err
	}
	names := slices.Sorted(maps.Keys(given))
	for _, name := range names {
		at := slices.IndexFunc(properties, func(property Property) bool { return property.Name == name })
		if at < 0 {
			return nil, nil, UnknownProperty(name, properties)
		}
		if !properties[at].Runtime {
			return nil, nil, invalidTreefile("the property %s is not given when a tree is configured: it is not marked @Runtime, and is given when a Treefile is applied", name)
		}
	}
	kept, err := o.Properties()
	if err != nil {
		return nil, nil, err
	}
	outcome, err := WorkOut(loader, recorded, kept, Asked{Given: given}, "")
	if err != nil {
		return nil, nil, err
	}
	// what may differ is what the tree is told, and its templates
	rest := func(said *Treefile) *Treefile {
		other := said.clone()
		other.Told, other.Templates = nil, nil
		return other
	}
	if was, now := rest(recorded.Said), rest(outcome.Intent.Said); !was.Equal(now) {
		var changed []string
		if was.OS != now.OS || was.Arch != now.Arch {
			changed = append(changed, "the platform")
		}
		if was.Security != now.Security || was.History != now.History || was.HasHistory != now.HasHistory {
			changed = append(changed, "the tree's own settings")
		}
		part := func(file *Treefile, name string) string { return compactJSON(file.Value()[name]) }
		if part(was, "repositories") != part(now, "repositories") {
			changed = append(changed, "the repositories")
		}
		if part(was, "packages") != part(now, "packages") {
			changed = append(changed, "the packages")
		}
		return nil, nil, invalidTreefile("given %s, the tree's Treefiles would change %s: what is given when a tree is configured changes only what the tree is told. Give it with `ops apply`",
			strings.Join(names, ", "), strings.Join(changed, " and "))
	}
	return outcome.Intent, outcome.Keep, nil
}

// PlanConfigure returns what configuring would write, with nothing written:
// every file that a template of the packages names name would write, or of
// every installed package where none is named.
//
// It fails as [Orbital.Configure] does, but that nothing is written, and a
// tree that was opened to read is enough.
func (o *Orbital) PlanConfigure(names ...orbital.Reference) ([]Written, error) {
	return o.PlanConfigureGiven(nil, nil, names...)
}

// PlanConfigureGiven is [Orbital.PlanConfigure], with values for the
// properties that are given when a tree is configured: see
// [Orbital.ConfigureGiven]. Nothing is recorded of them.
func (o *Orbital) PlanConfigureGiven(loader TreefileLoader, given map[string]string, names ...orbital.Reference) ([]Written, error) {
	anew, _, err := o.toldAnew(loader, given)
	if err != nil {
		return nil, err
	}
	rendered, err := o.rendered(names, anew)
	if err != nil {
		return nil, err
	}
	all := []Written{}
	for _, one := range rendered {
		for _, written := range one.written {
			place := filepath.Join(o.tree.Root(), filepath.FromSlash(written.Template.Path.String()))
			same := false
			if found, err := os.Lstat(place); err == nil && found.Mode().IsRegular() {
				there, err := os.ReadFile(place)
				same = err == nil && bytes.Equal(there, written.Text)
			}
			all = append(all, Written{Package: one.name, Name: written.Template.Name, Path: written.Template.Path.String(), Changed: !same})
		}
	}
	return all, nil
}

// Configure configures the installed packages names name, or every one
// where none is named: it evaluates each one's templates and writes what
// they come to. What was written is what is returned.
//
//   - A template reads what the tree was told, as cfg; the package it is of,
//     as pkg; the tree, as tree; and what the machine is, as sys. It reads
//     nothing else.
//   - A template is the package's, or the tree's own, which the tree's
//     Treefiles said: see [Treefile.Templates]. One of the tree's own of a
//     name the package has a template of is in that one's place, and one of
//     another name is written where it says. One for a package that is not
//     installed is passed over, and that is logged.
//   - Everything is evaluated before anything is written, and what would
//     stop any of it being written is looked for in every package: where
//     one template cannot be evaluated or written, nothing is written, and
//     the tree is as it was.
//   - What is written is the package's. It is recorded with its digest, so
//     that it is verified, and it goes when the package does. One that was
//     changed by hand is written over.
//
// What evaluates a template is the [TemplateRenderer] the tree was opened
// with, [Open.Renderer]: the package template gives one.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read; with
// what resolving a name gives, and [orbital.CodeNotInstalled]; with
// [orbital.CodeInvalidTree] where a template's file is not in the tree, and
// where a path a template writes cannot be written, as
// [tree.Tree.CheckRendered] says, or is one that templates of two packages
// write; with
// [orbital.CodeInvalidTreefile] where a template of the tree's alone does
// not say where it is written; with [orbital.CodeInvalidRequest] where a
// template is to be evaluated and the tree was opened with no renderer; and
// with [orbital.CodeInvalidTemplate] and [orbital.CodePkl] where a template
// cannot be evaluated, with the template and its line.
func (o *Orbital) Configure(names ...orbital.Reference) ([]Written, error) {
	return o.ConfigureGiven(nil, nil, names...)
}

// ConfigureGiven is [Orbital.Configure], with values for the properties
// that are given when a tree is configured, each by the name it is given
// by: those a Treefile marks @Runtime. The Treefiles are evaluated by
// loader, which may be nil where nothing is given.
//
//   - The Treefiles the tree's intent is from are evaluated again with what
//     is given, and with what was given before for the rest.
//   - Only what the tree is told, and its templates, are taken of what they
//     then say, with what the properties came to. Where anything else would
//     differ, the packages or the repositories or what the tree is, nothing
//     is done and that is the error: a property that those follow from is
//     given when a Treefile is applied.
//   - What was given is kept, so that the tree is configured again with it
//     where none is given.
//   - Everything is evaluated before anything is recorded or written.
//
// It fails as [Orbital.Configure] does; with [orbital.CodeNoIntent] where
// the tree has no intent; with [orbital.CodeNotReplayable] where a Treefile
// of the intent cannot be evaluated again; with [orbital.CodeInvalidRequest]
// where values are given and loader is nil; and with
// [orbital.CodeInvalidTreefile] for a name that is no property, for a
// property that is not given when a tree is configured, and where what is
// given would change more than what the tree is told.
func (o *Orbital) ConfigureGiven(loader TreefileLoader, given map[string]string, names ...orbital.Reference) ([]Written, error) {
	if err := writable(o.tree); err != nil {
		return nil, err
	}
	anew, keep, err := o.toldAnew(loader, given)
	if err != nil {
		return nil, err
	}
	rendered, err := o.rendered(names, anew)
	if err != nil {
		return nil, err
	}
	// What would stop any of it being written is looked for before anything
	// is recorded or written: so that where one cannot be, the tree is as
	// it was, and what it keeps is what it kept.
	if err := o.checkRendered(rendered); err != nil {
		return nil, err
	}
	if anew != nil {
		before, err := o.Intent()
		if err != nil {
			return nil, err
		}
		err = o.state(func(state *tree.State) error {
			if err := state.SetIntent(anew.Record()); err != nil {
				return err
			}
			if err := state.SetConfig(tree.PropertiesNamespace, keep); err != nil {
				return err
			}
			said := anew.Said.Told
			for _, namespace := range slices.Sorted(maps.Keys(said)) {
				if err := state.SetConfig(namespace, said[namespace]); err != nil {
					return err
				}
			}
			if before == nil {
				return nil
			}
			for _, namespace := range slices.Sorted(maps.Keys(before.Said.Told)) {
				if _, says := said[namespace]; !says {
					if err := state.SetConfig(namespace, nil); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	all := []Written{}
	for _, one := range rendered {
		changed, err := o.tree.WriteRendered(one.name, one.written)
		if err != nil {
			return nil, err
		}
		for at, written := range one.written {
			all = append(all, Written{Package: one.name, Name: written.Template.Name, Path: written.Template.Path.String(), Changed: changed[at]})
		}
	}
	return all, nil
}
