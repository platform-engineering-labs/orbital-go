package engine

import (
	"slices"
	"strings"

	orbital "github.com/platform-engineering-labs/orbital-go"
)

// Finding packages by what they are: what their headers say of them.

// tagged is one thing a header's metadata is to say: the value at a key of a
// namespace is one of some values.
type tagged struct {
	namespace, key string
	values         []string
}

// Query is what a package is asked to be, to be found. Every condition has
// to hold, and a query with none, which the zero value is, matches every
// package. It is a plain value: a condition is added to a copy, and the one
// it was added to is as it was.
type Query struct {
	metadata []tagged
	// texts is the texts to find, each in lower case.
	texts []string
}

// NewQuery returns a query that matches every package.
func NewQuery() Query { return Query{} }

// Metadata returns the query with one more condition: the header's metadata
// has, in namespace at key, one of values, exactly as written. A header
// without the namespace or the key does not match, and no value at all
// matches nothing.
func (q Query) Metadata(namespace, key string, values ...string) Query {
	q.metadata = append(slices.Clone(q.metadata), tagged{namespace: namespace, key: key, values: slices.Clone(values)})
	return q
}

// Text returns the query with one more condition: text is in the package's
// name, written with its publisher, or in its summary or its description,
// whatever the case of the letters.
func (q Query) Text(text string) Query {
	q.texts = append(slices.Clone(q.texts), strings.ToLower(text))
	return q
}

// Matches reports whether the package a header describes is what is asked
// for.
func (q Query) Matches(header *orbital.Header) bool {
	for _, wanted := range q.metadata {
		value, found := header.Metadata[wanted.namespace][wanted.key]
		if !found || !slices.Contains(wanted.values, value) {
			return false
		}
	}
	if len(q.texts) == 0 {
		return true
	}
	said := []string{
		strings.ToLower(header.PackageName().String()),
		strings.ToLower(header.Summary),
		strings.ToLower(header.Description),
	}
	for _, text := range q.texts {
		if !slices.ContainsFunc(said, func(part string) bool { return strings.Contains(part, text) }) {
			return false
		}
	}
	return true
}
