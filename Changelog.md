# Changelog

Notable changes to orbital-go, newest first. Versions follow [semantic versioning](https://semver.org);
while the version is 0.x, a minor release may change the API.

## Unreleased

orbital-go is released when every layer is done. So far there is the Go implementation of the model
of [orbitalv3](https://github.com/platform-engineering-labs/orbitalv3). It follows the rules in that
repository's `Design.md` and passes the same test vectors.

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
