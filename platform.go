package orbital

import (
	"runtime"
	"slices"
	"strings"
)

// OS is an operating system, or OSAll for a package that runs on any.
type OS string

const (
	Linux  OS = "linux"
	Darwin OS = "darwin"
	OSAll  OS = "all"
)

// ParseOS parses linux, darwin or all.
func ParseOS(text string) (OS, error) {
	switch os := OS(text); os {
	case Linux, Darwin, OSAll:
		return os, nil
	}
	return "", errorf(CodeInvalidPlatform, "invalid platform %q: the operating system must be linux, darwin or all", text)
}

func (o OS) String() string { return string(o) }

// Arch is a processor architecture, or ArchAll for a package that runs on any.
type Arch string

const (
	X8664   Arch = "x8664"
	Arm64   Arch = "arm64"
	ArchAll Arch = "all"
)

// ParseArch parses x8664, arm64 or all.
func ParseArch(text string) (Arch, error) {
	switch arch := Arch(text); arch {
	case X8664, Arm64, ArchAll:
		return arch, nil
	}
	return "", errorf(CodeInvalidPlatform, "invalid platform %q: the architecture must be x8664, arm64 or all", text)
}

func (a Arch) String() string { return string(a) }

// Platform is an operating system and an architecture: linux-x8664, all-all.
//
// Six pairs are platforms: linux-x8664, linux-arm64, linux-all, darwin-arm64,
// darwin-all and all-all.
//
//   - darwin-x8664 is not: Orbital has no packages for Macs with Intel
//     processors.
//   - all-x8664 and all-arm64 are not: what is built for a processor is built
//     for an operating system too, so nothing is for one architecture and
//     every operating system.
//
// [NewPlatform] and [ParsePlatform] refuse a pair that is no platform, and
// [Platform.Validate] says whether a value built otherwise is one.
type Platform struct {
	OS   OS
	Arch Arch
}

// NewPlatform returns the platform of os and arch. It fails with
// [CodeInvalidPlatform] for a pair that is no platform: darwin with x8664, and
// all with an architecture other than all.
func NewPlatform(os OS, arch Arch) (Platform, error) {
	platform := Platform{OS: os, Arch: arch}
	return platform, platform.Validate()
}

// Validate reports whether the operating system and the architecture are each
// one, and the two together a platform.
func (p Platform) Validate() error {
	if _, err := ParseOS(string(p.OS)); err != nil {
		return err
	}
	if _, err := ParseArch(string(p.Arch)); err != nil {
		return err
	}
	if p.OS == Darwin && p.Arch == X8664 {
		return errorf(CodeInvalidPlatform, "invalid platform %q: darwin on x8664 is not a supported platform", p.String())
	}
	if p.OS == OSAll && p.Arch != ArchAll {
		return errorf(CodeInvalidPlatform, "invalid platform %q: the operating system all requires the architecture all: use all-all", p.String())
	}
	return nil
}

// ParsePlatform parses os-arch.
func ParsePlatform(text string) (Platform, error) {
	os, arch, found := strings.Cut(text, "-")
	if !found {
		return Platform{}, errorf(CodeInvalidPlatform, "invalid platform %q: must be os-arch, like linux-x8664", text)
	}
	parsedOS, err := ParseOS(os)
	if err != nil {
		return Platform{}, err
	}
	parsedArch, err := ParseArch(arch)
	if err != nil {
		return Platform{}, err
	}
	return NewPlatform(parsedOS, parsedArch)
}

// CurrentPlatform returns the platform this program was built for. It reports
// false if it is not one Orbital has packages for.
func CurrentPlatform() (Platform, bool) {
	var platform Platform
	switch runtime.GOOS {
	case "linux":
		platform.OS = Linux
	case "darwin":
		platform.OS = Darwin
	default:
		return Platform{}, false
	}
	switch runtime.GOARCH {
	case "amd64":
		platform.Arch = X8664
	case "arm64":
		platform.Arch = Arm64
	default:
		return Platform{}, false
	}
	return platform, platform.Validate() == nil
}

func (p Platform) String() string { return p.OS.String() + "-" + p.Arch.String() }

// IsHost reports whether this is a machine's platform: neither part is all.
func (p Platform) IsHost() bool { return p.OS != OSAll && p.Arch != ArchAll }

// RunsOn reports whether a package for this platform runs on host.
func (p Platform) RunsOn(host Platform) bool {
	return (p.OS == OSAll || p.OS == host.OS) && (p.Arch == ArchAll || p.Arch == host.Arch)
}

// Accepts returns the platforms whose packages run where this one's do, most
// specific first and each once: os-arch, os-all, all-all for a machine's
// platform, os-all, all-all for one of every architecture, and all-all alone
// for that.
func (p Platform) Accepts() []Platform {
	accepted := []Platform{p}
	for _, wider := range []Platform{{p.OS, ArchAll}, {OSAll, ArchAll}} {
		if !slices.Contains(accepted, wider) {
			accepted = append(accepted, wider)
		}
	}
	return accepted
}
