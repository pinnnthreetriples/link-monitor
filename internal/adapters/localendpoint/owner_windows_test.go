//go:build windows

package localendpoint

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestARecordThisAccountWroteIsTrusted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "endpoint.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkOwner(path); err != nil {
		t.Fatalf("checkOwner() = %v for a file this process wrote", err)
	}
	if err := checkOwner(filepath.Join(t.TempDir(), "absent.json")); err != nil {
		t.Fatalf("checkOwner() = %v for an absent file, want it left to readFile", err)
	}
}

// Another account's SID is never trusted. SYSTEM stands in for it: a test
// cannot create a file owned by another account without privileges.
func TestAnotherAccountIsNotATrustedOwner(t *testing.T) {
	for _, kind := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinWorldSid} {
		sid, err := windows.CreateWellKnownSid(kind)
		if err != nil {
			t.Fatal(err)
		}
		if trustedOwner(sid) {
			t.Errorf("trustedOwner(%s) = true, want false", sid)
		}
	}
	if trustedOwner(nil) {
		t.Error("trustedOwner(nil) = true")
	}
}

// What the refusal carries: ErrStale, so a planted record reads as "not running".
func TestAForeignRecordReadsAsStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "endpoint.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkOwnerWith(path, func(*windows.SID) bool { return false })
	if !errors.Is(err, ErrStale) || !NotRunning(err) {
		t.Fatalf("foreign-record error %v does not answer ErrStale / NotRunning", err)
	}
}
