package orbital

import (
	"runtime"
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
type Platform struct {
	OS   OS
	Arch Arch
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
	return Platform{OS: parsedOS, Arch: parsedArch}, nil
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
	return platform, true
}

func (p Platform) String() string { return p.OS.String() + "-" + p.Arch.String() }

// IsHost reports whether this is a machine's platform: neither part is all.
func (p Platform) IsHost() bool { return p.OS != OSAll && p.Arch != ArchAll }

// RunsOn reports whether a package for this platform runs on host.
func (p Platform) RunsOn(host Platform) bool {
	return (p.OS == OSAll || p.OS == host.OS) && (p.Arch == ArchAll || p.Arch == host.Arch)
}

// Accepts returns the platforms whose packages run on this host, most
// specific first: os-arch, os-all, all-arch, all-all.
func (p Platform) Accepts() [4]Platform {
	return [4]Platform{p, {p.OS, ArchAll}, {OSAll, p.Arch}, {OSAll, ArchAll}}
}
