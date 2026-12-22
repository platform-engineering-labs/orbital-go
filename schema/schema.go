// Package schema has the Pkl modules that an Opkgfile and a tree's tree.pkl
// amend. They are the Rust repository's: the two hold the same files.
package schema

import "embed"

// Files is the modules, each by its name: opkg.pkl, tree.pkl and what they
// import.
//
//go:embed *.pkl
var Files embed.FS
