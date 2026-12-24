package orbital_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/opki-go/ca"
	orbital "github.com/platform-engineering-labs/orbital-go"
)

func must[T any](t testing.TB) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

// publisher is a domain's hierarchy: a root, an issuer and a signer.
type publisher struct {
	domain    opki.Domain
	signerKey *opki.PrivateKey
	trust     *opki.DomainTrust
}

func newPublisher(t testing.TB, domain string, issued time.Time) *publisher {
	t.Helper()
	key := func() *opki.PrivateKey { return must[*opki.PrivateKey](t)(opki.GenerateKey(opki.Ed25519)) }
	rootKey, issuerKey, signerKey := key(), key(), key()
	at := func(name string) ca.Params { return ca.Params{Name: name, NotBefore: issued} }
	d := opki.MustParseDomain(domain)
	root := must[*opki.Certificate](t)(ca.Root(d, rootKey, at("root")))
	issuer := must[*opki.Certificate](t)(ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer")))
	signer := must[*opki.Certificate](t)(ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release")))
	return &publisher{
		domain:    d,
		signerKey: signerKey,
		trust: &opki.DomainTrust{
			Domain:    d,
			Authority: d,
			Roots:     []opki.KeyID{root.KeyID()},
			Certs:     []*opki.Certificate{root, issuer, signer},
			FetchedAt: issued.Add(47 * time.Hour),
			ExpiresAt: issued.Add(49 * time.Hour),
		},
	}
}

func manifestFor(t testing.TB, publisher string) *orbital.Manifest {
	t.Helper()
	version := must[orbital.Version](t)(orbital.ParseVersion("1.2.3_20261221T093000Z"))
	header := &orbital.Header{
		Name:      "formae",
		Version:   version,
		Publisher: opki.MustParseDomain(publisher),
		Arch:      orbital.Arm64,
		OS:        orbital.Darwin,
		Summary:   "Infrastructure as code",
	}
	actions := []orbital.Action{
		&orbital.File{Path: "bin/ops", Owner: "root", Group: "admin", Mode: 0o755, Digest: opki.DigestOf(nil)},
		&orbital.Dir{Path: "bin", Owner: "root", Group: "admin", Mode: 0o755},
	}
	return must[*orbital.Manifest](t)(orbital.NewManifest(header, actions))
}

func TestSignAndVerify(t *testing.T) {
	issued := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	signedAt, now := issued.Add(24*time.Hour), issued.Add(48*time.Hour)
	pel := newPublisher(t, "platform.engineering", issued)
	other := newPublisher(t, "other.example", issued)
	policy := opki.PolicyAt(now)

	manifest := manifestFor(t, "platform.engineering")
	if _, err := manifest.Verify(pel.trust, policy); !errors.Is(err, orbital.CodeNoSignature) {
		t.Fatalf("unsigned: got %v", err)
	}
	unsigned := string(manifest.SigningJSON())

	if err := manifest.Sign(pel.signerKey, signedAt); err != nil {
		t.Fatal(err)
	}
	verified, err := manifest.Verify(pel.trust, policy)
	if err != nil {
		t.Fatal(err)
	}
	if verified.Publisher != pel.domain || !verified.SignedAt.Equal(signedAt) {
		t.Errorf("verified as %v at %v", verified.Publisher, verified.SignedAt)
	}
	if got := string(manifest.SigningJSON()); got != unsigned {
		t.Errorf("signing changed what is signed:\n%s\n%s", got, unsigned)
	}

	// the header verifies on its own with the same signatures
	header := manifest.Header()
	if _, err := header.Verify(manifest.Signatures(), pel.trust, policy); err != nil {
		t.Errorf("the header alone: %v", err)
	}
	header.Summary = "Something else"
	if _, err := header.Verify(manifest.Signatures(), pel.trust, policy); !errors.Is(err, orbital.CodeNoValidSignature) {
		t.Errorf("a changed header: got %v", err)
	}

	// read back, it is the same manifest and still verifies
	again := must[*orbital.Manifest](t)(orbital.ParseManifest(manifest.JSON()))
	if string(again.JSON()) != string(manifest.JSON()) {
		t.Error("the manifest reads back differently")
	}
	if _, err := again.Verify(pel.trust, policy); err != nil {
		t.Errorf("read back: %v", err)
	}

	// signing again with the same key replaces the signature
	if err := manifest.Sign(pel.signerKey, signedAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := len(manifest.Signatures()); n != 1 {
		t.Fatalf("%d signatures after signing twice with one key", n)
	}
	// another key adds one, and the signatures stay in order of key id
	if err := manifest.Sign(other.signerKey, signedAt); err != nil {
		t.Fatal(err)
	}
	signatures := manifest.Signatures()
	if len(signatures) != 2 || signatures[0].KeyID().String() >= signatures[1].KeyID().String() {
		t.Fatalf("signatures out of order: %v", signatures)
	}
	if string(must[*orbital.Manifest](t)(orbital.ParseManifest(manifest.JSON())).JSON()) != string(manifest.JSON()) {
		t.Error("a manifest with two signatures reads back differently")
	}
	if _, err := manifest.Verify(pel.trust, policy); err != nil {
		t.Errorf("one of two signatures is the publisher's: %v", err)
	}

	// the other publisher's key does not make it the other publisher's package
	_, err = manifest.Verify(other.trust, policy)
	var failed *orbital.Error
	if !errors.As(err, &failed) || failed.Code != orbital.CodeNoValidSignature || len(failed.Failures) != 2 {
		t.Fatalf("against another publisher's trust: got %v", err)
	}
	for _, failure := range failed.Failures {
		if orbital.CodeOf(failure) != "trust-domain-mismatch" {
			t.Errorf("failed with %v", failure)
		}
	}
	if !strings.Contains(err.Error(), "no valid signature found: ") {
		t.Errorf("the message does not say why: %v", err)
	}
}

func TestManifestKeepsItsRules(t *testing.T) {
	manifest := manifestFor(t, "platform.engineering")
	// the actions were given out of order
	if path, _ := orbital.PathOf(manifest.Actions()[0]); path != "bin" {
		t.Errorf("first action is %s", path)
	}
	// what is handed out can be changed without changing the manifest
	before := string(manifest.JSON())
	manifest.Header().Summary = "changed"
	manifest.Header().Metadata["x"] = map[string]string{"y": "z"}
	manifest.Actions()[0].(*orbital.Dir).Path = "../etc"
	manifest.Contents()[1].(*orbital.File).Mode = 0o4755
	if string(manifest.JSON()) != before {
		t.Error("the manifest changed through what it handed out")
	}

	header := manifest.Header()
	for name, actions := range map[string][]orbital.Action{
		"a path outside the tree": {&orbital.Dir{Path: "../etc", Owner: "root", Group: "root", Mode: 0o755}},
		"a mode with more bits":   {&orbital.Dir{Path: "etc", Owner: "root", Group: "root", Mode: 0o10000}},
		"an empty owner":          {&orbital.Dir{Path: "etc", Group: "root", Mode: 0o755}},
		"an empty target":         {&orbital.SymLink{Path: "etc", Owner: "root", Group: "root"}},
		"a missing action":        {nil},
		"half a signature":        {&orbital.Signature{}},
	} {
		if _, err := orbital.NewManifest(header, actions); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	header.Version.BuildTime = orbital.BuildTime{}
	if _, err := orbital.NewManifest(header, nil); !errors.Is(err, orbital.CodeInvalidHeader) {
		t.Errorf("a version without a build time: got %v", err)
	}
}

func TestErrorsMatchByCode(t *testing.T) {
	_, err := orbital.ParseTreePath("../etc")
	if !errors.Is(err, orbital.CodeInvalidPath) || errors.Is(err, orbital.CodeInvalidName) {
		t.Errorf("got %v", err)
	}
	wrapped := fmt.Errorf("reading the manifest: %w", err)
	if orbital.CodeOf(wrapped) != "invalid-path" {
		t.Errorf("the code is lost when wrapped: %v", wrapped)
	}
	// a failure that is opki's has opki's code
	_, err = orbital.ParsePackageName("not a domain/x")
	if orbital.CodeOf(err) != "invalid-domain" || !errors.Is(err, opki.CodeInvalidDomain) {
		t.Errorf("got %v", err)
	}
}

func Example() {
	// what a person types, before the publisher of formae is known
	request, _ := orbital.ParseRequest("formae@1.2.3")
	_, hasPublisher := request.Reference.PackageName()
	fmt.Println(request.Operator(), hasPublisher)

	// the same once it is
	name, _ := orbital.ParsePackageName("platform.engineering/formae")
	requirement := request.Requirement(name)
	build, _ := orbital.ParseVersion("1.2.3_20261221T093000Z")
	later, _ := orbital.ParseVersion("1.2.4_20261221T093000Z")
	fmt.Println(requirement.IsMetBy(build), requirement.IsMetBy(later))

	// Output:
	// EQ false
	// true false
}

func TestAVersionIsReadInParts(t *testing.T) {
	built, ok := orbital.NewBuildTime(2026, 12, 21, 9, 30, 0)
	if !ok {
		t.Fatal("not a build time")
	}
	release := orbital.Version{Major: 1, Minor: 2, Patch: 3, PreRelease: "rc.1"}
	build := release
	build.BuildTime = built
	if release.IsBuild() || !build.IsBuild() || build.Release() != release {
		t.Errorf("%v %v", release, build)
	}
	// a build time is read in parts, and is the same time as a count of
	// seconds and as a moment
	if built.Year() != 2026 || built.Month() != 12 || built.Day() != 21 || built.Hour() != 9 || built.Minute() != 30 || built.Second() != 0 {
		t.Errorf("%v", built)
	}
	for _, seconds := range []int64{0, 951_782_400, 1_798_018_200, 253_402_300_799, -62_167_219_200} {
		at, ok := orbital.BuildTimeFromUnix(seconds)
		if !ok || at.Unix() != seconds {
			t.Errorf("%d: %v %d", seconds, at, at.Unix())
		}
	}
	if again, ok := orbital.BuildTimeOf(built.Time()); !ok || again != built {
		t.Errorf("%v", again)
	}
}
