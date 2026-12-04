package app

import (
	"context"
	"io"
	"testing"

	"github.com/pinnnthreetriples/link-monitor/internal/core/foldersync"
)

// A peer chooses what it lists and what it streams, and nothing forces the two
// to agree. These tests put a peer in front of the pass whose files run on
// past the length they were listed with.

// overrunLimit is as far as the fake peer's stream goes before it ends by
// itself. It stands in for "forever" without hanging a test that is failing.
const overrunLimit = 1 << 20

// overrunSide is a tree whose files, once opened, hold their listed body and
// then keep going. served counts the bytes the pass actually pulled.
type overrunSide struct {
	*fakeSide
	served int64
}

// Open hands back the listed body followed by a long run of filler.
func (o *overrunSide) Open(ctx context.Context, rel string) (io.ReadCloser, error) {
	body, err := o.fakeSide.Open(ctx, rel)
	if err != nil {
		return nil, err
	}
	filler := io.LimitReader(countingFiller{served: &o.served}, overrunLimit)
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.TeeReader(body, tally{n: &o.served}), filler), body}, nil
}

// tally counts what is written to it, and is how a reader is counted through
// io.TeeReader.
type tally struct{ n *int64 }

func (c tally) Write(p []byte) (int, error) {
	*c.n += int64(len(p))
	return len(p), nil
}

// countingFiller is an endless source of 'x' that counts what it hands out.
type countingFiller struct{ served *int64 }

func (f countingFiller) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	*f.served += int64(len(p))
	return len(p), nil
}

// peerOf opens one tree for every pass and closes nothing.
type peerOf struct{ tree Tree }

func (p peerOf) Open(context.Context) (Tree, io.Closer, error) {
	return p.tree, closerFunc(func() error { return nil }), nil
}

func TestAPeerFileThatRunsPastItsListedLengthIsSkippedAndNotReadOnForever(t *testing.T) {
	t.Parallel()

	kit := newKit(t, nil, map[string]string{"big.txt": "hello"})
	peer := &overrunSide{fakeSide: kit.there}
	kit.folder.deps.There = peerOf{tree: peer}

	st := kit.pass(t)

	if st.Err != "" {
		t.Errorf("Err = %q, want no failure for a file that is merely skipped", st.Err)
	}
	if got := skippedNames(st); len(got) != 1 || got[0] != "big.txt:"+string(foldersync.WhyBusy) {
		t.Errorf("skipped = %s, want big.txt left for the next round as busy", joined(got))
	}
	if limit := int64(len("hello")) + 1; peer.served > limit {
		t.Errorf("the pass read %d bytes of a file listed at 5, want at most %d", peer.served, limit)
	}
	if got := kit.here.paths(); len(got) != 0 {
		t.Errorf("this side now holds %v, want nothing, so no temporary file was published", got)
	}
	if _, recorded := kit.state.record("big.txt"); recorded {
		t.Error("a copy that overran was recorded as synced")
	}
}

func TestAPeerFileThatRunsPastItsListedLengthWhileBeingWeighedIsLeftForLater(t *testing.T) {
	t.Parallel()

	// The same name on both sides with no history is the case that has to be
	// weighed before it can be ruled on.
	kit := newKit(t, map[string]string{"a.txt": "12345"}, map[string]string{"a.txt": "abcde"})
	peer := &overrunSide{fakeSide: kit.there}
	kit.folder.deps.There = peerOf{tree: peer}

	st := kit.pass(t)

	if limit := int64(len("abcde")) + 1; peer.served > limit {
		t.Errorf("the pass read %d bytes of a file listed at 5, want at most %d", peer.served, limit)
	}
	if got := kit.here.writes(); len(got) != 0 {
		t.Errorf("this side was written to: %v", got)
	}
	if got := kit.there.writes(); len(got) != 0 {
		t.Errorf("the peer was written to: %v", got)
	}
	if st.Err == msgSyncCopyFailed {
		t.Errorf("Err = %q, want a file that cannot be weighed left for the next pass, not a failed copy", st.Err)
	}
}
