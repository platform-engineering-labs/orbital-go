package engine

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// Online is what is outside a tree, reached over the network.
//
// A publisher's trust is read from DNS through Lookup, which answers only
// with what it has validated: the package engine/dns makes one with opki's
// resolver. A repository is reached where its address says, with what the
// machine has for credentials and no more. To open repositories in S3,
// Google Cloud Storage or Azure Blob Storage, import the matching package of
// ostore-go (s3store, gcsstore or azstore).
type Online struct {
	// Lookup is what DNS is read through.
	Lookup opki.Lookup
	// Context is what each lookup and store call is made with. Nil is the
	// background.
	Context context.Context

	// clients is the clients that were made, each by where it reaches and
	// whose credentials it has: one is made once and used for whatever is
	// asked of that place after.
	mu      sync.Mutex
	clients map[string]ostore.Source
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
// One that can be written to is an [ostore.Store] too.
func (o *Online) client(uri string) (ostore.Source, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := uri + " " + ambient
	if client, made := o.clients[key]; made {
		return client, nil
	}
	var client ostore.Source
	var err error
	scheme, _, _ := strings.Cut(uri, "://")
	switch scheme {
	case "https", "http":
		client, err = ostore.OpenSource(o.context(), uri)
	case "file", "s3", "gs", "az":
		client, err = ostore.Open(o.context(), uri)
	default:
		return nil, errorf(orbital.CodeInvalidRepository, "%s has an unsupported URL scheme", uri)
	}
	if err != nil {
		return nil, err
	}
	if o.clients == nil {
		o.clients = map[string]ostore.Source{}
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

// Repositories returns the records a publisher has of where its repositories
// are, looked up now.
func (o *Online) Repositories(publisher opki.Domain) ([]opki.Repo, error) {
	found, err := opki.ResolveRepos(o.context(), o.Lookup, publisher, time.Now())
	if err != nil {
		return nil, err
	}
	return found.Records, nil
}

// Fetch writes the file at a URL to to: over https, or from a bucket whose
// ostore-go package is imported. It fails with [orbital.CodeNoSuchPackage]
// where there is nothing at the URL.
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
	object, err := ostore.NewObjectKey(url[cut+1:])
	if err != nil {
		return err
	}
	found, err := source.Read(o.context(), object, to)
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
func (o *Online) Store(entry tree.TrustEntry) (ostore.Store, error) {
	address := entry.Address
	if entry.Publish != nil {
		address = *entry.Publish
	}
	client, err := o.client(address.URI)
	if err != nil {
		return nil, err
	}
	store, writes := client.(ostore.Store)
	if !writes {
		return nil, errorf(orbital.CodeInvalidRepository,
			"%s is an HTTP(S) address, which is read-only: set a separate publish address for the repository", address)
	}
	return store, nil
}

// Source returns the store that the repository of a trust list entry is in,
// by what kind its address is.
func (o *Online) Source(entry tree.TrustEntry) (ostore.Source, error) {
	return o.client(entry.Address.URI)
}
