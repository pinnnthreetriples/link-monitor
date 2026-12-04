package tailscale

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tailscale.com/client/tailscale/apitype"
)

// safeBase must apply foldersync.SafeRel's rules to a single inbox name. The
// daemon pre-filters most of these today; this is what holds if it ever stops.
func TestSafeBaseRefusesWhatTheSharedFolderRefuses(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"a.txt:hidden", "a::$DATA", "NUL", "nul.txt", "con.txt", "COM1", "lpt9.log", "COM²",
		"CONIN$", "x.exe.", "invoice\u202egpj.exe", "a\u2066b", "a\u200fb",
	} {
		if got, err := safeBase(name); !errors.Is(err, errUnsafeName) {
			t.Errorf("safeBase(%q) = %q, %v; want errUnsafeName", name, got, err)
		}
	}
}

func TestSafeBaseStillAcceptsPlainNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"report.txt", "заметки.txt", "archive.tar.gz", "console.txt", "a b (1).pdf"} {
		got, err := safeBase(name)
		if err != nil || got != name {
			t.Errorf("safeBase(%q) = %q, %v; want it accepted unchanged", name, got, err)
		}
	}
}

func TestAnInboxEntryWithAnAlternateStreamNameIsNeverWritten(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	d := &fakeDaemon{waiting: []apitype.WaitingFile{{Name: "a.txt:hidden"}}}

	got, err := newTestClient(d, &fakeRunner{}).ReceiveFiles(context.Background(), dir)
	if !errors.Is(err, errUnsafeName) || len(got) != 0 {
		t.Fatalf("ReceiveFiles = %v, %v; want errUnsafeName and nothing written", got, err)
	}
	if entries, readErr := os.ReadDir(dir); readErr != nil || len(entries) != 0 {
		t.Errorf("directory holds %d entries (read error %v), want none", len(entries), readErr)
	}
}

// A failure to mark a file is logged and the file is kept: it arrived, and the
// inbox entry is still cleared.
func TestAFileThatCannotBeMarkedIsStillKeptAndTheFailureIsLoggedWithoutItsContents(t *testing.T) {
	t.Parallel()

	var logged bytes.Buffer
	dir := t.TempDir()
	d := &fakeDaemon{waiting: []apitype.WaitingFile{{Name: "notes.txt"}}}
	c := newTestClient(d, &fakeRunner{})
	c.log = slog.New(slog.NewTextHandler(&logged, nil))
	c.markWeb = func(string) error { return errBoom }

	got, err := c.ReceiveFiles(context.Background(), dir)
	if err != nil || len(got) != 1 {
		t.Fatalf("ReceiveFiles = %v, %v; want the file kept", got, err)
	}
	if body, readErr := os.ReadFile(filepath.Join(dir, "notes.txt")); readErr != nil ||
		string(body) != "contents of notes.txt" {
		t.Errorf("file = %q, %v; want it intact", body, readErr)
	}
	if deleted := d.deletedNames(); len(deleted) != 1 {
		t.Errorf("cleared %v from the inbox, want the entry cleared", deleted)
	}
	if !strings.Contains(logged.String(), "notes.txt") || !strings.Contains(logged.String(), errBoom.Error()) {
		t.Errorf("log = %q, want the file and the failure named", logged.String())
	}
	if strings.Contains(logged.String(), "contents of") {
		t.Errorf("log = %q, must not carry the file's contents", logged.String())
	}
}

// A refused name stays in the inbox but does not block the files behind it.
func TestARefusedInboxEntryDoesNotHoldBackTheFilesBehindIt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	d := &fakeDaemon{waiting: []apitype.WaitingFile{{Name: "\u200fbad.txt"}, {Name: "good.txt"}}}

	got, err := newTestClient(d, &fakeRunner{}).ReceiveFiles(context.Background(), dir)
	if !errors.Is(err, errUnsafeName) {
		t.Fatalf("ReceiveFiles error = %v, want errUnsafeName reported", err)
	}
	if len(got) != 1 || filepath.Base(got[0]) != "good.txt" {
		t.Fatalf("ReceiveFiles = %v, want only good.txt written", got)
	}
}
