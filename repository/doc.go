// Package repository is where a publisher keeps packages for others to
// install.
//
//   - [Metadata] is what a repository says it has for one platform, and in
//     which channels.
//   - Stores are read and written through [github.com/platform-engineering-labs/ostore-go]:
//     a directory, memory, HTTPS, S3, Google Cloud Storage and Azure Blob Storage.
//   - A [Repository] is a repository in a store: publishing to it, changing
//     what is in its channels, and reading and fetching from it.
//
// The rules are in Design.md of the Rust repository, under Repositories.
package repository
