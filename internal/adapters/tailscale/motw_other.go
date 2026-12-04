//go:build !windows

package tailscale

// markFromInternet does nothing off Windows, which has no Mark of the Web.
func markFromInternet(string) error { return nil }
