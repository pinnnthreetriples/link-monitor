package peerclip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinnnthreetriples/link-monitor/internal/adapters/localendpoint"
)

// liveInbox is a peer instance that is safe to poke from several goroutines and
// counts what a persistent tunnel is supposed to save: connections, whoamis and
// items.
type liveInbox struct {
	server  *httptest.Server
	conns   atomic.Int32
	whoamis atomic.Int32
	posts   atomic.Int32
	status  atomic.Int32
	// onPost, when set, runs inside every POST before it is answered and may
	// return false to cut the connection without answering.
	onPost func(n int32, w http.ResponseWriter) bool
}

func newLiveInbox(t *testing.T) *liveInbox {
	t.Helper()

	in := &liveInbox{}
	in.status.Store(http.StatusOK)
	in.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		if r.URL.Path == "/"+whoamiPath {
			in.whoamis.Add(1)
			_, _ = fmt.Fprintf(w, `{"pid":%d}`, peerPID)
			return
		}
		n := in.posts.Add(1)
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		if in.onPost != nil && !in.onPost(n, w) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(in.status.Load()))
		_, _ = io.WriteString(w, `{"ok":true,"message":"Принято."}`)
	}))
	in.server.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			in.conns.Add(1)
		}
	}
	in.server.Start()
	t.Cleanup(in.server.Close)
	return in
}

func (in *liveInbox) tunnel() *fakeTunnel { return &fakeTunnel{addr: in.server.Listener.Addr()} }

// seqForwarder hands out one tunnel per LocalForward call, in order; the last
// one is handed out again if the list runs out. It records the context each
// forward was opened with and counts Invalidate calls.
type seqForwarder struct {
	mu      sync.Mutex
	tunnels []*fakeTunnel
	opened  int
	ctxs    []context.Context
	invalid atomic.Int32
}

func (f *seqForwarder) LocalForward(ctx context.Context, _ int, _ string, _ int) (io.Closer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := min(f.opened, len(f.tunnels)-1)
	f.opened++
	f.ctxs = append(f.ctxs, ctx)
	return f.tunnels[i], nil
}

func (f *seqForwarder) Invalidate() { f.invalid.Add(1) }

func (f *seqForwarder) forwards() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened
}

func seqPeer(t *testing.T, ins ...*liveInbox) (*Peer, *fakeShell, *seqForwarder) {
	t.Helper()

	fwd := &seqForwarder{}
	for _, in := range ins {
		fwd.tunnels = append(fwd.tunnels, in.tunnel())
	}
	shell := &fakeShell{stdout: liveAnswer(t, record(), liveProcess())}
	peer := New(shell, fwd, peerName)
	t.Cleanup(func() { _ = peer.Close() })
	return peer, shell, fwd
}

func deliver(t *testing.T, peer *Peer) {
	t.Helper()
	if err := peer.Deliver(context.Background(), []byte(theItem)); err != nil {
		t.Fatalf("Deliver() = %v", err)
	}
}

// A warm item is one request on a connection that is already open: no new
// forward, no whoami, no new TCP connection through the tunnel.
func TestTwoItemsShareOneForwardOneConnectionAndNoWhoami(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	peer, shell, fwd := seqPeer(t, in)
	deliver(t, peer)
	deliver(t, peer)

	if fwd.forwards() != 1 || len(shell.ran) != 1 {
		t.Errorf("forwards = %d, record scripts = %d; want 1 and 1", fwd.forwards(), len(shell.ran))
	}
	// The first tunnel's record was vouched for by the peer's own system; only a
	// tunnel rebuilt from a remembered record has to ask.
	if in.whoamis.Load() != 0 || in.conns.Load() != 1 || in.posts.Load() != 2 {
		t.Errorf("whoamis = %d, connections = %d, items = %d; want 0, 1 and 2",
			in.whoamis.Load(), in.conns.Load(), in.posts.Load())
	}
}

// The forward belongs to the Peer, not to the item that happened to open it:
// cancelling that item's context must not take the tunnel with it, and Close
// must.
func TestTheForwardOutlivesTheItemThatOpenedIt(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	peer, _, fwd := seqPeer(t, in)
	ctx, cancel := context.WithCancel(context.Background())
	if err := peer.Deliver(ctx, []byte(theItem)); err != nil {
		t.Fatalf("Deliver() = %v", err)
	}
	cancel()
	if fwd.ctxs[0].Err() != nil {
		t.Fatal("the forward was bound to the item's context and died with it")
	}
	deliver(t, peer)
	if fwd.forwards() != 1 {
		t.Errorf("the tunnel was rebuilt %d times after the item's context ended", fwd.forwards()-1)
	}
	if err := peer.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}
	if fwd.ctxs[0].Err() == nil {
		t.Error("Close left the forward's context running")
	}
}

// A tunnel that stopped carrying requests is rebuilt from the remembered record
// — one whoami, no PowerShell — and the item goes through.
func TestATransportFailureOnAReusedTunnelRebuildsAndDelivers(t *testing.T) {
	t.Parallel()

	first, second := newLiveInbox(t), newLiveInbox(t)
	peer, shell, fwd := seqPeer(t, first, second)
	deliver(t, peer)
	first.server.Close() // the far end is gone: nothing answers on the first tunnel any more
	deliver(t, peer)

	if fwd.forwards() != 2 || len(shell.ran) != 1 {
		t.Errorf("forwards = %d, record scripts = %d; want 2 and 1", fwd.forwards(), len(shell.ran))
	}
	if first.posts.Load() != 1 || second.posts.Load() != 1 {
		t.Errorf("items on the old tunnel = %d, on the new = %d; want 1 and 1",
			first.posts.Load(), second.posts.Load())
	}
	if second.whoamis.Load() != 1 {
		t.Errorf("the rebuilt tunnel asked whoami %d times, want 1", second.whoamis.Load())
	}
	if first := fwd.tunnels[0]; first.closed != 1 {
		t.Errorf("the broken tunnel was closed %d times, want 1", first.closed)
	}
	if fwd.invalid.Load() != 0 {
		t.Error("the session was reset for a failure that was not a timeout")
	}
}

// When the answer is lost after the instance has the item, the retry delivers it
// a second time. That is the accepted price: the receiver is idempotent.
func TestALostAnswerIsRetriedOnceAndMayDuplicateTheItem(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	in.onPost = func(n int32, w http.ResponseWriter) bool {
		if n != 2 {
			return true
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close() // the item has arrived; the answer never will
		}
		return false
	}
	peer, _, fwd := seqPeer(t, in)
	deliver(t, peer)
	deliver(t, peer)

	if in.posts.Load() != 3 || fwd.forwards() != 2 {
		t.Errorf("items = %d, forwards = %d; want 3 (one of them twice) and 2",
			in.posts.Load(), fwd.forwards())
	}
}

// A request that hangs on a tunnel that was already open is given a few seconds
// and no more; then the session is reset and the item goes through a fresh one.
func TestAHungReusedTunnelResetsTheSessionAndRebuilds(t *testing.T) {
	t.Parallel()

	first, second := newLiveInbox(t), newLiveInbox(t)
	release := make(chan struct{})
	// Registered after the inboxes, so it runs before they close: a server
	// cannot close while a handler is still hanging.
	t.Cleanup(func() { close(release) })
	first.onPost = func(n int32, _ http.ResponseWriter) bool {
		if n == 2 {
			<-release // a half-open session: the request never comes back
		}
		return true
	}
	peer, _, fwd := seqPeer(t, first, second)
	peer.reuse = 100 * time.Millisecond
	deliver(t, peer)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := peer.Deliver(ctx, []byte(theItem)); err != nil {
		t.Fatalf("Deliver() = %v", err)
	}
	if fwd.invalid.Load() != 1 || fwd.forwards() != 2 || second.posts.Load() != 1 {
		t.Errorf("resets = %d, forwards = %d, items on the new tunnel = %d; want 1, 2 and 1",
			fwd.invalid.Load(), fwd.forwards(), second.posts.Load())
	}
}

// pingFwd is a forwarder whose session can be asked: err is what Ping answers.
type pingFwd struct {
	*seqForwarder
	err   error
	pings atomic.Int32
}

func (f *pingFwd) Ping(context.Context) error {
	f.pings.Add(1)
	return f.err
}

// When the reuse bound fires and the session answers its ping, the request is
// slow and not hung: it finishes on the same tunnel, with no reset and no second
// send.
func TestASlowRequestOnALiveSessionIsLeftToFinish(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	in.onPost = func(n int32, _ http.ResponseWriter) bool {
		if n == 2 {
			time.Sleep(400 * time.Millisecond)
		}
		return true
	}
	fwd := &pingFwd{seqForwarder: &seqForwarder{tunnels: []*fakeTunnel{in.tunnel()}}}
	shell := &fakeShell{stdout: liveAnswer(t, record(), liveProcess())}
	peer := New(shell, fwd, peerName)
	t.Cleanup(func() { _ = peer.Close() })
	peer.reuse = 100 * time.Millisecond
	deliver(t, peer)
	deliver(t, peer)

	if fwd.pings.Load() != 1 || fwd.invalid.Load() != 0 || fwd.forwards() != 1 || in.posts.Load() != 2 {
		t.Errorf("pings = %d, resets = %d, forwards = %d, items = %d; want 1, 0, 1 and 2",
			fwd.pings.Load(), fwd.invalid.Load(), fwd.forwards(), in.posts.Load())
	}
}

// The same hang with a session that does not answer its ping is a half-open
// session: reset once, rebuild, and the item arrives on the new tunnel.
func TestAHungRequestOnADeadSessionIsResetAfterTheUnansweredPing(t *testing.T) {
	t.Parallel()

	first, second := newLiveInbox(t), newLiveInbox(t)
	release := make(chan struct{})
	// Registered after the inboxes, so it runs before they close.
	t.Cleanup(func() { close(release) })
	first.onPost = func(n int32, _ http.ResponseWriter) bool {
		if n == 2 {
			<-release
		}
		return true
	}
	fwd := &pingFwd{
		seqForwarder: &seqForwarder{tunnels: []*fakeTunnel{first.tunnel(), second.tunnel()}},
		err:          errors.New("no answer"),
	}
	shell := &fakeShell{stdout: liveAnswer(t, record(), liveProcess())}
	peer := New(shell, fwd, peerName)
	t.Cleanup(func() { _ = peer.Close() })
	peer.reuse = 100 * time.Millisecond
	deliver(t, peer)
	deliver(t, peer)

	if fwd.invalid.Load() != 1 || fwd.forwards() != 2 || second.posts.Load() != 1 {
		t.Errorf("resets = %d, forwards = %d, items on the new tunnel = %d; want 1, 2 and 1",
			fwd.invalid.Load(), fwd.forwards(), second.posts.Load())
	}
}

// Whatever status the instance answers with, it answered: the item is not sent
// again and the tunnel stays.
func TestAnHTTPAnswerIsNeverRetried(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		status  int32
		peerOff bool
	}{
		"503 means the peer's clipboard is off": {http.StatusServiceUnavailable, true},
		"500 is a refusal like any other":       {http.StatusInternalServerError, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			in := newLiveInbox(t)
			peer, _, fwd := seqPeer(t, in)
			deliver(t, peer)
			in.status.Store(tc.status)
			err := peer.Deliver(context.Background(), []byte(theItem))
			if err == nil {
				t.Fatal("Deliver() = nil for a refusal")
			}
			if errors.Is(err, ErrPeerOff) != tc.peerOff {
				t.Errorf("errors.Is(err, ErrPeerOff) = %v for %v", !tc.peerOff, err)
			}
			if in.posts.Load() != 2 || fwd.forwards() != 1 || in.conns.Load() != 1 {
				t.Errorf("items = %d, forwards = %d, connections = %d; want 2, 1 and 1",
					in.posts.Load(), fwd.forwards(), in.conns.Load())
			}
		})
	}
}

func TestWarmOpensATunnelAndProvesAnExistingOneWithoutOpeningAnother(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	peer, shell, fwd := seqPeer(t, in)
	for range 2 {
		if err := peer.Warm(context.Background()); err != nil {
			t.Fatalf("Warm() = %v", err)
		}
	}
	if fwd.forwards() != 1 || len(shell.ran) != 1 {
		t.Errorf("forwards = %d, record scripts = %d; want 1 and 1", fwd.forwards(), len(shell.ran))
	}
	// Each Warm proves the tunnel: the first pins the fresh tunnel's connection to
	// the confirmed pid, the second proves the existing one is alive.
	if in.whoamis.Load() != 2 {
		t.Errorf("whoamis = %d, want 2: one proof per warm", in.whoamis.Load())
	}
	deliver(t, peer)
	if in.conns.Load() != 1 {
		t.Errorf("%d connections, want the one Warm opened to carry the item too", in.conns.Load())
	}
}

func TestWarmRebuildsADeadTunnel(t *testing.T) {
	t.Parallel()

	first, second := newLiveInbox(t), newLiveInbox(t)
	peer, shell, fwd := seqPeer(t, first, second)
	if err := peer.Warm(context.Background()); err != nil {
		t.Fatalf("Warm() = %v", err)
	}
	first.server.Close()
	if err := peer.Warm(context.Background()); err != nil {
		t.Fatalf("Warm() on a dead tunnel = %v", err)
	}
	if fwd.forwards() != 2 || len(shell.ran) != 1 {
		t.Errorf("forwards = %d, record scripts = %d; want 2 and 1", fwd.forwards(), len(shell.ran))
	}
	deliver(t, peer)
	if second.posts.Load() != 1 {
		t.Error("the item did not arrive over the rebuilt tunnel")
	}
}

func TestWarmReportsAMissingInstanceAsNotRunning(t *testing.T) {
	t.Parallel()

	peer := New(&fakeShell{stdout: scriptOut + markAbsent + "\r\n"}, &seqForwarder{}, peerName)
	t.Cleanup(func() { _ = peer.Close() })
	if err := peer.Warm(context.Background()); !localendpoint.NotRunning(err) {
		t.Errorf("Warm() = %v, want an error NotRunning answers for", err)
	}
}

func TestCloseClosesTheTunnelOnceAndStopsTheFlow(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	peer, _, fwd := seqPeer(t, in)
	deliver(t, peer)
	for range 3 {
		if err := peer.Close(); err != nil {
			t.Fatalf("Close() = %v", err)
		}
	}
	if fwd.tunnels[0].closed != 1 {
		t.Errorf("the tunnel was closed %d times, want 1", fwd.tunnels[0].closed)
	}
	if err := peer.Deliver(context.Background(), []byte(theItem)); !errors.Is(err, ErrClosed) {
		t.Errorf("Deliver() after Close = %v, want ErrClosed", err)
	}
	if err := peer.Warm(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Warm() after Close = %v, want ErrClosed", err)
	}
	if fwd.forwards() != 1 {
		t.Error("a closed Peer opened another forward")
	}
}

func TestCloseBeforeAnythingWasOpenedIsHarmless(t *testing.T) {
	t.Parallel()

	peer := New(&fakeShell{}, &seqForwarder{}, peerName)
	if err := peer.Close(); err != nil {
		t.Errorf("Close() = %v", err)
	}
	if err := peer.Close(); err != nil {
		t.Errorf("second Close() = %v", err)
	}
}

// Items that arrive together take turns on the tunnel's one connection: a second
// connection would be a fresh path into the port that nobody has asked the pid
// of. Nothing is rebuilt, nothing is asked, and both items arrive.
func TestConcurrentItemsTakeTurnsOnOneConnection(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	peer, _, fwd := seqPeer(t, in)
	deliver(t, peer) // opens the tunnel, so both items below find it in place

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() { errs <- peer.Deliver(context.Background(), []byte(theItem)) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("Deliver() = %v", err)
		}
	}
	if in.posts.Load() != 5 || fwd.forwards() != 1 || in.conns.Load() != 1 || in.whoamis.Load() != 0 {
		t.Errorf("items = %d, forwards = %d, connections = %d, whoamis = %d; want 5, 1, 1 and 0",
			in.posts.Load(), fwd.forwards(), in.conns.Load(), in.whoamis.Load())
	}
}

// Warm does not queue behind an item: a tunnel with a request on it is alive.
func TestWarmDoesNotWaitBehindAnItem(t *testing.T) {
	t.Parallel()

	in := newLiveInbox(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	in.onPost = func(int32, http.ResponseWriter) bool {
		once.Do(func() { close(entered) })
		<-release
		return true
	}
	peer, _, _ := seqPeer(t, in)
	done := make(chan error, 1)
	go func() { done <- peer.Deliver(context.Background(), []byte(theItem)) }()
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// The tunnel is built by now, since the item is on it.
	if err := peer.Warm(ctx); err != nil {
		t.Errorf("Warm() = %v while an item was in flight", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("Deliver() = %v", err)
	}
	if in.whoamis.Load() != 0 {
		t.Errorf("Warm sent %d whoamis through a busy tunnel, want none", in.whoamis.Load())
	}
}
