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

Orbital is being built a layer at a time, each in Rust and then here. Six are done: the model,
in this package, the `.opkg` archive, in the packages `archive` and `opkgfile`, solving, in the
package `solve`, repositories, in the packages `repository`, `repository/s3store`,
`repository/gcsstore` and `repository/azstore`, trees, in
the package `tree`, and the engine, in the package `engine`, which is what a program that embeds
Orbital uses: its documentation says what is for a program and what is beneath.

```go
// read a tree: nothing reaches outside it. Its tree.pkl is evaluated with
// Pkl, by the loader of the package treefile
opened, err := engine.Open{Which: engine.Current(), LoadConfig: treefile.Config(ctx)}.Open(ctx)
installed, err := opened.Installed()

// change one: proposed, shown, and then applied
online, err := dns.New() // package engine/dns: DNS, and the stores of repositories
opened, err = engine.Open{
	Which: engine.At("/opt/pel"), Writable: true, SwitchUser: true, Remote: online,
	LoadConfig: treefile.Config(ctx),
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

// a tree whose configuration the program keeps itself: tree.pkl is not
// evaluated, and the program is built with no Pkl in it. Every repository is
// read in the channels given, with the trust list left as it is
opened, err = engine.Open{Which: engine.At("/opt/pel"), Config: &config, Channels: channels}.Open(ctx)

// a repository of the trust list, by its one name
name, err := repository.ParseRepositoryName("platform.engineering/pel")
pel, err := opened.Repository(name)
listed, err := pel.Contents(engine.All)
```

What reaches outside a tree is three things, `tree.TrustLookup`, `tree.Backends` and
`tree.Fetcher`, and a program may give its own of any one and keep the standard ones of the
rest: `tree.Provided{TrustLookup: mine, Backends: online, Fetcher: online}`. A store is handed
keys that were checked once, `repository.ObjectKey`, and a listing takes a
`repository.Prefix`. A repository is changed through `repository.Operations`, which is the
repository in a store unless what opens the stores is a `tree.Operator` and says otherwise.

The model, `archive`, `solve`, `repository`, `tree` and `engine` are Go alone: they are built
with no tags and no cgo, `CGO_ENABLED=0` too, and `repository` and `tree` keep what they keep
with a SQLite that is Go too. `repository/s3store` is apart so that only a program that uses S3
carries AWS's client, `repository/gcsstore` so that only one that uses Google Cloud Storage
carries Google's, and `repository/azstore` so that only one that uses Azure Blob Storage carries
Microsoft's.

Pkl is apart in the same way. It is used in one place, the package `schema`, which has the Pkl
modules and evaluates a file against them, and two packages read a file through it: `opkgfile`
an Opkgfile, and `treefile` a Treefile and a tree's `tree.pkl`. Pkl is evaluated in the program
itself, by Pkl's C library, so `schema`, `opkgfile` and `treefile`, and what imports them, are
built with the tags `libpkl` and `libpkl_static`, with cgo and libpkl, and do not build without:
see the documentation of `schema`. `tree` and `engine` import none of the three, so a program
chooses how its tree's configuration is had, and with it whether it carries Pkl:

```go
// with the configuration given: no Pkl, no cgo, and tree.pkl is not read
config, err := tree.NewConfig(platform)
opened, err := engine.Open{Which: engine.At("/opt/pel"), Config: &config}.Open(ctx)

// with tree.pkl evaluated: the program imports treefile, and is built with libpkl
opened, err = engine.Open{Which: engine.At("/opt/pel"), LoadConfig: treefile.Config(ctx)}.Open(ctx)
```

One of the two is given wherever a tree that is there is opened, and with neither that is an
error, `invalid-request`. `tree.Open(root, access, treefile.Config(ctx))` and
`tree.OpenGiven(root, access, config)` are the same two ways a layer down, and
`treefile.Load(ctx, path)` reads the Treefile that `engine.Open.WithTreefile` is given.

## Use

```
go get github.com/platform-engineering-labs/orbital-go@latest
```

The version is 0.x: the API may change in a minor release. Versions are numbered to match the
orbitalv3 release they correspond to.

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
