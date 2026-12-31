package orbital

import (
	"bytes"
	"sort"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
)

// Manifest is a header and the actions that make up the package.
//
// A manifest always keeps its rules: the paths are unique and nest only under
// directories, a template is a file of the package and has a name no other
// has, there is one signature per key, and the actions are in their one
// order. So it can always be written, and what is written is what is signed.
// Make one with [NewManifest] or [ParseManifest].
type Manifest struct {
	header Header
	// actions are the directories, files, symlinks and templates by path,
	// then the signatures by key id.
	actions []Action
}

func badManifest(format string, args ...any) error {
	return errorf(CodeInvalidManifest, "invalid manifest: "+format, args...)
}

func compareKeyIDs(a, b opki.KeyID) int { return bytes.Compare(a[:], b[:]) }

// NewManifest returns a manifest from a header and actions in any order. It
// fails if the header is not valid, or the actions break their rules.
func NewManifest(header *Header, actions []Action) (*Manifest, error) {
	if err := header.Validate(); err != nil {
		return nil, err
	}
	manifest := &Manifest{header: *header.clone()}
	manifest.header.Requirements = manifest.header.sortedRequirements()
	if manifest.header.Metadata == nil {
		manifest.header.Metadata = Metadata{}
	}

	var contents, signatures []Action
	for _, action := range actions {
		if action == nil {
			return nil, errorf(CodeInvalidAction, "invalid action: an action is missing")
		}
		if err := action.validate(); err != nil {
			return nil, err
		}
		// a copy, so that the caller cannot change the manifest afterwards
		action = action.clone()
		if _, ok := PathOf(action); ok {
			contents = append(contents, action)
		} else {
			signatures = append(signatures, action)
		}
	}

	path := func(action Action) TreePath {
		p, _ := PathOf(action)
		return p
	}
	sort.SliceStable(contents, func(i, j int) bool { return path(contents[i]) < path(contents[j]) })
	for i := 1; i < len(contents); i++ {
		if path(contents[i-1]) == path(contents[i]) {
			return nil, badManifest("duplicate path %s: used by a %s and a %s",
				path(contents[i]), contents[i-1].Type(), contents[i].Type())
		}
	}
	// anything a path passes through must be a directory, if it is listed at all
	notDirectories := map[string]bool{}
	for _, action := range contents {
		if _, isDir := action.(*Dir); !isDir {
			notDirectories[string(path(action))] = true
		}
	}
	for _, action := range contents {
		for _, ancestor := range path(action).ancestors() {
			if notDirectories[ancestor] {
				return nil, badManifest("%s is inside %s, which is not a directory", path(action), ancestor)
			}
		}
	}

	// a template is a file of the package, and is known by its name
	files, names := map[TreePath]bool{}, map[string]bool{}
	for _, action := range contents {
		if file, isFile := action.(*File); isFile {
			files[file.Path] = true
		}
	}
	for _, action := range contents {
		template, isTemplate := action.(*Template)
		if !isTemplate {
			continue
		}
		if !files[template.Source] {
			return nil, badManifest("the template %s has the source %s, which is not a file of the package", template.Name, template.Source)
		}
		if names[template.Name] {
			return nil, badManifest("more than one template with the name %s", template.Name)
		}
		names[template.Name] = true
	}

	keyID := func(action Action) opki.KeyID { return action.(*Signature).KeyID() }
	sort.SliceStable(signatures, func(i, j int) bool {
		return compareKeyIDs(keyID(signatures[i]), keyID(signatures[j])) < 0
	})
	for i := 1; i < len(signatures); i++ {
		if keyID(signatures[i-1]) == keyID(signatures[i]) {
			return nil, badManifest("more than one signature by the key %s", keyID(signatures[i]))
		}
	}

	manifest.actions = append(contents, signatures...)
	return manifest, nil
}

// Header returns the header. It is a copy: changing it does not change the
// manifest.
func (m *Manifest) Header() *Header { return m.header.clone() }

// ID returns the id of the build this is the manifest of. A manifest is made
// of a header that has one.
func (m *Manifest) ID() ID {
	id, err := m.header.ID()
	if err != nil {
		panic("a manifest is made of a header with a build time: " + err.Error())
	}
	return id
}

// Actions returns every action, in the order they are written. They are
// copies: changing one does not change the manifest.
func (m *Manifest) Actions() []Action {
	out := make([]Action, len(m.actions))
	for i, action := range m.actions {
		out[i] = action.clone()
	}
	return out
}

// Contents returns the directories, files, symlinks and templates, by path,
// as copies.
func (m *Manifest) Contents() []Action {
	var out []Action
	for _, action := range m.actions {
		if _, ok := PathOf(action); ok {
			out = append(out, action.clone())
		}
	}
	return out
}

// At returns the directory, file, symlink or template at path, as a copy, if
// the package has one.
//
// It is found without going through the others: the contents are kept by
// path.
func (m *Manifest) At(path TreePath) (Action, bool) {
	action, ok := m.at(path)
	if !ok {
		return nil, false
	}
	return action.clone(), true
}

func (m *Manifest) at(path TreePath) (Action, bool) {
	// the contents come first, and the signatures after them
	contents := sort.Search(len(m.actions), func(i int) bool {
		_, hasPath := PathOf(m.actions[i])
		return !hasPath
	})
	index := sort.Search(contents, func(i int) bool {
		found, _ := PathOf(m.actions[i])
		return found >= path
	})
	if index == contents {
		return nil, false
	}
	if found, _ := PathOf(m.actions[index]); found != path {
		return nil, false
	}
	return m.actions[index], true
}

// Signatures returns the signatures, by key id, as copies.
func (m *Manifest) Signatures() []*Signature {
	var out []*Signature
	for _, signature := range m.signatures() {
		out = append(out, signature.clone().(*Signature))
	}
	return out
}

func (m *Manifest) signatures() []*Signature {
	var out []*Signature
	for _, action := range m.actions {
		if signature, ok := action.(*Signature); ok {
			out = append(out, signature)
		}
	}
	return out
}

// JSON returns the manifest as JSON, in its one form.
func (m *Manifest) JSON() []byte { return m.write(true) }

// SigningJSON returns what a signature over the manifest is made over: the
// manifest as JSON without its signatures.
func (m *Manifest) SigningJSON() []byte { return m.write(false) }

// Digest returns the digest a manifest's signature is made over.
func (m *Manifest) Digest() opki.Digest { return opki.DigestOf(m.SigningJSON()) }

func (m *Manifest) headerDigest() opki.Digest {
	digest, err := m.header.Digest()
	if err != nil {
		panic("orbital: a manifest's header is not valid: " + err.Error())
	}
	return digest
}

func (m *Manifest) write(withSignatures bool) []byte {
	object := beginJSONObject(nil)
	m.header.writeFields(object)
	object.field("actions")
	object.out = append(object.out, '[')
	first := true
	for _, action := range m.actions {
		if _, isContent := PathOf(action); !isContent && !withSignatures {
			continue
		}
		if !first {
			object.out = append(object.out, ',')
		}
		first = false
		object.out = action.appendJSON(object.out)
	}
	object.out = append(object.out, ']')
	return object.end()
}

// ParseManifest reads a manifest from JSON.
func ParseManifest(data []byte) (*Manifest, error) {
	value, err := parseJSON(data)
	if err != nil {
		return nil, err
	}
	fields, err := newJSONFields(value, "a manifest")
	if err != nil {
		return nil, err
	}
	header, err := headerFromFields(fields)
	if err != nil {
		return nil, err
	}
	values, err := fields.array("actions")
	if err != nil {
		return nil, err
	}
	actions := make([]Action, 0, len(values))
	for _, value := range values {
		action, err := actionFromJSON(value)
		if err != nil {
			return nil, err
		}
		actions = append(actions, action)
	}
	if err := fields.finish(); err != nil {
		return nil, err
	}
	return NewManifest(header, actions)
}

// Sign signs the header and the manifest with key, dated at.
//
// The signature is added to the manifest, replacing an earlier one by the
// same key. Nothing here checks that the key belongs to the publisher: that
// shows when the package is verified.
func (m *Manifest) Sign(key *opki.PrivateKey, at time.Time) error {
	header, err := opki.SignDigest(m.headerDigest(), key, signedAt(at))
	if err != nil {
		return err
	}
	manifest, err := opki.SignDigest(m.Digest(), key, signedAt(at))
	if err != nil {
		return err
	}
	signature, err := NewSignature(header, manifest)
	if err != nil {
		return err
	}
	keyID := signature.KeyID()
	actions := make([]Action, 0, len(m.actions)+1)
	placed := false
	for _, action := range m.actions {
		if old, ok := action.(*Signature); ok {
			switch order := compareKeyIDs(old.KeyID(), keyID); {
			case order == 0:
				continue
			case order > 0 && !placed:
				actions = append(actions, signature)
				placed = true
			}
		}
		actions = append(actions, action)
	}
	if !placed {
		actions = append(actions, signature)
	}
	m.actions = actions
	return nil
}

// Verify verifies the package against its publisher's trust snapshot.
//
// A signature counts when both of its envelopes verify: the one over the
// manifest and the one over the header. The first that does makes the package
// verified. trust is the snapshot for the header's publisher.
//
// This shows that the publisher the header names made the package. Whether
// to accept that publisher is the caller's question.
//
// The error has code [CodeNoSignature] without signatures, and
// [CodeNoValidSignature] when none verifies.
func (m *Manifest) Verify(trust *opki.DomainTrust, policy opki.VerifyPolicy) (*opki.Verified, error) {
	manifest, header := m.Digest(), m.headerDigest()
	publisher := m.header.Publisher
	var failures []error
	for _, signature := range m.signatures() {
		verified, err := opki.VerifyDigest(manifest, signature.Manifest, publisher, trust, policy)
		if err == nil {
			_, err = opki.VerifyDigest(header, signature.Header, publisher, trust, policy)
		}
		if err == nil {
			return verified, nil
		}
		failures = append(failures, err)
	}
	if len(failures) == 0 {
		return nil, errorf(CodeNoSignature, "the archive is not signed")
	}
	return nil, &Error{Code: CodeNoValidSignature, Message: "no valid signature found", Failures: failures}
}

// String returns the package's name and version, for messages.
func (m *Manifest) String() string {
	return m.header.PackageName().String() + "@" + m.header.Version.String()
}
