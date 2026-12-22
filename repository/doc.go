// Package repository is where a publisher keeps packages for others to
// install.
//
//   - [Metadata] is what a repository says it has for one platform, and in
//     which channels.
//   - A [Store] is where a repository is kept: a directory, or a bucket. A
//     [Source] is one that is only read.
//   - A [Repository] is a repository in a store: publishing to it, changing
//     what is in its channels, and reading and fetching from it.
//
// The rules are in Design.md of the Rust repository, under Repositories.
package repository
