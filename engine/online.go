package engine

import (
	"context"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Online is what is outside a tree, reached over the network.
//
// A publisher's trust is read from DNS through Lookup, which answers only
// with what it has validated: the package engine/dns makes one with opki's
// resolver. A repository is reached where its address says, with what the
// machine has for credentials and no more.
type Online struct {
	// Lookup is what DNS is read through.
	Lookup opki.Lookup
	// Context is what each lookup is made with. Nil is the background.
	Context context.Context
	// S3 opens a repository that is in a bucket. It is nil in a program that
	// does not use package repository/s3store, where such a repository is
	// [orbital.CodeInvalidRepository].
	S3 func(ctx context.Context, url string) (repository.Source, error)
}

// NewOnline returns what is outside a tree, with lookup to read DNS through.
func NewOnline(lookup opki.Lookup) *Online { return &Online{Lookup: lookup} }

func (o *Online) context() context.Context {
	if o.Context == nil {
		return context.Background()
	}
	return o.Context
}

// Trust returns the trust of a publisher, looked up now: its roots, and
// everything held has, looked up again.
func (o *Online) Trust(publisher opki.Domain, held *opki.DomainTrust) (*opki.DomainTrust, error) {
	if held != nil {
		return opki.Refresh(o.context(), o.Lookup, held, time.Now())
	}
	return opki.ResolveRoots(o.context(), o.Lookup, publisher, time.Now())
}

// Chain returns the certificates from the key signer of a publisher up to
// its root, looked up now.
func (o *Online) Chain(publisher opki.Domain, signer opki.KeyID) (*opki.DomainTrust, error) {
	return opki.ResolveChain(o.context(), o.Lookup, publisher, signer, time.Now())
}

// Source returns the store that the repository of a trust list entry is in,
// by what kind its address is.
func (o *Online) Source(entry tree.TrustEntry) (repository.Source, error) {
	address := entry.Address
	switch address.Kind {
	case repository.KindFile:
		path := address.Path()
		if path == "" {
			return nil, errorf(orbital.CodeInvalidRepository, "%s names no directory", address)
		}
		return repository.NewFsStore(path), nil
	case repository.KindHTTPS:
		return repository.NewHTTPSource(address.URI, repository.HTTPAuth{})
	case repository.KindS3:
		if o.S3 == nil {
			return nil, errorf(orbital.CodeInvalidRepository,
				"%s is in a bucket, and this was built without the store for one", address)
		}
		return o.S3(o.context(), address.URI)
	}
	return nil, errorf(orbital.CodeInvalidRepository, "%s is in no kind of store that is known", address)
}
