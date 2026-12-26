package engine

import (
	"slices"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// The releases of a package: what there is of a name with the builds of one
// release taken together, and how each stands to what is installed.

// Standing is how a release stands to the release that is installed. The
// empty one is of a name nothing is installed of.
type Standing string

const (
	// StandingInstalled is of the release the installed build is of.
	StandingInstalled Standing = "installed"
	// StandingNewer is of a release that comes after the installed release.
	StandingNewer Standing = "newer"
	// StandingOlder is of a release that comes before the installed release.
	StandingOlder Standing = "older"
)

func (s Standing) String() string { return string(s) }

// Release is a release of a package: a version without its build time, and
// the builds there are of it.
type Release struct {
	version   orbital.Version
	preferred *orbital.Header
	builtAt   orbital.BuildTime
	builds    []*orbital.Header
	standing  Standing
}

// Version returns the release: a version that has no build time.
func (r *Release) Version() orbital.Version { return r.version }

// Preferred returns its preferred build, which is what installing the
// release installs: the best of its builds that there are to install, one of
// a repository that comes first in the trust list and of those the newer.
// Where no repository has the release and it is here because a build of it
// is installed, that build.
func (r *Release) Preferred() *orbital.Header { return r.preferred }

// Builds returns every build of the release, the newest first, each once.
// The build that is installed is among them though no repository has it.
func (r *Release) Builds() []*orbital.Header { return r.builds }

// BuiltAt returns when [Release.Preferred] was built.
func (r *Release) BuiltAt() orbital.BuildTime { return r.builtAt }

// Standing returns how it stands to the release that is installed, or the
// empty one where nothing of the name is installed.
func (r *Release) Standing() Standing { return r.standing }

// IsInstalled reports whether it is the release the installed build is of.
func (r *Release) IsInstalled() bool { return r.standing == StandingInstalled }

// Releases is the releases of a package: what is installed of the name and
// what there is to install of it, with the builds of one release taken
// together.
type Releases struct {
	name      orbital.PackageName
	releases  []Release
	installed *solve.Installed
	update    *orbital.ID
}

// builtOf returns when a header was built.
func builtOf(header *orbital.Header) (orbital.BuildTime, error) {
	if !header.Version.IsBuild() {
		return orbital.BuildTime{}, errorf(orbital.CodeInvalidHeader,
			"invalid header: the version %s has no build time", header.Version)
	}
	return header.Version.BuildTime, nil
}

// ReleasesOf returns the releases of name, from plain values: the package of
// the name that is installed, or nil, and the packages of the name there are
// to install, the best first, as [solve.Pool.Candidates] gives them. Nothing
// is read.
//
//   - A release is the builds whose versions are the same without their
//     build times. They are listed the newest release first.
//   - Its preferred build is the first of its builds among candidates, and
//     not the one that was built last where those are not the same.
//   - The installed build is a build of its release whether or not it is
//     among candidates. One that is among them is listed once.
//   - What an update would move to is the first of candidates, where it is
//     newer than the installed build and the installed package is not
//     frozen. The first is the best of the first repository that has the
//     name: where that has nothing newer there is no update, whatever a
//     later repository has, and an update does not move a package back.
//
// It fails with [orbital.CodeInvalidHeader] for a header whose version has
// no build time.
func ReleasesOf(name orbital.PackageName, installed *solve.Installed, candidates []*orbital.Header) (*Releases, error) {
	// the builds of each release, in the order of the candidates
	type group struct {
		version orbital.Version
		builds  []*orbital.Header
	}
	var grouped []group
	add := func(header *orbital.Header) error {
		if _, err := builtOf(header); err != nil {
			return err
		}
		release := header.Version.Release()
		at := slices.IndexFunc(grouped, func(one group) bool { return one.version == release })
		if at < 0 {
			at = len(grouped)
			grouped = append(grouped, group{version: release})
		}
		same := func(held *orbital.Header) bool { return held.Version == header.Version }
		if !slices.ContainsFunc(grouped[at].builds, same) {
			grouped[at].builds = append(grouped[at].builds, header)
		}
		return nil
	}
	for _, header := range candidates {
		if err := add(header); err != nil {
			return nil, err
		}
	}
	releases := &Releases{name: name}
	if installed != nil {
		if err := add(installed.Header); err != nil {
			return nil, err
		}
		held := *installed
		releases.installed = &held
	}
	// the newest release first
	slices.SortFunc(grouped, func(a, b group) int { return b.version.Compare(a.version) })
	for _, found := range grouped {
		preferred := found.builds[0]
		builtAt, err := builtOf(preferred)
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(found.builds, func(a, b *orbital.Header) int { return b.Version.Compare(a.Version) })
		var standing Standing
		if installed != nil {
			switch order := found.version.Compare(installed.Header.Version.Release()); {
			case order == 0:
				standing = StandingInstalled
			case order > 0:
				standing = StandingNewer
			default:
				standing = StandingOlder
			}
		}
		releases.releases = append(releases.releases, Release{
			version: found.version, preferred: preferred, builtAt: builtAt, builds: found.builds, standing: standing,
		})
	}
	// the best there is, where it is newer than what is installed: an
	// update does not move a package back, and a later repository does not
	// pass the first
	if installed != nil && !installed.Frozen && len(candidates) > 0 {
		if best := candidates[0]; best.Version.Compare(installed.Header.Version) > 0 {
			id, err := best.ID()
			if err != nil {
				return nil, err
			}
			releases.update = &id
		}
	}
	return releases, nil
}

// Name returns the package they are the releases of.
func (r *Releases) Name() orbital.PackageName { return r.name }

// Slice returns the releases, the newest first.
func (r *Releases) Slice() []Release { return r.releases }

// IsEmpty reports whether there is no release at all: nothing of the name is
// installed and there is nothing of it to install.
func (r *Releases) IsEmpty() bool { return len(r.releases) == 0 }

func (r *Releases) first(is func(*Release) bool) *Release {
	for index := range r.releases {
		if is(&r.releases[index]) {
			return &r.releases[index]
		}
	}
	return nil
}

// Installed returns the release the installed build is of, or nil where no
// package of the name is installed.
func (r *Releases) Installed() *Release { return r.first((*Release).IsInstalled) }

// InstalledBuild returns the build that is installed, which says whether it
// is frozen, or nil.
func (r *Releases) InstalledBuild() *solve.Installed { return r.installed }

// Newest returns the newest release, or nil where there is none. A
// pre-release is a release like any other: which of them a tree has to
// choose from is what its channels say.
func (r *Releases) Newest() *Release {
	if len(r.releases) == 0 {
		return nil
	}
	return &r.releases[0]
}

// Update returns the release an update would move to, or nil where there is
// no update: see [Releases.UpdateBuild]. It is the installed release itself
// where the update is another build of it.
func (r *Releases) Update() *Release {
	if r.update == nil {
		return nil
	}
	return r.Find(r.update.Version)
}

// UpdateBuild returns the build an update would try to put in the place of
// the one that is installed, or nil: the best there is to install, where it
// is another build than the installed one and the installed one is not
// frozen. Another build of the installed release is an update, as another
// release is. With nothing installed there is none. Whether what it needs
// can be had is what proposing the change says.
func (r *Releases) UpdateBuild() *orbital.ID { return r.update }

// Find returns the release a version names, or nil. A version without a
// build time names the release it is. One with a build time names the
// release that has that very build, and none where no release has it.
func (r *Releases) Find(version orbital.Version) *Release {
	return r.first(func(release *Release) bool {
		if !version.IsBuild() {
			return release.version == version
		}
		return slices.ContainsFunc(release.builds, func(build *orbital.Header) bool { return build.Version == version })
	})
}

// NewestAtLeast returns the newest release that is at least minimum, by
// major, minor and patch alone, or nil: neither its pre-release nor the
// minimum's is looked at, so 2.0.0-rc.1 is at least 2.0.0.
func (r *Releases) NewestAtLeast(minimum orbital.Version) *Release {
	return r.first(func(release *Release) bool {
		version := release.version
		switch {
		case version.Major != minimum.Major:
			return version.Major > minimum.Major
		case version.Minor != minimum.Minor:
			return version.Minor > minimum.Minor
		}
		return version.Patch >= minimum.Patch
	})
}

// PackageChange is what a change does to one package: the build it has
// before, and the build it has after.
type PackageChange struct {
	name           orbital.PackageName
	from, to       orbital.Version
	hasFrom, hasTo bool
}

// Name returns the package.
func (c PackageChange) Name() orbital.PackageName { return c.name }

// From returns the version that is removed, with its build time, and false
// where the package was not installed.
func (c PackageChange) From() (orbital.Version, bool) { return c.from, c.hasFrom }

// To returns the version that is installed, with its build time, and false
// where the package is removed.
func (c PackageChange) To() (orbital.Version, bool) { return c.to, c.hasTo }

// IsInstall reports whether the package comes new: nothing of the name was
// installed.
func (c PackageChange) IsInstall() bool { return !c.hasFrom && c.hasTo }

// IsRemoval reports whether the package goes, and nothing of the name comes
// in its place.
func (c PackageChange) IsRemoval() bool { return c.hasFrom && !c.hasTo }

// IsChange reports whether one build takes the place of another: a newer
// release, an older one, or another build of the same release.
func (c PackageChange) IsChange() bool { return c.hasFrom && c.hasTo && c.from != c.to }

// ChangesOf returns what operations do to each package they are about, in
// the order of the names: an operation that removes a build of a name and
// one that installs a build of it are one change of that name.
func ChangesOf(operations []tree.Operation) []PackageChange {
	changes := []PackageChange{}
	for _, operation := range operations {
		name := operation.Package.Name
		at := slices.IndexFunc(changes, func(change PackageChange) bool { return change.name == name })
		if at < 0 {
			at = len(changes)
			changes = append(changes, PackageChange{name: name})
		}
		switch operation.Change {
		case tree.ChangeInstall:
			changes[at].to, changes[at].hasTo = operation.Package.Version, true
		case tree.ChangeRemove:
			changes[at].from, changes[at].hasFrom = operation.Package.Version, true
		}
	}
	slices.SortFunc(changes, func(a, b PackageChange) int { return a.name.Compare(b.name) })
	return changes
}
