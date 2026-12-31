package orbital

import (
	"fmt"
	"slices"
	"strings"

	opki "github.com/platform-engineering-labs/opki-go"
)

const (
	// maxPath is the longest a path or a symlink target may be, in bytes.
	maxPath = 4096
	// maxOwner is the longest an owner or group name may be, in bytes.
	maxOwner = 255
	// maxTemplateName is the longest a template's name may be, in characters.
	maxTemplateName = 64
)

// TreePath is a place inside a tree: bin/ops.
//
// Relative, with components separated by '/', none of them empty, "." or
// "..". So a path cannot name anything outside the tree it is joined to. Use
// [ParseTreePath] to make one from text.
type TreePath string

// ParseTreePath checks that text is a path.
func ParseTreePath(text string) (TreePath, error) {
	bad := func(why string) (TreePath, error) {
		return "", errorf(CodeInvalidPath, "invalid path %q: %s", text, why)
	}
	switch {
	case text == "":
		return bad("must not be empty")
	case len(text) > maxPath:
		return bad("must not be longer than 4096 bytes")
	case hasControl(text):
		return bad("must not contain a control character")
	}
	for _, component := range strings.Split(text, "/") {
		switch component {
		case "":
			return bad("has an empty component: leading, trailing and doubled '/' are not allowed")
		case ".", "..":
			return bad("must not have a '.' or '..' component")
		}
	}
	return TreePath(text), nil
}

func (p TreePath) String() string { return string(p) }

// ancestors returns the paths of the directories this one is in, outermost
// first: for a/b/c, a and then a/b.
func (p TreePath) ancestors() []string {
	var out []string
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			out = append(out, string(p[:i]))
		}
	}
	return out
}

// Target is where a symlink points. It is not checked beyond being there: it
// may be absolute, and may lead out of the tree.
type Target string

// ParseTarget checks that text is a symlink target.
func ParseTarget(text string) (Target, error) {
	bad := func(why string) (Target, error) {
		return "", errorf(CodeInvalidPath, "invalid path %q: %s", text, why)
	}
	switch {
	case text == "":
		return bad("a symlink target must not be empty")
	case len(text) > maxPath:
		return bad("a symlink target must not be longer than 4096 bytes")
	case hasControl(text):
		return bad("a symlink target must not contain a control character")
	}
	return Target(text), nil
}

func (t Target) String() string { return string(t) }

// Owner is a user or group, by name.
type Owner string

// ParseOwner checks that text is a user or group name.
func ParseOwner(text string) (Owner, error) {
	bad := func(why string) (Owner, error) {
		return "", errorf(CodeInvalidOwner, "invalid owner or group %q: %s", text, why)
	}
	switch {
	case text == "":
		return bad("must not be empty")
	case len(text) > maxOwner:
		return bad("must not be longer than 255 bytes")
	case hasControl(text) || strings.ContainsAny(text, "/:"):
		return bad("must not contain a control character, '/' or ':'")
	}
	return Owner(text), nil
}

func (o Owner) String() string { return string(o) }

// Mode is permission bits, written as four octal digits: 0755.
//
// The first digit holds the set-user-id, set-group-id and sticky bits.
type Mode uint16

// ParseMode parses exactly four octal digits.
func ParseMode(text string) (Mode, error) {
	if len(text) != 4 {
		return 0, errorf(CodeInvalidMode, "invalid mode %q: must be four octal digits, like 0755", text)
	}
	var bits Mode
	for i := 0; i < 4; i++ {
		if text[i] < '0' || text[i] > '7' {
			return 0, errorf(CodeInvalidMode, "invalid mode %q: must be four octal digits, like 0755", text)
		}
		bits = bits<<3 | Mode(text[i]-'0')
	}
	return bits, nil
}

func (m Mode) String() string { return fmt.Sprintf("%04o", uint16(m)) }

// Action is one thing a package contains: a *[Dir], a *[File], a *[SymLink],
// a *[Template] or a *[Signature].
type Action interface {
	// Type returns the type as it is written: Dir, File, SymLink, Template or
	// Signature.
	Type() string
	// validate checks the action's own rules.
	validate() error
	// clone returns a copy that shares nothing with the action.
	clone() Action
	appendJSON(out []byte) []byte
}

// PathOf returns the path of a directory, file or symlink, and the path a
// template is written to. A signature has none.
func PathOf(action Action) (TreePath, bool) {
	switch a := action.(type) {
	case *Dir:
		return a.Path, true
	case *File:
		return a.Path, true
	case *SymLink:
		return a.Path, true
	case *Template:
		return a.Path, true
	}
	return "", false
}

// Dir is a directory.
type Dir struct {
	Path  TreePath
	Owner Owner
	Group Owner
	Mode  Mode
}

// File is a regular file, and where its contents are in the package's payload.
type File struct {
	Path  TreePath
	Owner Owner
	Group Owner
	Mode  Mode
	// Digest is the digest of the file's contents.
	Digest opki.Digest
	// Offset is where the contents start in the payload.
	Offset uint64
	// Csize is how many bytes the contents take in the payload.
	Csize uint64
	// Size is how many bytes the file has.
	Size uint64
}

// SymLink is a symbolic link.
type SymLink struct {
	Path   TreePath
	Owner  Owner
	Group  Owner
	Target Target
}

// Template is a file that is written when a tree is configured, from a
// template.
type Template struct {
	// Path is where what is written goes in a tree.
	Path  TreePath
	Owner Owner
	Group Owner
	Mode  Mode
	// Name is what the template is called: a tree may put its own in the
	// place of one by its name.
	Name string
	// Source is the template: a file of this package, by where it is in a
	// tree: share/app/server.conf.otpl.
	Source TreePath
}

// CheckTemplateName reports whether name may be what a template is called: 1
// to 64 characters, each a letter, a digit, '-', '_' or '.'.
//
// It fails with [CodeInvalidAction] if it is not.
func CheckTemplateName(name string) error {
	allowed := name != "" && len(name) <= maxTemplateName
	for i := 0; allowed && i < len(name); i++ {
		c := name[i]
		allowed = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
	}
	if !allowed {
		return errorf(CodeInvalidAction, "invalid action: the template name %q must be 1 to 64 characters, each a letter, a digit, '-', '_' or '.'", name)
	}
	return nil
}

// Signature is a publisher's signature over a package: one opki envelope over
// the header and one over the whole manifest, made with the same key at the
// same time.
//
// It is written with what the two share stated once, and the digest and
// signature of each under "header" and "manifest".
type Signature struct {
	// Header is the envelope over the header.
	Header *opki.Envelope
	// Manifest is the envelope over the manifest.
	Manifest *opki.Envelope
}

// NewSignature returns a signature. It fails if the two envelopes were not
// made with the same key at the same time.
func NewSignature(header, manifest *opki.Envelope) (*Signature, error) {
	signature := &Signature{Header: header, Manifest: manifest}
	return signature, signature.validate()
}

// KeyID returns the key that made both envelopes.
func (s *Signature) KeyID() opki.KeyID { return s.Manifest.KeyID }

func (*Dir) Type() string       { return "Dir" }
func (*File) Type() string      { return "File" }
func (*SymLink) Type() string   { return "SymLink" }
func (*Template) Type() string  { return "Template" }
func (*Signature) Type() string { return "Signature" }

func validatePlace(path TreePath, owner, group Owner) error {
	if _, err := ParseTreePath(string(path)); err != nil {
		return err
	}
	if _, err := ParseOwner(string(owner)); err != nil {
		return err
	}
	_, err := ParseOwner(string(group))
	return err
}

func validateMode(mode Mode) error {
	if mode > 0o7777 {
		return errorf(CodeInvalidMode, "invalid mode %q: must be four octal digits, like 0755", fmt.Sprintf("%o", uint16(mode)))
	}
	return nil
}

func (d *Dir) clone() Action      { c := *d; return &c }
func (f *File) clone() Action     { c := *f; return &c }
func (l *SymLink) clone() Action  { c := *l; return &c }
func (t *Template) clone() Action { c := *t; return &c }

func (s *Signature) clone() Action {
	envelope := func(e *opki.Envelope) *opki.Envelope {
		if e == nil {
			return nil
		}
		c := *e
		c.Signature = slices.Clone(e.Signature)
		return &c
	}
	return &Signature{Header: envelope(s.Header), Manifest: envelope(s.Manifest)}
}

func (d *Dir) validate() error {
	if err := validatePlace(d.Path, d.Owner, d.Group); err != nil {
		return err
	}
	return validateMode(d.Mode)
}

func (f *File) validate() error {
	if err := validatePlace(f.Path, f.Owner, f.Group); err != nil {
		return err
	}
	return validateMode(f.Mode)
}

func (l *SymLink) validate() error {
	if err := validatePlace(l.Path, l.Owner, l.Group); err != nil {
		return err
	}
	_, err := ParseTarget(string(l.Target))
	return err
}

func (t *Template) validate() error {
	if err := validatePlace(t.Path, t.Owner, t.Group); err != nil {
		return err
	}
	if err := validateMode(t.Mode); err != nil {
		return err
	}
	if err := CheckTemplateName(t.Name); err != nil {
		return err
	}
	_, err := ParseTreePath(string(t.Source))
	return err
}

func (s *Signature) validate() error {
	if s.Header == nil || s.Manifest == nil {
		return errorf(CodeInvalidAction, "invalid action: a signature requires both a header envelope and a manifest envelope")
	}
	// a signature states its key and its time once, for both
	if s.Header.KeyID != s.Manifest.KeyID || s.Header.Algorithm != s.Manifest.Algorithm || !s.Header.SignedAt.Equal(s.Manifest.SignedAt) {
		return errorf(CodeInvalidAction, "invalid action: the two envelopes of a signature must be made with the same key at the same time")
	}
	return nil
}

func (d *Dir) appendJSON(out []byte) []byte {
	object := beginJSONObject(out)
	object.string("type", d.Type())
	object.string("path", string(d.Path))
	object.string("owner", string(d.Owner))
	object.string("group", string(d.Group))
	object.string("mode", d.Mode.String())
	return object.end()
}

func (f *File) appendJSON(out []byte) []byte {
	object := beginJSONObject(out)
	object.string("type", f.Type())
	object.string("path", string(f.Path))
	object.string("owner", string(f.Owner))
	object.string("group", string(f.Group))
	object.string("mode", f.Mode.String())
	object.string("digest", f.Digest.String())
	object.number("offset", f.Offset)
	object.number("csize", f.Csize)
	object.number("size", f.Size)
	return object.end()
}

func (l *SymLink) appendJSON(out []byte) []byte {
	object := beginJSONObject(out)
	object.string("type", l.Type())
	object.string("path", string(l.Path))
	object.string("owner", string(l.Owner))
	object.string("group", string(l.Group))
	object.string("target", string(l.Target))
	return object.end()
}

func (t *Template) appendJSON(out []byte) []byte {
	object := beginJSONObject(out)
	object.string("type", t.Type())
	object.string("path", string(t.Path))
	object.string("owner", string(t.Owner))
	object.string("group", string(t.Group))
	object.string("mode", t.Mode.String())
	object.string("name", t.Name)
	object.string("source", string(t.Source))
	return object.end()
}

func (s *Signature) appendJSON(out []byte) []byte {
	object := beginJSONObject(out)
	object.string("type", s.Type())
	// both envelopes have the same key and time, so either gives the shared fields
	version, shared, manifest := envelopeFields(s.Manifest)
	_, _, header := envelopeFields(s.Header)
	object.number("v", version)
	for i, name := range sharedFields {
		object.string(name, shared[i])
	}
	for _, part := range []struct {
		name   string
		values [2]string
	}{{"header", header}, {"manifest", manifest}} {
		object.field(part.name)
		inner := beginJSONObject(object.out)
		for i, name := range partFields {
			inner.string(name, part.values[i])
		}
		object.out = inner.end()
	}
	return object.end()
}

// JSON returns the signature as JSON, in the form it has among a manifest's
// actions.
func (s *Signature) JSON() []byte { return s.appendJSON(nil) }

// ParseSignature reads a signature from JSON, as it is among a manifest's
// actions.
func ParseSignature(data []byte) (*Signature, error) {
	value, err := parseJSON(data)
	if err != nil {
		return nil, err
	}
	action, err := actionFromJSON(value)
	if err != nil {
		return nil, err
	}
	signature, ok := action.(*Signature)
	if !ok {
		return nil, errorf(CodeInvalidAction, "invalid action: expected a Signature action, found a %s action", action.Type())
	}
	return signature, nil
}

// placeFromJSON reads the three fields every directory, file, symlink and
// template has.
func placeFromJSON(fields *jsonFields) (path TreePath, owner, group Owner, err error) {
	var text string
	if text, err = fields.string("path"); err != nil {
		return
	}
	if path, err = ParseTreePath(text); err != nil {
		return
	}
	if text, err = fields.string("owner"); err != nil {
		return
	}
	if owner, err = ParseOwner(text); err != nil {
		return
	}
	if text, err = fields.string("group"); err != nil {
		return
	}
	group, err = ParseOwner(text)
	return
}

func modeFromJSON(fields *jsonFields) (Mode, error) {
	text, err := fields.string("mode")
	if err != nil {
		return 0, err
	}
	return ParseMode(text)
}

func actionFromJSON(value jsonValue) (Action, error) {
	fields, err := newJSONFields(value, "an action")
	if err != nil {
		return nil, err
	}
	kind, err := fields.string("type")
	if err != nil {
		return nil, err
	}
	var action Action
	switch kind {
	case "Dir":
		dir := &Dir{}
		if dir.Path, dir.Owner, dir.Group, err = placeFromJSON(fields); err != nil {
			return nil, err
		}
		if dir.Mode, err = modeFromJSON(fields); err != nil {
			return nil, err
		}
		action = dir
	case "File":
		file := &File{}
		if file.Path, file.Owner, file.Group, err = placeFromJSON(fields); err != nil {
			return nil, err
		}
		if file.Mode, err = modeFromJSON(fields); err != nil {
			return nil, err
		}
		digest, err := fields.string("digest")
		if err != nil {
			return nil, err
		}
		if file.Digest, err = opki.ParseDigest(digest); err != nil {
			return nil, err
		}
		if file.Offset, err = fields.uint64("offset"); err != nil {
			return nil, err
		}
		if file.Csize, err = fields.uint64("csize"); err != nil {
			return nil, err
		}
		if file.Size, err = fields.uint64("size"); err != nil {
			return nil, err
		}
		action = file
	case "SymLink":
		link := &SymLink{}
		if link.Path, link.Owner, link.Group, err = placeFromJSON(fields); err != nil {
			return nil, err
		}
		target, err := fields.string("target")
		if err != nil {
			return nil, err
		}
		if link.Target, err = ParseTarget(target); err != nil {
			return nil, err
		}
		action = link
	case "Template":
		template := &Template{}
		if template.Path, template.Owner, template.Group, err = placeFromJSON(fields); err != nil {
			return nil, err
		}
		if template.Mode, err = modeFromJSON(fields); err != nil {
			return nil, err
		}
		if template.Name, err = fields.string("name"); err != nil {
			return nil, err
		}
		source, err := fields.string("source")
		if err != nil {
			return nil, err
		}
		if template.Source, err = ParseTreePath(source); err != nil {
			return nil, err
		}
		if err := CheckTemplateName(template.Name); err != nil {
			return nil, err
		}
		action = template
	case "Signature":
		version, err := fields.uint64("v")
		if err != nil {
			return nil, err
		}
		var shared [3]string
		for i, name := range sharedFields {
			if shared[i], err = fields.string(name); err != nil {
				return nil, err
			}
		}
		header, err := fields.object("header")
		if err != nil {
			return nil, err
		}
		manifest, err := fields.object("manifest")
		if err != nil {
			return nil, err
		}
		headerEnvelope, err := envelopeFromParts(version, shared, header, "the header part of a signature")
		if err != nil {
			return nil, err
		}
		manifestEnvelope, err := envelopeFromParts(version, shared, manifest, "the manifest part of a signature")
		if err != nil {
			return nil, err
		}
		signature, err := NewSignature(headerEnvelope, manifestEnvelope)
		if err != nil {
			return nil, err
		}
		action = signature
	default:
		return nil, errorf(CodeInvalidAction, "invalid action: unknown action type %q: expected Dir, File, SymLink, Template or Signature", kind)
	}
	if err := fields.finish(); err != nil {
		return nil, err
	}
	return action, nil
}

// sharedFields are the fields of an envelope that a signature states once,
// for both of its envelopes, in the order they are written after the version.
var sharedFields = [3]string{"alg", "key_id", "signed_at"}

// partFields are the fields of an envelope that each part of a signature has.
var partFields = [2]string{"digest", "sig"}

// envelopeFromParts puts an envelope together from the fields a signature
// shares and one of its parts. The shape is checked here, and what the fields
// mean by opki.
func envelopeFromParts(version uint64, shared [3]string, part []jsonField, what string) (*opki.Envelope, error) {
	fields, err := newJSONFields(jsonValue{kind: jsonObject, fields: part}, what)
	if err != nil {
		return nil, err
	}
	object := beginJSONObject(nil)
	object.number("v", version)
	for i, name := range sharedFields {
		object.string(name, shared[i])
	}
	for _, name := range partFields {
		text, err := fields.string(name)
		if err != nil {
			return nil, err
		}
		object.string(name, text)
	}
	if err := fields.finish(); err != nil {
		return nil, err
	}
	return opki.ParseEnvelope(object.end())
}

// envelopeFields returns an envelope's fields as opki writes them: the
// version, the shared fields and the part.
func envelopeFields(envelope *opki.Envelope) (version uint64, shared [3]string, part [2]string) {
	fail := func(err error) {
		if err != nil {
			panic("orbital: opki wrote an envelope of another shape: " + err.Error())
		}
	}
	value, err := parseJSON(envelope.JSON())
	fail(err)
	fields, err := newJSONFields(value, "an envelope")
	fail(err)
	version, err = fields.uint64("v")
	fail(err)
	for i, name := range sharedFields {
		shared[i], err = fields.string(name)
		fail(err)
	}
	for i, name := range partFields {
		part[i], err = fields.string(name)
		fail(err)
	}
	return version, shared, part
}
