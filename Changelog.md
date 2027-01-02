# Changelog

Notable changes to orbital-go, newest first. Versions follow [semantic versioning](https://semver.org);
while the version is 0.x, a minor release may change the API.

## v0.20.0 - 2027-01-02

Nothing in the library changed. Orbital v0.20.0 changes what its command line does with a new
tree (`ops tree init` makes one that is ready to use), and this is released with it so that
the two keep one version.

## v0.19.0 - 2027-01-02

Changed:

- **What verifies an archive is `VerifyArchive`:** `engine.VerifyArchive` and
  `Orbital.VerifyArchive`, which were `Validate`, as Orbital's are now `verify_archive`. What
  is still `Validate` says whether a thing is well formed, and asks nothing of a publisher.

## v0.18.0 - 2027-01-02

Added:

- **A repository is added to a tree by its short name,** `publisher/reponame`. Where it is is
  found by the records its publisher has in DNS, which opki looks up and DNSSEC validates:
  `Orbital.ResolveRepository` finds it, and `tree.NamedTrustEntry` is its entry. Adding one by
  its address is as it was.
  - **The short name is what the tree keeps, and where the repository is is found again each
    time** its store is opened: to refresh it, to fetch an archive, to list everything it has,
    to fetch a package without installing it, and to change it. A publisher's records are
    looked up once while a tree is open. One that was added by its address is never looked up.
  - **A repository that its publisher moves is followed.** The tree says so once, as a warning
    and to what listens, as the event `tree.EventMoved`, keeps the new address, and reads the
    repository's metadata whole from the new place. Nothing about verifying changes: what is
    read is verified against the publisher's keys wherever it came from.
  - **With the security `offline` nothing is looked up,** and the repository is where it was
    last found. One is not added by its short name with it: that is `invalid-request`.
  - **Records that cannot be looked up are `trust-lookup`,** as a publisher's trust that
    cannot be is. A record that is gone is `no-such-repository`, and one that has come to say
    another repository is `invalid-repository`. At a refresh that repository is not refreshed
    and the others are, and its entry and what the tree has of it stay.
- In `tree`: the interface `RepositoryLookup`, which what looks up trust also is where it
  says where a publisher's repositories are, and which `engine.Online` is; `Tree.Resolve` and
  `Tree.Located`; `Provided.Repositories`; and `Event.From` and `Event.To`.
  - A `tree.Remote` that is not a `RepositoryLookup` finds no repository by its short name:
    that is `invalid-request`. What wraps another `Remote` is to hand `Repositories` on to it.
- **A Treefile gives a repository by its short name,** its `name`, where it gave one by its
  `address` alone: one of the two. `Treefile.Named` has them, each an
  `engine.NamedRepository`, and `Treefile.Repositories` are those that are given by where
  they are.
  - **Applying it adds the repository as one is added by its short name,** by the same
    lookup. One that is not found fails before anything is changed, and before a tree is
    made: `no-such-repository`, `invalid-repository` or `trust-lookup`. With the security
    `offline` one the tree does not have by its name already is `invalid-request`, and one
    it has is where it was last found.
  - **The tree's intent keeps the name,** and not where the repository was found: a
    repository that moves does not make the same Treefile a change, the intent is written
    out with `name`, and applying it again finds the repository afresh.
  - **A layer gives a repository as it gives it,** by its name or by where it is, whichever
    way it was given before. In one Treefile a repository is listed once.
  - In `tree`: `RepositoryRecords` and `Tree.SetRepositoryRecords`, by which what was looked
    up before a tree was made is the tree's.
- In `engine`: `Treefile.Entries` and `Treefile.FoundEntries`, which give the entries of a
  trust list that a Treefile says, each repository that is given by its short name found as
  one that is added is.

## v0.17.1 - 2027-01-01

Changed:

- **ostore-go is v0.1.1**, which puts five things right in the stores beneath a repository.
  Credentials that are named and cannot be got are an error when a repository is opened: the
  repository was read as anybody may read it before, so a private one was said not to be
  there. A listing that fails part of the way is an error and not a short list. Metadata that
  is written on a condition to a bucket that is gone is an error, where it was taken for
  another publisher and tried again. An error from reading says which object it was and how
  much had been read.
- **The store's part of a repository's address is read by ostore-go**, with `ostore.Locate`:
  the scheme, the host, the bucket, the storage account and the container, and that a URI has
  no user, query or fragment in it. `repository.ParseAddress` keeps what is a repository's:
  that an address is a URI, that it ends in `publisher/reponame`, that an `az://` address has
  a container before them, and that `ops://` cannot be used yet.
  - What was refused is refused with the code it had: `invalid-repository`.
  - Some messages are now ostore's: an `s3://`, `gs://` or `az://` address with a user, a
    query, a fragment or a space says one thing for all of them, and one with no bucket or no
    storage account says so, where it said `has no host`.
- **An `az://` address that could never have been opened is refused when it is given.** A
  storage account or a container that Azure does not let be named so, as `az://My-Account/…`
  or a container of two letters, is `invalid-repository` when the address is read, and the
  error says what is wrong with the name. Such an address was taken before: it was added to a
  tree, its publisher's trust was looked up, and only then did opening the store fail, as
  `invalid-store`.
- **`testdata/vectors/addresses.json` has 43 cases, where it had 53.** The 17 that are gone
  were of the store's part alone, and ostore's `urls.json` has each of them. The 7 that are
  new are of what an address adds to a store's URL: a path alone, an empty part before the
  name, `file:///` and `file://`, an `az://` address with no publisher, and one with a
  storage account and one with a container that cannot be named so.

Fixed:

- **`file:///` and `file://` as an address are `invalid-repository`.** Reading either as an
  address crashed the program.

## v0.17.0 - 2026-12-31

Changed:

- **Repositories use [ostore-go](https://github.com/platform-engineering-labs/ostore-go)
  `v0.1.0` directly for storage**, replacing the module's own filesystem, memory, HTTPS, S3,
  Google Cloud Storage and Azure Blob Storage implementations.
  - `repository.Repository`, `tree.Backends` and `engine.Online` use `ostore.Source`,
    `ostore.Store`, `ostore.Open` and `ostore.OpenSource` directly.
  - `repository/s3store`, `repository/gcsstore`, `repository/azstore` and the store types in
    `repository` (`Source`, `Store`, `MemoryStore`, `FsStore`, `HTTPSource`, `HTTPAuth`,
    `ObjectKey`, `Prefix`, `Object`, `Got`, `Tag`, `When`, `Wrote`, `Size`) are removed; use
    `ostore-go` and blank-import `ostore-go/s3store`, `ostore-go/gcsstore` or
    `ostore-go/azstore` where cloud buckets are needed. `engine.Online`'s `S3`, `GCS` and
    `Azure` hooks are removed.
  - `repository.MarkerKey`, `MetadataKey`, `ArchiveKey`, `IsArchive`, `PlatformPrefix`,
    `CacheImmutable` and `CacheMutable` remain for orbital's own object keys and
    `Cache-Control` values.
  - Opening a bucket whose `ostore-go` subpackage is not imported returns `ostore`'s
    `invalid-store` error code.

## v0.16.0 - 2026-12-31

Added:

- **A Treefile tells a tree its settings, by namespace**, in `config`: a mapping of
  namespaces, each a mapping of names to values. `engine.Treefile.Told` is it. A string, an
  integer, a number and a Boolean are settings of the kind `String`, `Int`, `Float` and
  `Boolean`, a `Float` written in full with its fraction; anything else, a listing say, is
  `other`, and its value is JSON. What is null is not said. A namespace is letters, digits,
  `-` and `_`, and a name may have `.` too. `tree`, `properties` and `sys` are the tree's
  own, `engine.ReservedNamespaces`, and are `invalid-treefile` in a Treefile.
- **`Open.WithIntent` tells the tree what its Treefiles say.** Applied exactly, each namespace
  the intent says is made exactly what it says, and one that the intent said before and says
  no more is left with nothing. Laid over the intent, each setting is set, and nothing is
  taken away. A namespace that no Treefile says is left as it is.
- `Treefile.Merge`, `Treefile.Value`, `Treefile.Pkl` and `Treefile.Equal` take what a tree is
  told with the rest, and a tree's intent records it, in rows of the kind `config`.
- **The namespace `sys` is what the machine is**: `cores`, `memory`, `cores_usable`,
  `memory_usable`, `hostname`, `fqdn`, `os`, `os_version` and `arch`; `cores_limit` and
  `memory_limit` where a container is held to one by Linux's cgroups, of either version; and
  `domain` where the machine has one. `fqdn` is the machine's name with its domain, from its
  name, its `/etc/hosts` and its `/etc/resolv.conf` with nothing looked up, and `domain` is
  what follows the first `.` of it.
  `Orbital.Settings` has it, found as it is asked and never read from the tree's database,
  and `Orbital.Set` and `Orbital.Unset` are `invalid-tree` there. `tree.GatherFacts` finds a
  `tree.Facts`, and `Facts.Settings` is it as settings; `tree.LimitsOf` reads a
  `tree.Limits` from the files of cgroups, `tree.CoresListed` counts the processors in a
  list like `0-3,8-11`, `tree.MeminfoTotal` reads the memory `/proc/meminfo` says, and
  `tree.FQDN` is a name with its domain, which `Facts.Domain` is the domain of.
  `tree.SysNamespace` is its name.
- **A package says its templates**, each a `Template` action: the `Path` that is written when
  a tree is configured, a `Name`, and the `Source`, a file of the package that is the
  template, named `.otpl`. In an Opkgfile `owner` and `group`, left out, are the build's, and
  `mode` is `0o644`.
  - **A manifest holds one to its rules**: its source is a file of the same package, no two
    have one name, and its path is no other action's, with nothing beneath it. A name is 1
    to 64 characters, each a letter, a digit, `-`, `_` or `.`: `orbital.CheckTemplateName`.
  - **A build is refused** where something is at a template's path in the directory it is
    built from, `invalid-source`, and where its source is not a file the package has,
    `invalid-manifest`, before any file is read.
  - **Installing writes nothing for one.** Extracting an archive writes none, and a tree
    passes it over when a package's files are put in, verified, repaired and taken out.
  - **The path it writes is its package's from when the package is installed**, with
    nothing written there yet: it is recorded as the package's, of the kind
    `tree.KindTemplate`, so `State.Owners` says whose it is, and a package that has
    something there or beneath it is `clash`.
  - **A version from before this refuses a package that has one**, as an action it does not
    know. The format version is still 1.
  - `orbital.Template`, `archive.DeclaredTemplate` with `Declared.Name` and
    `Declared.Source`, and `archive.Builder.Template`.
- **A tree is configured.** A template is a file of its package with Pkl in it:
  `<%= cfg.app.port %>`, `<% for (x in xs) { %>`, `<%# a comment %>`, with `<%-` and `-%>`
  to take the blanks about a tag, and `<%%` and `%%>` for a `<%` and a `%>` that are text.
  - **`Orbital.Configure`** evaluates the templates of every installed package, or of those
    named, and writes what they come to; **`Orbital.PlanConfigure`** says what would be
    written, with nothing written. Each gives an `engine.Written` for every file.
  - **A template reads** what the tree was told, as `cfg`; its package, as `pkg`, whose
    `version` is the release without when it was built; the tree, as `tree`; and the
    machine, as `sys`. It reads nothing else: not the environment, no file, and no module
    but Pkl's own. So configuring needs no network.
  - **What would stop a file being written is looked for in every package before anything
    is written or recorded**: `tree.Tree.CheckRendered`, which `Tree.WriteRendered` asks
    first and `Orbital.Configure` asks of every package. So where one cannot be written,
    the tree is as it was, and what was given with `ConfigureGiven` is not kept.
  - **Every template is evaluated before anything is written**, and one that cannot be says
    which template of which package it is, and its line: `pkl`, or `invalid-template` for a
    tag that is not closed, which is new, `orbital.CodeInvalidTemplate`.
  - **What is written is its package's**: it is recorded with its digest, removed with the
    package, found by `Orbital.Verify` and `tree.Tree.Verify` where it was changed, as an
    issue of the kind `tree.KindTemplate`, and written again by `Orbital.Repair`, which
    configures its package once the package's own files are put right. One that was changed
    by hand is written over. `tree.Tree.Repair` and `tree.RepairFiles` leave such an
    issue, with why.
  - **Where a package is replaced by another version**, what a template wrote stays where
    the new one has a template that writes there, and stays recorded of the package, under
    the new template's name, until it is written again. Where the new one has a file there,
    the file is its own and is not touched, and where it has nothing there what was written
    is removed. So what was written goes with the package whenever the package goes.
  - **A line of a template ends with a line feed, or a carriage return and a line feed**: a
    line that holds only tags that write nothing leaves neither.
  - **No Pkl is in the engine.** `engine.CompileTemplate` makes a template a Pkl module,
    with the line of the template each line of it is from, an `engine.CompiledTemplate`,
    and `engine.TemplateRoots` writes what it reads, from an `engine.TemplateOf` and an
    `engine.TemplateIn`: neither evaluates anything. An `engine.TemplateRenderer` evaluates
    the module, and `engine.Open.Renderer` is the one a tree is opened with: with none,
    evaluating a template is `invalid-request`. `engine.RenderTemplate` does both.
  - **The package `template` evaluates one with Pkl**: `template.Renderer(ctx)` is an
    `engine.TemplateRenderer`, and `template.Render` evaluates one template. It is built with
    the tags `libpkl` and `libpkl_static`, as `treefile` is.
  - In `tree`: `Tree.WriteRendered`, which takes a `tree.Rendering` for each file,
    `Tree.RenderedFaults` and `tree.RenderedFault`, `tree.Rendered`, `State.Rendered` and
    `State.SetRendered`, and `Issue.Compare`.
- **A tree has templates of its own**, which its Treefile says in `templates`: each for a
  package, with its publisher, by a name. `engine.Treefile.Templates` is them, each an
  `engine.TreeTemplate`, in the order of the packages and then of the names.
  - **One of a name the package has a template of is in that one's place**: its text is the
    tree's, and where it is written, its mode and its owner are the package's but for what
    the tree says. **One of another name is the tree's alone**, and says where it is
    written: its mode is `0644` and its owner `root` where it does not say, and one that
    does not say where is `invalid-treefile` when the tree is configured.
  - **Its text is `text`, or is in the file at `source`**, one of the two: a file beside the
    Treefile or beneath where it is, with no `..` and not from the root. It is read by what
    reads the Treefile and not by Pkl, `engine.TreefileBeside`, and is kept with the
    Treefile in the tree's intent, `tree.IntentLayer.Files`, each a `tree.IntentFile`: so
    the Treefile is evaluated again from what the tree has, with the file gone.
  - **Laid over the intent**, one is added, or is in the place of the one of the same
    package and name, whole. `Treefile.Merge`, `Value`, `Pkl`, `Equal` and `Validate` take
    them with the rest, and a tree's intent records each in a row of the kind `template`.
  - **`Orbital.Configure` writes them with their package's**, in the order of where they
    are written. One for a package that is not installed is passed over, and that is
    logged.
  - **Where one of the tree's alone wrote is in no package**, so a package that would have
    anything there, above it or beneath it, is `clash` with the package the template is of:
    `State.Clashes` looks at what was written. Until it is first written the path is
    nobody's, and a package that takes it before then is found when the tree is configured.
  - **It does not write over what its package has**, nor where another template of the
    package writes: a path the package has a directory, a file or a symlink at, one
    beneath a file or a symlink of it, and one with something of it beneath, are
    `invalid-tree` when the tree is configured, and so is a path two templates write.
  - **A symbolic link above where a template writes is not followed**: where it leads may
    be outside the tree, so that is `invalid-tree`. And **templates of two packages do not
    write one path**: that is found of every package together, before any is written.
  - **It does not set the set-user-id, set-group-id or sticky bits**: its `mode` is no more
    than `0o777`, which the schema holds it to and `Treefile.Validate` too, and one in the
    place of a package's that says no mode has the package's without those bits. They are
    a package's to say, which is signed, and a Treefile is not.
  - **A file that is recorded of a Treefile is held to where it may be** when the Treefile
    is evaluated again: one that is not beside the Treefile is `invalid-tree`, and nothing
    is written for it. A tree's database is not taken at its word for where to write.
- **A property may be given when a tree is configured**, where its Treefile marks it
  `@Runtime`: `engine.Property.Runtime` says so. One that is marked `@Sensitive` too is
  `invalid-treefile` when the properties are read.
  - **`Orbital.ConfigureGiven`** and **`Orbital.PlanConfigureGiven`** take the values, each
    by the name it is given by, and what evaluates a Treefile. The Treefiles the tree's
    intent is from are evaluated again with them, and only what the tree is told and its
    templates are taken of what they then say: where the platform, the tree's own settings,
    the repositories or the packages would differ, that is `invalid-treefile`, which says
    which, and nothing is done.
  - A property that is not marked is `invalid-treefile`, and so is a name that is none.
    With no intent it is `no-intent`, and where a Treefile of the intent cannot be evaluated
    again, `not-replayable`.
  - What was given is kept as what a property is given when a Treefile is applied is, and
    the tree is configured again with it where none is given. To plan records nothing.
  - `engine.IntentProperties` is the properties of the Treefiles an intent is from, each
    once, and `engine.RecordedProperties` is that for a tree: it has none where a Treefile
    of the intent cannot be evaluated again, where before it had those of the rest.
- **A tree's database is version 4**, with the tables `rendered` and `intent_layer_file`:
  `tree.StateVersion` is 4,
  and `tree.StateUpgrade3` makes one of version 3 one of version 4. One of an earlier
  version is read as it is and made version 4 when it is first opened to be changed: an
  older version of this module does not open it after that.

Changed:

- **No evaluation of Pkl sends anything over the network**: not a Treefile, a Treefile
  that is given values, an Opkgfile or a template, whatever it says. Pkl asks for a module
  at an `http:` or `https:` URL before it looks at whether the module is allowed, so one
  that was refused had been asked for by then, and an `import` or an `amends` in a
  Treefile from someone else reached wherever it named. Now the schemes that are read over
  the network have readers of this module's, which Pkl asks in the place of its own and
  which read nothing, and Pkl's own requests are given a proxy that nothing reaches,
  `http://127.0.0.1:0`. Such an import is `pkl`, as it was, and names the URL.
- `golang.org/x/sys` is required directly: it is how what a Mac is is asked.
- **`tree.Tree.Verify` gives its issues in the order of their packages, then their paths**,
  then what the package has there: a directory a package has something in and does not list
  was before the rest of its package's, and is now where its path puts it.
- **What evaluates a Treefile gives the files it named too.**
  `engine.TreefileLoader.EvaluateWith` and `treefile.EvaluateWith` return them after what
  the properties came to, and `engine.Evaluated.Files` has them: a loader of a program's
  own is changed to match. `engine.PropertiesOf` returns an error too, for a property that
  is marked both `@Runtime` and `@Sensitive`.
- `tree.IntentLayer` has `Files`, and is no longer compared with `==`: `IntentLayer.Equal`
  compares two.
- `schema.Options` has `Lines` and `Alone`, for a file that was written from another and
  may import nothing of the machine's.

## v0.15.4 - 2026-12-30

No change to the library: the version is orbitalv3's, whose setup script changed.

## v0.15.3 - 2026-12-30

No change to the library: the version is orbitalv3's, whose setup script changed.

## v0.15.2 - 2026-12-30

Changed:

- **A Treefile that is laid over itself is recorded once.** `WithIntent` with the same
  Treefile as a layer, as it was written, does not add to the Treefiles the tree's intent
  is from.

## v0.15.1 - 2026-12-30

No change to the library: the version is orbitalv3's, whose setup script changed.

## v0.15.0 - 2026-12-30

Added:

- **A tree records its intent**: what the Treefiles that were applied to it evaluated to,
  merged into one, and the Treefiles as they were written, so that they are evaluated again
  with other values for their properties. It is in the tree's database, and nothing is kept
  at `.ops/Treefile`. `engine.Intent` is it, `Orbital.Intent` reads it, and `Intent.Record`
  and `engine.ReadIntent` are how it is written and read.
- **A Treefile is applied exactly, or as a layer.** Applied exactly it is the whole of the
  intent, in the place of what the intent was, and the tree is made exactly what it says.
  With `Asked.Layer` it is laid over the intent: the tree is added to and changed, and
  nothing is taken away. With no Treefile the intent is applied again as it was recorded,
  with nothing evaluated: and with values given, or `Asked.Forget`, every Treefile it is from
  is evaluated again. `engine.WorkOut` says what comes of what is asked, an `Outcome`;
  `Open.WithIntent` does it and records it, `Orbital.PlanIntent` only works it out,
  `Orbital.RecordIntent` and `Orbital.ClearIntent` record and clear it, and
  `Orbital.ProposeOutcome` is what it does to the tree's packages.
  `engine.RecordedProperties` is the properties a value can be given for with no Treefile.
- `Treefile.Merge` lays one Treefile over another, `Treefile.Value` is one as it evaluates,
  which `TreefileOf` reads, `Treefile.Pkl` writes one out as a Treefile, and `Treefile.Equal`
  says whether two say the same. `Property.Said` is what an evaluated value of a property is
  said as, and `engine.UnknownProperty` the error for a name that is no property.
- New codes: `no-intent`, where no Treefile is given and the tree has no intent, and
  `not-replayable`, where a Treefile the intent is from imports other files and cannot be
  evaluated again from what the tree has of it.

Changed:

- **A tree's database is version 3**, with the tables `intent` and `intent_layer`:
  `State.Intent` and `State.SetIntent`, over `tree.RecordedIntent`, `tree.IntentRow` and
  `tree.IntentLayer`. One of version 1 or 2 is read as it is, and made version 3 when it is
  opened to be changed. `tree.StateUpgrade2` is the statements that make a 2 a 3.
- **`security` and `history` in a Treefile have no default**, so that one that is laid over an
  intent leaves them as they were where it does not say. `engine.Treefile.Security` is `""`
  where it is not said, and `Treefile.HasHistory` says whether `History` was: a tree that is
  made from one that says neither has `default` and `engine.DefaultHistory`, 5, as before.
- **`engine.ResolveTreefile` returns an `engine.Evaluated`**: what the Treefile says, its
  properties, what it was evaluated with, what the tree is to keep, and what each property
  came to. A value that is given or kept for a property the Treefile does not have is not
  used, and is no error there, so that several Treefiles are given the same values and each
  takes its own.
- **`engine.TreefileLoader` has `EvaluateWith`**, which gives what the properties came to
  beside what the Treefile says: `treefile.EvaluateWith` is it, and `engine.TreefileWhole`
  reads both from what a file evaluated to.
- Removed: `Open.WithTreefileAt`, `Orbital.TreefileAt`, `Orbital.KeepTreefile`,
  `Orbital.KeptTreefile`, `Orbital.KeepProperties`, `tree.TreefileName` and the code
  `no-treefile`, `CodeNoTreefile`. `Open.WithIntent`, `Orbital.PlanIntent`,
  `Orbital.RecordIntent` and `no-intent` are in their place.

- **The class of a Treefile's properties need not be named `Props`.** It is whichever class
  `properties` is declared to be.
- **A property that is no `String`, `Int`, `Float` or `Boolean` cannot be given a value**: it
  has the value the Treefile gives it, and `Property.Literal` is `invalid-treefile` for it.
  Its kind is `PropertyOther`, `other`, in the place of `PropertyUnknown`, `unknown`, and
  what was given is no longer written as whatever it looked like. Its default is said as
  JSON.
- A property of a type by another name, `UInt16` or a `typealias` of the Treefile's own, is
  known for the `Int` or `String` it is whether or not it has a default.
- `schema/treefile.pkl` is orbitalv3's, whose two functions are written plainly now that
  `pklr` 9.0.1 evaluates them as Pkl does.

## v0.14.0 - 2026-12-29

Added:

- **A Treefile can take properties**: values it is given when it is applied, declared as the
  members of a class `Props` in a Treefile that extends `orbital:/treefile.pkl`. Package
  `treefile` has `Properties`, which says what they are, `LoadWith`, which evaluates the
  Treefile with values, and `Loader`, which is what `engine.Open.WithTreefileAt` and
  `engine.Orbital.TreefileAt` are given. The engine has no Pkl in it still: it writes the
  modules that are evaluated, with `AskingModule` and `AmendingModule`.
- **A tree keeps the values its Treefile was applied with**, and a property that is not given
  has the value that was kept: `engine.ResolveTreefile`, `Orbital.Properties` and
  `Orbital.KeepProperties`. A property marked `@Sensitive` is not kept.
- **A tree keeps the Treefile that was applied to it**, at `.ops/Treefile`, and
  `Open.WithTreefileAt` with no path applies it again: with none kept that is the new code
  `no-treefile`. `Orbital.KeepTreefile` and `Orbital.KeptTreefile` are it. A Treefile whose
  copy does not evaluate to what it says, as one that imports files beside it does not, is not
  kept.
- **What a tree keeps is set and unset one at a time**, by its namespace and name:
  `Orbital.Set`, `Orbital.Unset` and `Orbital.Settings`, over `State.Set`, `State.Unset` and
  `State.Settings`.

Changed:

- **A tree's configuration is in its database, and `tree.pkl` is gone.** What a tree is (its
  platform, security and history) is the namespace `tree` of `config`, so **a tree is
  opened with no Pkl and with nothing given**: `tree.Open(root, access)` and `engine.Open`
  need no configuration and no loader. `Orbital.Set` and `Orbital.Unset` change it under its
  rules, and the platform is not changed. A directory is a tree by having a tree's database
  at `.ops/state.db`.
- **`reversible` is `history`**: `tree.Config.History`, `engine.Treefile.History`, and
  `history` in a Treefile and in a tree's settings. It is how many of the last transactions
  keep what they removed in the cache, and never was whether one could be reversed.
- Removed with it: `engine.Open.Config` and `LoadConfig`, `tree.ConfigLoader`,
  `tree.OpenGiven`, `tree.InitGiven`, `tree.ConfigOf`, `tree.Config.PKL`, `tree.TreeFile`,
  `treefile.Config` and `treefile.LoadConfig`. `tree.ConfigOfSettings` and
  `tree.Config.Settings` are how a configuration is read and written.
- **A tree's database is version 2**, with a `config` table for what a tree is told:
  `State.Config` and `State.SetConfig`. One of version 1 is read as it is, and made version 2
  when it is opened to be changed. **A program built with an orbital-go from before this does
  not open a tree once this one has changed it.**

## v0.12.0 - 2026-12-29

Added:

- **A tree is looked at against what is installed, and put right.** `Orbital.Verify` gives
  every way the tree is not as its packages have it: what is missing, a file's size and
  contents, where a symlink leads, permissions, and owners in a tree that root owns.
  `Orbital.Repair` puts that right, writing only the files that differ, from the package's
  archive, which is fetched and verified where the cache has it no more. What cannot be put
  right is given back with why. Beneath them are `Tree.Verify`, `Tree.Repair`,
  `tree.VerifyFiles` and `tree.RepairFiles`.

## v0.11.0 - 2026-12-29

Added:

- **A repository in a container of Azure Blob Storage**, at `az://account/container/path`:
  package `repository/azstore`, which is apart so that only a program that uses it carries
  Microsoft's client, as `repository/s3store` and `repository/gcsstore` are. `engine.Online`
  has `Azure`, to be given what opens one, and an address of the kind is `KindAzure`.

## v0.10.0 - 2026-12-28

Added:

- **A repository in a Google Cloud Storage bucket**, at `gs://bucket/path`: package
  `repository/gcsstore`, which is apart so that only a program that uses it carries Google's
  client, as `repository/s3store` is. `engine.Online` has `GCS`, to be given what opens one.

## v0.9.0 - 2026-12-28

Changed:

- **What to do about an error is apart from its message.** `(*Error).Hint` says it, and
  `HintOf` says it of a code: "" where there is nothing. The message says what went wrong
  and no longer what to do: `a.example/app is frozen`, where it said
  `… is frozen: thaw it before changing it`. The codes that have a hint are `frozen`, `busy`,
  `unfinished-transaction`, `no-trust`, `trust-lookup`, `ambiguous` and `no-tree`, and each
  has the hint the Rust library has: both are held to `testdata/vectors/hints.json`.

## v0.8.0 - 2026-12-28

Added:

- **`engine.Open.Security`** says how publishers' keys are checked for the tree that is opened,
  whatever its configuration says: `tree.SecurityOffline` to look nothing up and use the trust
  the tree has. Nothing is written. `Tree.SetSecurity` and `Tree.Security` are the same on a
  tree, as in orbital v0.7.0.

Changed:

- **`Nuke` is now `Purge`**: `Orbital.Purge`, `Tree.Purge` and `Tree.MayPurge`, as in orbital
  v0.7.0, where the flag of `ops tree destroy` is `--purge`.

## v0.7.1 - 2026-12-26

Changed:

- **An update does not pass the first repository that has a package.** Where that repository has
  nothing newer than what is installed, the package stays, whatever a later repository has, and
  `Status` and `Releases.Update` say there is no update. Before, the later repository's newer
  version was taken, which let a later repository get past one that was put first. A later
  repository's version is still installed when it is named, and when something needs it. This
  is a rule of the solver, as in orbital v0.6.1, and the `solve.json` and `releases.json`
  vectors changed with it.

## v0.7.0 - 2026-12-24

**A program that embeds the library is built with no Pkl and no cgo.** The packages `tree` and
`engine`, and all they import, evaluate no Pkl: a program that gives its tree's configuration as a
value, with `engine.Open.Config`, needs neither libpkl nor the build tags. Reading the files that
are written in Pkl is in packages of its own, which a program imports only where it wants them.
This changes the API:

- The new package `treefile` evaluates a Treefile, with `treefile.Load`, and a tree's `tree.pkl`,
  with `treefile.LoadConfig`. `engine.LoadTreefile` and `tree.LoadConfig` are gone.
- `engine.Open` has `LoadConfig`, the loader a tree's configuration is read with where `Config` is
  not given: `treefile.Config(ctx)` is the one that evaluates `tree.pkl`. With neither, opening a
  tree is `invalid-request`.
- `tree.Open` takes that loader, and no context. `tree.OpenGiven` is as it was.
- `tree.ConfigOf` and `engine.TreefileOf` make a configuration and a Treefile of what a file
  evaluated to, for a program that evaluates Pkl its own way.
- `treefile`, `opkgfile` and `schema` are built with the tags `libpkl` and `libpkl_static`, as the
  whole module was.

## v0.6.0 - 2026-12-24

Numbered to match orbitalv3 v0.6.0: there is no v0.5.x of orbital-go, since nothing of the library
changed in those releases. For a program that embeds the library, so that it needs no arithmetic
on versions:

- `(*Orbital).Releases` gives the releases of a package, the builds of one release taken together:
  which is installed, which are newer and older, the newest, the one an update would move to, a
  release by a version that was typed, and the newest that is at least a version.
- `Query`, with `(*Orbital).Search` and `InstalledMatching`, finds packages by the metadata of
  their headers and by text.
- `(*Orbital).OwnPackage` and `OwnerOf` say which installed package a program, or any file of the
  tree, belongs to.
- `(*Proposal).Changes` and `(*Applied).Changes` say what a change does to each package.
- `Open.Config` opens a tree with its configuration given, and `tree.pkl` is not evaluated.
  `Open.Channels` reads every repository in the channels that are given, for that instance alone.
  The module still builds only with libpkl.

Changed:

- **An update does not move a package to an older version.** Where all there is to install of a
  package is older than what is installed, it stays. This is a rule of the solver, and the
  `solve.json` vectors changed with it.
- **A version that is named is installed**, in the place of the build that is there, whether it
  is newer or older.

## v0.4.0 - 2026-12-24

The first release, numbered to match [orbitalv3](https://github.com/platform-engineering-labs/orbitalv3)
v0.4.0, whose library this is the Go implementation of. It follows the rules in that repository's
`Design.md` and passes the same test vectors. Every layer of the library is here but credentials;
there is no command line. While the version is 0.x the API may change in a minor release.

The archive, in the package `archive`:

- The `.opkg` format: a 16 byte preamble, the manifest compressed, and the contents of each file
  compressed on its own. An archive with bytes that belong to no part of it is refused.
- Reading: opening checks the layout and reads no file, and every file is checked against its size
  and digest as it is read or extracted.
- Building from a directory, from actions given one by one, or from what an author declares, with
  owners that do not come from whoever builds. Files are compressed several at once, which changes
  how long a build takes and nothing about the archive.
- Signing an archive, which keeps its payload as it is.
- Archives built here are read by the Rust implementation, and the other way round.

Solving, in the package `solve`:

- Which packages to install and remove for what is asked, found with
  [osat-go](https://github.com/platform-engineering-labs/osat-go). Jobs install, remove, update and
  upgrade. Packages are kept as new as they can be, or as they are, by the policy.
- The repositories are an order of preference: a package of the first is chosen before a newer one
  of the second, and the second's when the first's cannot be installed.
- What is installed stays unless it is removed, and a frozen package stays as it is. When there is
  no solution, the error's `Reasons` say which of the things asked for and held cannot go together.
- It gives the answer the Rust implementation gives, for the shared vectors and for 60,000 made-up
  requests that both were run on.

Repositories, in the package `repository`:

- A publisher's packages by platform, each in one or more channels, with metadata that is a SQLite
  database and is not trusted: every row is checked as it is read.
- Publishing, putting a package in a channel and taking it from one, yanking, pruning, `Repair`,
  `GC` and `Check`. Two publishers at once lose nothing of either, with no lock held between
  them.
- A reader's copy of the metadata is fetched only when it has changed, and has only packages
  whose headers verify against the publisher's keys.
- A repository in a directory, read over HTTPS, and, in `repository/s3store`, in an S3 bucket.
- Where a repository is, and finding one by its shorthand from the records opki looks up.
- Metadata files and whole repositories written here are read by the Rust implementation, and
  the other way round, and each publishes to a repository the other made.

Opkgfiles, in the package `opkgfile`:

- An Opkgfile is written in Pkl and evaluated with
  [pkl-go](https://github.com/apple/pkl-go), against the schema of the Rust implementation, which
  this package carries. It states the header and may declare actions.
- It reads the environment the build runs in, and files, and cannot fetch anything: what it may
  import and what it may read are both stated to Pkl.
- Built with the tags `libpkl` and `libpkl_static`, a program evaluates Pkl in itself, with
  Pkl's C library as part of it, and no `pkl` has to be installed. It does not build without
  them.
- A platform is every pair of an operating system and an architecture but `darwin-x8664`.

The model:

- Package names with their publisher, and the references and requests a person types.
- Versions with a build time, in one total order.
- Platforms, and which packages run on which host.
- Requirements with the operators `ANY`, `EQ`, `EXQ`, `GTE` and `LTE`.
- Headers and manifests, read strictly from JSON and written in exactly one form, with a reader and
  writer of their own in place of `encoding/json`.
- Actions for directories, files and symlinks.
- Signatures made and verified with
  [opki-go](https://github.com/platform-engineering-labs/opki-go): one envelope over the header and
  one over the whole manifest.
