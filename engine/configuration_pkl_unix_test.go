//go:build unix && libpkl && libpkl_static

package engine_test

import (
	"testing"

	"github.com/platform-engineering-labs/orbital-go/treefile"
)

// The tests of this package evaluate no Pkl, and are built with none. This
// one is built where there is Pkl: it is the test of a tree that is opened
// with its configuration given, against a file that is read by evaluating
// it. It is here and not in the package treefile for what it is made of,
// which is this package's tests'.

func TestATreeIsOpenedWithItsConfigurationGivenAndNotEvaluated(t *testing.T) {
	aTreeIsOpenedWithItsConfigurationGiven(t, treefile.Config(t.Context()), "pkl")
}
