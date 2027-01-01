package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/tree"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// Obtained is a package that was got, and is ready to install.
type Obtained struct {
	ID orbital.ID
	// Path is where its archive is, in the tree's cache.
	Path string
	// Fetched is whether it was fetched from a repository now, and not there
	// already.
	Fetched bool
}

func errorf(code orbital.Code, format string, args ...any) *orbital.Error {
	return &orbital.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func ioAt(path string, err error) error {
	return &orbital.Error{Code: orbital.CodeIO, Message: path + ": " + err.Error(), Err: err}
}

func noSuchPackage(id orbital.ID) error {
	return errorf(orbital.CodeNoSuchPackage, "package %s not found", id)
}

// verifying is what a package is verified against: the publisher's trust,
// which grows as the certificates of the keys that signed are looked up.
type verifying struct {
	tree   *tree.Tree
	remote tree.Remote
	trust  *opki.DomainTrust
	policy opki.VerifyPolicy
}

// verify verifies the archive at path: that it is a package its publisher
// made, and whole. Its manifest verifies against the trust, and its payload
// holds every file the manifest describes. The trust is first made to cover
// the keys that signed it, with cover, where there is one. With expected, it
// is also that package and no other. It returns the package it is, and the
// trust as it now is.
//
// This is the one check of an archive: of one that is in the cache, of one
// that was fetched to install or to keep, and of one that was given as a
// file.
func verify(path string, expected *orbital.ID, trust *opki.DomainTrust, policy opki.VerifyPolicy,
	cover func(*opki.DomainTrust, []opki.KeyID) (*opki.DomainTrust, error)) (orbital.ID, *opki.DomainTrust, error) {
	var none orbital.ID
	file, err := os.Open(path)
	if err != nil {
		return none, trust, ioAt(path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return none, trust, ioAt(path, err)
	}
	opened, err := archive.Open(file, info.Size())
	if err != nil {
		return none, trust, err
	}
	id, err := opened.Manifest().Header().ID()
	if expected != nil && (err != nil || id != *expected) {
		return none, trust, errorf(orbital.CodeInvalidArchive, "%s is a different package, expected %s", path, *expected)
	}
	if err != nil {
		return none, trust, err
	}
	if cover != nil {
		var signers []opki.KeyID
		for _, signature := range opened.Manifest().Signatures() {
			signers = append(signers, signature.KeyID())
		}
		more, err := cover(trust, signers)
		if err != nil {
			return none, trust, err
		}
		if more != nil {
			trust = more
		}
	}
	if _, err := opened.Manifest().Verify(trust, policy); err != nil {
		return none, trust, err
	}
	return id, trust, opened.CheckContents()
}

// check is [verify], of an archive that is to be the package id, with the
// trust kept as it grows.
func (v *verifying) check(path string, id orbital.ID) error {
	_, trust, err := verify(path, &id, v.trust, v.policy, func(trust *opki.DomainTrust, signers []opki.KeyID) (*opki.DomainTrust, error) {
		return v.tree.Cover(v.remote, trust, signers)
	})
	v.trust = trust
	return err
}

func discard(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return ioAt(path, err)
	}
	return nil
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Obtain gets the packages ids into the tree's cache, each verified, and
// says where each is, in the order asked.
//
// A package is looked for in the cache first, as an archive for any platform
// the tree takes packages of. One that is there and does not verify is
// deleted, and looked for in the repositories like one that was not there.
// Then in the repositories of the trust list that are used, in the order
// they come: the first whose copy of metadata lists the package, in a
// channel the tree takes from it, is where it is fetched from. What is
// fetched and does not verify is deleted, and is an error.
//
// The publisher's trust is the tree's snapshot, looked up again where it has
// run out, and with the certificates of the keys that signed a package
// looked up where it does not have them, as [tree.Tree.Refresh] does it.
// Nothing else is refreshed: a package is found in the copies of metadata
// the tree has.
//
// It fails with [orbital.CodeReadOnly] if the tree was opened to read; with
// [orbital.CodeNoTrust] and [orbital.CodeTrustLookup], as a refresh does;
// with [orbital.CodeNoSuchPackage] if a package is not in the cache and no
// repository lists it; with [orbital.CodeInvalidArchive],
// [orbital.CodeNoSignature], [orbital.CodeNoValidSignature] and as checking
// an archive's contents does, for what was fetched; and as the remote and
// reading a repository do.
func Obtain(t *tree.Tree, remote tree.Remote, ids []orbital.ID, now time.Time) ([]Obtained, error) {
	return ObtainWith(t, remote, ids, nil, now)
}

// ObtainWith is [Obtain], with packages that were given as files: files says
// where the archive of each is.
//
// One of these is not looked for in the cache or in a repository. Its
// archive is verified as one that was fetched is, and then copied into the
// tree's cache, where it is kept as any package's is. One that does not
// verify is an error, and the file that was given is left as it is.
//
// Its publisher need have no repository in the trust list: the trust is
// looked up, and kept, as for any publisher.
func ObtainWith(
	t *tree.Tree, remote tree.Remote, ids []orbital.ID, files map[orbital.ID]string, now time.Time,
) ([]Obtained, error) {
	if t.Access() != tree.Writable {
		return nil, errorf(orbital.CodeReadOnly, "%s was opened read-only and cannot be changed", t.Root())
	}
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	entries, err := state.Repositories()
	state.Close()
	if err != nil {
		return nil, err
	}
	policy := t.VerifyPolicy(now)
	accepts := t.Config().Platform.Accepts()
	trusts := map[opki.Domain]*verifying{}
	var all []Obtained
	for _, id := range ids {
		publisher := id.Name.Publisher
		against := trusts[publisher]
		if against == nil {
			trust, err := t.FreshTrust(remote, publisher, now)
			if err != nil {
				return nil, err
			}
			against = &verifying{tree: t, remote: remote, trust: trust, policy: policy}
			trusts[publisher] = against
		}
		if given, isFile := files[id]; isFile {
			got, err := keep(t, given, id, against)
			if err != nil {
				return nil, err
			}
			all = append(all, *got)
			continue
		}
		got, err := obtainOne(t, remote, entries, accepts[:], id, against)
		if err != nil {
			return nil, err
		}
		all = append(all, *got)
	}
	return all, nil
}

func obtainOne(t *tree.Tree, remote tree.Remote, entries []tree.TrustEntry, accepts []orbital.Platform,
	id orbital.ID, against *verifying) (*Obtained, error) {
	publisher := id.Name.Publisher
	dir := t.ArchiveDir(publisher)
	for _, platform := range accepts {
		path := filepath.Join(dir, id.ArchiveName(platform))
		if !isFile(path) {
			continue
		}
		failed := against.check(path, id)
		if failed != nil {
			t.Logger().Warn("deleting an unusable cached archive", "path", path, "why", failed.Error())
		}
		if failed == nil {
			t.Logger().Debug("found a package in the cache", "package", id.String(), "path", path)
			t.Report(tree.Event{Kind: tree.EventCached, ID: id})
			return &Obtained{ID: id, Path: path}, nil
		}
		if err := discard(path); err != nil {
			return nil, err
		}
	}
	for _, entry := range entries {
		if !entry.Enabled || entry.Address.Publisher != publisher {
			continue
		}
		for _, platform := range accepts {
			listed, err := listedIn(t.MetadataPath(entry.Repository(), platform), id)
			if err != nil {
				return nil, err
			}
			if listed == nil || !slices.ContainsFunc(listed.Channels, func(held repository.Channel) bool {
				return slices.Contains(t.ChannelsOf(entry), held)
			}) {
				continue
			}
			at, err := t.Located(remote, entry)
			if err != nil {
				return nil, err
			}
			source, err := remote.Source(at)
			if err != nil {
				return nil, err
			}
			counted := &counted{Source: source, tree: t, id: id, size: listed.Size}
			t.Report(tree.Event{Kind: tree.EventFetching, ID: id, Size: listed.Size})
			path, err := repository.New(counted, entry.Repository()).Fetch(*listed, dir)
			if err != nil {
				return nil, err
			}
			if err := against.check(path, id); err != nil {
				if gone := discard(path); gone != nil {
					return nil, gone
				}
				return nil, err
			}
			t.Report(tree.Event{Kind: tree.EventVerified, ID: id})
			t.Logger().Debug("fetched a package", "package", id.String(), "repository", entry.Repository())
			return &Obtained{ID: id, Path: path, Fetched: true}, nil
		}
	}
	return nil, noSuchPackage(id)
}

// listedIn returns the package id as the copy of metadata at kept has it, or
// nil if there is no copy or it does not list the package.
func listedIn(kept string, id orbital.ID) (*repository.Entry, error) {
	if !isFile(kept) {
		return nil, nil
	}
	metadata, err := repository.OpenMetadataReadOnly(kept)
	if err != nil {
		return nil, err
	}
	defer metadata.Close()
	return metadata.Get(id)
}

// saidEvery is how many bytes come between one saying of how a fetch stands
// and the next.
const saidEvery = 64 * 1024

// counted is a repository's store, with what is read of a package said as
// it comes.
type counted struct {
	ostore.Source
	tree *tree.Tree
	id   orbital.ID
	size uint64
}

func (c *counted) Read(ctx context.Context, key ostore.ObjectKey, to io.Writer) (bool, error) {
	return c.Source.Read(ctx, key, &counting{to: to, of: c})
}

type counting struct {
	to            io.Writer
	of            *counted
	fetched, said uint64
}

func (c *counting) Write(bytes []byte) (int, error) {
	written, err := c.to.Write(bytes)
	c.fetched += uint64(written)
	if c.fetched-c.said >= saidEvery || (c.fetched == c.of.size && c.said != c.fetched) {
		c.said = c.fetched
		c.of.tree.Report(tree.Event{Kind: tree.EventFetching, ID: c.of.id, Fetched: c.fetched, Size: c.of.size})
	}
	return written, err
}

// keep copies the archive of a package that was given as a file into the
// tree's cache, and verifies the copy: so that what is kept is what was
// verified, whatever becomes of the file meanwhile.
func keep(t *tree.Tree, given string, id orbital.ID, against *verifying) (*Obtained, error) {
	from, err := os.Open(given)
	if err != nil {
		return nil, ioAt(given, err)
	}
	defer from.Close()
	dir := t.ArchiveDir(id.Name.Publisher)
	if err := repository.MakeDirs(dir); err != nil {
		return nil, err
	}
	staged, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return nil, ioAt(dir, err)
	}
	copied := staged.Name()
	defer os.Remove(copied)
	_, err = io.Copy(staged, from)
	if closing := staged.Close(); err == nil {
		err = closing
	}
	if err != nil {
		return nil, ioAt(given, err)
	}
	if err := against.check(copied, id); err != nil {
		// what is said of it is said of the file that was given
		var said *orbital.Error
		if errors.As(err, &said) && said.Code == orbital.CodeInvalidArchive {
			return nil, &orbital.Error{Code: said.Code, Message: strings.ReplaceAll(said.Message, copied, given), Err: said.Err}
		}
		return nil, err
	}
	header, err := headerOf(copied)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, archive.FileName(header))
	// what is kept is read by whoever uses the tree
	if err := os.Chmod(copied, 0o644); err != nil {
		return nil, ioAt(copied, err)
	}
	if err := os.Rename(copied, path); err != nil {
		return nil, ioAt(path, err)
	}
	t.Report(tree.Event{Kind: tree.EventVerified, ID: id})
	t.Logger().Debug("a package was provided as a file and is now stored in the cache", "package", id.String(), "file", given)
	return &Obtained{ID: id, Path: path}, nil
}

// headerOf reads the header of the archive at path.
func headerOf(path string) (*orbital.Header, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, ioAt(path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, ioAt(path, err)
	}
	opened, err := archive.Open(file, info.Size())
	if err != nil {
		return nil, err
	}
	return opened.Manifest().Header(), nil
}
