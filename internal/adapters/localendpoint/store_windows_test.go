//go:build windows

package localendpoint

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAllAccess is FILE_ALL_ACCESS, which x/sys/windows does not name: what the
// "FA" in the record's SDDL expands to.
const fileAllAccess = 0x1F01FF

// aceSIDs reads back the DACL of path and returns who it grants access to and
// whether it is protected from inheritance.
func aceSIDs(t *testing.T, path string) (sids []string, protected bool) {
	t.Helper()

	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("reading the security descriptor of %s: %v", path, err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("reading the descriptor's control bits: %v", err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("reading the DACL of %s: %v (nil: %t)", path, err, dacl == nil)
	}
	for i := range dacl.AceCount {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			t.Fatalf("reading ACE %d: %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Errorf("ACE %d has type %d, want an allow entry", i, ace.Header.AceType)
		}
		if ace.Mask != fileAllAccess {
			t.Errorf("ACE %d grants %#x, want full access", i, ace.Mask)
		}
		sids = append(sids, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
	}
	slices.Sort(sids)
	return sids, control&windows.SE_DACL_PROTECTED != 0
}

// TestTheRecordIsWrittenWithAProtectedDACL reads the DACL back from a real file:
// the token in the record is only worth having if nobody but the owner, SYSTEM
// and the Administrators can open it, whatever the folder it sits in grants.
func TestTheRecordIsWrittenWithAProtectedDACL(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), fileName)
	want := []string{"S-1-3-4", "S-1-5-18", "S-1-5-32-544"} // Owner Rights, SYSTEM, Administrators

	// Twice, because the second write renames over the first and the protection
	// must survive the replacement, not only the first creation.
	for _, body := range []string{"first\n", "second\n"} {
		if err := (osFiles{}).writeFile(path, []byte(body)); err != nil {
			t.Fatalf("writeFile() = %v", err)
		}
		got, protected := aceSIDs(t, path)
		if !protected {
			t.Errorf("the DACL of the record is not protected: it inherits from the folder")
		}
		if !slices.Equal(got, want) {
			t.Errorf("the record grants access to %v, want exactly %v", got, want)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != body {
			t.Errorf("the owner reads %q, %v; want %q", data, err, body)
		}
	}

	left, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp"))
	if err != nil || len(left) != 0 {
		t.Errorf("temporary files left behind: %v, %v", left, err)
	}
}
