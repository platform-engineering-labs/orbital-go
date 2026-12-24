# Changelog

Notable changes to orbital-go, newest first. Versions follow [semantic versioning](https://semver.org);
while the version is 0.x, a minor release may change the API.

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
  Pkl's C library as part of it, and no `pkl` has to be installed. Without the tags it runs the
  `pkl` command.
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
