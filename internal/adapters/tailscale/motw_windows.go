//go:build windows

package tailscale

import (
	"errors"
	"fmt"
	"os"
)

// zoneStream is the NTFS alternate data stream Windows reads to learn where a
// file came from, and zoneContent is what says "the Internet": ZoneId 3.
// SmartScreen and Office's Protected View act on it; a file without it is
// treated as one the user made themselves.
const (
	zoneStream  = ":Zone.Identifier"
	zoneContent = "[ZoneTransfer]\r\nZoneId=3\r\n"
)

// markFromInternet writes the Mark of the Web onto a file that has just been
// received from another machine. A volume with no alternate streams (FAT,
// exFAT) refuses, and the caller decides what that is worth.
func markFromInternet(path string) error {
	// path is the file receiveOne has just created under the inbox directory;
	// the stream name is a constant.
	const flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	f, err := os.OpenFile(path+zoneStream, flags, 0o600) //nolint:gosec // G304: see above
	if err != nil {
		return fmt.Errorf("opening the zone stream: %w", err)
	}
	_, writeErr := f.WriteString(zoneContent)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("writing the zone stream: %w", err)
	}
	return nil
}
