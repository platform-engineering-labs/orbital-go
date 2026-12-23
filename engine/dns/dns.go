// Package dns makes what is outside a tree with opki's resolver, which reads
// DNS and validates it with DNSSEC. It is apart from package engine so that
// a program which looks nothing up does not carry a resolver.
package dns

import (
	"github.com/platform-engineering-labs/opki-go/resolver"
	"github.com/platform-engineering-labs/orbital-go/engine"
)

// New returns what is outside a tree, with the resolvers of the machine, and
// the public ones where those do not validate, unless options say otherwise.
func New(options ...resolver.Option) (*engine.Online, error) {
	lookup, err := resolver.New(options...)
	if err != nil {
		return nil, err
	}
	return engine.NewOnline(lookup), nil
}
