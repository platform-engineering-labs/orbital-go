//go:build !libpkl || !libpkl_static

package schema

// This file is built only when the tags are missing, and does not compile:
// the name below is what the compiler then says.
var _ = orbital_go_is_built_with_the_tags_libpkl_and_libpkl_static_see_the_package_schema
