package repository_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// rules is how the test server answers.
type rules struct {
	// auth is the Authorization header a request must have.
	auth string
	// forbiddenWhenMissing answers 403 and not 404 for what is not there, as
	// a bucket does.
	forbiddenWhenMissing bool
	// noTags sends no ETag.
	noTags bool
}

// serve serves a store on this machine, and returns the URL of its root.
func serve(t *testing.T, store *repository.MemoryStore, rules rules) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if given := r.Header.Get("Authorization"); rules.auth != "" && given != rules.auth {
			status := http.StatusUnauthorized
			if given != "" {
				status = http.StatusForbidden
			}
			w.WriteHeader(status)
			return
		}
		key, ok := strings.CutPrefix(r.URL.Path, "/repos/a.example/main/")
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var known *repository.Tag
		if given := r.Header.Get("If-None-Match"); given != "" {
			tag := repository.Tag(strings.Trim(given, `"`))
			known = &tag
		}
		var body bytes.Buffer
		got, tag, _ := store.ReadVersioned(k(key), known, &body)
		if !rules.noTags && got != repository.Missing {
			w.Header().Set("ETag", `"`+string(tag)+`"`)
		}
		switch {
		case got == repository.Missing && rules.forbiddenWhenMissing:
			w.WriteHeader(http.StatusForbidden)
		case got == repository.Missing:
			w.WriteHeader(http.StatusNotFound)
		case got == repository.Unchanged:
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("Content-Length", fmt.Sprint(body.Len()))
			w.Write(body.Bytes())
		}
	}))
	t.Cleanup(server.Close)
	return server.URL + "/repos/a.example/main"
}

func storeWith(t *testing.T, objects map[string]string) *repository.MemoryStore {
	store := repository.NewMemoryStore()
	path := filepath.Join(t.TempDir(), "object")
	for key, contents := range objects {
		os.WriteFile(path, []byte(contents), 0o644)
		if err := store.Write(k(key), path); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func TestObjectsAreReadOverHTTPAndOnlyWhenTheyHaveChanged(t *testing.T) {
	big := strings.Repeat("7", 3<<20)
	store := storeWith(t, map[string]string{".ops": "", "linux-arm64/metadata.db.zst": "first", "a/big": big})
	source := must[*repository.HTTPSource](t)(repository.NewHTTPSource(serve(t, store, rules{}), repository.HTTPAuth{}))

	var out bytes.Buffer
	if found, err := source.Read(k("a/big"), &out); !found || err != nil || out.String() != big {
		t.Errorf("a large object: %v %v", found, err)
	}
	if found, _ := source.Read(k("a/none"), &out); found {
		t.Error("read what is not there")
	}
	if size, _ := source.Size(k(".ops")); size != (repository.Size{State: repository.SizeKnown, Bytes: 0}) {
		t.Errorf("the marker: %+v", size)
	}
	if size, _ := source.Size(k("a/big")); size != (repository.Size{State: repository.SizeKnown, Bytes: 3 << 20}) {
		t.Errorf("a large object's size: %+v", size)
	}
	if size, _ := source.Size(k("a/none")); size.State != repository.SizeMissing {
		t.Error("the size of what is not there")
	}

	out.Reset()
	got, tag, err := source.ReadVersioned(k("linux-arm64/metadata.db.zst"), nil, &out)
	if got != repository.Found || err != nil || out.String() != "first" {
		t.Fatalf("get: %v %v", got, err)
	}
	out.Reset()
	if got, _, _ := source.ReadVersioned(k("linux-arm64/metadata.db.zst"), &tag, &out); got != repository.Unchanged || out.Len() != 0 {
		t.Errorf("get what is known: %v", got)
	}
	path := filepath.Join(t.TempDir(), "second")
	os.WriteFile(path, []byte("second"), 0o644)
	store.Write(k("linux-arm64/metadata.db.zst"), path)
	if got, newer, _ := source.ReadVersioned(k("linux-arm64/metadata.db.zst"), &tag, &out); got != repository.Found || newer == tag || out.String() != "second" {
		t.Errorf("get what has changed: %v %q", got, out.String())
	}
	if got, _, _ := source.ReadVersioned(k("a/none"), &tag, &out); got != repository.Missing {
		t.Errorf("get what is not there: %v", got)
	}

	// a server without tags is read each time
	untagged := must[*repository.HTTPSource](t)(repository.NewHTTPSource(serve(t, store, rules{noTags: true}), repository.HTTPAuth{}))
	if got, tag, _ := untagged.ReadVersioned(k("linux-arm64/metadata.db.zst"), nil, &out); got != repository.Found || tag != "" {
		t.Errorf("no tag: %v %q", got, tag)
	}
}

func TestAReaderSaysWhoItIs(t *testing.T) {
	store := storeWith(t, map[string]string{".ops": "", "a/one": "one"})
	url := serve(t, store, rules{auth: "Basic cmVhZGVyOnNlY3JldA=="}) // reader:secret
	read := func(url string, auth repository.HTTPAuth, key string) string {
		source := must[*repository.HTTPSource](t)(repository.NewHTTPSource(url, auth))
		var out bytes.Buffer
		found, err := source.Read(k(key), &out)
		if err != nil {
			return code(err)
		}
		return fmt.Sprint(found, " ", out.String())
	}
	cases := []struct{ got, want string }{
		{read(url, repository.BasicAuth("reader", "secret"), "a/one"), "true one"},
		{read(url, repository.BasicAuth("reader", "secret"), "a/none"), "false "},
		{read(url, repository.BasicAuth("reader", "guess"), "a/one"), "access-denied"},
		{read(url, repository.HTTPAuth{}, "a/one"), "access-denied"},
		{read(serve(t, store, rules{auth: "Bearer t0ken"}), repository.BearerAuth("t0ken"), "a/one"), "true one"},
		// what a bucket forbids is not there, to a reader that has not said who it is
		{read(serve(t, store, rules{forbiddenWhenMissing: true}), repository.HTTPAuth{}, "a/none"), "false "},
		{read(serve(t, store, rules{forbiddenWhenMissing: true}), repository.BearerAuth("t"), "a/none"), "access-denied"},
	}
	for index, c := range cases {
		if c.got != c.want {
			t.Errorf("%d: got %q, want %q", index, c.got, c.want)
		}
	}
	// a secret is not written out
	shown := fmt.Sprintf("%v %+v %#v %s", repository.BasicAuth("reader", "secret"), repository.BearerAuth("t0ken"),
		repository.BearerAuth("t0ken"), repository.BasicAuth("reader", "secret"))
	if strings.Contains(shown, "secret") || strings.Contains(shown, "t0ken") || strings.Contains(shown, "cmVh") {
		t.Error(shown)
	}
}

func TestAURLIsHTTPSAndHoldsNoSecret(t *testing.T) {
	for _, url := range []string{"https://hub.example/repos/a.example/main", "https://hub.example:8443/r/", "http://localhost:8080/r", "http://[::1]:8080/r"} {
		if _, err := repository.NewHTTPSource(url, repository.HTTPAuth{}); err != nil {
			t.Errorf("%s: %v", url, err)
		}
	}
	for _, url := range []string{
		"http://hub.example/repos/a.example/main", "https://user:password@hub.example/r", "https://token@hub.example/r",
		"https://hub.example/r?region=x", "https://hub.example/r#stable", "https:///r", "s3://bucket/r", "hub.example/r",
		"https://hub.example/a b",
	} {
		_, err := repository.NewHTTPSource(url, repository.HTTPAuth{})
		if code(err) != "invalid-repository" || strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "token") {
			t.Errorf("%s: %v", url, err)
		}
	}
	// nothing is listening
	source := must[*repository.HTTPSource](t)(repository.NewHTTPSource("http://127.0.0.1:9/r", repository.HTTPAuth{}))
	if _, err := source.Read(k("a"), &bytes.Buffer{}); code(err) != "io" {
		t.Errorf("nothing listening: %v", err)
	}
}

func TestARepositoryIsRefreshedAndFetchedFromOverHTTP(t *testing.T) {
	w := newWorld(t)
	built := w.build("app@1.0.0", "linux-arm64")
	must[[]repository.Published](t)(w.repo().Publish([]string{built}, stable, 0))

	source := must[*repository.HTTPSource](t)(repository.NewHTTPSource(serve(t, w.store, rules{}), repository.HTTPAuth{}))
	reader := repositoryIn(source)
	if found, err := reader.Exists(); !found || err != nil {
		t.Fatalf("exists: %v %v", found, err)
	}
	linux := platformOf("linux-arm64")
	kept := filepath.Join(w.dir, "over-http", "linux-arm64.db")
	refreshed := must[*repository.PlatformRefresh](t)(reader.Refresh(linux, kept, w.trust, policy()))
	if refreshed.State != repository.RefreshChanged || len(refreshed.Unverified) != 0 {
		t.Errorf("refreshed: %+v", refreshed)
	}
	if again := must[*repository.PlatformRefresh](t)(reader.Refresh(linux, kept, w.trust, policy())); again.State != repository.RefreshUnchanged {
		t.Errorf("refreshed again: %v", again.State)
	}
	absent := must[*repository.PlatformRefresh](t)(reader.Refresh(platformOf("darwin-arm64"), kept+".darwin", w.trust, policy()))
	if absent.State != repository.RefreshAbsent {
		t.Errorf("a platform with nothing: %v", absent.State)
	}
	metadata := must[*repository.Metadata](t)(repository.OpenMetadataReadOnly(kept))
	defer metadata.Close()
	entries := must[[]repository.Entry](t)(metadata.Entries(stable))
	fetched := must[string](t)(reader.Fetch(entries[0], filepath.Join(w.dir, "packages")))
	if !bytes.Equal(must[[]byte](t)(os.ReadFile(fetched)), must[[]byte](t)(os.ReadFile(built))) {
		t.Error("what was fetched is not what was published")
	}
	// what is only read is not written
	_, err := reader.Publish([]string{built}, stable, 0)
	equal(t, "publishing over HTTP", []string{code(err)}, []string{"access-denied"})
	var _ orbital.Code
}
