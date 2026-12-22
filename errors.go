package orbital

import (
	"fmt"
	"strings"
	"unicode"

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
	CodeUnsupportedVersion Code = "unsupported-version"
	CodeNoSignature        Code = "no-signature"
	CodeNoValidSignature   Code = "no-valid-signature"
	// What follows is from the archive package: a file that is not an archive
	// or breaks the format's rules, a compression this implementation does not
	// read, contents that are not what the manifest says, a path where a
	// package has no file, something on disk
	// that cannot go into or come out of a package, and a read or a write that
	// failed.
	CodeInvalidArchive         Code = "invalid-archive"
	CodeUnsupportedCompression Code = "unsupported-compression"
	CodeContentsMismatch       Code = "contents-mismatch"
	CodeNoSuchFile             Code = "no-such-file"
	CodeInvalidSource          Code = "invalid-source"
	CodeIO                     Code = "io"
	// From the opkgfile package: an Opkgfile that evaluates and is not the
	// shape of one, and one that cannot be evaluated.
	CodeInvalidOpkgfile Code = "invalid-opkgfile"
	CodePkl             Code = "pkl"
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
	// Err is the error of the read or the write that failed, when Code is
	// CodeIO.
	Err error
}

// Unwrap returns the error of the read or the write that failed, if that is
// what this is.
func (e *Error) Unwrap() error { return e.Err }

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

// FormatVersion is the format version of headers and manifests that this
// implementation reads and writes: their "v" field.
const FormatVersion = 1

// hasControl reports whether text has a control character: one below U+0020,
// or from U+007F to U+009F. Nothing that is shown to a person may have one, so
// that a package cannot write to the terminal of whoever lists it.
func hasControl(text string) bool {
	return strings.ContainsFunc(text, unicode.IsControl)
}

func errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}
