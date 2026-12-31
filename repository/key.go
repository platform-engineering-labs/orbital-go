package repository

import (
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
	ostore "github.com/platform-engineering-labs/ostore-go"
)

// The names a repository gives its objects in an ostore store.
//
// What a repository calls its objects is said here and nowhere else.

const (
	// Marker is the name of the empty object at a repository's root that
	// says a repository is there.
	Marker = ".ops"
	// MetadataFile is the name of a platform's metadata, in its directory.
	MetadataFile = "metadata.db.zst"
)

func mustKey(text string) ostore.ObjectKey {
	key, err := ostore.NewObjectKey(text)
	if err != nil {
		panic(err)
	}
	return key
}

func mustPrefix(text string) ostore.Prefix {
	prefix, err := ostore.ParsePrefix(text)
	if err != nil {
		panic(err)
	}
	return prefix
}

// MarkerKey returns the key of the object that marks a repository's root.
func MarkerKey() ostore.ObjectKey { return mustKey(Marker) }

// MetadataKey returns the key of a platform's metadata.
func MetadataKey(platform orbital.Platform) ostore.ObjectKey {
	return mustKey(platform.String() + "/" + MetadataFile)
}

// ArchiveKey returns the key of a package's archive, for a platform.
func ArchiveKey(id orbital.ID, platform orbital.Platform) ostore.ObjectKey {
	return mustKey(platform.String() + "/" + id.ArchiveName(platform))
}

// IsArchive reports whether key is the key of an archive.
func IsArchive(key ostore.ObjectKey) bool { return strings.HasSuffix(key.String(), ".opkg") }

// PlatformPrefix returns the prefix of the keys of a platform: its metadata
// and its archives.
func PlatformPrefix(platform orbital.Platform) ostore.Prefix {
	return mustPrefix(platform.String() + "/")
}
