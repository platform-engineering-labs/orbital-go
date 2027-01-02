//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"time"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
	"github.com/platform-engineering-labs/orbital-go/solve"
	"github.com/platform-engineering-labs/orbital-go/tree"
)

// Fetching a package to a directory without installing it, for any platform,
// and checking an archive that is in no tree.

// verified verifies the archive at path, as every archive is verified: see
// [verify]. With remote, the certificates of the keys that signed it are
// looked up where the trust lacks them, and kept nowhere.
func verified(remote tree.Remote, path string, expected *orbital.ID, trust *opki.DomainTrust, policy opki.VerifyPolicy) (orbital.ID, *opki.DomainTrust, error) {
	if remote == nil {
		return verify(path, expected, trust, policy, nil)
	}
	return verify(path, expected, trust, policy, func(trust *opki.DomainTrust, signers []opki.KeyID) (*opki.DomainTrust, error) {
		return tree.Covering(remote, trust, signers)
	})
}

// VerifyArchive verifies an archive that is in no tree: that its publisher made it,
// and that it is whole. The publisher's trust is looked up now, and is not
// kept anywhere. It returns the package it is.
//
// It fails with [orbital.CodeIO] and [orbital.CodeInvalidArchive] for what
// cannot be read as a package; with [orbital.CodeTrustLookup]; with
// [orbital.CodeNoSignature] and [orbital.CodeNoValidSignature]; and as
// checking its contents does.
func VerifyArchive(remote tree.Remote, path string, now time.Time) (orbital.ID, error) {
	header, err := headerIn(path)
	if err != nil {
		return orbital.ID{}, err
	}
	trust, err := tree.LookedUp(remote, header.Publisher, nil)
	if err != nil {
		return orbital.ID{}, err
	}
	id, _, err := verified(remote, path, nil, trust, opki.PolicyAt(now))
	return id, err
}

// FetchPackages fetches the package that meets each of requirements, for platform,
// into dir, and says where each archive is, in order. Nothing is installed,
// and what a package needs is not fetched with it.
//
//   - What there is is what the repositories of the trust list that are used
//     list now, for the platforms a machine of platform takes, in the
//     channels the tree takes from each. Their metadata is fetched for this,
//     and the tree's copies are left as they are: so a package can be
//     fetched for a platform the tree is not for.
//   - Which package is the best that has the requirement's name and meets
//     it: of the repository that comes first, and of those the newest.
//   - It is verified as a package that is installed is, against the
//     publisher's trust: the tree's snapshot, or one looked up where that
//     has run out. Nothing of the tree is changed, so the tree may be one
//     that was opened to read.
//
// It fails with [orbital.CodeNoSuchPackage] where nothing meets a
// requirement, as reading a repository does, and as verifying a package
// does: what was fetched and does not verify is deleted.
func FetchPackages(t *tree.Tree, remote tree.Remote, requirements []orbital.Requirement, platform orbital.Platform,
	dir string, now time.Time) ([]string, error) {
	entries, err := used(t)
	if err != nil {
		return nil, err
	}
	offline := t.Security() == tree.SecurityOffline
	policy := t.VerifyPolicy(now)
	scratch, err := os.MkdirTemp("", "orbital-*")
	if err != nil {
		return nil, ioAt(os.TempDir(), err)
	}
	defer os.RemoveAll(scratch)
	trusts := map[opki.Domain]*opki.DomainTrust{}
	pool, err := solve.NewPool(platform)
	if err != nil {
		return nil, err
	}
	// where each package is listed: the first repository that has it
	type place struct {
		entry tree.TrustEntry
		found repository.Entry
	}
	listed := map[orbital.ID]place{}
	accepts := platform.Accepts()
	for index, entry := range entries {
		publisher := entry.Address.Publisher
		if trusts[publisher] == nil {
			if trusts[publisher], err = trustToRead(t, remote, publisher, now); err != nil {
				return nil, err
			}
		}
		copies, trust, err := fresh(t, remote, entry, accepts[:], scratch, trusts[publisher], policy)
		if err != nil {
			return nil, err
		}
		trusts[publisher] = trust
		for _, one := range copies {
			found, err := entriesOf(one.kept, t.ChannelsOf(entry), false)
			if err != nil {
				return nil, err
			}
			for _, each := range found {
				id, err := each.Header.ID()
				if err != nil {
					return nil, err
				}
				added, err := pool.Add(each.Header, uint32(index))
				if err != nil {
					return nil, err
				}
				if added {
					listed[id] = place{entry, each}
				}
			}
		}
	}
	// which package each is, and where its archive would go: said for all
	// of them before any is written
	type choice struct {
		id   orbital.ID
		at   place
		path string
	}
	var chosen []choice
	for _, requirement := range requirements {
		var best *orbital.Header
		for _, header := range pool.Candidates(requirement.Name) {
			if solve.Meets(header, requirement) {
				best = header
				break
			}
		}
		if best == nil {
			return nil, errorf(orbital.CodeNoSuchPackage, "package %s not found", requirement.Name)
		}
		id, err := best.ID()
		if err != nil {
			return nil, err
		}
		at, isListed := listed[id]
		if !isListed {
			return nil, noSuchPackage(id)
		}
		path := filepath.Join(dir, archive.FileName(at.found.Header))
		// an archive's name does not say whose it is
		for _, other := range chosen {
			if other.path == path && other.id != id {
				return nil, errorf(orbital.CodeInvalidRequest,
					"%s and %s: their archives have the same file name and would overwrite each other: fetch them to separate directories", id, other.id)
			}
		}
		if isFile(path) {
			there, err := headerIn(path)
			same := false
			if err == nil {
				held, err := there.ID()
				same = err == nil && held == id
			}
			if !same {
				return nil, errorf(orbital.CodeInvalidRequest,
					"%s: a file already exists there and is not the package that would be fetched", path)
			}
		}
		chosen = append(chosen, choice{id, at, path})
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, ioAt(dir, err)
	}
	var fetched []string
	for _, one := range chosen {
		id, at := one.id, one.at
		now, err := t.Located(remote, at.entry)
		if err != nil {
			return nil, err
		}
		source, err := remote.Source(now)
		if err != nil {
			return nil, err
		}
		publisher := at.entry.Address.Publisher
		counted := &counted{Source: source, tree: t, id: id, size: at.found.Size}
		t.Report(tree.Event{Kind: tree.EventFetching, ID: id, Size: at.found.Size})
		path, err := repository.New(counted, at.entry.Repository()).Fetch(at.found, dir)
		if err != nil {
			return nil, err
		}
		reach := remote
		if offline {
			reach = nil
		}
		_, trust, err := verified(reach, path, &id, trusts[publisher], policy)
		if err != nil {
			os.Remove(path)
			return nil, err
		}
		trusts[publisher] = trust
		t.Report(tree.Event{Kind: tree.EventVerified, ID: id})
		t.Logger().Info("fetched a package", "package", id.String(), "repository", at.entry.Repository(), "to", path)
		fetched = append(fetched, path)
	}
	return fetched, nil
}
