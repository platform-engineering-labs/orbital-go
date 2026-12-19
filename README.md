# orbital-go

The Go port of the library side of [orbitalv3](https://github.com/platform-engineering-labs/orbitalv3),
the Rust rewrite of [Orbital](https://github.com/platform-engineering-labs/orbital). It keeps the
update manager available to Go programs, for embedding a software updater in an app and for
bootstrapping. The command line and the build tooling are in the Rust implementation only.

It builds on [osat-go](https://github.com/platform-engineering-labs/osat-go) for dependency resolution
and [opki-go](https://github.com/platform-engineering-labs/opki-go) for verification.

Nothing is implemented yet.

## License

Apache-2.0. See [LICENSE](LICENSE).
