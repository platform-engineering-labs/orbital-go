// Package s3store is a repository in an S3 bucket.
//
// Nothing about the bucket is configured: its region is asked of S3 each
// time, and there is no endpoint to set, so this is for AWS's S3 and not for
// other stores that speak its protocol.
//
// It is a package of its own so that a program that does not use S3 does not
// carry AWS's client.
package s3store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// Credentials is what a store in S3 is used with. The zero value is what the
// machine has: the environment, a profile, SSO or a role. With none at all, a
// repository is read as anybody may read it, and is not written.
type Credentials struct {
	profile string
	keys    *aws.Credentials
}

// Profile is a profile of AWS's configuration, by name.
func Profile(name string) Credentials { return Credentials{profile: name} }

// Keys is an access key, with a session token or "".
func Keys(accessKeyID, secretAccessKey, sessionToken string) Credentials {
	return Credentials{keys: &aws.Credentials{
		AccessKeyID: accessKeyID, SecretAccessKey: secretAccessKey, SessionToken: sessionToken,
	}}
}

// String does not write a secret out, whoever asks.
func (c Credentials) String() string {
	switch {
	case c.keys != nil:
		return "Keys(redacted)"
	case c.profile != "":
		return fmt.Sprintf("Profile(%q)", c.profile)
	}
	return "Ambient"
}

// GoString is what %#v writes, which is no more than String does.
func (c Credentials) GoString() string { return c.String() }

const (
	// partSize is the size of a part of an archive that is written in parts,
	// which one larger than this is.
	partSize = 32 << 20
	// changes: metadata is asked for again each time by whatever serves a
	// bucket.
	changes = "no-cache"
	// neverChanges: an archive never changes, since its version and build
	// time are in its name.
	neverChanges = "public, max-age=31536000, immutable"
)

// Store is a repository in a bucket.
type Store struct {
	client *s3.Client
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

// regionOf asks S3 which region a bucket is in, which it says to anybody.
func regionOf(ctx context.Context, bucket string) (string, error) {
	client := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://s3.amazonaws.com/"+bucket, nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("names a bucket whose region could not be determined: %w", err)
	}
	response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return "", errors.New("names a bucket that does not exist")
	}
	region := response.Header.Get("x-amz-bucket-region")
	if region == "" {
		return "", errors.New("names a bucket whose region S3 did not report")
	}
	return region, nil
}

// New returns the repository whose root is at url: s3://bucket/path.
//
// It fails with [orbital.CodeInvalidRepository] unless the URL is s3://, a
// bucket and a path, with no user, query or fragment, and if there is no such
// bucket; and with [orbital.CodeAccessDenied] if the machine has credentials
// that cannot be used: ones that have run out are not taken for none.
func New(ctx context.Context, url string, given Credentials) (*Store, error) {
	// what is said of a URL is said without the user in it, which may be a
	// secret: the user is what is before an @ in what names the host, and an
	// @ in the path is part of the path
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
	rest, ok := strings.CutPrefix(url, "s3://")
	if !ok {
		return bad("is not an s3 URL")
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
	region, err := regionOf(ctx, bucket)
	if err != nil {
		return bad(err.Error())
	}

	options := []func(*config.LoadOptions) error{config.WithRegion(region)}
	switch {
	case given.keys != nil:
		keys := *given.keys
		options = append(options, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(keys.AccessKeyID, keys.SecretAccessKey, keys.SessionToken)))
	case given.profile != "":
		options = append(options, config.WithSharedConfigProfile(given.profile))
	}
	denied := func(err error) (*Store, error) {
		return nil, errorf(orbital.CodeAccessDenied, "access denied: %s: %v", url, err)
	}
	loaded, err := config.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return denied(err)
	}
	// Credentials are asked for now, so that having none is known, and
	// having ones that cannot be used is said and not taken for none.
	anonymous := false
	if _, err := loaded.Credentials.Retrieve(ctx); err != nil {
		if given.keys != nil || given.profile != "" || !noneAtAll(err) {
			return denied(err)
		}
		anonymous = true
		loaded.Credentials = aws.AnonymousCredentials{}
	}
	return &Store{client: s3.NewFromConfig(loaded), bucket: bucket, prefix: prefix, anonymous: anonymous}, nil
}

// noneAtAll reports whether asking for credentials failed because the
// machine has none: nothing in the environment or in a profile, so that the
// last place that is asked, the instance's own role, is the one that said no.
// Credentials that are there and cannot be used fail before that is asked.
func noneAtAll(err error) bool {
	text := err.Error()
	return strings.Contains(text, "no EC2 IMDS role found") || strings.Contains(text, "ec2imds") ||
		strings.Contains(text, "EC2 IMDS")
}

func (s *Store) key(key string) *string { return aws.String(s.prefix + key) }

func (s *Store) at(key string) string { return "s3://" + s.bucket + "/" + s.prefix + key }

// status returns the status a failed request was answered with, or 0.
func status(err error) int {
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		return response.HTTPStatusCode()
	}
	return 0
}

// failed says what a request that failed is, where nil is an object that is
// not there.
func (s *Store) failed(key string, err error) error {
	switch code := status(err); {
	case code == http.StatusNotFound:
		return nil
	// S3 says this of an object that is not there, to one who may not list
	// the bucket.
	case code == http.StatusForbidden && s.anonymous:
		return nil
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return errorf(orbital.CodeAccessDenied, "access denied: %s", s.at(key))
	}
	return &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": " + err.Error(), Err: err}
}

func (s *Store) writable() error {
	if s.anonymous {
		return errorf(orbital.CodeAccessDenied, "access denied: s3://%s: no credentials available for writing", s.bucket)
	}
	return nil
}

func cacheControl(key string) *string {
	if strings.HasSuffix(key, ".opkg") {
		return aws.String(neverChanges)
	}
	return aws.String(changes)
}

func (s *Store) Read(named repository.ObjectKey, to io.Writer) (bool, error) {
	got, _, err := s.ReadVersioned(named, nil, to)
	return got != repository.Missing, err
}

func (s *Store) ReadVersioned(named repository.ObjectKey, known *repository.Tag, to io.Writer) (repository.Got, repository.Tag, error) {
	key := named.String()
	input := &s3.GetObjectInput{Bucket: &s.bucket, Key: s.key(key)}
	if known != nil {
		input.IfNoneMatch = aws.String(string(*known))
	}
	found, err := s.client.GetObject(context.Background(), input)
	if err != nil {
		if status(err) == http.StatusNotModified {
			return repository.Unchanged, *known, nil
		}
		return repository.Missing, "", s.failed(key, err)
	}
	defer found.Body.Close()
	if _, err := io.Copy(to, found.Body); err != nil {
		return repository.Missing, "", &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": " + err.Error(), Err: err}
	}
	return repository.Found, repository.Tag(aws.ToString(found.ETag)), nil
}

func (s *Store) Size(named repository.ObjectKey) (repository.Size, error) {
	key := named.String()
	found, err := s.client.HeadObject(context.Background(), &s3.HeadObjectInput{Bucket: &s.bucket, Key: s.key(key)})
	if err != nil {
		return repository.Size{}, s.failed(key, err)
	}
	if found.ContentLength == nil || *found.ContentLength < 0 {
		return repository.Size{State: repository.SizeUnknown}, nil
	}
	return repository.Size{State: repository.SizeKnown, Bytes: uint64(*found.ContentLength)}, nil
}

func (s *Store) Write(named repository.ObjectKey, from string) error {
	key := named.String()
	if err := s.writable(); err != nil {
		return err
	}
	file, err := os.Open(from)
	if err != nil {
		return &orbital.Error{Code: orbital.CodeIO, Message: from + ": " + err.Error(), Err: err}
	}
	defer file.Close()
	// A file larger than a part is written in parts, and what was sent of it
	// is aborted if that fails.
	uploader := manager.NewUploader(s.client, func(u *manager.Uploader) { u.PartSize = partSize })
	_, err = uploader.Upload(context.Background(), &s3.PutObjectInput{
		Bucket: &s.bucket, Key: s.key(key), Body: file, CacheControl: cacheControl(key),
	})
	if err != nil {
		if failure := s.failed(key, err); failure != nil {
			return failure
		}
		return &orbital.Error{Code: orbital.CodeIO, Message: s.at(key) + ": the bucket does not exist"}
	}
	return nil
}

func (s *Store) WriteIf(named repository.ObjectKey, from string, when repository.When) (repository.Wrote, error) {
	key := named.String()
	if err := s.writable(); err != nil {
		return repository.Conflict, err
	}
	file, err := os.Open(from)
	if err != nil {
		return repository.Conflict, &orbital.Error{Code: orbital.CodeIO, Message: from + ": " + err.Error(), Err: err}
	}
	defer file.Close()
	input := &s3.PutObjectInput{Bucket: &s.bucket, Key: s.key(key), Body: file, CacheControl: cacheControl(key)}
	if when == repository.Absent {
		input.IfNoneMatch = aws.String("*")
	} else {
		input.IfMatch = aws.String(string(repository.TagOf(when)))
	}
	if _, err := s.client.PutObject(context.Background(), input); err != nil {
		// The condition did not hold: 412. Or another write of the object
		// was under way, 409, which comes to the same. Under a condition
		// that names a version, an object that has gone is 404.
		switch status(err) {
		case http.StatusNotFound, http.StatusConflict, http.StatusPreconditionFailed:
			return repository.Conflict, nil
		}
		return repository.Conflict, s.failed(key, err)
	}
	return repository.Written, nil
}

func (s *Store) Delete(named repository.ObjectKey) error {
	key := named.String()
	if err := s.writable(); err != nil {
		return err
	}
	_, err := s.client.DeleteObject(context.Background(), &s3.DeleteObjectInput{Bucket: &s.bucket, Key: s.key(key)})
	if err != nil {
		return s.failed(key, err)
	}
	return nil
}

func (s *Store) List(under repository.Prefix) ([]repository.Object, error) {
	prefix := under.String()
	objects := []repository.Object{}
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: s.key(prefix)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(context.Background())
		if err != nil {
			if failure := s.failed(prefix, err); failure != nil {
				return nil, failure
			}
			break
		}
		for _, object := range page.Contents {
			text, ok := strings.CutPrefix(aws.ToString(object.Key), s.prefix)
			if !ok {
				continue
			}
			// what the bucket has under a name that is no key is no object
			// of the store
			key, err := repository.ParseObjectKey(text)
			if err != nil {
				continue
			}
			objects = append(objects, repository.Object{
				Key: key, Size: uint64(max(aws.ToInt64(object.Size), 0)), Modified: aws.ToTime(object.LastModified),
			})
		}
	}
	slices.SortFunc(objects, func(a, b repository.Object) int { return strings.Compare(a.Key.String(), b.Key.String()) })
	return objects, nil
}

var _ repository.Store = (*Store)(nil)
