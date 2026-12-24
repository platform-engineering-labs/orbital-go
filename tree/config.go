package tree

import (
	"encoding/json"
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
// what is in it.
type Config struct {
	// Platform is the platform the tree's packages are for: a machine's,
	// with an operating system and an architecture of its own. It is the
	// tree's, and need not be that of the machine the tree is on.
	Platform orbital.Platform
	Security Security
	// Reversible is how many of the last transactions can be reversed
	// without fetching: cleaning the cache keeps the archives of what they
	// removed.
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
			"invalid platform %q: a tree requires a specific operating system and architecture, not `all`", platform)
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

// ConfigLoader gives a tree's configuration, given the path of its tree.pkl.
//
// This package evaluates no Pkl: a program that has a tree read its file
// gives [Open] the loader that does, which the package treefile has as
// treefile.Config, and a program that keeps the configuration itself uses
// [OpenGiven] and needs none.
type ConfigLoader func(path string) (Config, error)

// ConfigOf returns the configuration that a tree.pkl evaluated to: evaluated
// is the file's value as the schema package gives it, an object whose
// numbers are [json.Number]. The package treefile evaluates the file and
// gives what it is here.
//
// It fails with [orbital.CodeInvalidTree] when evaluated is not a tree's
// configuration, and with [orbital.CodeInvalidPlatform] for a platform that
// is not a machine's.
func ConfigOf(evaluated any) (Config, error) {
	invalid := func(format string, args ...any) (Config, error) {
		return Config{}, errorf(orbital.CodeInvalidTree, "invalid tree: tree.pkl: "+format, args...)
	}
	fields, isObject := evaluated.(map[string]any)
	if !isObject {
		return invalid("expected an object")
	}
	// take takes a setting that is text, and says what is wrong with it if
	// it is not there or is something else.
	take := func(name string) (string, string) {
		value, found := fields[name]
		delete(fields, name)
		text, isText := value.(string)
		switch {
		case !found:
			return "", "missing `" + name + "`"
		case !isText:
			return "", "`" + name + "` must be a string"
		}
		return text, ""
	}
	osText, wrong := take("os")
	if wrong != "" {
		return invalid("%s", wrong)
	}
	operatingSystem, err := orbital.ParseOS(osText)
	if err != nil {
		return Config{}, err
	}
	archText, wrong := take("arch")
	if wrong != "" {
		return invalid("%s", wrong)
	}
	arch, err := orbital.ParseArch(archText)
	if err != nil {
		return Config{}, err
	}
	securityText, wrong := take("security")
	if wrong != "" {
		return invalid("%s", wrong)
	}
	security := Security(securityText)
	if security != SecurityDefault && security != SecurityOffline {
		return invalid("`security` must be \"default\" or \"offline\", found %q", securityText)
	}
	number, isNumber := fields["reversible"].(json.Number)
	delete(fields, "reversible")
	if !isNumber {
		return invalid("`reversible` is missing or not a number")
	}
	reversible, err := number.Int64()
	if err != nil || reversible < 0 || reversible > 65535 {
		return invalid("`reversible` must be an integer from 0 to 65535")
	}
	for name := range fields {
		return invalid("unknown field `%s`", name)
	}
	platform, err := orbital.NewPlatform(operatingSystem, arch)
	if err != nil {
		return Config{}, err
	}
	config, err := NewConfig(platform)
	if err != nil {
		return Config{}, err
	}
	config.Security, config.Reversible = security, uint16(reversible)
	return config, nil
}
