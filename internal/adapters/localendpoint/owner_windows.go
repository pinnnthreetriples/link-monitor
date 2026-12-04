//go:build windows

package localendpoint

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// checkOwner refuses a record that this account did not write.
//
// The record is created with a protected DACL, but the folder it lives in can
// grant other accounts the right to delete its children — on the work PC a
// sandbox group holds exactly that — and such an account could delete the
// record and plant its own, pointing this program's peer and its Explorer
// item at a listener of theirs. What it cannot do is make the planted file
// owned by this user, so the owner is the check: this user, or the
// Administrators group, which owns what an elevated copy of this user writes.
// An absent file is left for readFile to report as absent.
func checkOwner(path string) error { return checkOwnerWith(path, trustedOwner) }

// checkOwnerWith is checkOwner with the trust decision passed in, for a test.
func checkOwnerWith(path string, trusted func(*windows.SID) bool) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil
		}
		return fmt.Errorf("reading the owner of %s: %w", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("reading the owner of %s: %w", path, err)
	}
	if !trusted(owner) {
		return fmt.Errorf("%s was written by another account: %w", path, ErrStale)
	}
	return nil
}

// trustedOwner reports whether owner is this process's user or the
// Administrators group.
func trustedOwner(owner *windows.SID) bool {
	if owner == nil {
		return false
	}
	if user, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && owner.Equals(user.User.Sid) {
		return true
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	return err == nil && owner.Equals(admins)
}
