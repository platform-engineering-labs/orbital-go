package tree

import (
	"fmt"

	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Security is how what is installed is verified.
type Security string

const (
	// SecurityDefault is against the publisher's keys, which are looked up
	// again when what the tree has of them has run out.
	SecurityDefault Security = "default"
	// SecurityOffline is against what the tree has of them, with nothing
	// looked up.
	SecurityOffline Security = "offline"
)

// defaultReversible is how many transactions can be reversed unless a tree
// says otherwise.
const defaultReversible = 5

// Config is what a tree's tree.pkl says: what the tree is, and nothing about
// what is in it. The package treefile reads one, since that needs Pkl.
type Config struct {
	// Platform is the platform the tree's packages are for: a machine's,
	// with an operating system and an architecture of its own. It is the
	// tree's, and need not be that of the machine the tree is on.
	Platform orbital.Platform
	Security Security
	// Reversible is how many of the last transactions can be reversed.
	Reversible uint16
}

// NewConfig returns the configuration of a new tree for platform, with the
// rest as the schema has it. It fails with [orbital.CodeInvalidPlatform] if
// platform is not a machine's.
func NewConfig(platform orbital.Platform) (Config, error) {
	if err := platform.Validate(); err != nil {
		return Config{}, err
	}
	if !platform.IsHost() {
		return Config{}, errorf(orbital.CodeInvalidPlatform,
			"invalid platform %q: a tree is for an operating system and an architecture of its own", platform)
	}
	return Config{Platform: platform, Security: SecurityDefault, Reversible: defaultReversible}, nil
}

// PKL writes the configuration as the text of a tree.pkl. What is as the
// schema has it is left out.
func (c Config) PKL() string {
	text := fmt.Sprintf("amends \"orbital:/tree.pkl\"\n\nos = %q\narch = %q\n", c.Platform.OS, c.Platform.Arch)
	if c.Security != SecurityDefault {
		text += fmt.Sprintf("security = %q\n", c.Security)
	}
	if c.Reversible != defaultReversible {
		text += fmt.Sprintf("reversible = %d\n", c.Reversible)
	}
	return text
}
