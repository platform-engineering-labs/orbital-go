# orbital-go

The Go port of the library side of [orbitalv3](https://github.com/platform-engineering-labs/orbitalv3),
the Rust rewrite of [Orbital](https://github.com/platform-engineering-labs/orbital). It keeps the
update manager available to Go programs, for embedding a software updater in an app and for
bootstrapping. The command line and the build tooling are in the Rust implementation only.

It follows the Rust implementation and gives the same answer for the same input. It builds on
[osat-go](https://github.com/platform-engineering-labs/osat-go) for dependency resolution and
[opki-go](https://github.com/platform-engineering-labs/opki-go) for verification.

- The rules are in [Design.md](https://github.com/platform-engineering-labs/orbitalv3/blob/main/Design.md)
  in the Rust repository; [doc.go](doc.go) has them in short.
- [testdata/vectors](testdata/vectors) holds the cases both implementations have to agree on. The
  Rust side generates the files; these copies must be identical to them.

## Status

**What is stable is what is stable in Orbital:** the package manager is, and Treefiles, and what
is built on them (the packages `treefile` and `template`, and in `engine` what applies a
Treefile and configures a tree), are not, and will change while container images are added. See
[Stability](https://github.com/platform-engineering-labs/orbitalv3#stability) in Orbital's README.
This module's API is 0.x and may change between minor versions, in either part.

Orbital is being built a layer at a time, each in Rust and then here. Six are done: the model,
in this package, the `.opkg` archive, in the packages `archive` and `opkgfile`, solving, in the
package `solve`, repositories, in the package `repository` (on
[ostore-go](https://github.com/platform-engineering-labs/ostore-go) for storage), trees, in
the package `tree`, and the engine, in the package `engine`, which is what a program that embeds
Orbital uses: its documentation says what is for a program and what is beneath.

```go
// read a tree: nothing reaches outside it, and nothing of Pkl is needed
opened, err := engine.Open{Which: engine.Current()}.Open(ctx)
installed, err := opened.Installed()

// change one: proposed, shown, and then applied
online, err := dns.New() // package engine/dns: DNS, and the stores of repositories
opened, err = engine.Open{
	Which: engine.At("/opt/pel"), Writable: true, SwitchUser: true, Remote: online,
}.Open(ctx)
report, err := opened.Refresh()
for _, failure := range report.Failures() {
	fmt.Println(failure.Repository, "was not refreshed:", failure.Err)
}
target, err := engine.ParseInstallTarget("platform.engineering/formae")
proposal, err := opened.ProposeInstall(target, engine.File("./extra.opkg"))
for _, operation := range proposal.Operations() {
	fmt.Println(operation.Change, operation.Package)
}
applied, err := opened.Apply(proposal)

// what a program that embeds Orbital asks without version arithmetic: the
// releases of a package, the package a file is of, and packages by what
// their headers say
releases, err := opened.Releases(target.Request.Reference)
if update := releases.Update(); update != nil {
	fmt.Println("an update would move to", update.Version())
}
own, err := opened.OwnPackage() // nil where the program is in no package of this tree
plugins, err := opened.Search(engine.NewQuery().Metadata("formae", "kind", "plugin"))
for _, change := range applied.Changes() {
	fmt.Println(change.Name(), change.IsInstall(), change.IsChange(), change.IsRemoval())
}

// every repository read in the channels given, with the trust list left as
// it is
opened, err = engine.Open{Which: engine.At("/opt/pel"), Channels: channels}.Open(ctx)

// what a tree is, and what it was told: kept in its database, by namespace
err = opened.Set(tree.TreeNamespace, tree.Setting{Name: "history", Kind: "Int", Value: "10"})
settings, err := opened.Settings()

// a repository of the trust list, by its one name
name, err := repository.ParseRepositoryName("platform.engineering/pel")
pel, err := opened.Repository(name)
listed, err := pel.Contents(engine.All)

// configure a tree: evaluate the templates of its packages, and write what
// they come to. The package template is what evaluates one, with Pkl.
opened, err = engine.Open{
	Which: engine.At("/opt/pel"), Writable: true, Renderer: template.Renderer(ctx),
}.Open(ctx)
would, err := opened.PlanConfigure() // what would be written, with nothing written
written, err := opened.Configure()
for _, one := range written {
	fmt.Println(one.Package, one.Name, one.Path, one.Changed)
}
```

What reaches outside a tree is three things, `tree.TrustLookup`, `tree.Backends` and
`tree.Fetcher`, and a program may give its own of any one and keep the standard ones of the
rest: `tree.Provided{TrustLookup: mine, Backends: online, Fetcher: online}`. A repository reads
from an `ostore.Source` and writes to an `ostore.Store`, with keys checked once as
`ostore.ObjectKey` and listings by `ostore.Prefix`. A repository is changed through
`repository.Operations`, which is the repository in a store unless what opens the stores is a
`tree.Operator` and says otherwise.

A repository is added to a tree by its address, or by its short name, `publisher/reponame`:
`orbital.ResolveRepository` finds where it is by the publisher's records in DNS, and
`tree.NamedTrustEntry` is its entry. The tree keeps the short name, and finds where the
repository is again each time it reaches it, so that it follows a repository its publisher
moves. What looks up trust says where a publisher's repositories are by being a
`tree.RepositoryLookup` too, as `engine.Online` is.

The model, `archive`, `solve`, `repository`, `tree` and `engine` are Go alone: they are built
with no tags and no cgo, `CGO_ENABLED=0` too, and `repository` and `tree` keep what they keep
with a SQLite that is Go too. Cloud stores live in `ostore-go`'s own subpackages (`s3store`,
`gcsstore`, `azstore`), imported for their side effects by a program that needs them, so that
`orbital-go` carries no cloud SDK.

Pkl is apart in the same way. It is used in one place, the package `schema`, which has the Pkl
modules and evaluates a file against them, and three packages evaluate through it: `opkgfile`
an Opkgfile, `treefile` a Treefile, and `template` a package's template. Pkl is evaluated in
the program itself, by Pkl's C library, so `schema`, `opkgfile`, `treefile` and `template`, and
what imports them, are built with the tags `libpkl` and `libpkl_static`, with cgo and libpkl,
and do not build without: see the documentation of `schema`. `tree` and `engine` import none of
the four.

**A tree is opened with no Pkl.** What a tree is (its platform, how it verifies, and how much
it keeps to reverse) is in its database, in the namespace `tree` of its `config`, so
`engine.Open{Which: engine.At("/opt/pel")}.Open(ctx)` and `tree.Open(root, access)` need
nothing given and nothing evaluated. A program carries Pkl only to read a Treefile, with
`treefile.Load(ctx, path)`, or one that takes properties, with `treefile.Loader(ctx)`, and to
configure a tree, with `template.Renderer(ctx)`.

**A tree records its intent**: what the Treefiles that were applied to it evaluated to, as
one, in its database, with the Treefiles as they were written beside it.
`engine.Open.WithIntent` applies Treefiles and records it. Applied exactly, a Treefile is the
whole of the intent, and the tree is made exactly what it says; with `Asked.Layer` it is laid
over the intent, and the tree is added to with nothing taken away. With no Treefile the intent
is applied again as it was recorded, with no Pkl evaluated, and with values for its properties
the Treefiles it is from are evaluated again. `Orbital.ProposeOutcome` is what that does to the
tree's packages, and `Intent.Said.Pkl` writes the intent out as one Treefile.

**A package has templates, and a tree is configured.** A package's actions are its directories,
files and symlinks, which are put in a tree when it is installed, and its templates: a
`Template` action says where what a template writes goes, and the template is a file of the
package, named `.otpl`, with Pkl between `<%` and `%>`.

```
listen <%= cfg.app.port %>;
workers <%= sys.cores_usable %>;
<% for (host in cfg.app.hostnames) { %>
server_name <%= host %>;
<% } %>
```

Installing a package writes nothing for one. `Orbital.Configure` evaluates the templates of
every installed package, or of those named, and writes what they come to, from what the tree was
told (`cfg`), the package (`pkg`), the tree (`tree`) and the machine (`sys`): a template reads
nothing else, so configuring reads no repository and needs no network, and a tree can be built
on one machine and configured on another. No evaluation of Pkl sends anything over the network,
whatever the file says: not a template, a Treefile or an Opkgfile. Every template is evaluated before anything is
written. The path a template writes is its package's from when the package is installed, so no
other package has it. What is written is its package's: it is recorded with its digest, found by
`Orbital.Verify` where it was changed, written again by `Orbital.Repair`, and removed with the
package. `engine.CompileTemplate` makes a template a Pkl module and `engine.TemplateRoots` says
what it reads, with no Pkl; an `engine.TemplateRenderer` evaluates the module, and
`template.Renderer(ctx)` is the one that does it with Pkl.

**A tree has templates of its own**, which its Treefile says in `templates`: each for a package,
by a name. One of a name the package has a template of is in that one's place, and one of
another name is written where it says, with the package's. Its text is said, or is in a file
beside the Treefile, which is kept with the Treefile in the tree's intent. **A property that a
Treefile marks `@Runtime` may be given when the tree is configured**, with
`Orbital.ConfigureGiven(loader, given)`: the tree's Treefiles are evaluated again, and only
what the tree is told and its templates are taken of what they then say.

## Use

```
go get github.com/platform-engineering-labs/orbital-go@latest
```

The version is 0.x: the API may change in a minor release. **The version is orbitalv3's:**
from v0.14.0 the two are released together, and one number is the same behaviour in both, held
to the same test vectors. There is no v0.13: it was passed over to bring the two into step.

```go
// what a person types, before the publisher of formae is known
request, err := orbital.ParseRequest("formae@1.2.3")

// the same once it is
name, err := orbital.ParsePackageName("platform.engineering/formae")
requirement := request.Requirement(name)

// a manifest is read strictly and written one way, which is what is signed
manifest, err := orbital.ParseManifest(data)
if err != nil {
	return err
}
verified, err := manifest.Verify(trust, opki.PolicyAt(time.Now()))
```

- **A package is named with its publisher,** `platform.engineering/formae`, so two publishers can
  each have a package of the same name. The publisher is the domain whose keys sign it.
- **A version is a semantic version and, for a build, the time it was built:**
  `1.2.3_20261221T093000Z`. A requirement on `1.2.3` stands for every build of that release.
- **A manifest has exactly one written form,** and that form is what is signed. Reading accepts any
  JSON that says the same thing and rejects everything else. It does not use `encoding/json`, which
  matches field names without regard to case and keeps the last of a repeated field.
- **A package carries two signatures from its publisher:** one over the header and one over the
  whole manifest. So a header can be trusted on its own, wherever it is found.
- **Verifying shows that the publisher the header names made the package.** Whether to accept that
  publisher is the caller's question.

A failure is an `*orbital.Error` with a code, or an error of opki's where the value at fault is
opki's. `orbital.CodeOf` reads the code of either, and `errors.Is(err, orbital.CodeNoSignature)`
matches one.

## Test vectors

After the vectors change on the Rust side, copy them over and run the tests:

```
cp ../orbitalv3/testdata/vectors/*.json testdata/vectors/
go test ./...
```

## Development

```
gofmt -l .
go vet ./...
go mod tidy -diff
go test -race ./...
```

## License

Apache-2.0. See [LICENSE](LICENSE).
