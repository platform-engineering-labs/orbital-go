//go:build !unix

package tree

func private(dir, file string) error { return nil }
