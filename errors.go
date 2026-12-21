package orbital

import (
	"fmt"
	"strings"

	pelz "github.com/platform-engineering-labs/pelz-go"
)

// Code is a stable, machine-readable name for a kind of failure. Messages are
// for people and may change; codes are what the test vectors and the Rust
// implementation are held to.
type Code string

// The codes shared with the Rust implementation.
const (
	CodeInvalidName        Code = "invalid-name"
	CodeInvalidVersion     Code = "invalid-version"
	CodeInvalidPlatform    Code = "invalid-platform"
	CodeInvalidRequirement Code = "invalid-requirement"
	CodeInvalidPath        Code = "invalid-path"
	CodeInvalidMode        Code = "invalid-mode"
	CodeInvalidOwner       Code = "invalid-owner"
	CodeInvalidHeader      Code = "invalid-header"
	CodeInvalidAction      Code = "invalid-action"
	CodeInvalidManifest    Code = "invalid-manifest"
	CodeInvalidJSON        Code = "invalid-json"
	CodeNoSignature        Code = "no-signature"
	CodeNoValidSignature   Code = "no-valid-signature"
)

// Error is the error type of this module.
//
// A publisher, a digest and an envelope are opki's, and a failure in one of
// them is returned as opki's own error, with opki's code. [CodeOf] reads the
// code of either kind.
//
//	if errors.Is(err, orbital.CodeNoSignature) { ... }
type Error struct {
	Code    Code
	Message string
	// Failures holds why each signature failed, in order, when Code is
	// CodeNoValidSignature.
	Failures []error
}

func (e *Error) Error() string {
	if len(e.Failures) == 0 {
		return e.Message
	}
	reasons := make([]string, len(e.Failures))
	for i, failure := range e.Failures {
		reasons[i] = failure.Error()
	}
	return e.Message + ": " + strings.Join(reasons, "; ")
}

// Is reports whether target is the same code, so that
// errors.Is(err, orbital.CodeInvalidPath) works.
func (e *Error) Is(target error) bool {
	if c, ok := target.(Code); ok {
		return e.Code == c
	}
	return false
}

// ErrorCode returns the code as a string. It is the method shared tooling
// reads a code through, whatever module the error comes from.
func (e *Error) ErrorCode() string { return string(e.Code) }

// Error lets a Code be used as an errors.Is target.
func (c Code) Error() string { return string(c) }

// CodeOf returns the code of an error from this module or from opki, also
// when it is wrapped, or "" if it has none.
func CodeOf(err error) string { return pelz.CodeOf(err) }

func errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}
