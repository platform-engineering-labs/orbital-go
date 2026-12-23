package tree_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// A key store and a registry that the Rust implementation reads, and ones it
// wrote that are read here and added to. Run by hand, and by the Interop
// workflow, with a directory the two share, after the Rust side has written
// its own:
//
//	ORBITAL_INTEROP=/tmp/x go test ./tree/ -run Interop

func TestInterop(t *testing.T) {
	shared := os.Getenv("ORBITAL_INTEROP")
	if shared == "" {
		t.Skip("ORBITAL_INTEROP names no directory")
	}
	// apart from what the repositories' test of the same kind writes
	shared = filepath.Join(shared, "keys")
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pair := func(name string) (*opki.Certificate, *opki.PrivateKey) {
		certificate, err := opki.ParseCertificatePEM(fixture(t, name+".cert.pem"))
		fatal(err)
		key, err := opki.ParsePrivateKeyPEM(fixture(t, name+".key.pem"))
		fatal(err)
		return certificate, key
	}
	names := func(store *tree.KeyStore) []string {
		listed, err := store.List()
		fatal(err)
		var names []string
		for _, info := range listed {
			names = append(names, info.Publisher.String()+" "+info.Name)
		}
		return names
	}

	// what Rust wrote, read and then added to
	user := filepath.Join(shared, "rust", "user")
	store, err := tree.OpenKeyStore(user)
	if err != nil || store == nil {
		t.Fatalf("the store Rust wrote: %v", err)
	}
	if got := names(store); !slices.Equal(got, []string{"a.example release", "b.example release"}) {
		t.Errorf("the keys Rust wrote: %q", got)
	}
	stored, err := store.Get(opki.MustParseDomain("a.example"))
	if err != nil || stored == nil || !stored.Certificate.MatchesKey(stored.Key) {
		t.Errorf("a key Rust wrote: %v", err)
	}
	certificate, key := pair("a-second")
	_, err = store.Import(certificate, key, tree.ReplaceExisting)
	fatal(err)
	fatal(store.Close())

	registry, err := tree.OpenRegistry(user)
	if err != nil || registry == nil {
		t.Fatalf("the registry Rust wrote: %v", err)
	}
	current, err := registry.Current()
	if err != nil || current == nil || current.Name != "work" {
		t.Errorf("the current tree Rust wrote: %v %v", current, err)
	}
	other := filepath.Join(shared, "rust", "other")
	fatal(os.MkdirAll(filepath.Join(other, tree.DataDir), 0o755))
	fatal(os.WriteFile(filepath.Join(other, tree.DataDir, tree.TreeFile), nil, 0o644))
	fatal(registry.Add(orbital.Name("other"), other))
	fatal(registry.Switch(orbital.Name("other")))
	fatal(registry.Close())

	// the same, written here
	fatal(os.RemoveAll(filepath.Join(shared, "go")))
	user = filepath.Join(shared, "go", "user")
	store, err = tree.OpenOrCreateKeyStore(user)
	fatal(err)
	for _, name := range []string{"b-signer", "a-signer"} {
		certificate, key := pair(name)
		_, err := store.Import(certificate, key, tree.KeepExisting)
		fatal(err)
	}
	fatal(store.Close())
	work := filepath.Join(shared, "go", "tree")
	fatal(os.MkdirAll(filepath.Join(work, tree.DataDir), 0o755))
	fatal(os.WriteFile(filepath.Join(work, tree.DataDir, tree.TreeFile), nil, 0o644))
	registry, err = tree.OpenOrCreateRegistry(user)
	fatal(err)
	fatal(registry.Add(orbital.Name("work"), work))
	fatal(registry.Switch(orbital.Name("work")))
	fatal(registry.Close())
}
