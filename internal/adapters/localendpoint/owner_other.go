//go:build !windows

package localendpoint

// checkOwner has nothing to check away from Windows: the record is written
// with mode 0600 in a directory only its user can write.
func checkOwner(string) error { return nil }
