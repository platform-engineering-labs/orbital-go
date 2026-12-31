package repository_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/platform-engineering-labs/orbital-go/repository"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// serve serves a store on this machine, and returns the URL of its root.
func serve(t *testing.T, store *ostore.MemoryStore) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.URL.Path, "/repos/a.example/main/")
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var known *ostore.Tag
		if given := r.Header.Get("If-None-Match"); given != "" {
			tag := ostore.Tag(strings.Trim(given, `"`))
			known = &tag
		}
		var body bytes.Buffer
		got, tag, _ := store.ReadVersioned(context.Background(), k(key), known, &body)
		if got != ostore.Missing {
			w.Header().Set("ETag", `"`+string(tag)+`"`)
		}
		switch got {
		case ostore.Missing:
			w.WriteHeader(http.StatusNotFound)
		case ostore.Unchanged:
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("Content-Length", fmt.Sprint(body.Len()))
			w.Write(body.Bytes())
		}
	}))
	t.Cleanup(server.Close)
	return server.URL + "/repos/a.example/main"
}

func TestARepositoryIsRefreshedAndFetchedFromOverHTTP(t *testing.T) {
	w := newWorld(t)
	built := w.build("app@1.0.0", "linux-arm64")
	must[[]repository.Published](t)(w.repo().Publish([]string{built}, stable, 0))

	source := must[*ostore.HTTPSource](t)(ostore.NewHTTPSource(serve(t, w.store), ostore.HTTPAuth{}))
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
}
