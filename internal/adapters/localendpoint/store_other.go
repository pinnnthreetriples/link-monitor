//go:build !windows

package localendpoint

import (
	"fmt"
	"os"
)

// createTemp creates a new, empty file in dir whose name matches pattern, as
// os.CreateTemp does. os.CreateTemp already creates it with mode 0600, which is
// the whole of the protection a platform without Windows' DACLs has to give.
func createTemp(dir, pattern string) (*os.File, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, fmt.Errorf("creating a temporary file: %w", err)
	}
	return f, nil
}
