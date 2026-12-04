//go:build windows

package tailscale

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"tailscale.com/client/tailscale/apitype"
)

// Taildrop files come from another machine, so Windows must know they came
// from the network: without the zone stream SmartScreen never warns on a .exe,
// .lnk or .url that landed in Downloads.
func TestAReceivedFileCarriesTheMarkOfTheWeb(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	d := &fakeDaemon{waiting: []apitype.WaitingFile{{Name: "setup.exe"}, {Name: "notes.txt"}}}

	got, err := newTestClient(d, &fakeRunner{}).ReceiveFiles(context.Background(), dir)
	if err != nil || len(got) != 2 {
		t.Fatalf("ReceiveFiles = %v, %v", got, err)
	}
	for _, path := range got {
		stream, readErr := os.ReadFile(path + ":Zone.Identifier")
		if readErr != nil {
			t.Fatalf("reading the zone stream of %s: %v", filepath.Base(path), readErr)
		}
		if string(stream) != "[ZoneTransfer]\r\nZoneId=3\r\n" {
			t.Errorf("zone stream of %s = %q", filepath.Base(path), stream)
		}
		// The stream is separate from the file's own content, which is intact.
		if body, bodyErr := os.ReadFile(path); bodyErr != nil || len(body) == 0 {
			t.Errorf("%s: content = %q, %v; want it intact", filepath.Base(path), body, bodyErr)
		}
	}
}
