//go:build windows

package ui

import (
	"fmt"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// systemDirectory is the seam for the Windows system directory; tests replace
// it so that no assertion depends on where this machine keeps System32.
var systemDirectory = windows.GetSystemDirectory

// system32Path joins elem onto the system directory. Programs are started by
// absolute path, never by a bare name: a bare name is resolved through PATH,
// and a writable directory ahead of System32 would let a planted executable
// run in its place.
func system32Path(elem ...string) (string, error) {
	dir, err := systemDirectory()
	if err != nil {
		return "", fmt.Errorf("finding the Windows system directory: %w", err)
	}
	return filepath.Join(append([]string{dir}, elem...)...), nil
}

// openCommand returns the command that hands a URL to the user's default
// browser.
//
// rundll32 is used rather than `cmd /c start` because it takes the URL as one
// argument with no shell in the way: nothing re-reads `&`, `^` or `%` on the
// way through, and no console window flashes up.
func openCommand(rawURL string) (name string, args []string, err error) {
	name, err = system32Path("rundll32.exe")
	if err != nil {
		return "", nil, err
	}
	return name, []string{"url.dll,FileProtocolHandler", rawURL}, nil
}
