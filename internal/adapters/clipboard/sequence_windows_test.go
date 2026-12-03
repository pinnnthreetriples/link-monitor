//go:build windows

package clipboard

import (
	"math"
	"testing"
)

// Zero is what an empty, untouched clipboard reports after sign-in or resume;
// it must read as a position, not as a missing clipboard.
func TestSequenceZeroIsAValueNotAFailure(t *testing.T) {
	if got, err := sequenceOf(0); err != nil || got != 0 {
		t.Fatalf("sequenceOf(0) = %d, %v; want 0 and no error", got, err)
	}
	if got, err := sequenceOf(12); err != nil || got != 12 {
		t.Fatalf("sequenceOf(12) = %d, %v; want 12 and no error", got, err)
	}
	if _, err := sequenceOf(uintptr(math.MaxUint32) + 1); err == nil {
		t.Fatal("sequenceOf accepted a value past a DWORD")
	}
}
