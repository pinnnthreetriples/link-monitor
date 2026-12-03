package peerclip

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinnnthreetriples/link-monitor/internal/adapters/localendpoint"
)

func deliverCtx(ctx context.Context, p *Peer) error {
	return p.Deliver(ctx, []byte(theItem))
}

// The pid guarantee: no item goes to a port whose process has not named the pid.
// Warm opens a tunnel from a fresh record without dialling it; the item that
// follows is the first thing sent down it.
func TestVerifyAnItemAfterAWarmOnlyTunnelIsConfirmedFirst(t *testing.T) {
	knownFinding(t)

	in := newInst(t)
	peer, _, _ := newVerifyPeer(t, in)
	if err := peer.Warm(context.Background()); err != nil {
		t.Fatalf("Warm() = %v", err)
	}
	in.pid.Store(9999) // the instance restarted and an unrelated program has the port
	// A restarted process cannot inherit an established TCP connection, so the
	// restart also ends the connection Warm opened; without this cut the test
	// would model a pid that changes under a live connection, which cannot happen.
	in.srv.CloseClientConnections()
	err := deliverCtx(context.Background(), peer)
	if in.posts.Load() != 0 {
		t.Fatalf("an item was POSTed to a program that never confirmed the pid (Deliver = %v)", err)
	}
}

// The peer instance restarts and an unrelated program takes its port while the
// tunnel's connection drops: the rebuild must ask, and the item must not go.
func TestVerifyPeerRestartOnARecycledPortGetsNoItem(t *testing.T) {
	in := newInst(t)
	peer, shell, _ := newVerifyPeer(t, in)
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("first Deliver() = %v", err)
	}
	in.pid.Store(9999)
	in.srv.CloseClientConnections()
	shell.stdout = scriptOut + markAbsent + "\r\n" // the peer's OS: the instance is gone

	err := deliverCtx(context.Background(), peer)
	if !localendpoint.NotRunning(err) {
		t.Errorf("Deliver() = %v, want NotRunning", err)
	}
	if in.posts.Load() != 1 {
		t.Errorf("posts = %d, want 1: the second item went to an unconfirmed port", in.posts.Load())
	}
	if in.whoamis.Load() != 1 {
		t.Errorf("whoamis = %d, want the rebuild to have asked once", in.whoamis.Load())
	}
}

// Same, but the record still names a live instance (a new one, new pid) that
// the peer's OS vouches for: the item goes only to the tunnel confirmed for it.
func TestVerifyRestartedInstanceIsFoundThroughTheFullCheck(t *testing.T) {
	old, fresh := newInst(t), newInst(t)
	peer, _, fwd := newVerifyPeer(t, old, fresh)
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("first Deliver() = %v", err)
	}
	old.pid.Store(9999)
	old.srv.CloseClientConnections()
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("Deliver() after the restart = %v", err)
	}
	if old.posts.Load() != 1 {
		t.Errorf("the recycled port got %d items, want only the first", old.posts.Load())
	}
	if fresh.posts.Load() != 1 || fwd.forwards() < 2 {
		t.Errorf("fresh posts = %d, forwards = %d", fresh.posts.Load(), fwd.forwards())
	}
}

// Deliver, Warm and Close from many goroutines at once: everything returns,
// nothing is left running, and an item reported delivered did arrive.
func TestVerifyConcurrentDeliverWarmAndCloseLeaveNothingBehind(t *testing.T) {
	for iter := range 8 {
		in := newInst(t)
		base := runtime.NumGoroutine()
		peer, _, fwd := newVerifyPeer(t, in)

		var wg sync.WaitGroup
		var okCount atomic.Int32
		stop := make(chan struct{})
		for range 6 {
			wg.Go(func() { keepDelivering(peer, stop, &okCount) })
		}
		for range 3 {
			wg.Go(func() { keepWarming(peer, stop) })
		}
		time.Sleep(time.Duration(20+iter*10) * time.Millisecond)
		if iter%2 == 0 {
			in.srv.CloseClientConnections() // a connection drop in the middle of it all
			time.Sleep(15 * time.Millisecond)
		}
		var cw sync.WaitGroup
		for range 4 {
			cw.Go(func() { _ = peer.Close() })
		}
		done := make(chan struct{})
		go func() { cw.Wait(); close(stop); wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			buf := make([]byte, 1<<20)
			t.Fatalf("deadlock: Close/Deliver/Warm did not finish:\n%s", buf[:runtime.Stack(buf, true)])
		}
		if int(in.posts.Load()) < int(okCount.Load()) {
			t.Fatalf("iter %d: %d items reported delivered but only %d arrived", iter, okCount.Load(), in.posts.Load())
		}
		for i, c := range fwd.closedCounts() {
			if c == 0 {
				t.Errorf("iter %d: forward %d was never closed", iter, i)
			}
		}
		if err := deliverCtx(context.Background(), peer); !errors.Is(err, ErrClosed) {
			t.Errorf("Deliver after Close = %v", err)
		}
		in.srv.CloseClientConnections()
		settleGoroutines(t, base)
	}
}

// keepDelivering sends items until stop closes or the Peer is closed, counting
// the ones reported delivered.
func keepDelivering(peer *Peer, stop <-chan struct{}, ok *atomic.Int32) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := deliverCtx(ctx, peer)
		cancel()
		if err == nil {
			ok.Add(1)
		} else if errors.Is(err, ErrClosed) {
			return
		}
	}
}

// keepWarming warms until stop closes or the Peer is closed.
func keepWarming(peer *Peer, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		if err := peer.Warm(context.Background()); errors.Is(err, ErrClosed) {
			return
		}
	}
}

// Close while a tunnel is being built: LocalForward returns a live forward after
// the Peer was closed; it must be closed, not published.
func TestVerifyCloseDuringBuildClosesTheLateForward(t *testing.T) {
	in := newInst(t)
	peer, _, fwd := newVerifyPeer(t, in)
	building := make(chan struct{})
	fwd.before = func(ctx context.Context, _ int) error {
		close(building)
		<-ctx.Done() // the Peer's base context: Close cancels it
		return nil   // ... and the forward comes back anyway
	}
	res := make(chan error, 1)
	go func() { res <- deliverCtx(context.Background(), peer) }()
	<-building
	if err := peer.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}
	select {
	case err := <-res:
		if err == nil {
			t.Error("Deliver() = nil on a closed Peer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Deliver hung after Close")
	}
	if in.posts.Load() != 0 {
		t.Error("an item went through a tunnel built after Close")
	}
	for i, c := range fwd.closedCounts() {
		if c == 0 {
			t.Errorf("late forward %d was left open", i)
		}
	}
}

// The caller gives up while LocalForward is still waiting; a forward that comes
// back later is closed by the goroutine left behind for it.
func TestVerifyAForwardThatArrivesAfterTheCallerGaveUpIsClosed(t *testing.T) {
	in := newInst(t)
	base := runtime.NumGoroutine()
	peer, _, fwd := newVerifyPeer(t, in)
	release := make(chan struct{})
	fwd.before = func(context.Context, int) error { <-release; return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := deliverCtx(ctx, peer); err == nil {
		t.Fatal("Deliver() = nil while the forward was stuck")
	}
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c := fwd.closedCounts(); len(c) == 1 && c[0] > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c := fwd.closedCounts(); len(c) != 1 || c[0] == 0 {
		t.Errorf("the late forward was not closed: %v", c)
	}
	// And the Peer still works: the gate was released.
	fwd.before = nil
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("Deliver() after the abandoned build = %v", err)
	}
	_ = peer.Close()
	settleGoroutines(t, base)
}

// A caller whose context ends while the peer's script is running does not wedge
// the build gate for the next one.
func TestVerifyCancelMidRecordDoesNotWedgeTheGate(t *testing.T) {
	in := newInst(t)
	peer, _, _ := newVerifyPeer(t, in)
	blocking := &blockingShell{inner: peer.shell, started: make(chan struct{}, 4)}
	peer.shell = blocking

	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() { res <- deliverCtx(ctx, peer) }()
	<-blocking.started
	// A second caller queues on the gate behind the first and is cancelled too.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	if err := deliverCtx(ctx2, peer); err == nil {
		t.Error("the queued caller got nil")
	}
	cancel()
	if err := <-res; err == nil {
		t.Error("the cancelled caller got nil")
	}
	blocking.release.Store(true)
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("Deliver() after cancelled builds = %v", err)
	}
	if len(peer.gate) != 0 {
		t.Error("the build gate was left held")
	}
}

type blockingShell struct {
	inner   Shell
	started chan struct{}
	release atomic.Bool
}

func (b *blockingShell) RunPowerShell(ctx context.Context, s string) (string, string, int, error) {
	if !b.release.Load() {
		b.started <- struct{}{}
		<-ctx.Done()
		return "", "", -1, ctx.Err()
	}
	return b.inner.RunPowerShell(ctx, s)
}

// A hung request on the shared tunnel resets the session once, however many
// callers were waiting behind it, and every item still arrives.
func TestVerifyAHungRequestResetsTheSessionOnceForAllWaiters(t *testing.T) {
	first, second := newInst(t), newInst(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	first.onPost = func(n int32) {
		if n == 2 {
			<-release
		}
	}
	peer, _, fwd := newVerifyPeer(t, first, second)
	fwd.sessionDead.Store(true) // a half-open session: the ping goes unanswered too
	peer.reuse = 150 * time.Millisecond
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("first Deliver() = %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			errs <- deliverCtx(ctx, peer)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("Deliver() = %v", err)
		}
	}
	if fwd.invalid.Load() != 1 {
		t.Errorf("session resets = %d, want 1", fwd.invalid.Load())
	}
	if second.posts.Load() < 3 {
		t.Errorf("items on the rebuilt tunnel = %d, want all 3 (none lost)", second.posts.Load())
	}
}

// A caller that gives up mid-request says nothing about the tunnel: no reset, and
// the next item goes through.
func TestVerifyAnAbandonedRequestDoesNotResetTheSession(t *testing.T) {
	in := newInst(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	in.onPost = func(n int32) {
		if n == 2 {
			<-release
		}
	}
	peer, _, fwd := newVerifyPeer(t, in)
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("first Deliver() = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := deliverCtx(ctx, peer); err == nil {
		t.Fatal("Deliver() = nil for a request that never answered")
	}
	if fwd.invalid.Load() != 0 {
		t.Errorf("session resets = %d for a caller that gave up, want 0", fwd.invalid.Load())
	}
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("the next Deliver() = %v", err)
	}
}

// The reuse bound is a time limit on the whole attempt, body transfer included.
// A body that takes longer than it on a healthy tunnel — a big screenshot on a
// slow link — is taken for a half-open session: the session is reset (which
// also takes down everything else riding on it) and the item is sent twice.
func TestVerifyASlowButHealthyTransferIsNotTakenForAHungSession(t *testing.T) {
	knownFinding(t)

	in := newInst(t)
	in.onPost = func(n int32) {
		if n >= 2 {
			time.Sleep(300 * time.Millisecond) // a slow link, not a dead one
		}
	}
	peer, _, fwd := newVerifyPeer(t, in)
	peer.reuse = 150 * time.Millisecond
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("first Deliver() = %v", err)
	}
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("second Deliver() = %v", err)
	}
	if fwd.invalid.Load() != 0 || in.posts.Load() != 2 {
		t.Errorf("resets = %d, posts = %d; want 0 and 2", fwd.invalid.Load(), in.posts.Load())
	}
}

// Close from many goroutines closes the tunnel (the fake counts calls, and the
// forward's own context watcher also calls Close, as the real one does).
func TestVerifyConcurrentCloseClosesTheForward(t *testing.T) {
	in := newInst(t)
	peer, _, fwd := newVerifyPeer(t, in)
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("Deliver() = %v", err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { _ = peer.Close() })
	}
	wg.Wait()
	if c := fwd.closedCounts(); len(c) != 1 || c[0] < 1 {
		t.Errorf("closes per forward = %v, want it closed", c)
	}
}

// A 503 on a reused tunnel is the peer's answer: no retry, no reset, no rebuild.
func TestVerifyA503OnAReusedTunnelIsPeerOffAndNotRetried(t *testing.T) {
	in := newInst(t)
	peer, _, fwd := newVerifyPeer(t, in)
	if err := deliverCtx(context.Background(), peer); err != nil {
		t.Fatalf("first Deliver() = %v", err)
	}
	in.status.Store(503)
	err := deliverCtx(context.Background(), peer)
	if !errors.Is(err, ErrPeerOff) || localendpoint.NotRunning(err) {
		t.Errorf("Deliver() = %v, want ErrPeerOff and not NotRunning", err)
	}
	if in.posts.Load() != 2 || fwd.forwards() != 1 || fwd.invalid.Load() != 0 {
		t.Errorf("posts = %d, forwards = %d, resets = %d; want 2, 1, 0",
			in.posts.Load(), fwd.forwards(), fwd.invalid.Load())
	}
}
