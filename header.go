package orbital

import (
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	opki "github.com/platform-engineering-labs/opki-go"
)

const (
	// maxLine is the longest an originator, a license or a summary may be, in
	// characters.
	maxLine = 255
	// maxDescription is the longest a description may be, in characters.
	maxDescription = 65_535
	// maxRequirements is the most requirements a header may have.
	maxRequirements = 256
	// maxMetadata is the most namespaces metadata may have, and the most keys
	// a namespace may.
	maxMetadata = 64
	// maxValue is the longest a metadata value may be, in characters.
	maxValue = 1024
)

// Metadata is namespaces of keys and values that a package carries and
// Orbital does not interpret.
type Metadata map[string]map[string]string

// Header is what a package is, without what it contains.
//
// The fields are open, so a header can be built up piece by piece.
// [Header.Validate] says whether it is one that can be written.
type Header struct {
	Name Name
	// Version has a build time.
	Version   Version
	Publisher opki.Domain
	// Originator is who wrote the software, if not the publisher. Empty for
	// none.
	Originator string
	// License is empty for none.
	License string
	Arch    Arch
	OS      OS
	// Summary is one line.
	Summary      string
	Description  string
	Requirements []Requirement
	Metadata     Metadata

	// hasOriginator and hasLicense are set when the field was read from JSON,
	// so that an empty one is refused and not taken for none.
	hasOriginator, hasLicense bool
}

// clone returns a copy that shares nothing with the header.
func (h *Header) clone() *Header {
	c := *h
	c.Requirements = make([]Requirement, len(h.Requirements))
	for i, requirement := range h.Requirements {
		if requirement.Version != nil {
			version := *requirement.Version
			requirement.Version = &version
		}
		c.Requirements[i] = requirement
	}
	if h.Metadata != nil {
		c.Metadata = Metadata{}
		for namespace, values := range h.Metadata {
			c.Metadata[namespace] = maps.Clone(values)
		}
	}
	return &c
}

// PackageName returns the package's full name.
func (h *Header) PackageName() PackageName {
	return PackageName{Publisher: h.Publisher, Name: h.Name}
}

// ID returns the id of this build. It fails if the version has no build time.
func (h *Header) ID() (ID, error) { return NewID(h.PackageName(), h.Version) }

// Platform returns the platform the package is for.
func (h *Header) Platform() Platform { return Platform{OS: h.OS, Arch: h.Arch} }

func badHeader(format string, args ...any) error {
	return errorf(CodeInvalidHeader, "invalid header: "+format, args...)
}

// Validate checks every rule a header has to keep.
func (h *Header) Validate() error {
	if _, err := ParseName(string(h.Name)); err != nil {
		return err
	}
	if h.Publisher.IsZero() {
		_, err := opki.ParseDomain("")
		return err
	}
	if _, err := ParseArch(string(h.Arch)); err != nil {
		return err
	}
	if _, err := ParseOS(string(h.OS)); err != nil {
		return err
	}
	// each is one, and the two together must be a platform
	if err := h.Platform().Validate(); err != nil {
		return err
	}
	if h.Version.BuildTime.IsZero() {
		return badHeader("the version %s has no build time", h.Version)
	}
	for _, text := range []string{h.Originator, h.License, h.Summary, h.Description} {
		if !utf8.ValidString(text) {
			return badHeader("a field is not valid UTF-8")
		}
	}
	for _, field := range []struct {
		name, value string
		given       bool
	}{
		{"originator", h.Originator, h.hasOriginator},
		{"license", h.License, h.hasLicense},
	} {
		if length := utf8.RuneCountInString(field.value); length > maxLine || field.given && length == 0 {
			return badHeader("%s must be 1 to 255 characters", field.name)
		}
		if hasControl(field.value) {
			return badHeader("%s must not contain a control character", field.name)
		}
	}
	if utf8.RuneCountInString(h.Summary) > maxLine {
		return badHeader("the summary must not be longer than 255 characters")
	}
	if hasControl(h.Summary) {
		return badHeader("the summary must not contain a control character")
	}
	if utf8.RuneCountInString(h.Description) > maxDescription {
		return badHeader("the description must not be longer than 65535 characters")
	}
	// a description has lines, so it may have newlines and tabs, and nothing else
	if strings.ContainsFunc(h.Description, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
		return badHeader("the description must not contain control characters other than newline and tab")
	}

	if len(h.Requirements) > maxRequirements {
		return badHeader("a package cannot have more than 256 requirements")
	}
	if len(h.Metadata) > maxMetadata {
		return badHeader("the metadata cannot have more than 64 namespaces")
	}
	label := func(text string) bool {
		length := utf8.RuneCountInString(text)
		return utf8.ValidString(text) && length >= 1 && length <= maxLine && !hasControl(text)
	}
	for namespace, values := range h.Metadata {
		if !label(namespace) {
			return badHeader("a metadata namespace must be 1 to 255 characters with no control characters")
		}
		if len(values) > maxMetadata {
			return badHeader("the metadata namespace %q cannot have more than 64 keys", namespace)
		}
		for key, value := range values {
			if !label(key) {
				return badHeader("a metadata key in %q must be 1 to 255 characters with no control characters", namespace)
			}
			if !utf8.ValidString(value) || utf8.RuneCountInString(value) > maxValue || hasControl(value) {
				return badHeader("the metadata value %q.%q must be at most 1024 characters with no control characters", namespace, key)
			}
		}
	}

	own := h.PackageName()
	for _, requirement := range h.Requirements {
		if err := requirement.Validate(); err != nil {
			return err
		}
		if requirement.Method == Provides && requirement.Name.Publisher != h.Publisher {
			return badHeader("%s cannot provide %s, which belongs to another publisher", own, requirement.Name)
		}
		if requirement.Name == own && requirement.Method != Provides {
			if requirement.Method == Conflicts {
				return badHeader("%s conflicts with itself", own)
			}
			return badHeader("%s depends on itself", own)
		}
	}
	sorted := h.sortedRequirements()
	for i := 1; i < len(sorted); i++ {
		if sorted[i-1].Compare(sorted[i]) == 0 {
			return badHeader("the requirement on %s is listed more than once", sorted[i].Name)
		}
	}
	return nil
}

func (h *Header) sortedRequirements() []Requirement {
	sorted := slices.Clone(h.Requirements)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Compare(sorted[j]) < 0 })
	return sorted
}

// JSON returns the header as JSON, in the one form it is signed in. It fails
// if the header is not valid.
func (h *Header) JSON() ([]byte, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	object := beginJSONObject(nil)
	h.writeFields(object)
	return object.end(), nil
}

// ParseHeader reads a header from JSON.
func ParseHeader(data []byte) (*Header, error) {
	value, err := parseJSON(data)
	if err != nil {
		return nil, err
	}
	fields, err := newJSONFields(value, "a header")
	if err != nil {
		return nil, err
	}
	header, err := headerFromFields(fields)
	if err != nil {
		return nil, err
	}
	if err := fields.finish(); err != nil {
		return nil, err
	}
	return header, nil
}

// Digest returns the digest a header's signature is made over. It fails if
// the header is not valid.
func (h *Header) Digest() (opki.Digest, error) {
	text, err := h.JSON()
	if err != nil {
		return opki.Digest{}, err
	}
	return opki.DigestOf(text), nil
}

// Verify verifies the header on its own against the signatures that came
// with it.
//
// The signatures are the Signature actions of the package the header belongs
// to. Only their header envelopes are looked at, so this needs nothing else
// of the package. trust is the snapshot for the header's publisher.
//
// The error has code [CodeNoSignature] without signatures, and
// [CodeNoValidSignature] when none verifies.
func (h *Header) Verify(signatures []*Signature, trust *opki.DomainTrust, policy opki.VerifyPolicy) (*opki.Verified, error) {
	digest, err := h.Digest()
	if err != nil {
		return nil, err
	}
	if len(signatures) == 0 {
		return nil, errorf(CodeNoSignature, "the archive is not signed")
	}
	var failures []error
	for _, signature := range signatures {
		verified, err := opki.VerifyDigest(digest, signature.Header, h.Publisher, trust, policy)
		if err == nil {
			return verified, nil
		}
		failures = append(failures, err)
	}
	return nil, &Error{Code: CodeNoValidSignature, Message: "no valid signature found", Failures: failures}
}

// headerFromFields reads the header's fields out of an object that may hold
// more.
func headerFromFields(fields *jsonFields) (*Header, error) {
	h := &Header{}
	// the version decides how everything else is read, so it is looked at first
	version, err := fields.uint64("v")
	if err != nil {
		return nil, err
	}
	if version != FormatVersion {
		return nil, errorf(CodeUnsupportedVersion, "unsupported format version %d: this implementation reads version %d", version, FormatVersion)
	}
	text, err := fields.string("name")
	if err != nil {
		return nil, err
	}
	if h.Name, err = ParseName(text); err != nil {
		return nil, err
	}
	if text, err = fields.string("version"); err != nil {
		return nil, err
	}
	if h.Version, err = ParseVersion(text); err != nil {
		return nil, err
	}
	if text, err = fields.string("publisher"); err != nil {
		return nil, err
	}
	if h.Publisher, err = opki.ParseDomain(text); err != nil {
		return nil, err
	}
	if h.Originator, h.hasOriginator, err = fields.optionalString("originator"); err != nil {
		return nil, err
	}
	if h.License, h.hasLicense, err = fields.optionalString("license"); err != nil {
		return nil, err
	}
	if text, err = fields.string("arch"); err != nil {
		return nil, err
	}
	if h.Arch, err = ParseArch(text); err != nil {
		return nil, err
	}
	if text, err = fields.string("os"); err != nil {
		return nil, err
	}
	if h.OS, err = ParseOS(text); err != nil {
		return nil, err
	}
	if h.Summary, err = fields.string("summary"); err != nil {
		return nil, err
	}
	if h.Description, err = fields.string("description"); err != nil {
		return nil, err
	}
	requirements, err := fields.array("requirements")
	if err != nil {
		return nil, err
	}
	for _, value := range requirements {
		requirement, err := requirementFromJSON(value)
		if err != nil {
			return nil, err
		}
		h.Requirements = append(h.Requirements, requirement)
	}

	namespaces, err := fields.object("metadata")
	if err != nil {
		return nil, err
	}
	h.Metadata = Metadata{}
	for _, namespace := range namespaces {
		if namespace.value.kind != jsonObject {
			return nil, badJSON("the metadata namespace %q must be an object", namespace.name)
		}
		values := map[string]string{}
		for _, entry := range namespace.value.fields {
			if entry.value.kind != jsonString {
				return nil, badJSON("the metadata value %q.%q must be a string", namespace.name, entry.name)
			}
			values[entry.name] = entry.value.text
		}
		h.Metadata[namespace.name] = values
	}

	if err := h.Validate(); err != nil {
		return nil, err
	}
	h.Requirements = h.sortedRequirements()
	return h, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	// strings compare as their bytes
	sort.Strings(keys)
	return keys
}

// writeFields writes the header's fields into an object that may get more.
// The header has been validated.
func (h *Header) writeFields(object *jsonObjectWriter) {
	object.number("v", FormatVersion)
	object.string("name", string(h.Name))
	object.string("version", h.Version.String())
	object.string("publisher", h.Publisher.String())
	if h.Originator != "" {
		object.string("originator", h.Originator)
	}
	if h.License != "" {
		object.string("license", h.License)
	}
	object.string("arch", string(h.Arch))
	object.string("os", string(h.OS))
	object.string("summary", h.Summary)
	object.string("description", h.Description)

	object.field("requirements")
	object.out = append(object.out, '[')
	for i, requirement := range h.sortedRequirements() {
		if i > 0 {
			object.out = append(object.out, ',')
		}
		object.out = requirement.appendJSON(object.out)
	}
	object.out = append(object.out, ']')

	object.field("metadata")
	namespaces := beginJSONObject(object.out)
	for _, namespace := range sortedKeys(h.Metadata) {
		namespaces.field(namespace)
		values := h.Metadata[namespace]
		entries := beginJSONObject(namespaces.out)
		for _, key := range sortedKeys(values) {
			entries.string(key, values[key])
		}
		namespaces.out = entries.end()
	}
	object.out = namespaces.end()
}

// signedAt is the form opki dates a signature in: UTC, to the second.
func signedAt(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }
