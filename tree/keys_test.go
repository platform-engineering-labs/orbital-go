package tree_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/tree"
	"github.com/platform-engineering-labs/pelz-go/vectortest"
)

// The vectors are shared with the Rust implementation, which generates them.
// They use the keys and certificates in testdata/vectors/keys, which were
// made once and are for nothing but this.

const keyFixtures = "../testdata/vectors/keys"

type keyStep struct {
	Op          string  `json:"op"`
	Certificate *string `json:"certificate"`
	Key         *string `json:"key"`
	Replace     bool    `json:"replace"`
	Publisher   *string `json:"publisher"`
}

type keyInfo struct {
	Publisher string `json:"publisher"`
	KeyID     string `json:"key_id"`
	Algorithm string `json:"algorithm"`
	Name      string `json:"name"`
	NotBefore string `json:"not_before"`
	NotAfter  string `json:"not_after"`
}

type keyCase struct {
	Name   string    `json:"name"`
	Steps  []keyStep `json:"steps"`
	Expect struct {
		Steps []string  `json:"steps"`
		Keys  []keyInfo `json:"keys"`
	} `json:"expect"`
}

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(keyFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (s keyStep) run(t *testing.T, store *tree.KeyStore) (string, error) {
	switch s.Op {
	case "import":
		certificate, err := opki.ParseCertificatePEM(fixture(t, *s.Certificate))
		if err != nil {
			return "", err
		}
		key, err := opki.ParsePrivateKeyPEM(fixture(t, *s.Key))
		if err != nil {
			return "", err
		}
		info, err := store.Import(certificate, key, tree.Existing(s.Replace))
		if err != nil {
			return "", err
		}
		return "ok " + info.KeyID.String(), nil
	case "get":
		stored, err := store.Get(opki.MustParseDomain(*s.Publisher))
		if err != nil {
			return "", err
		}
		if stored == nil {
			return "none", nil
		}
		return "ok " + stored.Certificate.KeyID().String(), nil
	case "remove":
		return "ok", store.Remove(opki.MustParseDomain(*s.Publisher))
	}
	t.Fatalf("unknown step %s", s.Op)
	return "", nil
}

func TestKeysVectors(t *testing.T) {
	vectortest.Run(t, "../testdata/vectors/keys.json", 8,
		func(c keyCase) string { return c.Name },
		func(t *testing.T, c keyCase) {
			user := filepath.Join(t.TempDir(), "orbital")
			store, err := tree.OpenOrCreateKeyStore(user)
			if err != nil {
				t.Fatal(err)
			}
			var steps []string
			for _, step := range c.Steps {
				gave, err := step.run(t, store)
				if err != nil {
					if gave = orbital.CodeOf(err); gave == "" {
						t.Fatalf("an error with no code: %v", err)
					}
				}
				steps = append(steps, gave)
			}
			if !slices.Equal(steps, c.Expect.Steps) {
				t.Errorf("steps: got %q, want %q", steps, c.Expect.Steps)
			}
			// what is listed is what the file holds once it is closed
			store.Close()
			store, err = tree.OpenKeyStore(user)
			if err != nil || store == nil {
				t.Fatalf("opened again: %v", err)
			}
			defer store.Close()
			listed, err := store.List()
			if err != nil {
				t.Fatal(err)
			}
			got := []keyInfo{}
			for _, info := range listed {
				got = append(got, keyInfo{
					Publisher: info.Publisher.String(), KeyID: info.KeyID.String(), Algorithm: string(info.Algorithm),
					Name: info.Name, NotBefore: info.NotBefore.Format(time.RFC3339), NotAfter: info.NotAfter.Format(time.RFC3339),
				})
			}
			if !slices.Equal(got, c.Expect.Keys) {
				t.Errorf("keys: got %+v, want %+v", got, c.Expect.Keys)
			}
		})
}

func TestAKeyStoreThatOthersCanReadIsNotUsed(t *testing.T) {
	user := filepath.Join(t.TempDir(), "orbital")
	code := func() string {
		store, err := tree.OpenKeyStore(user)
		switch {
		case err != nil:
			return orbital.CodeOf(err)
		case store == nil:
			return "none"
		}
		store.Close()
		return "ok"
	}
	if got := code(); got != "none" {
		t.Errorf("where there is none: %s", got)
	}
	store, err := tree.OpenOrCreateKeyStore(user)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	file := filepath.Join(user, tree.KeysFile)
	mode := func(path string) os.FileMode {
		info, _ := os.Stat(path)
		return info.Mode().Perm()
	}
	if mode(user) != 0o700 || mode(file) != 0o600 {
		t.Errorf("made as %v and %v", mode(user), mode(file))
	}
	if got := code(); got != "ok" {
		t.Errorf("the user's alone: %s", got)
	}
	for _, open := range []os.FileMode{0o640, 0o604, 0o660} {
		os.Chmod(file, open)
		if got := code(); got != "invalid-key" {
			t.Errorf("the file as %04o: %s", open, got)
		}
	}
	os.Chmod(file, 0o600)
	for _, open := range []os.FileMode{0o750, 0o705, 0o770} {
		os.Chmod(user, open)
		if got := code(); got != "invalid-key" {
			t.Errorf("the directory as %04o: %s", open, got)
		}
	}
	os.Chmod(user, 0o700)
	// a file that is not a key store is not taken for one
	os.WriteFile(file, []byte("not a database, and long enough to be read as one"), 0o600)
	if got := code(); got != "invalid-key" {
		t.Errorf("what is not a database: %s", got)
	}
}

func TestAStoredKeyIsNotWrittenOut(t *testing.T) {
	store, err := tree.OpenOrCreateKeyStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	certificate, _ := opki.ParseCertificatePEM(fixture(t, "a-signer.cert.pem"))
	pem := fixture(t, "a-signer.key.pem")
	key, _ := opki.ParsePrivateKeyPEM(pem)
	if _, err := store.Import(certificate, key, tree.KeepExisting); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Get(opki.MustParseDomain("a.example"))
	if err != nil || stored == nil || !certificate.MatchesKey(stored.Key) {
		t.Fatalf("stored: %v %v", stored, err)
	}
	secret := strings.Split(string(pem), "\n")[1]
	if shown := fmt.Sprintf("%v %+v %#v %s", stored, *stored, *stored, stored); strings.Contains(shown, secret) || strings.Contains(shown, "0x") {
		t.Error(shown)
	}
}
