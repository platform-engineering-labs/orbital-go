package engine

import (
	"context"
	"io"
	"strings"
	"sync"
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
	S3 func(ctx context.Context, url string) (repository.Store, error)
	// GCS opens a repository that is in a bucket of Google Cloud Storage. It
	// is nil in a program that does not use package repository/gcsstore,
	// where such a repository is [orbital.CodeInvalidRepository].
	GCS func(ctx context.Context, url string) (repository.Store, error)
	// Azure opens a repository that is in a container of Azure Blob Storage.
	// It is nil in a program that does not use package repository/azstore,
	// where such a repository is [orbital.CodeInvalidRepository].
	Azure func(ctx context.Context, url string) (repository.Store, error)

	// clients is the clients that were made, each by where it reaches and
	// whose credentials it has: one is made once and used for whatever is
	// asked of that place after.
	mu      sync.Mutex
	clients map[string]repository.Source
}

// ambient is whose credentials a client has. Until credentials are designed
// there is one answer: what the machine has.
const ambient = "ambient"

// Clients returns how many clients have been made: one for each place that
// was reached, with each set of credentials.
func (o *Online) Clients() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.clients)
}

// client returns the client for what is at uri, made if there is none yet.
// One that can be written to is a [repository.Store] too.
func (o *Online) client(uri string) (repository.Source, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := uri + " " + ambient
	if client, made := o.clients[key]; made {
		return client, nil
	}
	var client repository.Source
	var err error
	scheme, rest, _ := strings.Cut(uri, "://")
	switch scheme {
	case "file":
		client = repository.NewFsStore(strings.TrimPrefix(rest, "localhost"))
	case "https", "http":
		client, err = repository.NewHTTPSource(uri, repository.HTTPAuth{})
	case "s3":
		if o.S3 == nil {
			return nil, errorf(orbital.CodeInvalidRepository,
				"%s is an S3 address, but this program was built without S3 support", uri)
		}
		client, err = o.S3(o.context(), uri)
	case "gs":
		if o.GCS == nil {
			return nil, errorf(orbital.CodeInvalidRepository,
				"%s is a Google Cloud Storage address, but this program was built without Cloud Storage support", uri)
		}
		client, err = o.GCS(o.context(), uri)
	case "az":
		if o.Azure == nil {
			return nil, errorf(orbital.CodeInvalidRepository,
				"%s is an Azure Blob Storage address, but this program was built without Blob Storage support", uri)
		}
		client, err = o.Azure(o.context(), uri)
	default:
		return nil, errorf(orbital.CodeInvalidRepository, "%s has an unsupported URL scheme", uri)
	}
	if err != nil {
		return nil, err
	}
	if o.clients == nil {
		o.clients = map[string]repository.Source{}
	}
	o.clients[key] = client
	return client, nil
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

// Fetch writes the file at a URL to to: over https, or from a bucket where
// S3 was given. It fails with [orbital.CodeNoSuchPackage] where there is
// nothing at the URL.
func (o *Online) Fetch(url string, to io.Writer) error {
	cut := strings.LastIndex(url, "/")
	scheme, _, isURL := strings.Cut(url, "://")
	if !isURL || cut < len(scheme)+3 || cut == len(url)-1 {
		return errorf(orbital.CodeInvalidRequest, "%s: a package URL must include the path to a file", url)
	}
	if scheme != "https" && scheme != "http" && scheme != "s3" && scheme != "gs" && scheme != "az" {
		return errorf(orbital.CodeInvalidRequest, "%s: unsupported URL scheme: packages can be fetched from https, http, s3, gs and az URLs", url)
	}
	source, err := o.client(url[:cut])
	if err != nil {
		return err
	}
	object, err := repository.ParseObjectKey(url[cut+1:])
	if err != nil {
		return err
	}
	found, err := source.Read(object, to)
	if err != nil {
		return err
	}
	if !found {
		return errorf(orbital.CodeNoSuchPackage, "package %s not found", url)
	}
	return nil
}

// Store returns the store that the repository of a trust list entry is
// published to, to change: where the entry says it publishes, or where it
// is. A repository that is only read over HTTPS cannot be changed, and is
// [orbital.CodeInvalidRepository].
func (o *Online) Store(entry tree.TrustEntry) (repository.Store, error) {
	address := entry.Address
	if entry.Publish != nil {
		address = *entry.Publish
	}
	client, err := o.client(address.URI)
	if err != nil {
		return nil, err
	}
	store, writes := client.(repository.Store)
	if !writes {
		return nil, errorf(orbital.CodeInvalidRepository,
			"%s is an HTTP(S) address, which is read-only: set a separate publish address for the repository", address)
	}
	return store, nil
}

// Source returns the store that the repository of a trust list entry is in,
// by what kind its address is.
func (o *Online) Source(entry tree.TrustEntry) (repository.Source, error) {
	return o.client(entry.Address.URI)
}
