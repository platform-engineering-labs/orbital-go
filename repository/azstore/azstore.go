// Package azstore is a repository in a container of Azure Blob Storage.
//
// It is the store an S3 bucket is, kept by Microsoft: the same objects under
// the same keys, read and written the same way. Azure has one name more than
// a bucket has: a container is in a storage account, and both are in the
// address, az://account/container/path, so that nothing about the store is
// configured.
//
// An object that changes, which is metadata, is told from its next version
// by its ETag: that is its tag. It is written on the condition that it is the
// one that was read, or that there is none.
//
// It is a package of its own so that a program that does not use Blob
// Storage does not carry Microsoft's client.
package azstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// Credentials is what a store in Blob Storage is used with. The zero value is
// what the machine has, as Microsoft's tools find it: a service principal in
// AZURE_TENANT_ID, AZURE_CLIENT_ID and AZURE_CLIENT_SECRET, a workload
// identity, a managed identity, or what az login set up. With none at all, a
// repository is read as anybody may read it, and is not written.
type Credentials struct {
	tenant, client, secret string
}

// ClientSecret is a service principal, by its secret.
func ClientSecret(tenant, client, secret string) Credentials {
	return Credentials{tenant: tenant, client: client, secret: secret}
}

// String does not write a secret out, whoever asks.
func (c Credentials) String() string {
	if c.secret != "" {
		return "ClientSecret(redacted)"
	}
	return "Ambient"
}

// GoString is what %#v writes, which is no more than String does.
func (c Credentials) GoString() string { return c.String() }

const (
	// changes: metadata is asked for again each time by whatever serves a
	// container.
	changes = "no-cache"
	// neverChanges: an archive never changes, since its version and build
	// time are in its name.
	neverChanges = "public, max-age=31536000, immutable"
	// scope is what a token is asked for.
	scope = "https://storage.azure.com/.default"
	// asking is how long is waited to find whether the machine has an
	// identity of its own, where nothing else says who is asking: a machine
	// that is not at Azure has nobody to answer.
	asking = 3 * time.Second
	// makingGood is how long is waited for credentials that are there to be
	// made good: a token is asked of Microsoft for them.
	makingGood = 60 * time.Second
)

// Store is a repository in a container.
type Store struct {
	container *container.Client
	account   string
	name      string
	// prefix is what every key begins with: empty, or parts with a / after
	// each.
	prefix string
	// anonymous is whether nothing says who is asking.
	anonymous bool
}

func errorf(code orbital.Code, format string, args ...any) *orbital.Error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// loggedIn reports whether az login has been done here: what it keeps names
// a subscription. One that was logged out of names none.
func loggedIn() bool {
	kept := os.Getenv("AZURE_CONFIG_DIR")
	if kept == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		kept = filepath.Join(home, ".azure")
	}
	profile, err := os.ReadFile(filepath.Join(kept, "azureProfile.json"))
	if err != nil {
		return false
	}
	// the tool writes the file with a byte order mark
	var said struct {
		Subscriptions []json.RawMessage `json:"subscriptions"`
	}
	if json.Unmarshal(bytes.TrimPrefix(profile, []byte("\xef\xbb\xbf")), &said) != nil {
		return false
	}
	return len(said.Subscriptions) > 0
}

func lowerOrDigit(r rune) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' }

// parts returns the parts of az://account/container/path, and the URL as it
// is said: without a user, which may be a secret.
func parts(url string) (shown, account, name, prefix string, err error) {
	scheme, after, hasScheme := strings.Cut(url, "://")
	if !hasScheme {
		scheme, after = "", url
	}
	authority, inPath := after, ""
	if at := strings.Index(after, "/"); at >= 0 {
		authority, inPath = after[:at], after[at:]
	}
	shown = url
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		shown = authority[at+1:] + inPath
		if hasScheme {
			shown = scheme + "://" + shown
		}
	}
	bad := func(why string) (string, string, string, string, error) {
		return shown, "", "", "", errorf(orbital.CodeInvalidRepository, "invalid repository: %q %s", shown, why)
	}
	rest, ok := strings.CutPrefix(url, "az://")
	if !ok {
		return bad("is not an az URL")
	}
	if strings.Contains(authority, "@") || strings.ContainsAny(rest, "?#") ||
		strings.ContainsFunc(rest, func(r rune) bool { return unicode.IsControl(r) || r == ' ' }) {
		return bad("must not contain user information, a query, a fragment, spaces or control characters")
	}
	// The account is where a host is, and nowhere else: what follows an empty
	// one is not taken for it.
	account, path, _ := strings.Cut(rest, "/")
	if account == "" {
		return bad("has no storage account")
	}
	// An account's name becomes the name of a host, so it is held to what
	// Azure allows one to be.
	if len(account) < 3 || len(account) > 24 || strings.ContainsFunc(account, func(r rune) bool { return !lowerOrDigit(r) }) {
		return bad("must begin with the name of a storage account, which is 3 to 24 lower case letters and digits: az://account/container/path")
	}
	var named []string
	for part := range strings.SplitSeq(path, "/") {
		if part != "" {
			named = append(named, part)
		}
	}
	if len(named) == 0 {
		return bad("has no container: an address is az://account/container/path, the storage account first")
	}
	name = named[0]
	fits := len(name) >= 3 && len(name) <= 63 &&
		!strings.ContainsFunc(name, func(r rune) bool { return !lowerOrDigit(r) && r != '-' }) &&
		!strings.HasPrefix(name, "-") && !strings.HasSuffix(name, "-") && !strings.Contains(name, "--")
	if !fits && name != "$web" && name != "$root" {
		return bad("names a container that cannot be: one is 3 to 63 lower case letters, digits and single hyphens")
	}
	for _, part := range named[1:] {
		prefix += part + "/"
	}
	return shown, account, name, prefix, nil
}

// usable asks for a token with a limit, and says why there is none.
func usable(ctx context.Context, credential azcore.TokenCredential, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	_, err := credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope}})
	if err != nil && ctx.Err() != nil {
		return errors.New("no answer when asking for credentials")
	}
	return err
}

// New returns the repository whose root is at url:
// az://account/container/path.
//
// It fails with [orbital.CodeInvalidRepository] unless the URL is az://, a
// storage account, a container and a path, with no user, query or fragment;
// and with [orbital.CodeAccessDenied] if the machine has credentials that
// cannot be used: ones that are wrong or have run out are not taken for none.
func New(ctx context.Context, url string, given Credentials) (*Store, error) {
	shown, account, name, prefix, err := parts(url)
	if err != nil {
		return nil, err
	}
	denied := func(why string) (*Store, error) {
		return nil, errorf(orbital.CodeAccessDenied, "access denied: %s: %s", shown, why)
	}
	// Credentials are asked for now, so that having none is known, and
	// having ones that cannot be used is said and not taken for none. What
	// says who is asking is looked for in the order Microsoft's tools look.
	var said azcore.TokenCredential
	tenant, client, secret := given.tenant, given.client, given.secret
	if secret == "" {
		tenant, client, secret = os.Getenv("AZURE_TENANT_ID"), os.Getenv("AZURE_CLIENT_ID"), os.Getenv("AZURE_CLIENT_SECRET")
	}
	switch {
	case given.secret != "" || tenant != "" && client != "" && secret != "":
		made, err := azidentity.NewClientSecretCredential(tenant, client, secret, nil)
		if err != nil {
			// what is said of a secret that is none may have the secret in it
			return denied("the service principal cannot be used")
		}
		said = made
	case os.Getenv("AZURE_FEDERATED_TOKEN_FILE") != "":
		made, err := azidentity.NewWorkloadIdentityCredential(nil)
		if err != nil {
			return denied(err.Error())
		}
		said = made
	// a service of Azure's that gives what runs in it an identity says so
	case os.Getenv("IDENTITY_ENDPOINT") != "" || os.Getenv("MSI_ENDPOINT") != "":
		made, err := azidentity.NewManagedIdentityCredential(nil)
		if err != nil {
			return denied(err.Error())
		}
		said = made
	case loggedIn():
		made, err := azidentity.NewAzureCLICredential(nil)
		if err != nil {
			return denied(err.Error())
		}
		said = made
	}
	var found azcore.TokenCredential
	if said != nil {
		if err := usable(ctx, said, makingGood); err != nil {
			if given.secret != "" {
				return denied("the service principal cannot be used")
			}
			return denied(err.Error())
		}
		found = said
	} else if machine, err := azidentity.NewManagedIdentityCredential(nil); err == nil {
		// What is left is the identity of a machine at Azure: one that does
		// not answer is no credentials, and the repository is read as anybody
		// may read it.
		if usable(ctx, machine, asking) == nil {
			found = machine
		}
	}
	at := "https://" + account + ".blob.core.windows.net/" + name
	var made *container.Client
	if found == nil {
		made, err = container.NewClientWithNoCredential(at, nil)
	} else {
		made, err = container.NewClient(at, found, nil)
	}
	if err != nil {
		return nil, &orbital.Error{Code: orbital.CodeIO, Message: shown + ": " + err.Error(), Err: err}
	}
	return &Store{container: made, account: account, name: name, prefix: prefix, anonymous: found == nil}, nil
}

func (s *Store) blob(key string) *blockblob.Client {
	return s.container.NewBlockBlobClient(s.prefix + key)
}

func (s *Store) at(key string) string {
	return "az://" + s.account + "/" + s.name + "/" + s.prefix + key
}

// status returns the status a failed request was answered with, or 0.
func status(err error) int {
	var response *azcore.ResponseError
	if errors.As(err, &response) {
		return response.StatusCode
	}
	return 0
}

// failed says what a request that failed is, where nil is an object that is
// not there.
func (s *Store) failed(key string, err error) error {
	switch code := status(err); {
	case code == http.StatusNotFound:
		return nil
	// Blob Storage says this of an object that is not there, to one who may
	// not list the container. An account that lets nobody read without
	// saying who they are answers 409.
	case (code == http.StatusForbidden || code == http.StatusUnauthorized || code == http.StatusConflict) && s.anonymous:
		return nil
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return errorf(orbital.CodeAccessDenied, "access denied: %s", s.at(key))
	}
	var unauthenticated *azidentity.AuthenticationFailedError
	if errors.As(err, &unauthenticated) {
		return errorf(orbital.CodeAccessDenied, "access denied: %s", s.at(key))
	}
	return &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": " + err.Error(), Err: err}
}

func (s *Store) writable() error {
	if s.anonymous {
		return errorf(orbital.CodeAccessDenied, "access denied: az://%s/%s: no credentials available for writing", s.account, s.name)
	}
	return nil
}

func cacheControl(key string) string {
	if strings.HasSuffix(key, ".opkg") {
		return neverChanges
	}
	return changes
}

func (s *Store) Read(named repository.ObjectKey, to io.Writer) (bool, error) {
	got, _, err := s.ReadVersioned(named, nil, to)
	return got != repository.Missing, err
}

func (s *Store) ReadVersioned(named repository.ObjectKey, known *repository.Tag, to io.Writer) (repository.Got, repository.Tag, error) {
	key := named.String()
	var options *blob.DownloadStreamOptions
	if known != nil {
		is := azcore.ETag(*known)
		options = &blob.DownloadStreamOptions{AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &is},
		}}
	}
	found, err := s.blob(key).DownloadStream(context.Background(), options)
	if err != nil {
		if status(err) == http.StatusNotModified {
			return repository.Unchanged, *known, nil
		}
		return repository.Missing, "", s.failed(key, err)
	}
	// Microsoft's client takes "not modified" for an answer and no error:
	// one with nothing in it.
	if found.Body == nil {
		if known != nil {
			return repository.Unchanged, *known, nil
		}
		return repository.Missing, "", &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": answered with nothing"}
	}
	defer found.Body.Close()
	if _, err := io.Copy(to, found.Body); err != nil {
		return repository.Missing, "", &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": " + err.Error(), Err: err}
	}
	var tag repository.Tag
	if found.ETag != nil {
		tag = repository.Tag(*found.ETag)
	}
	return repository.Found, tag, nil
}

func (s *Store) Size(named repository.ObjectKey) (repository.Size, error) {
	key := named.String()
	found, err := s.blob(key).GetProperties(context.Background(), nil)
	if err != nil {
		return repository.Size{}, s.failed(key, err)
	}
	if found.ContentLength == nil || *found.ContentLength < 0 {
		return repository.Size{State: repository.SizeUnknown}, nil
	}
	return repository.Size{State: repository.SizeKnown, Bytes: uint64(*found.ContentLength)}, nil
}

// put writes the file at from under a key, on the conditions that are given
// if any are. What it returns is the error of the write, as the client gave
// it.
func (s *Store) put(key, from string, only *blob.ModifiedAccessConditions) error {
	file, err := os.Open(from)
	if err != nil {
		return &orbital.Error{Code: orbital.CodeIO, Message: from + ": " + err.Error(), Err: err}
	}
	defer file.Close()
	control := cacheControl(key)
	options := &blockblob.UploadFileOptions{HTTPHeaders: &blob.HTTPHeaders{BlobCacheControl: &control}}
	if only != nil {
		options.AccessConditions = &blob.AccessConditions{ModifiedAccessConditions: only}
	}
	// a file that is large is sent in parts
	_, err = s.blob(key).UploadFile(context.Background(), file, options)
	return err
}

func (s *Store) Write(named repository.ObjectKey, from string) error {
	key := named.String()
	if err := s.writable(); err != nil {
		return err
	}
	err := s.put(key, from, nil)
	if err == nil {
		return nil
	}
	var ours *orbital.Error
	if errors.As(err, &ours) {
		return ours
	}
	if failure := s.failed(key, err); failure != nil {
		return failure
	}
	return &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": the container does not exist"}
}

func (s *Store) WriteIf(named repository.ObjectKey, from string, when repository.When) (repository.Wrote, error) {
	key := named.String()
	if err := s.writable(); err != nil {
		return repository.Conflict, err
	}
	only := &blob.ModifiedAccessConditions{}
	if when == repository.Absent {
		any := azcore.ETagAny
		only.IfNoneMatch = &any
	} else {
		is := azcore.ETag(repository.TagOf(when))
		only.IfMatch = &is
	}
	err := s.put(key, from, only)
	if err == nil {
		return repository.Written, nil
	}
	var ours *orbital.Error
	if errors.As(err, &ours) {
		return repository.Conflict, ours
	}
	// The condition did not hold: 412, or 409 of a blob that is there where
	// the write was to be the first. An object that has gone is 404.
	switch status(err) {
	case http.StatusNotFound, http.StatusConflict, http.StatusPreconditionFailed:
		return repository.Conflict, nil
	}
	return repository.Conflict, s.failed(key, err)
}

func (s *Store) Delete(named repository.ObjectKey) error {
	key := named.String()
	if err := s.writable(); err != nil {
		return err
	}
	if _, err := s.blob(key).Delete(context.Background(), nil); err != nil {
		return s.failed(key, err)
	}
	return nil
}

func (s *Store) List(under repository.Prefix) ([]repository.Object, error) {
	prefix := s.prefix + under.String()
	objects := []repository.Object{}
	listed := s.container.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix})
	for listed.More() {
		page, err := listed.NextPage(context.Background())
		if err != nil {
			if failure := s.failed(under.String(), err); failure != nil {
				return nil, failure
			}
			break
		}
		if page.Segment == nil {
			continue
		}
		for _, item := range page.Segment.BlobItems {
			if item == nil || item.Name == nil {
				continue
			}
			text, ok := strings.CutPrefix(*item.Name, s.prefix)
			if !ok {
				continue
			}
			// what the container has under a name that is no key is no
			// object of the store
			key, err := repository.ParseObjectKey(text)
			if err != nil {
				continue
			}
			object := repository.Object{Key: key}
			if about := item.Properties; about != nil {
				if about.ContentLength != nil {
					object.Size = uint64(max(*about.ContentLength, 0))
				}
				if about.LastModified != nil {
					object.Modified = *about.LastModified
				}
			}
			objects = append(objects, object)
		}
	}
	slices.SortFunc(objects, func(a, b repository.Object) int { return strings.Compare(a.Key.String(), b.Key.String()) })
	return objects, nil
}

var _ repository.Store = (*Store)(nil)
