package orbital

import (
	"strings"

	opki "github.com/platform-engineering-labs/opki-go"
)

// maxName is the longest a name may be, in characters.
const maxName = 64

// Name is a package's name without its publisher: formae.
//
// One to 64 characters from a-z, 0-9, '-', '_', '.' and '+', starting with a
// letter or a digit and not ending with '-', '_' or '.'. Use [ParseName] to
// make one from text.
type Name string

// ParseName checks that text is a name.
func ParseName(text string) (Name, error) {
	bad := func(why string) (Name, error) {
		return "", errorf(CodeInvalidName, "invalid name %q: %s", text, why)
	}
	if text == "" {
		return bad("must not be empty")
	}
	if first := text[0]; !(first >= 'a' && first <= 'z') && !(first >= '0' && first <= '9') {
		return bad("must start with a lowercase letter or a digit")
	}
	if len(text) > maxName {
		return bad("must not be longer than 64 characters")
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') && c != '-' && c != '_' && c != '.' && c != '+' {
			return bad("may contain only lowercase letters, digits, '-', '_', '.' and '+'")
		}
	}
	if last := text[len(text)-1]; last == '-' || last == '_' || last == '.' {
		return bad("must not end with '-', '_' or '.'")
	}
	return Name(text), nil
}

func (n Name) String() string { return string(n) }

// PackageName is a package's full name: platform.engineering/formae.
//
// The publisher is the domain whose keys sign the package, so two publishers
// can each have a package of the same name.
type PackageName struct {
	Publisher opki.Domain
	Name      Name
}

// ParsePackageName parses publisher/name.
func ParsePackageName(text string) (PackageName, error) {
	publisher, name, found := strings.Cut(text, "/")
	if !found {
		return PackageName{}, errorf(CodeInvalidName, "invalid name %q: must be publisher/name", text)
	}
	domain, err := opki.ParseDomain(publisher)
	if err != nil {
		return PackageName{}, err
	}
	parsed, err := ParseName(name)
	if err != nil {
		return PackageName{}, err
	}
	return PackageName{Publisher: domain, Name: parsed}, nil
}

func (n PackageName) String() string { return n.Publisher.String() + "/" + n.Name.String() }

// Compare orders package names by publisher and then name, each as bytes.
func (n PackageName) Compare(other PackageName) int {
	if c := strings.Compare(n.Publisher.String(), other.Publisher.String()); c != 0 {
		return c
	}
	return strings.Compare(string(n.Name), string(other.Name))
}

// Reference is what a person types to name a package: formae, or
// platform.engineering/formae.
//
// Without a publisher it does not yet name a package: the publisher has to be
// found first.
type Reference struct {
	// Publisher is the zero Domain when the reference names none.
	Publisher opki.Domain
	Name      Name
}

// ParseReference parses name or publisher/name.
func ParseReference(text string) (Reference, error) {
	if strings.Contains(text, "/") {
		name, err := ParsePackageName(text)
		if err != nil {
			return Reference{}, err
		}
		return Reference{Publisher: name.Publisher, Name: name.Name}, nil
	}
	name, err := ParseName(text)
	if err != nil {
		return Reference{}, err
	}
	return Reference{Name: name}, nil
}

// PackageName returns the package this names, if it says whose it is.
func (r Reference) PackageName() (PackageName, bool) {
	if r.Publisher.IsZero() {
		return PackageName{}, false
	}
	return PackageName{Publisher: r.Publisher, Name: r.Name}, true
}

func (r Reference) String() string {
	if r.Publisher.IsZero() {
		return r.Name.String()
	}
	return r.Publisher.String() + "/" + r.Name.String()
}

// ID is one build of one package:
// platform.engineering/formae@1.2.3_20261221T093000Z.
type ID struct {
	Name PackageName
	// Version has a build time.
	Version Version
}

// NewID returns the id of a build. It fails if the version has no build time:
// that would name every build of a release.
func NewID(name PackageName, version Version) (ID, error) {
	if version.BuildTime.IsZero() {
		return ID{}, errorf(CodeInvalidName, "invalid name %q: a package id requires a version with a build time",
			name.String()+"@"+version.String())
	}
	return ID{Name: name, Version: version}, nil
}

// ParseID parses publisher/name@version.
func ParseID(text string) (ID, error) {
	name, version, found := strings.Cut(text, "@")
	if !found {
		return ID{}, errorf(CodeInvalidName, "invalid name %q: must be publisher/name@version", text)
	}
	parsedName, err := ParsePackageName(name)
	if err != nil {
		return ID{}, err
	}
	parsedVersion, err := ParseVersion(version)
	if err != nil {
		return ID{}, err
	}
	return NewID(parsedName, parsedVersion)
}

func (id ID) String() string { return id.Name.String() + "@" + id.Version.String() }

// ArchiveName returns the name of the build's archive for platform:
// formae@1.2.3_20261221T093000Z-darwin-arm64.opkg. It is what the archive is
// called wherever it is kept: in a repository, in a tree's cache and where
// it is built.
func (id ID) ArchiveName(platform Platform) string {
	return ArchiveName(id.Name.Name, id.Version, platform)
}

// ArchiveName returns the name of the archive of a version of a package for
// a platform. This is the one place it is spelled.
func ArchiveName(name Name, version Version, platform Platform) string {
	return name.String() + "@" + version.String() + "-" + platform.String() + ".opkg"
}
