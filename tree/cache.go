package tree

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/platform-engineering-labs/opki-go"
	orbital "github.com/platform-engineering-labs/orbital-go"
	"github.com/platform-engineering-labs/orbital-go/archive"
	"github.com/platform-engineering-labs/orbital-go/repository"
)

// A tree's cache: the copies of its repositories' metadata, and the archives
// of packages that were fetched.
//
// Nothing in it is deleted without being asked. Cleaning it keeps what the
// tree can still use, and clearing it keeps nothing.

const (
	// MetadataDir is the directory of a cache that the copies of metadata
	// are in.
	MetadataDir = "metadata"
	// PackagesDir is the directory of a cache that archives are in.
	PackagesDir = "packages"
)

// Cleaned is what cleaning or clearing a cache deleted.
type Cleaned struct {
	// Removed is the files that were deleted, as paths in the cache, in
	// order.
	Removed []string
	// Bytes is how many bytes they were.
	Bytes uint64
}

func metadataKey(publisher opki.Domain, repository orbital.Name, platform orbital.Platform) string {
	return MetadataDir + "/" + publisher.String() + "/" + repository.String() + "/" + platform.String() + ".db"
}

func archiveKey(publisher opki.Domain, file string) string {
	return PackagesDir + "/" + publisher.String() + "/" + file
}

// sweep deletes what is in dir, apart from the files whose paths in the
// cache are in kept, and then every directory that is left empty. It
// returns whether dir itself is left empty.
func sweep(dir, within string, kept map[string]bool, cleaned *Cleaned) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, ioAt(dir, err)
	}
	empty := true
	for _, entry := range entries {
		place := filepath.Join(dir, entry.Name())
		key := entry.Name()
		if within != "" {
			key = within + "/" + key
		}
		// a symlink is deleted, and not followed
		found, err := os.Lstat(place)
		if err != nil {
			return false, ioAt(place, err)
		}
		switch {
		case found.IsDir():
			inner, err := sweep(place, key, kept, cleaned)
			if err != nil {
				return false, err
			}
			if !inner {
				empty = false
			} else if err := os.Remove(place); err != nil {
				return false, ioAt(place, err)
			}
		case kept[key]:
			empty = false
		default:
			if err := os.Remove(place); err != nil {
				return false, ioAt(place, err)
			}
			cleaned.Bytes += uint64(found.Size())
			cleaned.Removed = append(cleaned.Removed, key)
		}
	}
	return empty, nil
}

// MetadataPath returns where the copy of a repository's metadata for
// platform is kept. Which version it is, is kept beside it: see
// [repository.Repository.Refresh].
func (t *Tree) MetadataPath(named repository.RepositoryName, platform orbital.Platform) string {
	return filepath.Join(t.CacheDir(), filepath.FromSlash(metadataKey(named.Publisher, named.Name, platform)))
}

// ArchiveDir returns the directory the archives of a publisher's packages
// are fetched into.
func (t *Tree) ArchiveDir(publisher opki.Domain) string {
	return filepath.Join(t.CacheDir(), PackagesDir, publisher.String())
}

// ArchivePath returns where the archive of the package with header is, if it
// was fetched.
func (t *Tree) ArchivePath(header *orbital.Header) string {
	return filepath.Join(t.ArchiveDir(header.Publisher), archive.FileName(header))
}

// kept returns the files of the cache that cleaning keeps, as paths in the
// cache.
func (t *Tree) kept() (map[string]bool, error) {
	state, err := t.State()
	if err != nil {
		return nil, err
	}
	defer state.Close()
	accepts := t.config.Platform.Accepts()
	kept := map[string]bool{}
	repositories, err := state.Repositories()
	if err != nil {
		return nil, err
	}
	for _, entry := range repositories {
		for _, platform := range accepts {
			key := metadataKey(entry.Address.Publisher, entry.Address.Name, platform)
			kept[key] = true
			kept[key+".tag"] = true
		}
	}
	installed, err := state.Installed()
	if err != nil {
		return nil, err
	}
	for _, one := range installed {
		kept[archiveKey(one.Header.Publisher, archive.FileName(one.Header))] = true
	}
	transactions, err := state.Transactions()
	if err != nil {
		return nil, err
	}
	last := len(transactions) - int(t.config.Reversible)
	for index, listed := range transactions {
		open := listed.Status == StatusOpen
		if !open && index < last {
			continue
		}
		transaction, err := state.Transaction(listed.ID)
		if err != nil {
			return nil, err
		}
		if transaction == nil {
			continue
		}
		for _, operation := range transaction.Operations {
			// what it removed, to install again if it is reversed, and
			// what one that is not finished has still to install
			if operation.Change != ChangeRemove && !open {
				continue
			}
			// An operation says which package and not which platform it
			// is for, so an archive of it for any platform the tree takes
			// is kept.
			id := operation.Package
			for _, platform := range accepts {
				file := id.Name.Name.String() + "@" + id.Version.String() + "-" + platform.String() + ".opkg"
				kept[archiveKey(id.Name.Publisher, file)] = true
			}
		}
	}
	return kept, nil
}

// CacheClean deletes from the cache what the tree has no more use for. What
// is kept:
//
//   - the copies of metadata of the repositories in the trust list, for the
//     platforms the tree takes packages of;
//   - the archives of the packages that are installed;
//   - the archives of the packages that the last transactions removed, as
//     many transactions as the tree's Reversible says, so that they can be
//     reversed;
//   - the archives of every package of a transaction that is open.
//
// Everything else in the cache is deleted, whatever it is. It fails with
// [orbital.CodeReadOnly] if the tree was opened to read.
func (t *Tree) CacheClean() (Cleaned, error) {
	if err := t.writable(); err != nil {
		return Cleaned{}, err
	}
	kept, err := t.kept()
	if err != nil {
		return Cleaned{}, err
	}
	return t.sweep(kept)
}

// CacheClear deletes everything in the cache. It fails with
// [orbital.CodeReadOnly] if the tree was opened to read.
func (t *Tree) CacheClear() (Cleaned, error) {
	if err := t.writable(); err != nil {
		return Cleaned{}, err
	}
	return t.sweep(nil)
}

func (t *Tree) sweep(kept map[string]bool) (Cleaned, error) {
	var cleaned Cleaned
	dir := t.CacheDir()
	if found, err := os.Stat(dir); err != nil || !found.IsDir() {
		return cleaned, nil
	}
	if _, err := sweep(dir, "", kept, &cleaned); err != nil {
		return Cleaned{}, err
	}
	slices.Sort(cleaned.Removed)
	return cleaned, nil
}
