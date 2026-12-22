//go:build !unix

package archive

// syncDir does nothing where a directory cannot be written on its own.
func syncDir(string) error { return nil }
