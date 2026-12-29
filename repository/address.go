package repository

import (
	"strings"
	"unicode"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Kind is what kind of store a repository is in, which its URI's scheme
// says.
type Kind string

const (
	// KindFile is a directory: file:///srv/repos/a.example/main.
	KindFile Kind = "file"
	// KindHTTPS is read over HTTPS: https://hub.example/repos/a.example/main.
	KindHTTPS Kind = "https"
	// KindS3 is a bucket: s3://bucket/repos/a.example/main.
	KindS3 Kind = "s3"
	// KindGCS is a bucket of Google Cloud Storage:
	// gs://bucket/repos/a.example/main.
	KindGCS Kind = "gs"
	// KindAzure is a container of Azure Blob Storage, after the storage
	// account it is in: az://account/container/repos/a.example/main.
	KindAzure Kind = "az"
)

// Address is where a repository is: a URI whose path ends in the
// repository's publisher and name.
type Address struct {
	// Kind is what the repository is kept in.
	Kind Kind
	// URI is the URI, without a / at its end. It is the root of the
	// repository: what a store of its kind is made with.
	URI string
	// Publisher is the publisher whose repository it is.
	Publisher opki.Domain
	// Name is the repository's name, without its publisher.
	Name orbital.Name
}

func (a Address) String() string { return a.URI }

// Path returns the directory of a repository that is in one, or "".
func (a Address) Path() string {
	rest, ok := strings.CutPrefix(a.URI, "file://")
	if !ok {
		return ""
	}
	return strings.TrimPrefix(rest, "localhost")
}

// hostOf returns the host of an authority, without its port.
func hostOf(authority string) string {
	if v6, ok := strings.CutPrefix(authority, "["); ok {
		host, _, _ := strings.Cut(v6, "]")
		return host
	}
	if at := strings.LastIndex(authority, ":"); at >= 0 {
		return authority[:at]
	}
	return authority
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// hasSpace reports whether text has a space or a control character.
func hasSpace(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) || r == ' ' })
}

// ParseAddress reads where a repository is. It fails with
// [orbital.CodeInvalidRepository] for what is not somewhere a repository can
// be.
func ParseAddress(text string) (Address, error) {
	scheme, rest, found := strings.Cut(text, "://")
	if !found {
		return Address{}, errorf(orbital.CodeInvalidRepository, "invalid repository: %q is not a URI", text)
	}
	authority, path := rest, ""
	if at := strings.Index(rest, "/"); at >= 0 {
		authority, path = rest[:at], rest[at:]
	}
	// what is said of a URI is said without the user in it, which may be a
	// secret
	shown := text
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		shown = scheme + "://" + authority[at+1:] + path
	}
	bad := func(why string) (Address, error) {
		return Address{}, errorf(orbital.CodeInvalidRepository, "invalid repository: %q %s", shown, why)
	}
	switch {
	case strings.Contains(authority, "@"):
		return bad("contains user information: credentials cannot be given in a URI")
	case strings.ContainsAny(rest, "?#"):
		return bad("must not contain a query or fragment")
	case hasSpace(text):
		return bad("must not contain spaces or control characters")
	}
	var kind Kind
	switch scheme {
	case "file":
		if authority != "" && authority != "localhost" {
			return bad("refers to another host: a file URI must be local")
		}
		kind = KindFile
	case "https", "s3", "gs":
		if authority == "" {
			return bad("has no host")
		}
		kind = Kind(scheme)
	case "az":
		if authority == "" {
			return bad("has no host")
		}
		// the storage account is where a bucket is, and the container comes
		// before the publisher and the name
		named := 0
		for part := range strings.SplitSeq(rest[len(authority):], "/") {
			if part != "" {
				named++
			}
		}
		if named < 3 {
			return bad("has no container: an address is az://account/container/…/publisher/reponame")
		}
		kind = KindAzure
	case "http":
		if !isLoopback(hostOf(authority)) {
			return bad("must use https: http is allowed only for localhost")
		}
		kind = KindHTTPS
	case "ops":
		return bad("is a repository server URI, which is not supported yet")
	default:
		return bad("is not a file, https, s3, gs or az URI")
	}
	uri := strings.TrimRight(text, "/")
	parts := strings.Split(uri[len(scheme)+3+len(authority):], "/")
	ends := "does not end in publisher/reponame"
	if len(parts) < 2 {
		return bad(ends)
	}
	name, err := orbital.ParseName(parts[len(parts)-1])
	if err != nil {
		return bad(ends)
	}
	publisher, err := opki.ParseDomain(parts[len(parts)-2])
	if err != nil {
		return bad(ends)
	}
	return Address{Kind: kind, URI: uri, Publisher: publisher, Name: name}, nil
}

// Named is how a repository is named when it is added to a tree: by a
// shorthand, publisher/reponame, which the publisher's records resolve, or
// by where it is.
// RepositoryName is which repository: whose it is, and its name. It is
// written publisher/reponame, and that is how a repository is named wherever
// one is: in an address, in the trust list, and in what is said of it.
type RepositoryName struct {
	Publisher opki.Domain
	Name      orbital.Name
}

// String returns the name, as publisher/reponame.
func (n RepositoryName) String() string { return n.Publisher.String() + "/" + n.Name.String() }

// ParseRepositoryName reads publisher/reponame. It fails with
// [orbital.CodeInvalidRepository] for what is not a publisher and a
// repository's name with / between.
func ParseRepositoryName(text string) (RepositoryName, error) {
	bad := errorf(orbital.CodeInvalidRepository,
		"invalid repository: %q is not a repository name: expected publisher/reponame", text)
	before, after, found := strings.Cut(text, "/")
	if !found {
		return RepositoryName{}, bad
	}
	publisher, err := opki.ParseDomain(before)
	if err != nil {
		return RepositoryName{}, bad
	}
	name, err := orbital.ParseName(after)
	if err != nil {
		return RepositoryName{}, bad
	}
	return RepositoryName{Publisher: publisher, Name: name}, nil
}

// Repository returns which repository it is the address of.
func (a Address) Repository() RepositoryName {
	return RepositoryName{Publisher: a.Publisher, Name: a.Name}
}

// Repository returns which repository is named.
func (n Named) Repository() RepositoryName {
	return RepositoryName{Publisher: n.Publisher, Name: n.Name}
}

type Named struct {
	// Address is where it is, or nil for a shorthand.
	Address *Address
	// Publisher and Name are the shorthand's, or the address's.
	Publisher opki.Domain
	Name      orbital.Name
}

// ParseNamed reads how a repository is named. What has :// in it is a URI,
// and anything else a shorthand.
func ParseNamed(text string) (Named, error) {
	if strings.Contains(text, "://") {
		address, err := ParseAddress(text)
		if err != nil {
			return Named{}, err
		}
		return Named{Address: &address, Publisher: address.Publisher, Name: address.Name}, nil
	}
	bad := errorf(orbital.CodeInvalidRepository,
		"invalid repository: %q is neither a URI nor a repository name of the form publisher/reponame", text)
	publisherText, nameText, found := strings.Cut(text, "/")
	if !found {
		return Named{}, bad
	}
	publisher, err := opki.ParseDomain(publisherText)
	if err != nil {
		return Named{}, bad
	}
	name, err := orbital.ParseName(nameText)
	if err != nil {
		return Named{}, bad
	}
	return Named{Publisher: publisher, Name: name}, nil
}

// Find returns where the repository publisher/name is, by the records the
// publisher has in DNS, which opki looks up.
//
// It fails with [orbital.CodeNoSuchRepository] if no record has the name,
// and with [orbital.CodeInvalidRepository] if the record's URI is not where
// a repository can be, or does not end in the publisher and the name: a
// publisher's records say where its own repositories are, and no others.
func Find(named RepositoryName, records []opki.Repo) (Address, error) {
	publisher, name := named.Publisher, named.Name
	for _, record := range records {
		if record.Name != name.String() {
			continue
		}
		address, err := ParseAddress(record.URI)
		if err != nil {
			return Address{}, err
		}
		if address.Publisher != publisher || address.Name != name {
			return Address{}, errorf(orbital.CodeInvalidRepository,
				"invalid repository: the DNS record for %s/%s points to %s, which is the repository %s/%s",
				publisher, name, address, address.Publisher, address.Name)
		}
		return address, nil
	}
	return Address{}, errorf(orbital.CodeNoSuchRepository, "repository %s not found/%s", publisher, name)
}
