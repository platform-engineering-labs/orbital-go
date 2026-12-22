# Changelog

Notable changes to orbital-go, newest first. Versions follow [semantic versioning](https://semver.org);
while the version is 0.x, a minor release may change the API.

## Unreleased

orbital-go is released when every layer is done. So far there is the Go implementation of the model
and the archive of [orbitalv3](https://github.com/platform-engineering-labs/orbitalv3). It follows
the rules in that repository's `Design.md` and passes the same test vectors.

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

Not here yet: Opkgfiles, which are written in Pkl.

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
