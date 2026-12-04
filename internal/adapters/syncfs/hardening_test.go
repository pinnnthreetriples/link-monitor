package syncfs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinnnthreetriples/link-monitor/internal/core/foldersync"
)

// The scan limits are chosen numbers; the tests below shrink them on the tree
// rather than building a hundred thousand files, and this one pins the real
// values so that a change to them is a decision and not an accident.
func TestTheRemoteScanLimitsAreTheChosenOnes(t *testing.T) {
	t.Parallel()

	remote := peerTree(t, t.TempDir())
	if remote.maxDepth != MaxScanDepth || remote.maxEntries != MaxScanEntries {
		t.Errorf("limits = %d deep, %d entries; want %d and %d",
			remote.maxDepth, remote.maxEntries, MaxScanDepth, MaxScanEntries)
	}
	if MaxScanDepth != 32 || MaxScanEntries != 100_000 {
		t.Errorf("MaxScanDepth, MaxScanEntries = %d, %d; want 32 and 100000", MaxScanDepth, MaxScanEntries)
	}
}

// A peer that lists folders nested without end must not keep the walk going
// until memory or patience runs out: the walk stops and says why.
func TestARemoteTreeNestedTooDeepIsRefused(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	remote := peerTree(t, root)
	remote.maxDepth = 3
	write(t, root, "a/b/c/d/e/deep.txt", "x")

	_, err := remote.Scan(context.Background(), keepAll)
	if !errors.Is(err, ErrScanTooDeep) {
		t.Fatalf("Scan = %v, want ErrScanTooDeep", err)
	}
}

func TestARemoteTreeAtExactlyTheDepthLimitIsAccepted(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	remote := peerTree(t, root)
	remote.maxDepth = 3
	write(t, root, "a/b/c/ok.txt", "x")

	got, err := remote.Scan(context.Background(), keepAll)
	if err != nil || len(got) != 1 {
		t.Fatalf("Scan = %+v, %v; want the one file", got, err)
	}
}

// Every entry the peer lists counts, including the ones keep would refuse: it
// is the listing that costs round trips and memory, not what is kept of it.
func TestARemoteTreeWithTooManyEntriesIsRefused(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	remote := peerTree(t, root)
	remote.maxEntries = 5
	for i := range 8 {
		write(t, root, "f"+strconv.Itoa(i)+".txt", "x")
	}

	_, err := remote.Scan(context.Background(), func(string) bool { return false })
	if !errors.Is(err, ErrScanTooLarge) {
		t.Fatalf("Scan = %v, want ErrScanTooLarge", err)
	}
}

func TestARemoteTreeAtExactlyTheEntryLimitIsAccepted(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	remote := peerTree(t, root)
	remote.maxEntries = 3
	for i := range 3 {
		write(t, root, "f"+strconv.Itoa(i)+".txt", "x")
	}

	got, err := remote.Scan(context.Background(), keepAll)
	if err != nil || len(got) != 3 {
		t.Fatalf("Scan = %+v, %v; want three files", got, err)
	}
}

// A folder name goes through SafeRel before the walk queues it. This one hides
// its extension behind a right-to-left override; its files are not listed,
// because nothing under a folder the rule refuses may be read.
func TestARemoteFolderWithAnUnsafeNameIsNotDescended(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	remote := peerTree(t, root)
	write(t, root, "notes.txt", "hello")
	write(t, root, "dir\u202egpj/inside.txt", "x")

	got, err := remote.Scan(context.Background(), keepAll)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got) != 1 || got[0].Path != "notes.txt" {
		t.Errorf("scan found %+v, want only notes.txt", got)
	}
}

// makeJunction links link to target with mklink /J, which needs no privilege.
// A machine that cannot make one skips the test rather than failing it.
func makeJunction(t *testing.T, link, target string) {
	t.Helper()

	if runtime.GOOS != "windows" {
		t.Skip("junctions are a Windows thing")
	}
	out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Skipf("cannot create a junction here: %v: %s", err, out)
	}
}

// A junction inside the root is a way out of it that no textual check sees.
// Receive through one must be refused and must write nothing at the far end.
func TestReceiveRefusesToWriteThroughAJunction(t *testing.T) {
	t.Parallel()

	root, elsewhere := t.TempDir(), t.TempDir()
	makeJunction(t, filepath.Join(root, "sub"), elsewhere)
	local := NewLocal(root, "here")

	err := local.Receive(context.Background(), "sub/x.txt", time.Now(), send("payload"))
	if !errors.Is(err, foldersync.ErrUnsafeName) {
		t.Fatalf("Receive = %v, want ErrUnsafeName", err)
	}
	entries, readErr := os.ReadDir(elsewhere)
	if readErr != nil {
		t.Fatalf("reading the far end: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("the far end now holds %d entries, want none", len(entries))
	}
}

func TestReceiveRefusesAJunctionDeeperInThePath(t *testing.T) {
	t.Parallel()

	root, elsewhere := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "real"), 0o750); err != nil {
		t.Fatalf("making the folder: %v", err)
	}
	makeJunction(t, filepath.Join(root, "real", "link"), elsewhere)
	local := NewLocal(root, "here")

	err := local.Receive(context.Background(), "real/link/deeper/x.txt", time.Now(), send("payload"))
	if !errors.Is(err, foldersync.ErrUnsafeName) {
		t.Fatalf("Receive = %v, want ErrUnsafeName", err)
	}
	entries, readErr := os.ReadDir(elsewhere)
	if readErr != nil || len(entries) != 0 {
		t.Errorf("the far end holds %d entries (read error %v), want none", len(entries), readErr)
	}
}

func TestStatAndOpenRefuseAJunctionToo(t *testing.T) {
	t.Parallel()

	root, elsewhere := t.TempDir(), t.TempDir()
	write(t, elsewhere, "secret.txt", "private")
	makeJunction(t, filepath.Join(root, "sub"), elsewhere)
	local := NewLocal(root, "here")

	if _, err := local.Stat(context.Background(), "sub/secret.txt"); !errors.Is(err, foldersync.ErrUnsafeName) {
		t.Errorf("Stat = %v, want ErrUnsafeName", err)
	}
	if _, err := local.Open(context.Background(), "sub/secret.txt"); !errors.Is(err, foldersync.ErrUnsafeName) {
		t.Errorf("Open = %v, want ErrUnsafeName", err)
	}
}

// The ordinary case must keep working: nested folders that exist, and ones that
// do not exist yet, are not links.
func TestReceiveStillWritesIntoOrdinaryFolders(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	write(t, root, "have/old.txt", "old")
	local := NewLocal(root, "here")

	for _, rel := range []string{"have/new.txt", "fresh/deeper/new.txt", "have/old.txt"} {
		if err := local.Receive(context.Background(), rel, time.Now(), send("body")); err != nil {
			t.Fatalf("Receive(%s) = %v", rel, err)
		}
		if got := read(t, root, rel); got != "body" {
			t.Errorf("%s holds %q, want %q", rel, got, "body")
		}
	}
	if strings.Contains(strings.Join(leftovers(t, root), ","), "lm-") {
		t.Errorf("temporary files left behind: %v", leftovers(t, root))
	}
}
