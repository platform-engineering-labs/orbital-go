package repository

import (
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
	// A server is who the machine's certificates say it is. This is the list
	// that is used on a machine that has none, such as a bare container, and
	// only there: Go asks it of nothing else.
	_ "golang.org/x/crypto/x509roots/fallback"
)

// HTTPAuth is what a reader says who it is with: nothing, [BasicAuth] or
// [BearerAuth].
type HTTPAuth struct {
	header string
	kind   string
}

// BasicAuth is a name and a password.
func BasicAuth(username, password string) HTTPAuth {
	encoded := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	return HTTPAuth{header: "Basic " + encoded, kind: "Basic"}
}

// BearerAuth is a token.
func BearerAuth(token string) HTTPAuth {
	return HTTPAuth{header: "Bearer " + token, kind: "Bearer"}
}

// String does not write a secret out, whoever asks.
func (a HTTPAuth) String() string {
	if a.kind == "" {
		return "None"
	}
	return a.kind + "(redacted)"
}

// GoString is what %#v writes, which is no more than String does.
func (a HTTPAuth) GoString() string { return a.String() }

// HTTPSource is a repository that is read over HTTPS.
//
// This is how what is public is read: a repository that is published to a
// bucket or a directory, and served by whatever serves it. Nothing is written
// this way.
type HTTPSource struct {
	// root is the repository's root, without a / at its end.
	root   string
	auth   HTTPAuth
	client *http.Client
}

// NewHTTPSource returns the repository whose root is at url.
//
// It fails with [orbital.CodeInvalidRepository] unless the URL is https://, a
// host and a path, with no user, query or fragment: a secret is not in a URL,
// and a repository's objects are under its path. http:// is taken for this
// machine alone, localhost and the loopback addresses, where there is nobody
// between to listen.
func NewHTTPSource(url string, auth HTTPAuth) (*HTTPSource, error) {
	shown := url
	scheme, rest, found := strings.Cut(url, "://")
	authority := rest
	if at := strings.Index(rest, "/"); at >= 0 {
		authority = rest[:at]
	}
	// what is said of a URL is said without the user in it, which may be a
	// secret
	if at := strings.LastIndex(authority, "@"); found && at >= 0 {
		shown = scheme + "://" + rest[at+1:]
	}
	bad := func(why string) (*HTTPSource, error) {
		return nil, errorf(orbital.CodeInvalidRepository, "invalid repository: %q %s", shown, why)
	}
	switch {
	case !found:
		return bad("is not a URL")
	case authority == "":
		return bad("has no host")
	case strings.Contains(authority, "@"):
		return bad("contains user information: credentials cannot be given in a URL")
	case strings.ContainsAny(rest, "?#"):
		return bad("must not contain a query or fragment")
	case hasSpace(url):
		return bad("must not contain spaces or control characters")
	}
	switch scheme {
	case "https":
	case "http":
		if !isLoopback(hostOf(authority)) {
			return bad("must use https: http is allowed only for localhost")
		}
	default:
		return bad("is not an https URL")
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		// a repository's objects are fetched as they are
		DisableCompression: true,
	}
	return &HTTPSource{
		root:   strings.TrimRight(url, "/"),
		auth:   auth,
		client: &http.Client{Transport: transport},
	}, nil
}

// ask asks for the object under key. The response is nil if there is none.
// The caller closes its body.
func (s *HTTPSource) ask(method, key string, known *Tag) (*http.Response, error) {
	url := s.root + "/" + key
	failed := func(why string) error {
		return &orbital.Error{Code: orbital.CodeIO, Message: url + ": " + why}
	}
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		return nil, failed(err.Error())
	}
	request.Header.Set("User-Agent", "orbital-go")
	if s.auth.header != "" {
		// Go does not send this on to another host that a server redirects
		// to.
		request.Header.Set("Authorization", s.auth.header)
	}
	if known != nil {
		request.Header.Set("If-None-Match", string(*known))
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, failed(err.Error())
	}
	switch response.StatusCode {
	case http.StatusOK, http.StatusNotModified:
		return response, nil
	}
	response.Body.Close()
	switch {
	case response.StatusCode == http.StatusNotFound, response.StatusCode == http.StatusGone:
		return nil, nil
	// What serves a bucket says this of an object that is not there, to a
	// reader that may not list it.
	case response.StatusCode == http.StatusForbidden && s.auth.header == "":
		return nil, nil
	case response.StatusCode == http.StatusUnauthorized, response.StatusCode == http.StatusForbidden:
		return nil, errorf(orbital.CodeAccessDenied, "access denied: %s: %s", url, response.Status)
	}
	return nil, failed(response.Status)
}

func (s *HTTPSource) Read(named ObjectKey, to io.Writer) (bool, error) {
	got, _, err := s.ReadVersioned(named, nil, to)
	return got != Missing, err
}

func (s *HTTPSource) ReadVersioned(named ObjectKey, known *Tag, to io.Writer) (Got, Tag, error) {
	key := named.String()
	response, err := s.ask(http.MethodGet, key, known)
	if err != nil || response == nil {
		return Missing, "", err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		return Unchanged, *known, nil
	}
	// Without a tag there is no telling one version from the next, and the
	// object is fetched each time.
	tag := Tag(response.Header.Get("ETag"))
	if _, err := io.Copy(to, response.Body); err != nil {
		return Missing, "", &orbital.Error{Code: orbital.CodeIO, Message: s.root + "/" + key + ": " + err.Error(), Err: err}
	}
	return Found, tag, nil
}

func (s *HTTPSource) Size(named ObjectKey) (Size, error) {
	key := named.String()
	response, err := s.ask(http.MethodHead, key, nil)
	if err != nil || response == nil {
		return Size{}, err
	}
	response.Body.Close()
	size, err := strconv.ParseUint(response.Header.Get("Content-Length"), 10, 64)
	if err != nil {
		// it is there, and how big it is is not said
		return Size{State: SizeUnknown}, nil
	}
	return Size{State: SizeKnown, Bytes: size}, nil
}

var _ Source = (*HTTPSource)(nil)
