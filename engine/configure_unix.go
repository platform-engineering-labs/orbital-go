//go:build unix

package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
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
// Everything is evaluated, so one template that cannot be is the error,
// whatever the others came to.
func (o *Orbital) rendered(names []orbital.Reference) ([]renderedPackage, error) {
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
		platform := o.tree.Config().Platform
		within := TemplateIn{Root: o.tree.Root(), OS: platform.OS.String(), Arch: platform.Arch.String()}
		intent, err := intentIn(state)
		if err != nil {
			return err
		}
		if intent != nil {
			within.Properties = intent.Properties
		}
		machine := tree.GatherFacts().Settings()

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
			var written []tree.Rendering
			for _, action := range record.Manifest.Contents() {
				template, is := action.(*orbital.Template)
				if !is {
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
				named := template.Source.String() + " of " + name.String()
				text, err := RenderTemplate(o.renderer, string(source), reads, named)
				if err != nil {
					return err
				}
				written = append(written, tree.Rendering{Template: template, Text: []byte(text)})
			}
			if len(written) > 0 {
				all = append(all, renderedPackage{name, written})
			}
		}
		return nil
	})
	return all, err
}

// PlanConfigure returns what configuring would write, with nothing written:
// every file that a template of the packages names name would write, or of
// every installed package where none is named.
//
// It fails as [Orbital.Configure] does, but that nothing is written, and a
// tree that was opened to read is enough.
func (o *Orbital) PlanConfigure(names ...orbital.Reference) ([]Written, error) {
	rendered, err := o.rendered(names)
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
//   - Everything is evaluated before anything is written: where one template
//     cannot be, nothing is written, and the tree is as it was.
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
// where a path a template writes is another package's; with
// [orbital.CodeInvalidRequest] where a template is to be evaluated and the
// tree was opened with no renderer; and with [orbital.CodeInvalidTemplate]
// and [orbital.CodePkl] where a template cannot be evaluated, with the
// template and its line.
func (o *Orbital) Configure(names ...orbital.Reference) ([]Written, error) {
	if err := writable(o.tree); err != nil {
		return nil, err
	}
	rendered, err := o.rendered(names)
	if err != nil {
		return nil, err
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
