// Package gcsstore is a repository in a Google Cloud Storage bucket.
//
// It is the store an S3 bucket is, kept by Google: the same objects under
// the same keys, read and written the same way. Nothing about the bucket is
// configured, and where it is is not asked: a bucket's name is enough.
//
// An object that changes, which is metadata, is told from its next version
// by its generation, the number Cloud Storage gives each version of an
// object: that is its tag. It is written on the condition that it is the
// generation that was read, or that there is none.
//
// It is a package of its own so that a program that does not use Cloud
// Storage does not carry Google's client.
package gcsstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"cloud.google.com/go/storage"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

// Credentials is what a store in Cloud Storage is used with. The zero value
// is what the machine has, as Google's tools find it: the file
// GOOGLE_APPLICATION_CREDENTIALS names, what gcloud set up for applications,
// a workload identity, or the machine's own account where it runs at Google.
// With none at all, a repository is read as anybody may read it, and is not
// written.
type Credentials struct {
	key []byte
}

// ServiceAccountKey is the key of a service account, as the JSON Google
// gives for one.
func ServiceAccountKey(json []byte) Credentials { return Credentials{key: slices.Clone(json)} }

// String does not write a secret out, whoever asks.
func (c Credentials) String() string {
	if c.key != nil {
		return "ServiceAccountKey(redacted)"
	}
	return "Ambient"
}

// GoString is what %#v writes, which is no more than String does.
func (c Credentials) GoString() string { return c.String() }

const (
	// changes: metadata is asked for again each time by whatever serves a
	// bucket.
	changes = "no-cache"
	// neverChanges: an archive never changes, since its version and build
	// time are in its name.
	neverChanges = "public, max-age=31536000, immutable"
	// asking is how long is waited to find whether credentials can be used.
	asking = 10 * time.Second
)

// Store is a repository in a bucket.
type Store struct {
	client *storage.Client
	bucket string
	// prefix is what every key begins with: empty, or parts with a / after
	// each.
	prefix string
	// anonymous is whether nothing says who is asking.
	anonymous bool
}

func errorf(code orbital.Code, format string, args ...any) *orbital.Error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// hasCredentialsFile reports whether the machine has credentials Google's
// tools would find without asking anything of the network: a file that is
// named, or the one gcloud keeps.
func hasCredentialsFile() bool {
	if os.Getenv("GOOGLE_APPLICATION_CREDENTIALS") != "" {
		return true
	}
	// where Google's client looks for it, and nowhere else
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	about, err := os.Stat(filepath.Join(home, ".config", "gcloud", "application_default_credentials.json"))
	return err == nil && about.Mode().IsRegular()
}

// New returns the repository whose root is at url: gs://bucket/path.
//
// It fails with [orbital.CodeInvalidRepository] unless the URL is gs://, a
// bucket and a path, with no user, query or fragment; and with
// [orbital.CodeAccessDenied] if the machine has credentials that cannot be
// used: ones that are wrong or have run out are not taken for none.
func New(ctx context.Context, url string, given Credentials) (*Store, error) {
	// what is said of a URL is said without the user in it, which may be a
	// secret
	scheme, after, hasScheme := strings.Cut(url, "://")
	if !hasScheme {
		scheme, after = "", url
	}
	authority, inPath := after, ""
	if at := strings.Index(after, "/"); at >= 0 {
		authority, inPath = after[:at], after[at:]
	}
	shown := url
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		shown = authority[at+1:] + inPath
		if hasScheme {
			shown = scheme + "://" + shown
		}
	}
	bad := func(why string) (*Store, error) {
		return nil, errorf(orbital.CodeInvalidRepository, "invalid repository: %q %s", shown, why)
	}
	rest, ok := strings.CutPrefix(url, "gs://")
	if !ok {
		return bad("is not a gs URL")
	}
	if strings.Contains(authority, "@") || strings.ContainsAny(rest, "?#") ||
		strings.ContainsFunc(rest, func(r rune) bool { return unicode.IsControl(r) || r == ' ' }) {
		return bad("must not contain user information, a query, a fragment, spaces or control characters")
	}
	bucket, path, _ := strings.Cut(rest, "/")
	if bucket == "" {
		return bad("has no bucket")
	}
	prefix := ""
	for part := range strings.SplitSeq(path, "/") {
		if part != "" {
			prefix += part + "/"
		}
	}

	denied := func(why string) (*Store, error) {
		return nil, errorf(orbital.CodeAccessDenied, "access denied: %s: %s", shown, why)
	}
	// Credentials are asked for now, so that having none is known, and
	// having ones that cannot be used is said and not taken for none.
	var found *google.Credentials
	var err error
	if given.key != nil {
		found, err = google.CredentialsFromJSONWithType(ctx, given.key, google.ServiceAccount, storage.ScopeReadWrite)
		if err != nil {
			// what a key that is none is said to be may have the key in it
			return denied("the service account key cannot be used")
		}
	} else {
		found, err = google.FindDefaultCredentials(ctx, storage.ScopeReadWrite)
	}
	anonymous := false
	switch {
	case err != nil && hasCredentialsFile():
		// a file that is there and cannot be used is said
		return denied(err.Error())
	case err != nil:
		// with no file and not at Google, there are none: the repository is
		// read as anybody may read it
		anonymous = true
	default:
		// asked with a limit: a machine that is not at Google has nobody to
		// answer for an account of its own
		answered := make(chan error, 1)
		go func() {
			_, err := found.TokenSource.Token()
			answered <- err
		}()
		var err error
		select {
		case err = <-answered:
		case <-time.After(asking):
			err = errors.New("no answer when asking for credentials")
		}
		switch {
		case err == nil:
		case given.key != nil || hasCredentialsFile():
			return denied(err.Error())
		default:
			anonymous = true
		}
	}
	// An object is read as everything else is asked: over the API that takes
	// the condition a read is made on, which the other way of reading does
	// not.
	options := []option.ClientOption{storage.WithJSONReads()}
	if anonymous {
		options = append(options, option.WithoutAuthentication())
	} else {
		options = append(options, option.WithCredentials(found))
	}
	client, err := storage.NewClient(ctx, options...)
	if err != nil {
		return nil, &orbital.Error{Code: orbital.CodeIO, Message: shown + ": " + err.Error(), Err: err}
	}
	return &Store{client: client, bucket: bucket, prefix: prefix, anonymous: anonymous}, nil
}

func (s *Store) object(key string) *storage.ObjectHandle {
	return s.client.Bucket(s.bucket).Object(s.prefix + key)
}

func (s *Store) at(key string) string { return "gs://" + s.bucket + "/" + s.prefix + key }

// status returns the status a failed request was answered with, or 0.
func status(err error) int {
	if errors.Is(err, storage.ErrObjectNotExist) || errors.Is(err, storage.ErrBucketNotExist) {
		return http.StatusNotFound
	}
	var response *googleapi.Error
	if errors.As(err, &response) {
		return response.Code
	}
	return 0
}

// failed says what a request that failed is, where nil is an object that is
// not there.
func (s *Store) failed(key string, err error) error {
	switch code := status(err); {
	case code == http.StatusNotFound:
		return nil
	// Cloud Storage says this of an object that is not there, to one who may
	// not list the bucket.
	case (code == http.StatusForbidden || code == http.StatusUnauthorized) && s.anonymous:
		return nil
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return errorf(orbital.CodeAccessDenied, "access denied: %s", s.at(key))
	}
	return &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": " + err.Error(), Err: err}
}

func (s *Store) writable() error {
	if s.anonymous {
		return errorf(orbital.CodeAccessDenied, "access denied: gs://%s: no credentials available for writing", s.bucket)
	}
	return nil
}

func cacheControl(key string) string {
	if strings.HasSuffix(key, ".opkg") {
		return neverChanges
	}
	return changes
}

// generation is the generation a tag says, where it says one: a tag that is
// none is one this store did not give.
func generation(tag repository.Tag) (int64, bool) {
	number, err := strconv.ParseInt(string(tag), 10, 64)
	return number, err == nil && number > 0
}

func (s *Store) Read(named repository.ObjectKey, to io.Writer) (bool, error) {
	got, _, err := s.ReadVersioned(named, nil, to)
	return got != repository.Missing, err
}

func (s *Store) ReadVersioned(named repository.ObjectKey, known *repository.Tag, to io.Writer) (repository.Got, repository.Tag, error) {
	key := named.String()
	object := s.object(key)
	if known != nil {
		// one that is no generation is not the object's: the object is read
		if is, ok := generation(*known); ok {
			object = object.If(storage.Conditions{GenerationNotMatch: is})
		}
	}
	found, err := object.NewReader(context.Background())
	if err != nil {
		if status(err) == http.StatusNotModified {
			return repository.Unchanged, *known, nil
		}
		return repository.Missing, "", s.failed(key, err)
	}
	defer found.Close()
	if _, err := io.Copy(to, found); err != nil {
		return repository.Missing, "", &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": " + err.Error(), Err: err}
	}
	return repository.Found, repository.Tag(strconv.FormatInt(found.Attrs.Generation, 10)), nil
}

func (s *Store) Size(named repository.ObjectKey) (repository.Size, error) {
	key := named.String()
	found, err := s.object(key).Attrs(context.Background())
	if err != nil {
		return repository.Size{}, s.failed(key, err)
	}
	if found.Size < 0 {
		return repository.Size{State: repository.SizeUnknown}, nil
	}
	return repository.Size{State: repository.SizeKnown, Bytes: uint64(found.Size)}, nil
}

// put writes the file at from under a key, on the conditions that are given
// if any are. What it returns is the error of the write, as the client gave
// it.
func (s *Store) put(key, from string, only *storage.Conditions) error {
	file, err := os.Open(from)
	if err != nil {
		return &orbital.Error{Code: orbital.CodeIO, Message: from + ": " + err.Error(), Err: err}
	}
	defer file.Close()
	object := s.object(key)
	if only != nil {
		object = object.If(*only)
	}
	// A file that is large is sent in parts, and what was sent of it is
	// given up where the write fails.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writer := object.NewWriter(ctx)
	writer.CacheControl = cacheControl(key)
	if _, err := io.Copy(writer, file); err != nil {
		cancel()
		_ = writer.Close()
		return err
	}
	return writer.Close()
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
	return &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": the bucket does not exist"}
}

func (s *Store) WriteIf(named repository.ObjectKey, from string, when repository.When) (repository.Wrote, error) {
	key := named.String()
	if err := s.writable(); err != nil {
		return repository.Conflict, err
	}
	only := storage.Conditions{DoesNotExist: true}
	if when != repository.Absent {
		// a tag that is no generation is one the object is not
		is, ok := generation(repository.TagOf(when))
		if !ok {
			return repository.Conflict, nil
		}
		only = storage.Conditions{GenerationMatch: is}
	}
	err := s.put(key, from, &only)
	if err == nil {
		return repository.Written, nil
	}
	var ours *orbital.Error
	if errors.As(err, &ours) {
		return repository.Conflict, ours
	}
	// The condition did not hold: 412. Under a condition that names a
	// generation, an object that has gone is 404.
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
	if err := s.object(key).Delete(context.Background()); err != nil {
		return s.failed(key, err)
	}
	return nil
}

func (s *Store) List(under repository.Prefix) ([]repository.Object, error) {
	prefix := under.String()
	objects := []repository.Object{}
	listed := s.client.Bucket(s.bucket).Objects(context.Background(), &storage.Query{Prefix: s.prefix + prefix})
	for {
		object, err := listed.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			if failure := s.failed(prefix, err); failure != nil {
				return nil, failure
			}
			break
		}
		text, ok := strings.CutPrefix(object.Name, s.prefix)
		if !ok {
			continue
		}
		// what the bucket has under a name that is no key is no object of
		// the store
		key, err := repository.ParseObjectKey(text)
		if err != nil {
			continue
		}
		objects = append(objects, repository.Object{Key: key, Size: uint64(max(object.Size, 0)), Modified: object.Updated})
	}
	slices.SortFunc(objects, func(a, b repository.Object) int { return strings.Compare(a.Key.String(), b.Key.String()) })
	return objects, nil
}

var _ repository.Store = (*Store)(nil)
