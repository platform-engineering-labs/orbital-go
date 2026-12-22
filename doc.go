// Package orbital is the Go implementation of Orbital, a packaging system:
// signed archives, repositories in buckets, and publishers whose keys are
// found through DNS.
//
// It follows the Rust implementation, a layer at a time. This package holds
// the model: what a package is called, its version and platform, what it
// requires and contains, and the signatures over it. Nothing in the model
// reads a file or a clock. The package archive reads and builds the .opkg
// archives that packages are kept in, the package opkgfile reads the
// Opkgfiles that say what a package is, the package solve says which packages
// to install and remove for what is asked, and the package repository is
// where a publisher keeps packages for others to install.
//
// The rules are in Design.md in the Rust repository, and both implementations
// pass the same test vectors (testdata/vectors), so both give the same answer
// for the same input.
//
// # Names and versions
//
// A package is named with its publisher, platform.engineering/formae, so that
// two publishers can each have a package of the same name. What a person
// types may leave the publisher out; that is a [Reference], and a [Request]
// when it may also name a version.
//
// A [Version] is a semantic version and, for a build, the time it was built:
// 1.2.3_20261221T093000Z. A requirement on 1.2.3 stands for every build of
// that release.
//
// # Manifests
//
// A [Manifest] is a [Header] and the actions that make up the package. It is
// read strictly and written in exactly one form, which is the form that is
// signed:
//
//	manifest, err := orbital.ParseManifest(data)
//	if err != nil {
//		return err
//	}
//	verified, err := manifest.Verify(trust, opki.PolicyAt(time.Now()))
//
// Verifying shows that the publisher the header names made the package.
// Whether to accept that publisher is the caller's question.
//
// # Errors
//
// A failure is an *[Error] with a [Code], or an error of opki's where the
// value at fault is opki's: a publisher, a digest, an envelope. [CodeOf]
// reads the code of either.
package orbital
