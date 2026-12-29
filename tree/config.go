package tree

import (
	"strconv"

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

// Config is what a tree is, and nothing about what is in it: what the
// namespace tree of its config says.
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

// Settings returns the configuration as the tree's database has it: os,
// arch, security and reversible, in that order.
func (c Config) Settings() []Setting {
	return []Setting{
		{Name: "os", Kind: "String", Value: c.Platform.OS.String()},
		{Name: "arch", Kind: "String", Value: c.Platform.Arch.String()},
		{Name: "security", Kind: "String", Value: string(c.Security)},
		{Name: "reversible", Kind: "Int", Value: strconv.FormatUint(uint64(c.Reversible), 10)},
	}
}

func invalidConfig(format string, args ...any) error {
	return errorf(orbital.CodeInvalidTree, "invalid tree: the tree's configuration: "+format, args...)
}

// SecurityOf returns how a tree verifies, by its name: default or offline.
// It fails with [orbital.CodeInvalidTree] for any other.
func SecurityOf(text string) (Security, error) {
	switch security := Security(text); security {
	case SecurityDefault, SecurityOffline:
		return security, nil
	}
	return "", invalidConfig("`security` must be `default` or `offline`, found %q", text)
}

// ReversibleOf returns how many transactions can be reversed, from digits: 0
// to 65535. It fails with [orbital.CodeInvalidTree] for anything else.
func ReversibleOf(text string) (uint16, error) {
	digits := text != ""
	for index := range len(text) {
		digits = digits && text[index] >= '0' && text[index] <= '9'
	}
	count, err := strconv.ParseUint(text, 10, 16)
	if !digits || err != nil {
		return 0, invalidConfig("`reversible` must be an integer from 0 to 65535")
	}
	return uint16(count), nil
}

// ConfigOfSettings returns the configuration that settings say, which are
// the namespace tree of a tree's config. What they do not say is as a new
// tree has it, and the platform is then machine's, where hasMachine.
//
// It fails with [orbital.CodeInvalidTree] for a name that is none of the
// four, for a value that is not what its name takes, and where the platform
// is not said and there is no machine; and with
// [orbital.CodeInvalidPlatform] for a platform that is not a machine's.
func ConfigOfSettings(settings []Setting, machine orbital.Platform, hasMachine bool) (Config, error) {
	var operatingSystem orbital.OS
	var arch orbital.Arch
	saidOS, saidArch := false, false
	security, reversible := SecurityDefault, uint16(defaultReversible)
	for _, setting := range settings {
		var err error
		switch setting.Name {
		case "os":
			operatingSystem, err = orbital.ParseOS(setting.Value)
			saidOS = true
		case "arch":
			arch, err = orbital.ParseArch(setting.Value)
			saidArch = true
		case "security":
			security, err = SecurityOf(setting.Value)
		case "reversible":
			reversible, err = ReversibleOf(setting.Value)
		default:
			err = invalidConfig("unknown setting `%s`", setting.Name)
		}
		if err != nil {
			return Config{}, err
		}
	}
	platform := machine
	switch {
	case saidOS && saidArch:
		var err error
		if platform, err = orbital.NewPlatform(operatingSystem, arch); err != nil {
			return Config{}, err
		}
	case saidOS || saidArch:
		return Config{}, invalidConfig("`os` and `arch` are set together")
	case !hasMachine:
		return Config{}, invalidConfig("the platform is not set, and this machine's is not one a tree may be for")
	}
	config, err := NewConfig(platform)
	if err != nil {
		return Config{}, err
	}
	config.Security, config.Reversible = security, reversible
	return config, nil
}
