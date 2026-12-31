package repository

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	opki "github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// Every change is made to the metadata of one platform, by reading it,
// changing a copy and writing the copy back only if the store's is still as
// it was read. A publisher that finds it changed reads it again and does its
// work over. Nothing is locked for longer than one write, and a publisher
// that stops half way leaves a repository that reads as it did before.

const (
	// maxMetadata is the largest that metadata may be once it is unpacked.
	// More is refused, so that a small object cannot fill a disk.
	maxMetadata = 1 << 30
	// tries is how many times a change is tried when others change the
	// repository too.
	tries = 5
	// CacheMutable is the Cache-Control of objects that change: metadata and
	// the repository marker.
	CacheMutable = "no-cache"
	// CacheImmutable is the Cache-Control of an archive, whose version and
	// build time are in its name.
	CacheImmutable = "public, max-age=31536000, immutable"
)

// allPlatforms is every platform a repository may have packages for, in the
// order of their names.
// Platforms returns every platform a repository may have packages for.
func Platforms() []orbital.Platform { return allPlatforms() }

func allPlatforms() []orbital.Platform {
	var platforms []orbital.Platform
	for _, text := range []string{"all-all", "darwin-all", "darwin-arm64", "linux-all", "linux-arm64", "linux-x8664"} {
		platform, err := orbital.ParsePlatform(text)
		if err != nil {
			panic(err)
		}
		platforms = append(platforms, platform)
	}
	return platforms
}

// Refresh is what refreshing a platform's metadata found.
type Refresh int

const (
	// RefreshUnchanged: the metadata that is kept is the repository's.
	RefreshUnchanged Refresh = iota
	// RefreshChanged: the repository's metadata was fetched, and is now
	// what is kept.
	RefreshChanged
	// RefreshAbsent: the repository has nothing for the platform, and
	// nothing is kept.
	RefreshAbsent
)

// Unverified is a package whose header did not verify.
type Unverified struct {
	ID orbital.ID
	// Why is why not: an error with [orbital.CodeNoValidSignature].
	Why error
}

// PlatformRefresh is what a refresh gave.
type PlatformRefresh struct {
	State Refresh
	// Unverified is the packages the repository lists whose headers did not
	// verify, in order. They are not in the metadata that is kept. It is
	// empty when nothing was fetched.
	Unverified []Unverified
}

// Published is what publishing did to one platform of a repository.
type Published struct {
	Platform orbital.Platform
	// Added is the packages the repository did not have, and now has, in
	// order.
	Added []orbital.ID
	// Had is the packages it had already, in order.
	Had []orbital.ID
	// Removed is the packages that pruning removed, in order. One that was
	// published just now may be among them, when it is older than those
	// that are kept.
	Removed []orbital.ID
}

// Changed is what a change did to one platform of a repository.
type Changed struct {
	Platform orbital.Platform
	// Changed is whether the platform's metadata was changed. It may be
	// with nothing removed: a package that is taken from one channel and is
	// still in another stays.
	Changed bool
	// Removed is the packages that were removed from the metadata, in
	// order. Their archives are deleted later, but for one that was yanked:
	// see [Repository.GC].
	Removed []orbital.ID
}

// Check is what checking a platform of a repository found.
type Check struct {
	// Unlisted is the keys of the archives that the metadata does not list,
	// in order.
	Unlisted []ostore.ObjectKey
	// Missing is the packages the metadata lists that have no archive, or
	// one of another size, in order.
	Missing []orbital.ID
}

// Repository is a repository in a store.
type Repository struct {
	source ostore.Source
	// store is the source, if it can be written.
	store     ostore.Store
	publisher opki.Domain
	name      orbital.Name
}

// New returns the repository publisher/name in a store, whose root is the
// repository's. A store that is only an [ostore.Source] gives a repository
// that is only read.
func New(source ostore.Source, named RepositoryName) *Repository {
	publisher, name := named.Publisher, named.Name
	store, _ := source.(ostore.Store)
	return &Repository{source: source, store: store, publisher: publisher, name: name}
}

// Publisher returns the publisher whose repository it is.
func (r *Repository) Publisher() opki.Domain { return r.publisher }

// Name returns the repository's name, without its publisher.
func (r *Repository) Name() orbital.Name { return r.name }

// Repository returns which repository it is.
func (r *Repository) Repository() RepositoryName {
	return RepositoryName{Publisher: r.publisher, Name: r.name}
}

func (r *Repository) String() string { return r.publisher.String() + "/" + r.name.String() }

// own checks that metadata is this repository's, for platform.
func (r *Repository) own(metadata *Metadata, platform orbital.Platform) error {
	if metadata.Publisher() != r.publisher || metadata.Name() != r.name || metadata.Platform() != platform {
		return invalid("expected %s for %s, found %s/%s for %s",
			r, platform, metadata.Publisher(), metadata.Name(), metadata.Platform())
	}
	return nil
}

func pack(from, to string) (err error) {
	source, err := os.Open(from)
	if err != nil {
		return ioAt(from, err)
	}
	defer source.Close()
	out, err := os.Create(to)
	if err != nil {
		return ioAt(to, err)
	}
	defer func() {
		if closing := out.Close(); err == nil && closing != nil {
			err = ioAt(to, closing)
		}
	}()
	encoder, err := zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return ioAt(to, err)
	}
	if _, err := io.Copy(encoder, source); err != nil {
		encoder.Close()
		return ioAt(to, err)
	}
	if err := encoder.Close(); err != nil {
		return ioAt(to, err)
	}
	return nil
}

func unpack(from string, to io.Writer) error {
	source, err := os.Open(from)
	if err != nil {
		return ioAt(from, err)
	}
	defer source.Close()
	decoder, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return invalid("failed to decompress: %v", err)
	}
	defer decoder.Close()
	copied, err := io.Copy(to, io.LimitReader(decoder, maxMetadata+1))
	if err != nil {
		return invalid("failed to decompress: %v", err)
	}
	if copied > maxMetadata {
		return invalid("decompressed size exceeds the maximum allowed")
	}
	return nil
}

// Exists reports whether there is a repository in the store.
func (r *Repository) Exists() (bool, error) {
	size, err := r.source.Size(context.Background(), MarkerKey())
	found := size.State != ostore.SizeMissing
	return found, err
}

func (r *Repository) require() error {
	found, err := r.Exists()
	if err != nil {
		return err
	}
	if !found {
		return errorf(orbital.CodeNoSuchRepository, "repository %s not found", r)
	}
	return nil
}

// trustID is what says which keys and certificates a header was verified
// against: a digest of the trust without when it was fetched and when it
// runs out, which change each time it is fetched and decide nothing that
// lasts.
func trustID(trust *opki.DomainTrust) string {
	lasting := trust.Clone()
	// nor does the order the certificates were found in
	slices.SortFunc(lasting.Certs, func(a, b *opki.Certificate) int {
		one, other := a.KeyID(), b.KeyID()
		return bytes.Compare(one[:], other[:])
	})
	lasting.FetchedAt, lasting.ExpiresAt = time.Unix(0, 0).UTC(), time.Unix(0, 0).UTC()
	sum := sha512.Sum512(lasting.JSON())
	return "go:" + hex.EncodeToString(sum[:])
}

// MakeDirs makes the directory dir and whatever is above it that is not
// there, and lets everybody read and enter what was made, whatever the mask
// of who runs this is. What was there already is left as it was.
func MakeDirs(dir string) error {
	var made []string
	for above := dir; above != "" && above != string(filepath.Separator) && above != "."; above = filepath.Dir(above) {
		if _, err := os.Lstat(above); err == nil {
			break
		}
		made = append(made, above)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ioAt(dir, err)
	}
	for _, path := range made {
		if err := os.Chmod(path, 0o755); err != nil {
			return ioAt(path, err)
		}
	}
	return nil
}

// replace puts bytes at path, whole or not at all.
func replace(path string, write func(*os.File) error) error {
	dir := filepath.Dir(path)
	staged, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return ioAt(dir, err)
	}
	defer os.Remove(staged.Name())
	err = write(staged)
	if closing := staged.Close(); err == nil {
		err = closing
	}
	// what is kept is read by whoever uses the tree
	if err == nil {
		err = os.Chmod(staged.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(staged.Name(), path)
	}
	if err != nil {
		var known *orbital.Error
		if errors.As(err, &known) {
			return err
		}
		return ioAt(path, err)
	}
	return nil
}

// Refresh brings the copy of a platform's metadata that is kept at kept up
// to date, with every header in it verified against trust, the publisher's.
//
// Beside the copy is kept which version it is and which trust it was
// verified against, in a file of its name with .tag after it. Metadata that
// is still that version, for that trust, is not fetched again.
//
// What is fetched is checked before it takes the place of what is kept: it
// is this repository's, for this platform, and every row keeps the rules.
// Then each header is verified with its signatures. A package whose header
// does not verify is left out of the copy and said in what is returned. A
// package the copy already has, with the same header and signatures, was
// verified before and is not verified again.
//
// While a package is left out, every refresh fetches the metadata and tries
// it again, and says so again.
//
// It fails with [orbital.CodeNoSuchRepository] if there is no repository in
// the store, [orbital.CodeNotOfRepository] if the trust is of another
// publisher, opki's trust-expired or trust-too-old if the trust is not
// fresh, and [orbital.CodeInvalidMetadata] if what is fetched is not this
// repository's metadata, when what is kept stays as it was.
func (r *Repository) Refresh(platform orbital.Platform, kept string, trust *opki.DomainTrust, policy opki.VerifyPolicy) (*PlatformRefresh, error) {
	return r.RefreshCovering(platform, kept, trust, policy, nil)
}

// RefreshCovering does as [Repository.Refresh], with the trust made to cover
// the signers of what is fetched before any of it is verified.
//
// A publisher's certificates are found a signer at a time, by the key a
// signature names, so a trust may not yet have the certificates of the keys
// that signed what a repository lists. cover is given the keys that signed
// the packages that are to be verified, in order. It returns a trust that
// has more of them, or nil to keep the one it was given. What is fetched is
// verified against that trust, and the copy is noted as verified against it.
//
// cover is not called when nothing is fetched, or when every package that
// was fetched was verified before. A nil cover covers nothing.
//
// It fails as [Repository.Refresh] does, and as cover does, and with
// [orbital.CodeNotOfRepository] if the trust cover returns is of another
// publisher.
func (r *Repository) RefreshCovering(platform orbital.Platform, kept string, trust *opki.DomainTrust,
	policy opki.VerifyPolicy, cover func(signers []opki.KeyID) (*opki.DomainTrust, error)) (*PlatformRefresh, error) {
	if trust.Domain != r.publisher {
		return nil, errorf(orbital.CodeNotOfRepository,
			"the trust data is for %s, but the repository is published by %s", trust.Domain, r.publisher)
	}
	// Said once here, and not by every header in turn.
	switch {
	case policy.MaxTrustAge > 0 && policy.Now.Sub(trust.FetchedAt) > policy.MaxTrustAge:
		return nil, errorf(orbital.Code(opki.CodeTrustTooOld), "the trust data for %s is older than the allowed maximum age", r.publisher)
	case policy.MaxTrustAge <= 0 && policy.Now.After(trust.ExpiresAt):
		return nil, errorf(orbital.Code(opki.CodeTrustExpired), "the trust data for %s has expired", r.publisher)
	}
	trusted := trustID(trust)

	dir := filepath.Dir(kept)
	if err := MakeDirs(dir); err != nil {
		return nil, err
	}
	tagPath := kept + ".tag"
	// The version, and on the next line the trust. A copy that was verified
	// against another trust is as good as none. The version is empty when
	// something was left out of the copy, so that it is tried again: what
	// did not verify may only have been dated ahead of a clock that was
	// wrong.
	var known *ostore.Tag
	verifiedBefore := false
	if info, err := os.Stat(kept); err == nil && info.Mode().IsRegular() {
		if text, err := os.ReadFile(tagPath); err == nil {
			if tag, against, found := strings.Cut(string(text), "\n"); found && against == trusted {
				verifiedBefore = true
				if tag != "" {
					known = new(ostore.Tag)
					*known = ostore.Tag(tag)
				}
			}
		}
	}

	packed, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return nil, ioAt(dir, err)
	}
	defer os.Remove(packed.Name())
	got, tag, err := r.source.ReadVersioned(context.Background(), MetadataKey(platform), known, packed)
	if closing := packed.Close(); err == nil && closing != nil {
		err = ioAt(packed.Name(), closing)
	}
	if err != nil {
		return nil, err
	}
	switch got {
	case ostore.Unchanged:
		return &PlatformRefresh{State: RefreshUnchanged}, nil
	case ostore.Missing:
		if err := r.require(); err != nil {
			return nil, err
		}
		for _, path := range []string{kept, tagPath} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, ioAt(path, err)
			}
		}
		return &PlatformRefresh{State: RefreshAbsent}, nil
	}

	fetched, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return nil, ioAt(dir, err)
	}
	defer os.Remove(fetched.Name())
	err = unpack(packed.Name(), fetched)
	if err == nil {
		err = fetched.Sync()
	}
	if closing := fetched.Close(); err == nil {
		err = closing
	}
	if err != nil {
		var known *orbital.Error
		if errors.As(err, &known) {
			return nil, err
		}
		return nil, ioAt(fetched.Name(), err)
	}

	// What the copy has was verified, if it was against this trust.
	before := map[string]Entry{}
	if verifiedBefore {
		if metadata, err := OpenMetadataReadOnly(kept); err == nil {
			if entries, err := metadata.all(); err == nil {
				for _, entry := range entries {
					if id, err := entry.Header.ID(); err == nil {
						before[id.String()] = entry
					}
				}
			}
			metadata.Close()
		}
	}
	unverified := []Unverified{}
	err = func() error {
		metadata, err := OpenMetadata(fetched.Name())
		if err != nil {
			return err
		}
		defer metadata.Close()
		if err := r.own(metadata, platform); err != nil {
			return err
		}
		if err := metadata.Check(); err != nil {
			return err
		}
		entries, err := metadata.all()
		if err != nil {
			return err
		}
		type pending struct {
			id    orbital.ID
			entry Entry
		}
		var toVerify []pending
		var signers []opki.KeyID
		for _, entry := range entries {
			id, err := entry.Header.ID()
			if err != nil {
				return err
			}
			if held, ok := before[id.String()]; ok && sameEntry(held, entry) {
				continue
			}
			for _, signature := range entry.Signatures {
				signers = append(signers, signature.KeyID())
			}
			toVerify = append(toVerify, pending{id, entry})
		}
		if len(signers) > 0 && cover != nil {
			slices.SortFunc(signers, func(a, b opki.KeyID) int { return bytes.Compare(a[:], b[:]) })
			more, err := cover(slices.Compact(signers))
			if err != nil {
				return err
			}
			if more != nil {
				if more.Domain != r.publisher {
					return errorf(orbital.CodeNotOfRepository,
						"the trust data is for %s, but the repository is published by %s", more.Domain, r.publisher)
				}
				trust, trusted = more, trustID(more)
			}
		}
		for _, one := range toVerify {
			id, entry := one.id, one.entry
			if _, why := entry.Header.Verify(entry.Signatures, trust, policy); why != nil {
				if err := metadata.forget(id); err != nil {
					return err
				}
				unverified = append(unverified, Unverified{ID: id, Why: why})
			}
		}
		return metadata.Close()
	}()
	if err != nil {
		return nil, err
	}
	// what is kept is read by whoever uses the tree
	if err := os.Chmod(fetched.Name(), 0o644); err != nil {
		return nil, ioAt(kept, err)
	}
	if err := os.Rename(fetched.Name(), kept); err != nil {
		return nil, ioAt(kept, err)
	}
	noted := string(tag)
	if len(unverified) > 0 {
		noted = ""
	}
	err = replace(tagPath, func(file *os.File) error {
		_, err := file.WriteString(noted + "\n" + trusted)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &PlatformRefresh{State: RefreshChanged, Unverified: unverified}, nil
}

// sameEntry reports whether two entries have the same header and
// signatures, as they are written.
func sameEntry(a, b Entry) bool {
	one, err := a.Header.JSON()
	if err != nil {
		return false
	}
	other, err := b.Header.JSON()
	if err != nil || string(one) != string(other) || len(a.Signatures) != len(b.Signatures) {
		return false
	}
	for index := range a.Signatures {
		if string(a.Signatures[index].JSON()) != string(b.Signatures[index].JSON()) {
			return false
		}
	}
	return true
}

// isListed reports whether the archive at path is the package an entry
// lists: of its size, with its header.
func isListed(path string, entry Entry, listed []byte) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, ioAt(path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, ioAt(path, err)
	}
	opened, err := archive.Open(file, info.Size())
	if err != nil {
		return false, err
	}
	header, err := opened.Manifest().Header().JSON()
	if err != nil {
		return false, err
	}
	return uint64(info.Size()) == entry.Size && string(header) == string(listed), nil
}

// Fetch fetches the archive of a package that the metadata lists into dir,
// under its name, and returns where it is. One that is there already is not
// fetched again.
//
// The archive must be the package that was listed: of the size the metadata
// says, with the header it says. Whether its signature is good and its
// contents are what its manifest says is checked by what opens it.
//
// It fails with [orbital.CodeNoSuchPackage] if the repository does not have
// the archive, and [orbital.CodeInvalidArchive] if it is not the package
// that was listed.
func (r *Repository) Fetch(entry Entry, dir string) (string, error) {
	id, err := entry.Header.ID()
	if err != nil {
		return "", err
	}
	listed, err := entry.Header.JSON()
	if err != nil {
		return "", err
	}
	if err := MakeDirs(dir); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, archive.FileName(entry.Header))
	if info, err := os.Stat(dest); err == nil && info.Mode().IsRegular() {
		if is, err := isListed(dest, entry, listed); err == nil && is {
			return dest, nil
		}
	}
	fetched, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", ioAt(dir, err)
	}
	defer os.Remove(fetched.Name())
	found, err := r.source.Read(context.Background(), ArchiveKey(id, entry.Header.Platform()), fetched)
	if err == nil {
		err = fetched.Sync()
	}
	if closing := fetched.Close(); err == nil && closing != nil {
		err = ioAt(dest, closing)
	}
	if err != nil {
		if orbital.CodeOf(err) != "" {
			return "", err
		}
		return "", ioAt(dest, err)
	}
	if !found {
		return "", noSuchPackage(id)
	}
	is, err := isListed(fetched.Name(), entry, listed)
	if err != nil {
		return "", err
	}
	if !is {
		return "", errorf(orbital.CodeInvalidArchive,
			"invalid archive: the archive the repository serves for %s does not match the package listed in its metadata", id)
	}
	if err := os.Chmod(fetched.Name(), 0o644); err != nil {
		return "", ioAt(dest, err)
	}
	if err := os.Rename(fetched.Name(), dest); err != nil {
		return "", ioAt(dest, err)
	}
	return dest, nil
}

// writable returns the store, or fails for a repository that is only read.
func (r *Repository) writable() (ostore.Store, error) {
	if r.store == nil {
		return nil, errorf(orbital.CodeAccessDenied, "access denied: %s is in a read-only store", r)
	}
	return r.store, nil
}

// Init makes a repository in the store. If one is there, everything in it is
// deleted first, for every platform.
func (r *Repository) Init() error {
	store, err := r.writable()
	if err != nil {
		return err
	}
	there, err := r.Exists()
	if err != nil {
		return err
	}
	if there {
		return errorf(orbital.CodeRepositoryExists, "repository %s/%s already exists", r.publisher, r.name)
	}
	ctx := context.Background()
	objects, err := store.List(ctx, ostore.AllKeys())
	if err != nil {
		return err
	}
	if len(objects) > 0 {
		return errorf(orbital.CodeInvalidRepository,
			"cannot create %s/%s: the store already contains %s and is not a repository. A repository can only be created in an empty store",
			r.publisher, r.name, objects[0].Key)
	}
	empty, err := os.CreateTemp("", "orbital-*")
	if err != nil {
		return ioAt(os.TempDir(), err)
	}
	empty.Close()
	defer os.Remove(empty.Name())
	return store.Write(ctx, MarkerKey(), empty.Name(), ostore.Meta{CacheControl: CacheMutable})
}

// Reset empties the repository that is in the store: everything in it is
// deleted, for every platform, and it is a repository with nothing in it.
// What was yanked may be published again.
//
// It fails with [orbital.CodeNoSuchRepository] if the store has no
// repository: what is in a store that is not one is never deleted.
func (r *Repository) Reset() error {
	store, err := r.writable()
	if err != nil {
		return err
	}
	if err := r.require(); err != nil {
		return err
	}
	ctx := context.Background()
	objects, err := store.List(ctx, ostore.AllKeys())
	if err != nil {
		return err
	}
	for _, object := range objects {
		if object.Key == MarkerKey() {
			continue
		}
		if err := store.Delete(ctx, object.Key); err != nil {
			return err
		}
	}
	return nil
}

// Grace is how long an archive that no metadata lists is left before it is
// deleted: long enough that whoever is publishing it has finished.
const Grace = 24 * time.Hour

// sweep deletes what a change left behind for a platform: the archives its
// metadata does not list that are older than [Grace]. A failure to do so is
// no failure of the change: what is not listed harms no reader, and is
// deleted the next time.
func (r *Repository) sweep(platform orbital.Platform) {
	_, _ = r.GC(platform, time.Now().Add(-Grace))
}

// draft is a copy of a platform's metadata that is being changed.
type draft struct {
	dir string
	// tag is the version that was read, or nil if the store had none.
	tag      *ostore.Tag
	metadata *Metadata
}

func (d *draft) discard() {
	d.metadata.Close()
	os.RemoveAll(d.dir)
}

// draft returns a copy of a platform's metadata to change. It is nil if the
// repository has none for the platform, unless one is to be made.
func (r *Repository) draft(platform orbital.Platform, make bool) (made *draft, err error) {
	dir, err := os.MkdirTemp("", "orbital-*")
	if err != nil {
		return nil, ioAt(os.TempDir(), err)
	}
	defer func() {
		if made == nil {
			os.RemoveAll(dir)
		}
	}()
	packed, path := filepath.Join(dir, MetadataFile), filepath.Join(dir, "metadata.db")
	out, err := os.Create(packed)
	if err != nil {
		return nil, ioAt(packed, err)
	}
	got, tag, err := r.source.ReadVersioned(context.Background(), MetadataKey(platform), nil, out)
	if closing := out.Close(); err == nil && closing != nil {
		err = ioAt(packed, closing)
	}
	if err != nil {
		return nil, err
	}
	var metadata *Metadata
	var read *ostore.Tag
	switch {
	case got == ostore.Found:
		file, err := os.Create(path)
		if err != nil {
			return nil, ioAt(path, err)
		}
		err = unpack(packed, file)
		if closing := file.Close(); err == nil && closing != nil {
			err = ioAt(path, closing)
		}
		if err != nil {
			return nil, err
		}
		if metadata, err = OpenMetadata(path); err != nil {
			return nil, err
		}
		read = &tag
	case !make:
		return nil, nil
	default:
		if metadata, err = CreateMetadata(path, r.Repository(), platform); err != nil {
			return nil, err
		}
	}
	if err := r.own(metadata, platform); err != nil {
		metadata.Close()
		return nil, err
	}
	return &draft{dir: dir, tag: read, metadata: metadata}, nil
}

// commit writes a draft back, and discards it. It reports false if the
// store's metadata is no longer what the draft was made from, and nothing
// was written.
func (r *Repository) commit(platform orbital.Platform, draft *draft) (bool, error) {
	defer os.RemoveAll(draft.dir)
	if err := draft.metadata.Close(); err != nil {
		return false, err
	}
	packed := filepath.Join(draft.dir, MetadataFile)
	if err := pack(filepath.Join(draft.dir, "metadata.db"), packed); err != nil {
		return false, err
	}
	when := ostore.Absent
	if draft.tag != nil {
		// nothing says whether it is still what was read
		if !draft.tag.Said() {
			return false, errorf(orbital.CodeInvalidRepository,
				"the store of %s does not report a version for its metadata, so it cannot be changed without risking the loss of concurrent changes", r)
		}
		when = ostore.Is(*draft.tag)
	}
	wrote, err := r.store.WriteIf(context.Background(), MetadataKey(platform), packed, when, ostore.Meta{CacheControl: CacheMutable})
	return wrote == ostore.Written, err
}

func (r *Repository) busy(platform orbital.Platform) error {
	return errorf(orbital.CodeBusy, "%s for %s was modified concurrently on every attempt", r, platform)
}

func (r *Repository) deleteArchives(platform orbital.Platform, removed []orbital.ID) error {
	ctx := context.Background()
	for _, id := range removed {
		if err := r.store.Delete(ctx, ArchiveKey(id, platform)); err != nil {
			return err
		}
	}
	return nil
}

func hasID(ids []orbital.ID, id orbital.ID) bool {
	return slices.ContainsFunc(ids, func(held orbital.ID) bool {
		return held.Name == id.Name && held.Version.Compare(id.Version) == 0
	})
}

// offered is a package that is to be published.
type offered struct {
	path       string
	id         orbital.ID
	header     *orbital.Header
	signatures []*orbital.Signature
	size       uint64
}

// Publish publishes the archives at the paths in channels, and then prunes
// to prune versions of a name in a channel, where 0 keeps everything.
//
// The packages are published by platform, in the order of the platforms'
// names, and each platform's are published whole or not at all: its archives
// are written first, then its metadata, and only then are the archives of
// what was pruned deleted.
//
// It fails with [orbital.CodeNoSuchRepository] if the store has no
// repository, with whatever adding a package to the metadata gives, and with
// [orbital.CodeBusy] if others changed the repository each time.
func (r *Repository) Publish(archives []string, channels []Channel, prune uint32) ([]Published, error) {
	if _, err := r.writable(); err != nil {
		return nil, err
	}
	if err := r.require(); err != nil {
		return nil, err
	}
	// said of nothing to publish too
	if len(channels) == 0 {
		return nil, errorf(orbital.CodeInvalidChannel, "invalid channel: a package must be published to at least one channel")
	}
	byPlatform := map[string][]offered{}
	for _, path := range archives {
		file, err := os.Open(path)
		if err != nil {
			return nil, ioAt(path, err)
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return nil, ioAt(path, err)
		}
		opened, err := archive.Open(file, info.Size())
		file.Close()
		if err != nil {
			return nil, err
		}
		header := opened.Manifest().Header()
		id, err := header.ID()
		if err != nil {
			return nil, err
		}
		platform := header.Platform().String()
		byPlatform[platform] = append(byPlatform[platform], offered{
			path: path, id: id, header: header,
			signatures: opened.Manifest().Signatures(), size: uint64(info.Size()),
		})
	}
	names := make([]string, 0, len(byPlatform))
	for name := range byPlatform {
		names = append(names, name)
	}
	slices.Sort(names)

	published := []Published{}
	for _, name := range names {
		packages := byPlatform[name]
		platform := packages[0].header.Platform()
		done, err := r.publishTo(platform, packages, channels, prune)
		if err != nil {
			return nil, err
		}
		published = append(published, *done)
	}
	return published, nil
}

func (r *Repository) publishTo(platform orbital.Platform, packages []offered, channels []Channel, prune uint32) (*Published, error) {
	var added, had []orbital.ID
	_, done, err := r.attempt(platform, true, false, func(metadata *Metadata) (*step, error) {
		added, had = nil, nil
		for _, pkg := range packages {
			isNew, err := metadata.Add(pkg.header, pkg.signatures, pkg.size, channels)
			if err != nil {
				return nil, err
			}
			switch {
			case isNew:
				added = append(added, pkg.id)
			case !hasID(added, pkg.id) && !hasID(had, pkg.id):
				had = append(had, pkg.id)
			}
		}
		pruned, err := metadata.Prune(prune)
		if err != nil {
			return nil, err
		}
		ctx := context.Background()
		for _, pkg := range packages {
			if hasID(pruned.Removed, pkg.id) {
				continue
			}
			key := ArchiveKey(pkg.id, platform)
			// one that was listed is not about to be deleted: any other is
			// written again, which makes it new
			size, err := r.store.Size(ctx, key)
			if err == nil && !(hasID(had, pkg.id) && size == ostore.Known(pkg.size)) {
				err = r.store.Write(ctx, key, pkg.path, ostore.Meta{CacheControl: CacheImmutable})
			}
			if err != nil {
				return nil, err
			}
		}
		return &step{wrote: true, removed: pruned.Removed}, nil
	})
	if err != nil {
		return nil, err
	}
	kept := func(ids []orbital.ID) []orbital.ID {
		out := []orbital.ID{}
		for _, id := range ids {
			if !hasID(done.removed, id) {
				out = append(out, id)
			}
		}
		inOrder(out)
		return out
	}
	return &Published{Platform: platform, Added: kept(added), Had: kept(had), Removed: done.removed}, nil
}

// each makes a change to the metadata of each of platforms, or of every
// platform the repository has when none is named.
//
// change says whether it changed anything, and what it removed. For a change
// that is about one package, about, a platform that does not have it is
// passed over when no platform is named, and at least one must have it.
func (r *Repository) each(platforms []orbital.Platform, about *orbital.ID, deleteNow bool, change func(orbital.Platform, *Metadata) (bool, []orbital.ID, error)) ([]Changed, error) {
	if _, err := r.writable(); err != nil {
		return nil, err
	}
	if err := r.require(); err != nil {
		return nil, err
	}
	every := platforms == nil
	if every {
		platforms = allPlatforms()
	}
	changed := []Changed{}
	for _, platform := range platforms {
		ended, done, err := r.attempt(platform, false, deleteNow, func(metadata *Metadata) (*step, error) {
			wrote, removed, err := change(platform, metadata)
			switch {
			// a platform that does not have what the change is about is
			// passed over when none is named
			case err != nil && every && errors.Is(err, orbital.CodeNoSuchPackage):
				return nil, nil
			case err != nil:
				return nil, err
			}
			return &step{wrote: wrote, removed: removed}, nil
		})
		switch {
		case err != nil:
			return nil, err
		case ended == attemptDone:
			changed = append(changed, Changed{Platform: platform, Changed: done.wrote, Removed: done.removed})
		case ended == attemptAbsent && about != nil && !every:
			return nil, noSuchPackage(*about)
		}
	}
	if about != nil && len(changed) == 0 {
		return nil, noSuchPackage(*about)
	}
	return changed, nil
}

// step is what one try at a change did to a copy of a platform's metadata:
// whether the copy was changed, and is to be written back, and the packages
// the change removed from it.
type step struct {
	wrote   bool
	removed []orbital.ID
}

// How a change to a platform's metadata ended: the platform has no metadata
// and none was to be made, the change passed the platform over, or the
// change was made, and written if it changed anything.
const (
	attemptAbsent = iota
	attemptPassed
	attemptDone
)

// attempt makes one change to one platform's metadata, as every change is
// made: read it with its version, make the change to a copy, write the copy
// back on the condition that the store's is still what was read, and do it
// over if it was not, tries times at most. Then clear up after it.
// Publishing and every other change are this.
//
// work makes the change to the copy, and writes whatever archives it adds.
// It returns what it did, or nil to pass the platform over. It is run again
// each time the work is done over, so it starts from the metadata as it then
// is.
//
// With make, a platform that has no metadata starts with empty metadata;
// without, it is attemptAbsent. The archives of what was removed are deleted
// now only with deleteNow, which is for what cannot be published again;
// otherwise they are left, and what has been unlisted for [Grace] is
// deleted. It fails with [orbital.CodeBusy] if others changed the platform
// each time.
func (r *Repository) attempt(platform orbital.Platform, make, deleteNow bool, work func(*Metadata) (*step, error)) (int, *step, error) {
	for try := 0; try < tries; try++ {
		draft, err := r.draft(platform, make)
		if err != nil {
			return 0, nil, err
		}
		if draft == nil {
			return attemptAbsent, nil, nil
		}
		done, err := work(draft.metadata)
		if err != nil || done == nil {
			draft.discard()
			return attemptPassed, nil, err
		}
		if !done.wrote {
			draft.discard()
		} else {
			written, err := r.commit(platform, draft)
			if err != nil {
				return 0, nil, err
			}
			if !written {
				continue
			}
		}
		if deleteNow {
			if err := r.deleteArchives(platform, done.removed); err != nil {
				return 0, nil, err
			}
		} else {
			r.sweep(platform)
		}
		return attemptDone, done, nil
	}
	return 0, nil, r.busy(platform)
}

// AddToChannel puts a package in a channel, for each of platforms, or for
// every platform that has it when platforms is nil. It returns the platforms
// that have the package.
//
// It fails with [orbital.CodeNoSuchPackage] if a platform that is named does
// not have the package, or none has it.
func (r *Repository) AddToChannel(id orbital.ID, channel Channel, platforms []orbital.Platform) ([]Changed, error) {
	return r.each(platforms, &id, false, func(_ orbital.Platform, metadata *Metadata) (bool, []orbital.ID, error) {
		added, err := metadata.AddToChannel(id, channel)
		return added, []orbital.ID{}, err
	})
}

// RemoveFromChannel takes a package from a channel, as [Repository.AddToChannel]
// puts it in one. A package taken from its last channel is removed, and its
// archive deleted.
func (r *Repository) RemoveFromChannel(id orbital.ID, channel Channel, platforms []orbital.Platform) ([]Changed, error) {
	return r.each(platforms, &id, false, func(_ orbital.Platform, metadata *Metadata) (bool, []orbital.ID, error) {
		// a package that was not in the channel changes nothing
		taken, err := metadata.RemoveFromChannel(id, channel)
		return taken.Taken > 0 || len(taken.Removed) > 0, taken.Removed, err
	})
}

// Yank yanks a package, for each of platforms, or for every platform that
// has it when platforms is nil. Its archive is deleted, and its name and
// version are not published again.
//
// It fails with [orbital.CodeNoSuchPackage] if a platform that is named does
// not have the package, or none has it.
func (r *Repository) Yank(id orbital.ID, platforms []orbital.Platform) ([]Changed, error) {
	// what is yanked is not published again, so nobody is about to rely on
	// its archive
	return r.each(platforms, &id, true, func(_ orbital.Platform, metadata *Metadata) (bool, []orbital.ID, error) {
		removed, err := metadata.Yank(id)
		return true, removed, err
	})
}

// Prune prunes each of platforms, or every platform the repository has when
// platforms is nil, to count versions of a name in a channel.
func (r *Repository) Prune(count uint32, platforms []orbital.Platform) ([]Changed, error) {
	return r.each(platforms, nil, false, func(_ orbital.Platform, metadata *Metadata) (bool, []orbital.ID, error) {
		pruned, err := metadata.Prune(count)
		return pruned.Taken > 0, pruned.Removed, err
	})
}

// Repair makes the metadata say what there is: it takes out of it every
// package whose archive the store does not have, or has at another size, for
// each of platforms, or for every platform the repository has when platforms
// is nil. It returns what was taken out.
//
// This goes one way. An archive that is gone is not looked for, and one that
// no metadata lists is not put in: nothing says which channels it was in. A
// package taken out this way was not yanked, and can be published again.
func (r *Repository) Repair(platforms []orbital.Platform) ([]Changed, error) {
	return r.each(platforms, nil, false, func(platform orbital.Platform, metadata *Metadata) (bool, []orbital.ID, error) {
		objects, err := r.store.List(context.Background(), PlatformPrefix(platform))
		if err != nil {
			return false, nil, err
		}
		sizes := map[ostore.ObjectKey]uint64{}
		for _, object := range objects {
			sizes[object.Key] = object.Size
		}
		entries, err := metadata.all()
		if err != nil {
			return false, nil, err
		}
		removed := []orbital.ID{}
		for _, entry := range entries {
			id, err := entry.Header.ID()
			if err != nil {
				return false, nil, err
			}
			if size, found := sizes[ArchiveKey(id, platform)]; !found || size != entry.Size {
				if err := metadata.forget(id); err != nil {
					return false, nil, err
				}
				removed = append(removed, id)
			}
		}
		return len(removed) > 0, removed, nil
	})
}

// Check compares a platform's archives with its metadata, and changes
// nothing.
//
// An archive that is not listed harms no reader: it is what a publisher that
// stopped part way leaves, or one that has not finished, and [Repository.GC]
// deletes it. A package that is listed and has no archive cannot be
// installed.
func (r *Repository) Check(platform orbital.Platform) (*Check, error) {
	store, err := r.writable()
	if err != nil {
		return nil, err
	}
	if err := r.require(); err != nil {
		return nil, err
	}
	type listing struct {
		id   orbital.ID
		size uint64
	}
	listed := map[ostore.ObjectKey]listing{}
	draft, err := r.draft(platform, false)
	if err != nil {
		return nil, err
	}
	if draft != nil {
		entries, err := draft.metadata.all()
		draft.discard()
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			id, err := entry.Header.ID()
			if err != nil {
				return nil, err
			}
			listed[ArchiveKey(id, platform)] = listing{id, entry.Size}
		}
	}
	objects, err := store.List(context.Background(), PlatformPrefix(platform))
	if err != nil {
		return nil, err
	}
	check := &Check{Unlisted: []ostore.ObjectKey{}, Missing: []orbital.ID{}}
	for _, object := range objects {
		entry, found := listed[object.Key]
		delete(listed, object.Key)
		switch {
		case found && entry.size != object.Size:
			check.Missing = append(check.Missing, entry.id)
		case !found && IsArchive(object.Key):
			check.Unlisted = append(check.Unlisted, object.Key)
		}
	}
	for _, entry := range listed {
		check.Missing = append(check.Missing, entry.id)
	}
	inOrder(check.Missing)
	return check, nil
}

// GC deletes the archives of a platform that its metadata does not list and
// that were last written before before. It returns their keys, in order.
//
// An archive is written before the metadata that lists it, so one that is
// not listed may be a publisher's that has not finished: before is to be
// long enough ago that none is.
func (r *Repository) GC(platform orbital.Platform, before time.Time) ([]ostore.ObjectKey, error) {
	store, err := r.writable()
	if err != nil {
		return nil, err
	}
	if err := r.require(); err != nil {
		return nil, err
	}
	listed := map[ostore.ObjectKey]bool{}
	draft, err := r.draft(platform, false)
	if err != nil {
		return nil, err
	}
	if draft != nil {
		ids, err := draft.metadata.IDs()
		draft.discard()
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			listed[ArchiveKey(id, platform)] = true
		}
	}
	ctx := context.Background()
	objects, err := store.List(ctx, PlatformPrefix(platform))
	if err != nil {
		return nil, err
	}
	deleted := []ostore.ObjectKey{}
	for _, object := range objects {
		if !IsArchive(object.Key) || listed[object.Key] || !object.Modified.Before(before) {
			continue
		}
		// looked at again just before it goes: one that was written since
		// is somebody's who is publishing it
		still, err := store.List(ctx, object.Key.Prefix())
		if err != nil {
			return nil, err
		}
		old := slices.ContainsFunc(still, func(now ostore.Object) bool {
			return now.Key == object.Key && now.Modified.Before(before)
		})
		if old {
			if err := store.Delete(ctx, object.Key); err != nil {
				return nil, err
			}
			deleted = append(deleted, object.Key)
		}
	}
	return deleted, nil
}

// Operations is what changes a repository and keeps it in order, as
// operations and not as objects of a store.
//
// A repository in a store does each by reading and writing the store's
// objects, which is [Repository]. A repository behind a server would do each
// by asking the server, and need never be made to look like a store. What a
// repository has is read the same way whichever it is: from the copies of
// its metadata that a tree keeps.
type Operations interface {
	// Init: see [Repository.Init].
	Init() error
	// Reset: see [Repository.Reset].
	Reset() error
	// Publish: see [Repository.Publish].
	Publish(archives []string, channels []Channel, prune uint32) ([]Published, error)
	// Yank: see [Repository.Yank].
	Yank(id orbital.ID, platforms []orbital.Platform) ([]Changed, error)
	// AddToChannel: see [Repository.AddToChannel].
	AddToChannel(id orbital.ID, channel Channel, platforms []orbital.Platform) ([]Changed, error)
	// RemoveFromChannel: see [Repository.RemoveFromChannel].
	RemoveFromChannel(id orbital.ID, channel Channel, platforms []orbital.Platform) ([]Changed, error)
	// Prune: see [Repository.Prune].
	Prune(count uint32, platforms []orbital.Platform) ([]Changed, error)
	// Check: see [Repository.Check].
	Check(platform orbital.Platform) (*Check, error)
	// Repair: see [Repository.Repair].
	Repair(platforms []orbital.Platform) ([]Changed, error)
	// GC: see [Repository.GC].
	GC(platform orbital.Platform, before time.Time) ([]ostore.ObjectKey, error)
}

var _ Operations = (*Repository)(nil)
