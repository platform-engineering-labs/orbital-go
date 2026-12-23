package repository_test

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	opki "github.com/platform-engineering-labs/opki-go"
	"github.com/platform-engineering-labs/opki-go/ca"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// now is when the tests are run, as far as verifying goes.
var now = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

func policy() opki.VerifyPolicy { return opki.PolicyAt(now) }

func must[T any](t testing.TB) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

func code(err error) string {
	if err == nil {
		return "ok"
	}
	return orbital.CodeOf(err)
}

// signer returns a key that signs for a.example, and the trust that says so.
func signer(t testing.TB) (*opki.PrivateKey, *opki.DomainTrust) {
	t.Helper()
	key := func() *opki.PrivateKey { return must[*opki.PrivateKey](t)(opki.GenerateKey(opki.Ed25519)) }
	rootKey, issuerKey, signerKey := key(), key(), key()
	at := func(name string) ca.Params { return ca.Params{Name: name, NotBefore: now.Add(-72 * time.Hour)} }
	domain := opki.MustParseDomain("a.example")
	root := must[*opki.Certificate](t)(ca.Root(domain, rootKey, at("root")))
	issuer := must[*opki.Certificate](t)(ca.Issuer(root, rootKey, issuerKey.PublicKeyDER(), at("issuer")))
	leaf := must[*opki.Certificate](t)(ca.Signer(issuer, issuerKey, signerKey.PublicKeyDER(), at("release")))
	return signerKey, &opki.DomainTrust{
		Domain: domain, Authority: domain,
		Roots: []opki.KeyID{root.KeyID()}, Certs: []*opki.Certificate{root, issuer, leaf},
		FetchedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour),
	}
}

func idOf(short string) orbital.ID {
	name, version, _ := strings.Cut(short, "@")
	id, err := orbital.ParseID(idText(name, version))
	if err != nil {
		panic(err)
	}
	return id
}

func platformOf(text string) orbital.Platform {
	platform, err := orbital.ParsePlatform(text)
	if err != nil {
		panic(err)
	}
	return platform
}

// build builds the package short for on in dir, signed unless key is nil,
// with a summary.
func build(t testing.TB, dir, short, on string, key *opki.PrivateKey, summary string) string {
	t.Helper()
	id, platform := idOf(short), platformOf(on)
	header := &orbital.Header{
		Name: id.Name.Name, Version: id.Version, Publisher: id.Name.Publisher,
		OS: platform.OS, Arch: platform.Arch, Summary: summary,
	}
	_, path, err := archive.NewBuilder(header).WriteInto(dir)
	if err != nil {
		t.Fatal(err)
	}
	if key == nil {
		return path
	}
	file := must[*os.File](t)(os.Open(path))
	defer file.Close()
	info := must[os.FileInfo](t)(file.Stat())
	opened := must[*archive.Archive](t)(archive.Open(file, info.Size()))
	var signed bytes.Buffer
	if _, err := opened.Sign(key, now.Add(-14*time.Hour), &signed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, signed.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// world is what a test works with: a key and the trust it signs under, a
// directory to build in, and a repository in memory that has been
// initialised.
type world struct {
	t     testing.TB
	key   *opki.PrivateKey
	trust *opki.DomainTrust
	dir   string
	store *repository.MemoryStore
}

func newWorld(t testing.TB) *world {
	key, trust := signer(t)
	w := &world{t: t, key: key, trust: trust, dir: t.TempDir(), store: repository.NewMemoryStore()}
	if err := w.repo().Init(); err != nil {
		t.Fatal(err)
	}
	return w
}

func repositoryIn(source repository.Source) *repository.Repository {
	name, _ := orbital.ParseName("main")
	return repository.New(source, repository.RepositoryName{Publisher: opki.MustParseDomain("a.example"), Name: name})
}

func (w *world) repo() *repository.Repository { return repositoryIn(w.store) }

// sweep deletes the archives that nothing lists, however new: what is done
// to them once they have been unlisted for long enough.
func (w *world) sweep() {
	w.t.Helper()
	for _, on := range []string{"linux-arm64", "darwin-arm64", "all-all"} {
		if _, err := w.repo().GC(platformOf(on), time.Now().Add(time.Minute)); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *world) build(short, on string) string { return build(w.t, w.dir, short, on, w.key, "") }

func (w *world) publish(on string, prune uint32, to []repository.Channel, shorts ...string) {
	w.t.Helper()
	var archives []string
	for _, short := range shorts {
		archives = append(archives, w.build(short, on))
	}
	if _, err := w.repo().Publish(archives, to, prune); err != nil {
		w.t.Fatal(err)
	}
}

func keysOf(t testing.TB, store repository.Store) []string {
	t.Helper()
	keys := []string{}
	for _, object := range must[[]repository.Object](t)(store.List(under(""))) {
		if object.Key != repository.MarkerKey() {
			keys = append(keys, strings.ReplaceAll(object.Key.String(), "_"+built, ""))
		}
	}
	return keys
}

func (w *world) keys() []string { return keysOf(w.t, w.store) }

// read is what reading from of a platform gives, after a refresh: each
// package written short with its channels.
func (w *world) read(on string, from ...repository.Channel) []string {
	w.t.Helper()
	kept := filepath.Join(w.dir, "cache", on+".db")
	refreshed := must[*repository.PlatformRefresh](w.t)(w.repo().Refresh(platformOf(on), kept, w.trust, policy()))
	if len(refreshed.Unverified) != 0 {
		w.t.Fatalf("unverified: %v", refreshed.Unverified)
	}
	if refreshed.State == repository.RefreshAbsent {
		return []string{}
	}
	metadata := must[*repository.Metadata](w.t)(repository.OpenMetadataReadOnly(kept))
	defer metadata.Close()
	listed := []string{}
	for _, entry := range must[[]repository.Entry](w.t)(metadata.Entries(from)) {
		version := strings.ReplaceAll(entry.Header.Version.String(), "_"+built, "")
		listed = append(listed, fmt.Sprintf("%s@%s %s", entry.Header.Name, version, strings.Join(strings_(entry.Channels), ",")))
	}
	return listed
}

// keyTexts is keys as they are written.
func keyTexts(keys []repository.ObjectKey) []string {
	texts := []string{}
	for _, key := range keys {
		texts = append(texts, key.String())
	}
	return texts
}

func equal(t testing.TB, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

var stable, dev = []repository.Channel{"stable"}, []repository.Channel{"dev"}

func TestARepositoryIsInitialisedBeforeItIsUsed(t *testing.T) {
	w := newWorld(t)
	bare := repository.NewMemoryStore()
	repo := repositoryIn(bare)
	if found, _ := repo.Exists(); found {
		t.Fatal("a repository in an empty store")
	}
	built := w.build("app@1.0.0", "linux-arm64")
	_, err := repo.Publish([]string{built}, stable, 0)
	equal(t, "publish", []string{code(err)}, []string{"no-such-repository"})
	_, err = repo.Refresh(platformOf("linux-arm64"), filepath.Join(w.dir, "kept.db"), w.trust, policy())
	equal(t, "refresh", []string{code(err)}, []string{"no-such-repository"})
	_, err = repo.Yank(idOf("app@1.0.0"), nil)
	equal(t, "yank", []string{code(err)}, []string{"no-such-repository"})
	if objects, _ := bare.List(under("")); len(objects) != 0 {
		t.Errorf("written to: %v", objects)
	}

	if err := repo.Init(); err != nil {
		t.Fatal(err)
	}
	if size, _ := bare.Size(k(repository.Marker)); size != (repository.Size{State: repository.SizeKnown, Bytes: 0}) {
		t.Errorf("the marker: %+v", size)
	}
	if _, err := repo.Publish([]string{built}, stable, 0); err != nil {
		t.Fatal(err)
	}
	equal(t, "keys", keysOf(t, bare), []string{"linux-arm64/app@1.0.0-linux-arm64.opkg", "linux-arm64/metadata.db.zst"})
	// a repository that is there is not made again, and nothing of it is
	// deleted: emptying it is asked for apart
	equal(t, "made again", []string{code(repo.Init())}, []string{"repository-exists"})
	if len(keysOf(t, bare)) != 2 {
		t.Errorf("keys: %q", keysOf(t, bare))
	}
	if err := repo.Reset(); err != nil {
		t.Fatal(err)
	}
	equal(t, "keys", keysOf(t, bare), []string{})
	must[[]repository.Published](t)(repo.Publish([]string{built}, stable, 0))
}

func TestAStoreThatIsNoRepositoryIsLeftAsItIs(t *testing.T) {
	w := newWorld(t)
	theirs := repository.NewMemoryStore()
	other := filepath.Join(w.dir, "somebody-elses")
	if err := os.WriteFile(other, []byte("not ours"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := theirs.Write(k("backups/2026.tar"), other); err != nil {
		t.Fatal(err)
	}
	repo := repositoryIn(theirs)
	// one is not made over what is in it, and it is not emptied either
	equal(t, "made", []string{code(repo.Init())}, []string{"invalid-repository"})
	equal(t, "emptied", []string{code(repo.Reset())}, []string{"no-such-repository"})
	equal(t, "keys", keysOf(t, theirs), []string{"backups/2026.tar"})
}

// between is a store in which something else happens once, straight after
// the next change to metadata is written: what another publisher does in
// between.
type between struct {
	*repository.MemoryStore
	then func()
}

func (b *between) WriteIf(key repository.ObjectKey, from string, when repository.When) (repository.Wrote, error) {
	written, err := b.MemoryStore.WriteIf(key, from, when)
	if err == nil && written == repository.Written && b.then != nil {
		then := b.then
		b.then = nil
		then()
	}
	return written, err
}

func TestABuildThatIsPublishedAgainWhileItIsRemovedKeepsItsArchive(t *testing.T) {
	w := newWorld(t)
	linux := platformOf("linux-arm64")
	built := w.build("app@1.0.0", "linux-arm64")
	must[[]repository.Published](t)(w.repo().Publish([]string{built}, stable, 0))

	// one takes the build from its last channel. Between its metadata being
	// written and whatever it does next, another publishes the same build
	// to another channel.
	store := &between{MemoryStore: w.store, then: func() {
		published := must[[]repository.Published](t)(w.repo().Publish([]string{built}, dev, 0))
		equal(t, "added", strings_(published[0].Added), []string{idText("app", "1.0.0")})
	}}
	removed := must[[]repository.Changed](t)(repositoryIn(store).RemoveFromChannel(idOf("app@1.0.0"), "stable", nil))
	equal(t, "removed", strings_(removed[0].Removed), []string{idText("app", "1.0.0")})
	if store.then != nil {
		t.Fatal("nothing happened in between")
	}

	// both were done, and what was published is there to be fetched
	equal(t, "read", w.read("linux-arm64", "dev"), []string{"app@1.0.0 dev"})
	check := must[*repository.Check](t)(w.repo().Check(linux))
	equal(t, "missing", strings_(check.Missing), []string{})
	equal(t, "unlisted", keyTexts(check.Unlisted), []string{})
	w.sweep()
	check = must[*repository.Check](t)(w.repo().Check(linux))
	equal(t, "missing", strings_(check.Missing), []string{})
	metadata := must[*repository.Metadata](t)(repository.OpenMetadataReadOnly(filepath.Join(w.dir, "cache", "linux-arm64.db")))
	defer metadata.Close()
	entry := must[*repository.Entry](t)(metadata.Get(idOf("app@1.0.0")))
	must[string](t)(w.repo().Fetch(*entry, filepath.Join(w.dir, "fetched")))
}

func TestAnArchiveThatIsNotListedIsWrittenAgainAndNotReliedOn(t *testing.T) {
	w := newWorld(t)
	built := w.build("app@1.0.0", "linux-arm64")
	must[[]repository.Published](t)(w.repo().Publish([]string{built}, stable, 0))
	must[[]repository.Changed](t)(w.repo().RemoveFromChannel(idOf("app@1.0.0"), "stable", nil))
	modified := func() time.Time {
		t.Helper()
		objects := must[[]repository.Object](t)(w.store.List(under("linux-arm64/app")))
		if len(objects) != 1 {
			t.Fatalf("%v", objects)
		}
		return objects[0].Modified
	}
	// its archive is there still
	old := modified()

	// published again, it is written again: it is as new as its publishing
	time.Sleep(20 * time.Millisecond)
	must[[]repository.Published](t)(w.repo().Publish([]string{built}, stable, 0))
	written := modified()
	if !written.After(old) {
		t.Errorf("the archive was not written again: %v then %v", old, written)
	}
	// one that is listed is left as it is
	must[[]repository.Published](t)(w.repo().Publish([]string{built}, dev, 0))
	if !modified().Equal(written) {
		t.Error("an archive that was listed was written again")
	}
}

func TestPruningThatOnlyTakesFromAChannelIsKept(t *testing.T) {
	w := newWorld(t)
	w.publish("linux-arm64", 0, []repository.Channel{"stable", "dev"}, "app@1.0.0")
	w.publish("linux-arm64", 0, stable, "app@2.0.0")

	// the older is taken from stable and is in dev still: nothing is
	// removed, and the metadata is changed all the same
	pruned := must[[]repository.Changed](t)(w.repo().Prune(1, nil))
	if len(pruned) != 1 || !pruned[0].Changed || len(pruned[0].Removed) != 0 {
		t.Errorf("%+v", pruned)
	}
	equal(t, "stable", w.read("linux-arm64", "stable"), []string{"app@2.0.0 stable"})
	equal(t, "dev", w.read("linux-arm64", "dev"), []string{"app@1.0.0 dev"})
	w.sweep()
	if len(w.keys()) != 3 {
		t.Errorf("keys: %q", w.keys())
	}
	// and with nothing to take, nothing is changed
	again := must[[]repository.Changed](t)(w.repo().Prune(1, nil))
	if again[0].Changed || len(again[0].Removed) != 0 {
		t.Errorf("%+v", again)
	}
}

func TestPackagesArePublishedByPlatform(t *testing.T) {
	w := newWorld(t)
	archives := []string{
		w.build("app@1.0.0", "linux-arm64"), w.build("app@1.0.0", "darwin-arm64"),
		w.build("lib@2.0.0", "all-all"), w.build("app@2.0.0", "linux-arm64"),
	}
	published := must[[]repository.Published](t)(w.repo().Publish(archives, stable, 0))
	var summary []string
	for _, platform := range published {
		summary = append(summary, platform.Platform.String()+": "+strings.Join(strings_(platform.Added), " "))
	}
	equal(t, "published", summary, []string{
		"all-all: " + idText("lib", "2.0.0"),
		"darwin-arm64: " + idText("app", "1.0.0"),
		"linux-arm64: " + idText("app", "1.0.0") + " " + idText("app", "2.0.0"),
	})
	equal(t, "keys", w.keys(), []string{
		"all-all/lib@2.0.0-all-all.opkg", "all-all/metadata.db.zst",
		"darwin-arm64/app@1.0.0-darwin-arm64.opkg", "darwin-arm64/metadata.db.zst",
		"linux-arm64/app@1.0.0-linux-arm64.opkg", "linux-arm64/app@2.0.0-linux-arm64.opkg", "linux-arm64/metadata.db.zst",
	})
	equal(t, "linux", w.read("linux-arm64", "stable"), []string{"app@1.0.0 stable", "app@2.0.0 stable"})
	equal(t, "all", w.read("all-all", "stable"), []string{"lib@2.0.0 stable"})
	equal(t, "x8664", w.read("linux-x8664", "stable"), []string{})

	// publishing what is there again says so, and puts it in a new channel
	again := must[[]repository.Published](t)(w.repo().Publish(archives[:1], dev, 0))
	equal(t, "had", strings_(again[0].Had), []string{idText("app", "1.0.0")})
	equal(t, "added", strings_(again[0].Added), []string{})
	equal(t, "dev", w.read("linux-arm64", "dev"), []string{"app@1.0.0 dev,stable"})
}

func TestWhatCannotBePublishedChangesNothing(t *testing.T) {
	w := newWorld(t)
	w.publish("linux-arm64", 0, stable, "app@1.0.0")
	before := w.keys()

	unsigned := build(t, w.dir, "lib@1.0.0", "linux-arm64", nil, "")
	_, err := w.repo().Publish([]string{unsigned}, stable, 0)
	equal(t, "unsigned", []string{code(err)}, []string{"no-signature"})
	signed := w.build("lib@1.0.0", "linux-arm64")
	_, err = w.repo().Publish([]string{signed}, nil, 0)
	equal(t, "no channel", []string{code(err)}, []string{"invalid-channel"})
	name, _ := orbital.ParseName("main")
	other := repository.New(w.store, repository.RepositoryName{Publisher: opki.MustParseDomain("b.example"), Name: name})
	_, err = other.Publish([]string{signed}, stable, 0)
	equal(t, "another publisher's repository", []string{code(err)}, []string{"invalid-metadata"})
	// a package under the id of another, which the second archive is
	changed := build(t, t.TempDir(), "app@1.0.0", "linux-arm64", w.key, "not the same")
	_, err = w.repo().Publish([]string{w.build("tool@1.0.0", "linux-arm64"), changed}, stable, 0)
	equal(t, "conflict", []string{code(err)}, []string{"conflict"})

	equal(t, "keys", w.keys(), before)
	equal(t, "read", w.read("linux-arm64", "stable"), []string{"app@1.0.0 stable"})
}

func TestPruningDeletesTheArchivesOfWhatItRemoves(t *testing.T) {
	w := newWorld(t)
	w.publish("linux-arm64", 0, stable, "app@1.0.0", "app@2.0.0")
	w.publish("linux-arm64", 2, stable, "app@3.0.0")
	// what was pruned is not listed, and its archive is there until it has
	// been unlisted for long enough
	if len(w.read("linux-arm64", "stable")) != 2 || len(w.keys()) != 4 {
		t.Errorf("keys: %q", w.keys())
	}
	w.sweep()
	equal(t, "keys", w.keys(), []string{
		"linux-arm64/app@2.0.0-linux-arm64.opkg", "linux-arm64/app@3.0.0-linux-arm64.opkg", "linux-arm64/metadata.db.zst",
	})
	// one that is older than what is kept is published and pruned at once
	published := must[[]repository.Published](t)(w.repo().Publish([]string{w.build("app@1.5.0", "linux-arm64")}, stable, 2))
	equal(t, "added", strings_(published[0].Added), []string{})
	equal(t, "removed", strings_(published[0].Removed), []string{idText("app", "1.5.0")})
	if len(w.keys()) != 3 {
		t.Errorf("keys: %q", w.keys())
	}

	w.publish("darwin-arm64", 0, stable, "app@1.0.0", "app@2.0.0")
	var removed []string
	for _, changed := range must[[]repository.Changed](t)(w.repo().Prune(1, nil)) {
		removed = append(removed, changed.Platform.String()+": "+strings.Join(strings_(changed.Removed), " "))
	}
	equal(t, "pruned", removed, []string{"darwin-arm64: " + idText("app", "1.0.0"), "linux-arm64: " + idText("app", "2.0.0")})
	w.sweep()
	equal(t, "keys", w.keys(), []string{
		"darwin-arm64/app@2.0.0-darwin-arm64.opkg", "darwin-arm64/metadata.db.zst",
		"linux-arm64/app@3.0.0-linux-arm64.opkg", "linux-arm64/metadata.db.zst",
	})
}

func TestChannelsAndYankingAreForEveryPlatformOrTheOnesNamed(t *testing.T) {
	w := newWorld(t)
	w.publish("linux-arm64", 0, dev, "app@1.0.0")
	w.publish("darwin-arm64", 0, dev, "app@1.0.0", "lib@1.0.0")
	repo, app, linux := w.repo(), idOf("app@1.0.0"), []orbital.Platform{platformOf("linux-arm64")}

	// on one platform
	must[[]repository.Changed](t)(repo.AddToChannel(app, "stable", linux))
	equal(t, "linux", w.read("linux-arm64", "stable"), []string{"app@1.0.0 dev,stable"})
	equal(t, "darwin", w.read("darwin-arm64", "stable"), []string{})
	// on every platform that has it
	if changed := must[[]repository.Changed](t)(repo.AddToChannel(app, "stable", nil)); len(changed) != 2 {
		t.Errorf("changed: %v", changed)
	}
	equal(t, "darwin", w.read("darwin-arm64", "stable"), []string{"app@1.0.0 dev,stable"})
	// lib is on one platform only
	if changed := must[[]repository.Changed](t)(repo.AddToChannel(idOf("lib@1.0.0"), "stable", nil)); len(changed) != 1 {
		t.Errorf("changed: %v", changed)
	}
	_, err := repo.AddToChannel(idOf("lib@1.0.0"), "stable", linux)
	equal(t, "a platform without it", []string{code(err)}, []string{"no-such-package"})
	_, err = repo.AddToChannel(idOf("lib@9.0.0"), "stable", nil)
	equal(t, "no platform has it", []string{code(err)}, []string{"no-such-package"})
	_, err = repo.Yank(app, []orbital.Platform{platformOf("linux-x8664")})
	equal(t, "a platform with nothing", []string{code(err)}, []string{"no-such-package"})

	// taken from one channel it stays, and from its last it goes
	// nothing is published to no channel, and that is said of no package too
	if _, err := repo.Publish(nil, nil, 0); err == nil || !strings.Contains(err.Error(), "invalid channel") {
		t.Errorf("%v", err)
	}
	if taken := must[[]repository.Changed](t)(repo.RemoveFromChannel(app, "dev", nil)); !taken[0].Changed {
		t.Errorf("%+v", taken)
	}
	// from a channel it is not in, nothing is changed and nothing written
	if again := must[[]repository.Changed](t)(repo.RemoveFromChannel(app, "dev", nil)); again[0].Changed || len(again[0].Removed) != 0 {
		t.Errorf("%+v", again)
	}
	equal(t, "linux", w.read("linux-arm64", "dev", "stable"), []string{"app@1.0.0 stable"})
	changed := must[[]repository.Changed](t)(repo.RemoveFromChannel(app, "stable", linux))
	equal(t, "removed", strings_(changed[0].Removed), []string{app.String()})
	w.sweep()

	// yanked from the platform that still has it, and not published again
	changed = must[[]repository.Changed](t)(repo.Yank(app, nil))
	if len(changed) != 1 || changed[0].Platform != platformOf("darwin-arm64") {
		t.Errorf("yanked: %v", changed)
	}
	equal(t, "keys", w.keys(), []string{
		"darwin-arm64/lib@1.0.0-darwin-arm64.opkg", "darwin-arm64/metadata.db.zst", "linux-arm64/metadata.db.zst",
	})
	_, err = repo.Publish([]string{w.build("app@1.0.0", "darwin-arm64")}, dev, 0)
	equal(t, "yanked", []string{code(err)}, []string{"yanked"})
	if len(w.keys()) != 3 {
		t.Errorf("keys: %q", w.keys())
	}
	// on linux it was taken from its channels, which leaves no record
	w.publish("linux-arm64", 0, dev, "app@1.0.0")
	equal(t, "linux", w.read("linux-arm64", "dev"), []string{"app@1.0.0 dev"})
}

func TestCheckRepairAndGC(t *testing.T) {
	w := newWorld(t)
	repo, linux := w.repo(), platformOf("linux-arm64")
	w.publish("linux-arm64", 0, stable, "app@1.0.0", "lib@1.0.0", "tool@1.0.0")
	key := func(short string) string { return fmt.Sprintf("linux-arm64/%s_%s-linux-arm64.opkg", short, built) }
	if check := must[*repository.Check](t)(repo.Check(linux)); len(check.Unlisted)+len(check.Missing) != 0 {
		t.Errorf("a sound repository: %v", check)
	}
	for _, changed := range must[[]repository.Changed](t)(repo.Repair(nil)) {
		if len(changed.Removed) != 0 {
			t.Errorf("a sound repository was repaired: %v", changed)
		}
	}

	stray := w.build("stray@1.0.0", "linux-arm64")
	for _, name := range []string{"stray@1.0.0", "old@1.0.0"} {
		if err := w.store.Write(k(key(name)), stray); err != nil {
			t.Fatal(err)
		}
	}
	w.store.SetModified(k(key("old@1.0.0")), time.Now().Add(-48*time.Hour))
	w.store.SetModified(k(key("app@1.0.0")), time.Now().Add(-48*time.Hour))
	w.store.Delete(k(key("lib@1.0.0")))
	short := filepath.Join(w.dir, "short")
	os.WriteFile(short, []byte("cut off"), 0o644)
	w.store.Write(k(key("tool@1.0.0")), short)

	check := must[*repository.Check](t)(repo.Check(linux))
	equal(t, "unlisted", keyTexts(check.Unlisted), []string{key("old@1.0.0"), key("stray@1.0.0")})
	equal(t, "missing", strings_(check.Missing), []string{idText("lib", "1.0.0"), idText("tool", "1.0.0")})

	// gc deletes what is not listed and is old
	deleted := keyTexts(must[[]repository.ObjectKey](t)(repo.GC(linux, time.Now().Add(-24*time.Hour))))
	equal(t, "deleted", deleted, []string{key("old@1.0.0")})
	// repair takes out what has no archive, and goes one way
	repaired := must[[]repository.Changed](t)(repo.Repair(nil))
	equal(t, "repaired", strings_(repaired[0].Removed), []string{idText("lib", "1.0.0"), idText("tool", "1.0.0")})
	equal(t, "read", w.read("linux-arm64", "stable"), []string{"app@1.0.0 stable"})
	check = must[*repository.Check](t)(repo.Check(linux))
	// what is not listed is left for gc, as the archive that was cut off is
	equal(t, "unlisted", keyTexts(check.Unlisted), []string{key("stray@1.0.0"), key("tool@1.0.0")})
	equal(t, "missing", strings_(check.Missing), []string{})
	// what was taken out was not yanked, and is published again
	w.publish("linux-arm64", 0, dev, "lib@1.0.0")
	equal(t, "read", w.read("linux-arm64", "dev"), []string{"lib@1.0.0 dev"})
}

func TestARefreshVerifiesAndFetchesOnlyWhatChanged(t *testing.T) {
	w := newWorld(t)
	repo, linux := w.repo(), platformOf("linux-arm64")
	kept := filepath.Join(w.dir, "cache", "linux-arm64.db")
	refresh := func(trust *opki.DomainTrust, policy opki.VerifyPolicy) (string, []string) {
		t.Helper()
		refreshed, err := repo.Refresh(linux, kept, trust, policy)
		if err != nil {
			return code(err), nil
		}
		left := []string{}
		for _, unverified := range refreshed.Unverified {
			if code(unverified.Why) != "no-valid-signature" {
				t.Errorf("why: %v", unverified.Why)
			}
			left = append(left, string(unverified.ID.Name.Name))
		}
		return []string{"unchanged", "changed", "absent"}[refreshed.State], left
	}
	listed := func() []string {
		metadata := must[*repository.Metadata](t)(repository.OpenMetadataReadOnly(kept))
		defer metadata.Close()
		names := []string{}
		for _, entry := range must[[]repository.Entry](t)(metadata.Entries(stable)) {
			names = append(names, string(entry.Header.Name))
		}
		return names
	}
	expect := func(what string, trust *opki.DomainTrust, policy opki.VerifyPolicy, state string, left ...string) {
		t.Helper()
		got, unverified := refresh(trust, policy)
		if got != state || !slices.Equal(unverified, left) && len(left)+len(unverified) > 0 {
			t.Errorf("%s: got %s %q, want %s %q", what, got, unverified, state, left)
		}
	}

	expect("nothing there", w.trust, policy(), "absent")
	w.publish("linux-arm64", 0, stable, "app@1.0.0")
	expect("first", w.trust, policy(), "changed")
	expect("again", w.trust, policy(), "unchanged")

	// one package by a key nobody knows is left out, and tried each time
	stranger, otherTrust := signer(t)
	forged := build(t, w.dir, "evil@1.0.0", "linux-arm64", stranger, "")
	must[[]repository.Published](t)(repo.Publish([]string{forged}, stable, 0))
	expect("forged", w.trust, policy(), "changed", "evil")
	equal(t, "kept", listed(), []string{"app"})
	expect("forged again", w.trust, policy(), "changed", "evil")

	// What was verified is not verified again. With a clock from before
	// anything was signed, a signature is dated in the future and fails: the
	// new package does, and the one that is kept is not looked at.
	w.publish("linux-arm64", 0, stable, "lib@1.0.0")
	early := opki.PolicyAt(now.Add(-24 * time.Hour))
	early.MaxTrustAge = 30 * 24 * time.Hour
	expect("early", w.trust, early, "changed", "evil", "lib")
	equal(t, "kept", listed(), []string{"app"})
	os.Remove(kept)
	expect("a copy that is gone", w.trust, early, "changed", "app", "evil", "lib")
	expect("back", w.trust, policy(), "changed", "evil")
	equal(t, "kept", listed(), []string{"app", "lib"})

	// another trust is another answer, though the repository has not changed
	grown := w.trust.Clone()
	grown.Certs = append(grown.Certs, otherTrust.Certs...)
	grown.Roots = append(grown.Roots, otherTrust.Roots...)
	slices.SortFunc(grown.Roots, func(a, b opki.KeyID) int { return strings.Compare(a.String(), b.String()) })
	expect("more trust", grown, policy(), "changed")
	equal(t, "kept", listed(), []string{"app", "evil", "lib"})
	later := grown.Clone()
	later.FetchedAt, later.ExpiresAt = later.FetchedAt.Add(30*time.Minute), later.ExpiresAt.Add(30*time.Minute)
	expect("the same trust fetched again", later, policy(), "unchanged")

	// trust that has run out, or is another publisher's, verifies nothing
	expired := w.trust.Clone()
	expired.ExpiresAt = now.Add(-time.Minute)
	expect("expired", expired, policy(), "trust-expired")
	old := policy()
	old.MaxTrustAge = 5 * time.Minute
	expect("too old", w.trust, old, "trust-too-old")
	theirs := w.trust.Clone()
	theirs.Domain = opki.MustParseDomain("b.example")
	expect("another publisher's", theirs, policy(), "not-of-repository")

	// what is not metadata does not take the place of what is kept
	junk := filepath.Join(w.dir, "junk")
	os.WriteFile(junk, []byte("not zstd"), 0o644)
	w.store.Write(k("linux-arm64/metadata.db.zst"), junk)
	expect("junk", grown, policy(), "invalid-metadata")
	equal(t, "kept", listed(), []string{"app", "evil", "lib"})
	w.store.Delete(k("linux-arm64/metadata.db.zst"))
	expect("gone", grown, policy(), "absent")
	if _, err := os.Stat(kept); err == nil {
		t.Error("the copy stayed")
	}
}

func TestAPackageIsFetchedAndIsTheOneListed(t *testing.T) {
	w := newWorld(t)
	repo := w.repo()
	built := w.build("app@1.0.0", "linux-arm64")
	must[[]repository.Published](t)(repo.Publish([]string{built}, stable, 0))
	w.publish("linux-arm64", 0, stable, "lib@1.0.0")
	w.read("linux-arm64", "stable")
	metadata := must[*repository.Metadata](t)(repository.OpenMetadataReadOnly(filepath.Join(w.dir, "cache", "linux-arm64.db")))
	defer metadata.Close()
	app := must[*repository.Entry](t)(metadata.Get(idOf("app@1.0.0")))
	lib := must[*repository.Entry](t)(metadata.Get(idOf("lib@1.0.0")))

	into := filepath.Join(w.dir, "packages")
	fetched := must[string](t)(repo.Fetch(*app, into))
	if !bytes.Equal(must[[]byte](t)(os.ReadFile(fetched)), must[[]byte](t)(os.ReadFile(built))) {
		t.Error("what was fetched is not what was published")
	}
	// one that is there is not fetched again: the store no longer has it
	key := fmt.Sprintf("linux-arm64/app@1.0.0_%s-linux-arm64.opkg", "20261221T093000Z")
	w.store.Delete(k(key))
	if again, err := repo.Fetch(*app, into); err != nil || again != fetched {
		t.Errorf("fetched again: %v", err)
	}
	// one that is there and is not the package is
	os.WriteFile(fetched, []byte("something else"), 0o644)
	_, err := repo.Fetch(*app, into)
	equal(t, "gone from the store", []string{code(err)}, []string{"no-such-package"})
	// what the repository has under a package's key is another package
	w.store.Write(k(strings.Replace(key, "app@", "lib@", 1)), built)
	_, err = repo.Fetch(*lib, into)
	equal(t, "another package", []string{code(err)}, []string{"invalid-archive"})
}

// raced is a store in which another publisher gets in first: before each of
// the first races writes of metadata on a condition, other is run.
type raced struct {
	*repository.MemoryStore
	races int
	other func(left int)
}

func (r *raced) WriteIf(key repository.ObjectKey, from string, when repository.When) (repository.Wrote, error) {
	if r.races > 0 {
		r.races--
		r.other(r.races)
	}
	return r.MemoryStore.WriteIf(key, from, when)
}

func TestAPublisherThatLosesARaceDoesItsWorkOver(t *testing.T) {
	w := newWorld(t)
	w.publish("linux-arm64", 0, stable, "app@1.0.0")
	theirs := w.build("lib@1.0.0", "linux-arm64")
	store := &raced{MemoryStore: w.store, races: 1, other: func(int) {
		must[[]repository.Published](t)(w.repo().Publish([]string{theirs}, dev, 0))
	}}
	published := must[[]repository.Published](t)(repositoryIn(store).Publish([]string{w.build("app@2.0.0", "linux-arm64")}, stable, 0))
	equal(t, "added", strings_(published[0].Added), []string{idText("app", "2.0.0")})
	// nothing of either publisher is lost
	equal(t, "read", w.read("linux-arm64", "dev", "stable"), []string{"app@1.0.0 stable", "app@2.0.0 stable", "lib@1.0.0 dev"})

	// a yank that is raced yanks what the other publisher left
	store = &raced{MemoryStore: w.store, races: 1, other: func(int) { w.publish("linux-arm64", 0, dev, "tool@1.0.0") }}
	must[[]repository.Changed](t)(repositoryIn(store).Yank(idOf("app@1.0.0"), nil))
	equal(t, "read", w.read("linux-arm64", "dev", "stable"), []string{"app@2.0.0 stable", "lib@1.0.0 dev", "tool@1.0.0 dev"})

	// a publisher that always loses gives up
	store = &raced{MemoryStore: w.store, races: 100, other: func(left int) {
		w.publish("linux-arm64", 0, dev, fmt.Sprintf("p%d@1.0.0", left))
	}}
	_, err := repositoryIn(store).Publish([]string{w.build("app@3.0.0", "linux-arm64")}, stable, 0)
	equal(t, "always losing", []string{code(err)}, []string{"busy"})
	if store.races != 95 {
		t.Errorf("tries: %d", 100-store.races)
	}
}

// aStore is what every store does.
func aStore(t *testing.T, store repository.Store) {
	dir := t.TempDir()
	file := func(contents string) string {
		path := filepath.Join(dir, "file")
		os.WriteFile(path, []byte(contents), 0o644)
		return path
	}
	get := func(key string, known *repository.Tag) (repository.Got, repository.Tag, string) {
		var out bytes.Buffer
		got, tag, err := store.ReadVersioned(k(key), known, &out)
		if err != nil {
			t.Fatal(err)
		}
		return got, tag, out.String()
	}
	if got, _, _ := get("a/one", nil); got != repository.Missing {
		t.Error("an object that is not there")
	}
	if size, _ := store.Size(k("a/one")); size.State != repository.SizeMissing {
		t.Error("the size of an object that is not there")
	}
	store.Delete(k("a/one"))

	// a plain write and a plain read, with no version
	if err := store.Write(k("a/one"), file("first")); err != nil {
		t.Fatal(err)
	}
	var plain bytes.Buffer
	if found, _ := store.Read(k("a/one"), &plain); !found || plain.String() != "first" {
		t.Errorf("read: %q", plain.String())
	}
	if found, _ := store.Read(k("a/none"), io.Discard); found {
		t.Error("read what is not there")
	}
	got, first, contents := get("a/one", nil)
	if got != repository.Found || contents != "first" {
		t.Errorf("get: %v %q", got, contents)
	}
	if got, _, contents := get("a/one", &first); got != repository.Unchanged || contents != "" {
		t.Errorf("get what is known: %v %q", got, contents)
	}
	if size, _ := store.Size(k("a/one")); size != (repository.Size{State: repository.SizeKnown, Bytes: 5}) {
		t.Errorf("size: %d", size)
	}

	// written only if it is absent, or as it was read
	put := func(key, contents string, when repository.When) (repository.Tag, bool) {
		wrote, err := store.WriteIf(k(key), file(contents), when)
		if err != nil {
			t.Fatal(err)
		}
		if wrote != repository.Written {
			return "", false
		}
		// which version it then is is read, and not said by the write
		_, tag, _ := get(key, nil)
		return tag, true
	}
	if _, written := put("a/one", "second", repository.Absent); written {
		t.Error("written over")
	}
	if _, written := put("a/one", "second", repository.Is("stale")); written {
		t.Error("written on a stale version")
	}
	second, written := put("a/one", "second", repository.Is(first))
	if !written || second == first {
		t.Errorf("not written: %v", second)
	}
	if got, tag, contents := get("a/one", &first); got != repository.Found || tag != second || contents != "second" {
		t.Errorf("get: %v %q", got, contents)
	}
	if _, written := put("a/one", "third", repository.Is(first)); written {
		t.Error("written on the version before")
	}
	if _, written := put("b/two", "third", repository.Absent); !written {
		t.Error("not written where there was none")
	}
	if _, written := put("b/two", "third", repository.Absent); written {
		t.Error("written twice")
	}
	if _, written := put("b/gone", "third", repository.Is("stale")); written {
		t.Error("written where the object is gone")
	}
	store.Write(k("a/three"), file(""))

	var listed []string
	for _, object := range must[[]repository.Object](t)(store.List(under(""))) {
		listed = append(listed, fmt.Sprintf("%s %d", object.Key, object.Size))
	}
	equal(t, "listed", listed, []string{"a/one 6", "a/three 0", "b/two 5"})
	if objects, _ := store.List(under("b/")); len(objects) != 1 {
		t.Errorf("under b/: %v", objects)
	}
	store.Delete(k("a/one"))
	if got, _, _ := get("a/one", &second); got != repository.Missing {
		t.Error("deleted, and there")
	}
	for _, key := range []string{"", "/a", "a//b", "a/../b", "a/.", `a\b`} {
		if _, err := repository.ParseObjectKey(key); code(err) != "io" {
			t.Errorf("%q: %v", key, err)
		}
	}
}

func TestAStoreInMemory(t *testing.T) { aStore(t, repository.NewMemoryStore()) }

func TestAStoreInADirectory(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not", "there", "yet")
	aStore(t, repository.NewFsStore(root))
	// the lock a writer takes is not an object
	if _, err := os.Stat(filepath.Join(root, "a", ".lock")); err != nil {
		t.Error(err)
	}
}

func TestPublishersInADirectoryAtOnceLoseNothing(t *testing.T) {
	dir := t.TempDir()
	key, trust := signer(t)
	store := repository.NewFsStore(filepath.Join(dir, "repos", "a.example", "main"))
	if err := repositoryIn(store).Init(); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(dir, "work")
	os.Mkdir(work, 0o755)
	var wait sync.WaitGroup
	for n := range 4 {
		built := build(t, work, fmt.Sprintf("p%d@1.0.0", n), "linux-arm64", key, "")
		wait.Go(func() {
			// each may lose a few times, and four cannot all lose five
			for {
				_, err := repositoryIn(store).Publish([]string{built}, stable, 0)
				if err == nil {
					return
				}
				if code(err) != "busy" {
					t.Error(err)
					return
				}
			}
		})
	}
	wait.Wait()
	kept := filepath.Join(dir, "kept.db")
	linux := platformOf("linux-arm64")
	refreshed := must[*repository.PlatformRefresh](t)(repositoryIn(store).Refresh(linux, kept, trust, policy()))
	if refreshed.State != repository.RefreshChanged || len(refreshed.Unverified) != 0 {
		t.Errorf("refreshed: %v", refreshed)
	}
	again := must[*repository.PlatformRefresh](t)(repositoryIn(store).Refresh(linux, kept, trust, policy()))
	if again.State != repository.RefreshUnchanged {
		t.Errorf("refreshed again: %v", again.State)
	}
	metadata := must[*repository.Metadata](t)(repository.OpenMetadataReadOnly(kept))
	defer metadata.Close()
	if count, _ := metadata.Len(); count != 4 {
		t.Errorf("%d packages", count)
	}
	// what is not a repository is not written to
	elsewhere := repositoryIn(repository.NewFsStore(filepath.Join(dir, "repos", "a.example", "typo")))
	_, err := elsewhere.Publish([]string{build(t, work, "q@1.0.0", "linux-arm64", key, "")}, stable, 0)
	equal(t, "a path that was mistyped", []string{code(err)}, []string{"no-such-repository"})
	if _, err := os.Stat(filepath.Join(dir, "repos", "a.example", "typo")); err == nil {
		t.Error("it was written to")
	}
}

// unversioned is a store that does not say which version an object is.
type unversioned struct{ *repository.MemoryStore }

func (u unversioned) ReadVersioned(key repository.ObjectKey, _ *repository.Tag, to io.Writer) (repository.Got, repository.Tag, error) {
	got, _, err := u.MemoryStore.ReadVersioned(key, nil, to)
	return got, "", err
}

func TestMetadataWhoseVersionIsNotSaidIsReadEachTimeAndNotChanged(t *testing.T) {
	w := newWorld(t)
	w.publish("linux-arm64", 0, stable, "app@1.0.0")
	repo := repositoryIn(unversioned{w.store})

	// read, it is fetched each time: nothing says it is as it was
	kept := filepath.Join(w.dir, "cache", "unversioned.db")
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		refreshed := must[*repository.PlatformRefresh](t)(repo.Refresh(platformOf("linux-arm64"), kept, w.trust, policy()))
		if refreshed.State != repository.RefreshChanged {
			t.Errorf("%v", refreshed.State)
		}
	}
	// and it is not changed, since nothing would say that another had
	// changed it in between
	_, err := repo.Publish([]string{w.build("app@2.0.0", "linux-arm64")}, stable, 0)
	equal(t, "changed", []string{code(err)}, []string{"invalid-repository"})
	equal(t, "read", w.read("linux-arm64", "stable"), []string{"app@1.0.0 stable"})
	// a platform that has no metadata yet is written: there is none to lose
	must[[]repository.Published](t)(repo.Publish([]string{w.build("app@1.0.0", "darwin-arm64")}, stable, 0))
}

// k is a key of a store.
func k(text string) repository.ObjectKey {
	key, err := repository.ParseObjectKey(text)
	if err != nil {
		panic(err)
	}
	return key
}

// under is how keys begin, to list them by.
func under(text string) repository.Prefix {
	prefix, err := repository.ParsePrefix(text)
	if err != nil {
		panic(err)
	}
	return prefix
}

func TestAKeyIsCheckedOnceAndAPrefixIsNotAKey(t *testing.T) {
	// a key is parts with / between them, none of them empty, . or ..
	for _, good := range []string{".ops", "linux-arm64/metadata.db.zst", "a/b/c.opkg"} {
		if key, err := repository.ParseObjectKey(good); err != nil || key.String() != good {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"", "/a", "a/", "a//b", "a/../b", "a/.", `a\b`, "a\x00b"} {
		if _, err := repository.ParseObjectKey(bad); code(err) != "io" {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// how keys begin: every key, the keys of a directory, or of a name
	for _, good := range []string{"", "linux-arm64/", "linux-arm64/app", "a/b/"} {
		if prefix, err := repository.ParsePrefix(good); err != nil || prefix.String() != good {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"/a", "a//b", "../a", "a/..", `a\`} {
		if _, err := repository.ParsePrefix(bad); code(err) != "io" {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if repository.AllKeys().String() != "" || k("a/one").Prefix().String() != "a/one" {
		t.Error("the prefix of every key, and of one key")
	}

	// what a repository calls its own objects is said in one place
	linux := platformOf("linux-arm64")
	equal(t, "names", []string{
		repository.MarkerKey().String(), repository.MetadataKey(linux).String(),
		repository.ArchiveKey(idOf("app@1.0.0"), linux).String(), repository.PlatformPrefix(linux).String(),
	}, []string{
		repository.Marker, "linux-arm64/metadata.db.zst",
		"linux-arm64/app@1.0.0_20261221T093000Z-linux-arm64.opkg", "linux-arm64/",
	})
	if !repository.ArchiveKey(idOf("app@1.0.0"), linux).IsArchive() || repository.MetadataKey(linux).IsArchive() {
		t.Error("which key is an archive's")
	}
}
