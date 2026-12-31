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
	// From the solve package: a job on a package that is not installed, a
	// job that would remove a frozen package, jobs that no set of packages
	// does, and a search that was stopped at its limit.
	CodeNotInstalled Code = "not-installed"
	CodeFrozen       Code = "frozen"
	CodeUnsolvable   Code = "unsolvable"
	CodeTooHard      Code = "too-hard"
	// From the repository package: a channel's name that breaks a rule, or
	// none where one is needed; a file that is not a repository's metadata,
	// or a row of it that breaks a rule; a package that is another
	// publisher's or for another platform than the metadata it is put in; a
	// package the metadata does not have; no repository where one is looked
	// for; a place where no repository can be; a package published under the
	// name and version of another, or of one that was yanked; a repository
	// that others changed each time; a store that refused; and a database
	// that could not be read or written.
	CodeInvalidChannel    Code = "invalid-channel"
	CodeInvalidMetadata   Code = "invalid-metadata"
	CodeNotOfRepository   Code = "not-of-repository"
	CodeNoSuchPackage     Code = "no-such-package"
	CodeNoSuchRepository  Code = "no-such-repository"
	CodeInvalidRepository Code = "invalid-repository"
	CodeConflict          Code = "conflict"
	CodeYanked            Code = "yanked"
	CodeBusy              Code = "busy"
	CodeAccessDenied      Code = "access-denied"
	CodeDatabase          Code = "database"
	// From the tree package: text that is not the id of a transaction.
	CodeInvalidTransactionID Code = "invalid-transaction-id"
	// Also from the tree package: a tree has a transaction that did not
	// finish, and is not changed until it is finished or abandoned; a tree
	// has no transaction of an id; and something is asked of a transaction
	// that it cannot do as it stands.
	CodeUnfinishedTransaction Code = "unfinished-transaction"
	// Also from the tree package: a package names a user or a group that
	// the machine does not have; and what is in a tree where a package's
	// file is to go cannot be replaced.
	CodeNoSuchOwner Code = "no-such-owner"
	CodeInTheWay    Code = "in-the-way"
	// Also from the tree package: a repository is in a tree's trust list
	// already.
	CodeRepositoryExists Code = "repository-exists"
	// Also from the tree package: two packages would have one path in a
	// tree; and a tree that was opened to read is to be changed.
	CodeClash              Code = "clash"
	CodeReadOnly           Code = "read-only"
	CodeNoSuchTransaction  Code = "no-such-transaction"
	CodeInvalidTransaction Code = "invalid-transaction"
	CodeNotReversible      Code = "not-reversible"
	CodeAmbiguous          Code = "ambiguous"
	CodeInvalidRequest     Code = "invalid-request"
	CodeInvalidTreefile    Code = "invalid-treefile"
	// CodeInvalidTemplate: a template is not written as one is: a tag that
	// is not closed.
	CodeInvalidTemplate Code = "invalid-template"
	CodeNoTrust         Code = "no-trust"
	CodeTrustLookup     Code = "trust-lookup"
	// Also from the tree package: no tree to act on; no tree of a name or
	// at a path in the registry; a tree that is registered already; and a
	// directory that is not a tree, or a registry that is not one.
	CodeNoTree Code = "no-tree"
	// CodeNoIntent: no Treefile was given, and the tree has no intent to
	// apply again.
	CodeNoIntent Code = "no-intent"
	// CodeNotReplayable: a Treefile a tree's intent is from cannot be
	// evaluated again from what the tree has of it.
	CodeNotReplayable Code = "not-replayable"
	CodeNoSuchTree    Code = "no-such-tree"
	CodeTreeExists    Code = "tree-exists"
	CodeInvalidTree   Code = "invalid-tree"
	// A tree that root owns and a user who is not root would change, and a
	// tree that a user who does not own it would change.
	CodePrivileged Code = "privileged"
	CodeNotOwner   Code = "not-owner"
	// And for the user's signing keys: a key and a certificate that cannot
	// be kept, or a store that is not one or that others can read; a key
	// that a publisher has already; and no key for a publisher.
	CodeInvalidKey Code = "invalid-key"
	CodeKeyExists  Code = "key-exists"
	CodeNoSuchKey  Code = "no-such-key"
)

// ReasonKind is which kind of thing a [Reason] is.
type ReasonKind string

const (
	// ReasonJob is a job, by its place among the jobs, from 0.
	ReasonJob ReasonKind = "job"
	// ReasonFrozen: a frozen package stays as it is.
	ReasonFrozen ReasonKind = "frozen"
	// ReasonInstalled: an installed name stays, at some version, unless it
	// is removed.
	ReasonInstalled ReasonKind = "installed"
	// ReasonDepends: a package needs what a requirement asks for.
	ReasonDepends ReasonKind = "depends"
	// ReasonConflicts: a package cannot be in a tree with another.
	ReasonConflicts ReasonKind = "conflicts"
	// ReasonOneVersion: a tree has one version of a name.
	ReasonOneVersion ReasonKind = "one-version"
)

// Reason is one of the things that cannot all hold when there is no
// solution. It is written in one form, which is what the test vectors hold.
type Reason struct {
	Kind ReasonKind
	// Job is the place of the job, for ReasonJob.
	Job int
	// Asked is what the job asks, in words, for ReasonJob: "a.example/app is
	// to be installed".
	Asked string
	// Name is the installed name, for ReasonInstalled.
	Name PackageName
	// ID is the frozen package, the package that depends or conflicts, or
	// the older of two versions.
	ID ID
	// Other is what the package conflicts with, or the newer of two
	// versions.
	Other ID
	// Requirement is what the package needs, for ReasonDepends.
	Requirement Requirement
}

func (r Reason) String() string {
	switch r.Kind {
	case ReasonJob:
		return fmt.Sprintf("job %d", r.Job)
	case ReasonFrozen:
		return "frozen " + r.ID.String()
	case ReasonInstalled:
		return "installed " + r.Name.String()
	case ReasonDepends:
		text := fmt.Sprintf("depends %s on %s %s", r.ID, r.Requirement.Name, r.Requirement.Operator)
		if r.Requirement.Version != nil {
			text += " " + r.Requirement.Version.String()
		}
		return text
	case ReasonConflicts:
		return fmt.Sprintf("conflicts %s with %s", r.ID, r.Other)
	case ReasonOneVersion:
		return fmt.Sprintf("one-version %s %s", r.ID, r.Other)
	}
	return string(r.Kind)
}

// Explain returns the reason in words, for a person: what [Reason.String]
// gives is one form for programs and the test vectors, and names a job by
// its place, which says nothing to whoever asked.
func (r Reason) Explain() string {
	switch r.Kind {
	case ReasonJob:
		return r.Asked
	case ReasonFrozen:
		return r.ID.String() + " is frozen and cannot change"
	case ReasonInstalled:
		return r.Name.String() + " is installed and was not asked to be removed"
	case ReasonDepends:
		text := fmt.Sprintf("%s requires %s", r.ID, r.Requirement.Name)
		if r.Requirement.Version != nil {
			text += fmt.Sprintf(" %s %s", r.Requirement.Operator, r.Requirement.Version)
		}
		return text
	case ReasonConflicts:
		return fmt.Sprintf("%s conflicts with %s", r.ID, r.Other)
	case ReasonOneVersion:
		return fmt.Sprintf("%s and %s cannot both be installed: only one version of a package is allowed", r.ID, r.Other)
	}
	return string(r.Kind)
}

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
	// Reasons holds what cannot all hold, in order, when Code is
	// CodeUnsolvable. Minimal says whether leaving any one of them out would
	// let the rest hold: it is false only when a search that would show it
	// was stopped at its limit.
	Reasons []Reason
	Minimal bool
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

// Hint returns what to do about the error, where there is something to do,
// and "" where there is not. It is said apart from what went wrong, which is
// what the message says, so that a program can show it its own way or not at
// all. It is a clause with no capital and no full stop, as a message is.
//
// It is of the kind of error and not of the one that was raised: see
// [HintOf].
func (e *Error) Hint() string { return HintOf(e.Code) }

// HintOf returns the hint of a code, or "" for a code that has none. Each
// code that has one has the same one wherever the error came from, and the
// same as in the Rust library: both are held to testdata/vectors/hints.json.
func HintOf(code Code) string {
	switch code {
	case CodeAmbiguous:
		return "specify it as publisher/name"
	case CodeBusy:
		return "try again"
	case CodeFrozen:
		return "thaw it before changing it"
	case CodeNoTree:
		return "create a tree with `tree init`, register one with `tree add`, or choose one with `tree switch`"
	case CodeNoTrust:
		return "refresh once with security `default` to fetch it"
	case CodeTrustLookup:
		return "to use the copy the tree has, set its security to `offline`"
	case CodeUnfinishedTransaction:
		return "retry it to finish it, or abandon it to close it as it is"
	}
	return ""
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
