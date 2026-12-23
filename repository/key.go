package repository

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
)

// The keys of a store's objects, and the names a repository gives its own.
//
// A key is checked once, when it is made, and a store is handed keys that
// are sound: no store checks one again, and each takes the same keys. What a
// listing is asked for is a prefix, which is not a key and is not taken for
// one. And what a repository calls its objects is said here and nowhere
// else.

const (
	// Marker is the name of the empty object at a repository's root that
	// says a repository is there.
	Marker = ".ops"
	// MetadataFile is the name of a platform's metadata, in its directory.
	MetadataFile = "metadata.db.zst"
)

func soundPart(part string) bool { return part != "" && part != "." && part != ".." }

// ObjectKey is the key of an object in a store: a path from the store's
// root, as parts with / between them, none of them empty, "." or "..", and
// with no \ and no NUL in it. The zero value is no key.
type ObjectKey struct{ key string }

// ParseObjectKey checks a key. It fails with [orbital.CodeIO] for what is
// not one.
func ParseObjectKey(text string) (ObjectKey, error) {
	sound := !strings.ContainsAny(text, "\\\x00")
	for part := range strings.SplitSeq(text, "/") {
		sound = sound && soundPart(part)
	}
	if !sound {
		return ObjectKey{}, ioAt(strconv.Quote(text), errors.New("is not a key of a store"))
	}
	return ObjectKey{text}, nil
}

// String returns the key as text.
func (k ObjectKey) String() string { return k.key }

// Prefix returns the prefix that is this key: what lists the object alone,
// and what else begins as it does.
func (k ObjectKey) Prefix() Prefix { return Prefix{k.key} }

// IsArchive reports whether it is the key of an archive.
func (k ObjectKey) IsArchive() bool { return strings.HasSuffix(k.key, ".opkg") }

// MarkerKey returns the key of the object that marks a repository's root.
func MarkerKey() ObjectKey { return ObjectKey{Marker} }

// MetadataKey returns the key of a platform's metadata.
func MetadataKey(platform orbital.Platform) ObjectKey {
	return ObjectKey{platform.String() + "/" + MetadataFile}
}

// ArchiveKey returns the key of a package's archive, for a platform.
func ArchiveKey(id orbital.ID, platform orbital.Platform) ObjectKey {
	return ObjectKey{fmt.Sprintf("%s/%s@%s-%s-%s.opkg", platform, id.Name.Name, id.Version, platform.OS, platform.Arch)}
}

// Prefix is what a listing is asked for: how the keys it gives begin. It is
// every key, the keys under a directory, or the keys that begin as a name
// does. It is not a key, and no object is read or written by one. The zero
// value is every key.
type Prefix struct{ prefix string }

// AllKeys returns the prefix of every key.
func AllKeys() Prefix { return Prefix{} }

// PlatformPrefix returns the prefix of the keys of a platform: its metadata
// and its archives.
func PlatformPrefix(platform orbital.Platform) Prefix { return Prefix{platform.String() + "/"} }

// ParsePrefix checks a prefix. It fails with [orbital.CodeIO] for what no
// key begins with: one with \ or NUL in it, or with a part that is empty,
// "." or "..", but for the last, which may be empty or the beginning of a
// name.
func ParsePrefix(text string) (Prefix, error) {
	parts := strings.Split(text, "/")
	last := parts[len(parts)-1]
	sound := !strings.ContainsAny(text, "\\\x00") && last != ".."
	for _, part := range parts[:len(parts)-1] {
		sound = sound && soundPart(part)
	}
	if !sound {
		return Prefix{}, ioAt(strconv.Quote(text), errors.New("is not a prefix of the keys of a store"))
	}
	return Prefix{text}, nil
}

// String returns the prefix as text.
func (p Prefix) String() string { return p.prefix }
