// Package engine makes the layers beneath it one thing: it is what a program
// that embeds Orbital uses.
//
// # What a program uses
//
//   - [Orbital] is Orbital on one tree, and [Open] is how one is opened: its
//     Which is [At] a path, the [Current] tree, or the tree [OfProgram].
//     Nothing is on unless it is asked for: a tree is opened to read.
//   - What is asked of it: [InstallTarget], made by [Package], [File] and
//     [URL] or read by [ParseInstallTarget]; [Dependents]; [Treefile];
//     [Query]; and for a repository of the trust list, [View].
//   - What it gives: [Proposal], [Applied], [PackageChange], [Marked],
//     [Fetch], [PackageStatus], [Releases] with each [Release] and its
//     [Standing], [TrustedRepository], [Listed], and from a refresh a
//     tree.RefreshReport.
//   - What a program gives it: a tree.Remote, which reaches outside a tree,
//     of which [Online] is the standard one; a [Chooser], which chooses when
//     a name is more than one package; and a tree.Progress, which hears each
//     event as it happens.
//
// # Pkl
//
// This package and the package tree evaluate no Pkl and import nothing that
// does: they are built with no tags and no cgo. A tree's configuration is
// given as a value, in [Open].Config, or is read by the loader the program
// gives in [Open].LoadConfig, and one of the two is given wherever a tree
// that is there is opened. A [Treefile] is given as a value too, and
// [TreefileOf] makes one of what a file evaluated to.
//
// What evaluates Pkl is the packages treefile, opkgfile and schema, which
// are built with the tags libpkl and libpkl_static and Pkl's C library: a
// program that wants a tree.pkl or a Treefile read imports treefile, for
// treefile.Config and treefile.Load, and one that does not carries no Pkl.
//
// # What that is made of
//
// The rest of the package is the steps themselves, on a tree that is open,
// for a program that puts them together another way. Nothing of it is needed
// to use [Orbital], and it is held to the same rules. The Rust implementation
// keeps these in a module of their own, engine::foundation. Go has no way to
// offer a name from two packages, and the steps and what they give are one
// package's, so here they are set apart by this list and not by a package.
//
//   - Changing packages: [Pool], [Propose], [ProposeWith], [ProposeExactly],
//     [ProposeReversal], [Apply] and [Retry]; and beneath them [Obtain] and
//     [ObtainWith], which get the packages a change installs, with
//     [Obtained] and [Archives].
//   - Names: [Resolve], [ResolveInstalled], [InstallJobs], [RemoveJobs] and
//     [UpdateJobs].
//   - Reading: [Status], [Available], [Info] and [Contents]; [ReleasesIn]
//     and [ReleasesOf], [Search], [InstalledMatching] and [OwnerOf]; and
//     [ChangesOf], which folds operations into what is done to each package.
//   - Without installing: [FetchPackages] and [Validate], and [Bring],
//     [Brought] and [IsFile] for a package that is given as a file.
//   - The process: [FindSudo], [SudoCommand], [SudoPlaces] and [NoBanner], by
//     which the program is run again under sudo.
//
// The rules are in Design.md of the Rust repository, under The engine.
package engine
