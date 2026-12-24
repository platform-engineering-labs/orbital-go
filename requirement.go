package orbital

import "strings"

// Method is what a requirement says about the package it names.
type Method string

const (
	// Depends: the named package must be installed.
	Depends Method = "depends"
	// Conflicts: the named package must not be installed.
	Conflicts Method = "conflicts"
	// Provides: this package stands in for the named one, which is another
	// name of the same publisher.
	Provides Method = "provides"
)

// ParseMethod parses depends, conflicts or provides.
func ParseMethod(text string) (Method, error) {
	switch method := Method(text); method {
	case Depends, Conflicts, Provides:
		return method, nil
	}
	return "", errorf(CodeInvalidRequirement, "invalid requirement: unknown method %q: expected depends, conflicts or provides", text)
}

func (m Method) String() string { return string(m) }

// rank is the method's place in the order requirements are written in.
func (m Method) rank() int {
	switch m {
	case Depends:
		return 0
	case Conflicts:
		return 1
	default:
		return 2
	}
}

// Operator is which versions a requirement is about.
type Operator string

const (
	// Any version.
	Any Operator = "ANY"
	// EQ: the same release, or the same build if the requirement names one.
	EQ Operator = "EQ"
	// EXQ: the same build.
	EXQ Operator = "EXQ"
	// GTE: that version or later.
	GTE Operator = "GTE"
	// LTE: that version or earlier.
	LTE Operator = "LTE"
)

// ParseOperator parses ANY, EQ, EXQ, GTE or LTE.
func ParseOperator(text string) (Operator, error) {
	switch operator := Operator(text); operator {
	case Any, EQ, EXQ, GTE, LTE:
		return operator, nil
	}
	return "", errorf(CodeInvalidRequirement, "invalid requirement: unknown operator %q: expected ANY, EQ, EXQ, GTE or LTE", text)
}

func (o Operator) String() string { return string(o) }

// rank is the operator's place in the order requirements are written in.
func (o Operator) rank() int {
	switch o {
	case Any:
		return 0
	case EQ:
		return 1
	case EXQ:
		return 2
	case GTE:
		return 3
	default:
		return 4
	}
}

// Requirement is what a package says about another package.
type Requirement struct {
	Name     PackageName
	Method   Method
	Operator Operator
	// Version is nil for Any, and set for the other operators.
	Version *Version
}

// Validate checks that the method and operator are known and that the method,
// the operator and the version go together: ANY has no version, the others
// have one, and EXQ has one with a build time; provides takes ANY, or EQ with
// a version that has no build time.
func (r Requirement) Validate() error {
	if _, err := ParseMethod(string(r.Method)); err != nil {
		return err
	}
	if _, err := ParseOperator(string(r.Operator)); err != nil {
		return err
	}
	bad := func(why string) error {
		return errorf(CodeInvalidRequirement, "invalid requirement: %s: %s", r.Name, why)
	}
	if r.Method == Provides {
		// a package stands in for a name, or for one release of it
		if r.Operator != Any && r.Operator != EQ {
			return bad("provides requires the operator ANY, or EQ with a version")
		}
		if r.Version != nil && !r.Version.BuildTime.IsZero() {
			return bad("provides requires a version without a build time")
		}
	}
	switch {
	case r.Operator == Any && r.Version != nil:
		return bad("the operator ANY does not take a version")
	case r.Operator == Any:
		return nil
	case r.Version == nil:
		return bad("the operator " + string(r.Operator) + " requires a version")
	case r.Operator == EXQ && r.Version.BuildTime.IsZero():
		return bad("the operator EXQ requires a version with a build time")
	}
	return nil
}

// IsMetBy reports whether a version meets this requirement's operator and
// version. The method and the name are the caller's to look at.
//
// A requirement version without a build time stands for every build of that
// release.
func (r Requirement) IsMetBy(version Version) bool {
	if r.Version == nil {
		return r.Operator == Any
	}
	required := *r.Version
	// how version stands to the requirement: by release alone when the
	// requirement names a release, by build when it names a build
	var order int
	if required.BuildTime.IsZero() {
		order = version.CompareRelease(required)
	} else {
		order = version.Compare(required)
	}
	switch r.Operator {
	case Any:
		return true
	case EXQ:
		return version.SameBuild(required)
	case EQ:
		return order == 0
	case GTE:
		return order >= 0
	case LTE:
		return order <= 0
	}
	return false
}

// Compare orders requirements as they are written: by name, then method, then
// operator, then version.
func (r Requirement) Compare(other Requirement) int {
	if c := r.Name.Compare(other.Name); c != 0 {
		return c
	}
	if c := r.Method.rank() - other.Method.rank(); c != 0 {
		return c
	}
	if c := r.Operator.rank() - other.Operator.rank(); c != 0 {
		return c
	}
	switch {
	case r.Version == nil && other.Version == nil:
		return 0
	case r.Version == nil:
		return -1
	case other.Version == nil:
		return 1
	}
	return r.Version.Compare(*other.Version)
}

// JSON returns the requirement as JSON, as it is written in a header. It
// fails if the requirement is not valid.
func (r Requirement) JSON() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return r.appendJSON(nil), nil
}

func (r Requirement) appendJSON(out []byte) []byte {
	object := beginJSONObject(out)
	object.string("name", r.Name.String())
	object.string("method", string(r.Method))
	object.string("operator", string(r.Operator))
	if r.Version != nil {
		object.string("version", r.Version.String())
	}
	return object.end()
}

// ParseRequirement reads a requirement from JSON.
func ParseRequirement(data []byte) (Requirement, error) {
	value, err := parseJSON(data)
	if err != nil {
		return Requirement{}, err
	}
	return requirementFromJSON(value)
}

func requirementFromJSON(value jsonValue) (Requirement, error) {
	var r Requirement
	fields, err := newJSONFields(value, "a requirement")
	if err != nil {
		return r, err
	}
	name, err := fields.string("name")
	if err != nil {
		return r, err
	}
	if r.Name, err = ParsePackageName(name); err != nil {
		return r, err
	}
	method, err := fields.string("method")
	if err != nil {
		return r, err
	}
	if r.Method, err = ParseMethod(method); err != nil {
		return r, err
	}
	operator, err := fields.string("operator")
	if err != nil {
		return r, err
	}
	if r.Operator, err = ParseOperator(operator); err != nil {
		return r, err
	}
	text, found, err := fields.optionalString("version")
	if err != nil {
		return r, err
	}
	if found {
		version, err := ParseVersion(text)
		if err != nil {
			return r, err
		}
		r.Version = &version
	}
	if err := fields.finish(); err != nil {
		return r, err
	}
	return r, r.Validate()
}

// Request is what a person asks for: a package, and optionally which version
// of it. formae, platform.engineering/formae@1.2.3, or with a build time to
// name one build.
type Request struct {
	Reference Reference
	// Version is nil for any version.
	Version *Version
}

// ParseRequest parses a reference, optionally followed by '@' and a version.
func ParseRequest(text string) (Request, error) {
	reference, version, found := strings.Cut(text, "@")
	parsed, err := ParseReference(reference)
	if err != nil {
		return Request{}, err
	}
	request := Request{Reference: parsed}
	if found {
		v, err := ParseVersion(version)
		if err != nil {
			return Request{}, err
		}
		request.Version = &v
	}
	return request, nil
}

// Operator returns the operator the request means: any version, that release,
// or that build.
func (r Request) Operator() Operator {
	switch {
	case r.Version == nil:
		return Any
	case r.Version.BuildTime.IsZero():
		return EQ
	default:
		return EXQ
	}
}

// Requirement returns the requirement this request is once the package's
// publisher is known.
func (r Request) Requirement(name PackageName) Requirement {
	return Requirement{Name: name, Method: Depends, Operator: r.Operator(), Version: r.Version}
}

func (r Request) String() string {
	if r.Version == nil {
		return r.Reference.String()
	}
	return r.Reference.String() + "@" + r.Version.String()
}
