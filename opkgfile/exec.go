//go:build !libpkl

package opkgfile

// InProcess reports whether Pkl is evaluated in the program itself, by the
// library libpkl, and not by running the pkl command. It is what the program
// was built with: the tag libpkl.
const InProcess = false
