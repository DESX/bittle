//go:build !unix

package guard

// private does nothing here: on Windows the file's mode means nothing, and
// what keeps it private is the folder's access list (see docs/SECURITY.md).
func private(string) error { return nil }
