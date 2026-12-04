//go:build windows

package localendpoint

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// recordSDDL is the security descriptor the record is created with: a
// protected DACL (D:P, so nothing is inherited from the folder) that grants
// full access to the file's owner, to SYSTEM and to the Administrators group,
// and to nobody else.
//
// This is what keeps the API token in the record away from another account on
// the machine. %LOCALAPPDATA%\LinkMonitor can carry extra ACEs — a sandbox group
// with Modify, for one — and a file that merely inherited them would hand the
// token to exactly the accounts it exists to keep out.
const recordSDDL = "D:P(A;;FA;;;OW)(A;;FA;;;SY)(A;;FA;;;BA)"

// tempAttempts bounds the search for an unused temporary name.
const tempAttempts = 100

// createTemp creates a new, empty file in dir whose name matches pattern (one
// "*" is replaced by random digits, as os.CreateTemp does) with the protected
// DACL in [recordSDDL]. CREATE_NEW means a file that already has the name is an
// error rather than something to open and trust, and no sharing is allowed
// while the handle is open.
func createTemp(dir, pattern string) (*os.File, error) {
	sd, err := windows.SecurityDescriptorFromString(recordSDDL)
	if err != nil {
		return nil, fmt.Errorf("building the record's security descriptor: %w", err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa)) //nolint:gosec // G115: the size of a small fixed struct

	prefix, suffix, _ := strings.Cut(pattern, "*")
	for range tempAttempts {
		suffixRand, err := randomDigits()
		if err != nil {
			return nil, err
		}
		name := filepath.Join(dir, prefix+suffixRand+suffix)
		f, err := createNew(name, sa)
		if errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			continue
		}
		return f, err
	}
	return nil, fmt.Errorf("creating a temporary file in %s: every name was taken", dir)
}

// createNew creates name with sa and hands the handle to os.File.
func createNew(name string, sa *windows.SecurityAttributes) (*os.File, error) {
	namep, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, fmt.Errorf("creating %s: %w", name, err)
	}
	handle, err := windows.CreateFile(namep, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, sa,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("creating %s: %w", name, err)
	}
	return os.NewFile(uintptr(handle), name), nil
}

// randomDigits is the unpredictable part of a temporary file's name.
func randomDigits() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("choosing a temporary file name: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
