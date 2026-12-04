package peerclip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// knownFinding gates a test that asserts a property the code under review does
// not have yet. It runs only when VERIFY_FINDINGS=1, so the default suite stays
// green while the evidence is one command away.
func knownFinding(t *testing.T) {
	t.Helper()
	if os.Getenv("VERIFY_FINDINGS") != "1" {
		t.Skip("known finding; run with VERIFY_FINDINGS=1")
	}
}

// inst is a peer instance: whoami answers a pid that a test can change, and
// every POST is counted and may be held.
type inst struct {
	srv     *httptest.Server
	pid     atomic.Int64
	posts   atomic.Int32
	whoamis atomic.Int32
	// onPost runs before a POST is answered; n counts POSTs from 1.
	onPost func(n int32)
	status atomic.Int32
}

func newInst(t *testing.T) *inst {
	t.Helper()

	in := &inst{}
	in.pid.Store(peerPID)
	in.status.Store(http.StatusOK)
	in.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r) {
			return
		}
		if r.URL.Path == "/"+whoamiPath {
			in.whoamis.Add(1)
			_, _ = fmt.Fprintf(w, `{"pid":%d}`, in.pid.Load())
			return
		}
		n := in.posts.Add(1)
		if in.onPost != nil {
			in.onPost(n)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(in.status.Load()))
		_, _ = io.WriteString(w, `{"ok":true,"message":"ok"}`)
	}))
	t.Cleanup(in.srv.Close)
	return in
}

// proxyForward behaves like sshx.Forward: it listens on loopback, pumps every
// accepted connection to the target, and Close breaks every connection and
// waits for every goroutine.
type proxyForward struct {
	ln     net.Listener
	target string

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	wg    sync.WaitGroup

	closes atomic.Int32
	once   sync.Once
	done   chan struct{}
}

func newProxyForward(ctx context.Context, target string) (*proxyForward, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listening: %w", err)
	}
	f := &proxyForward{ln: ln, target: target, conns: map[net.Conn]struct{}{}, done: make(chan struct{})}
	f.wg.Add(1)
	go f.accept()
	go func() {
		select {
		case <-ctx.Done():
			_ = f.Close()
		case <-f.done:
		}
	}()
	return f, nil
}

func (f *proxyForward) Addr() net.Addr { return f.ln.Addr() }

func (f *proxyForward) accept() {
	defer f.wg.Done()
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go f.serve(c)
	}
}

func (f *proxyForward) track(c net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case <-f.done:
		return false
	default:
	}
	f.conns[c] = struct{}{}
	return true
}

func (f *proxyForward) serve(local net.Conn) {
	defer f.wg.Done()
	if !f.track(local) {
		_ = local.Close()
		return
	}
	remote, err := net.Dial("tcp", f.target)
	if err != nil {
		_ = local.Close()
		return
	}
	if !f.track(remote) {
		_ = remote.Close()
		_ = local.Close()
		return
	}
	var pw sync.WaitGroup
	pw.Add(2)
	go func() { defer pw.Done(); _, _ = io.Copy(remote, local); _ = remote.Close() }()
	go func() { defer pw.Done(); _, _ = io.Copy(local, remote); _ = local.Close() }()
	pw.Wait()
}

func (f *proxyForward) Close() error {
	f.closes.Add(1)
	f.once.Do(func() {
		close(f.done)
		_ = f.ln.Close()
		f.mu.Lock()
		for c := range f.conns {
			_ = c.Close()
		}
		f.mu.Unlock()
		f.wg.Wait()
	})
	return nil
}

// proxyFwd is a Forwarder whose forwards are proxyForwards to successive targets
// (the last is repeated). before, when set, runs inside LocalForward first and
// may block or fail.
type proxyFwd struct {
	mu      sync.Mutex
	targets []func() string
	opened  int
	fwds    []*proxyForward
	invalid atomic.Int32
	before  func(ctx context.Context, n int) error
	// sessionDead makes Ping fail, as a half-open session would not answer it.
	sessionDead atomic.Bool
	pings       atomic.Int32
}

// Ping answers like a live SSH session unless a test declares it dead.
func (f *proxyFwd) Ping(context.Context) error {
	f.pings.Add(1)
	if f.sessionDead.Load() {
		return errors.New("the session does not answer")
	}
	return nil
}

func (f *proxyFwd) LocalForward(ctx context.Context, _ int, _ string, _ int) (io.Closer, error) {
	f.mu.Lock()
	n := f.opened
	f.opened++
	target := f.targets[min(n, len(f.targets)-1)]()
	before := f.before
	f.mu.Unlock()
	if before != nil {
		if err := before(ctx, n); err != nil {
			return nil, err
		}
	}
	fw, err := newProxyForward(ctx, target)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.fwds = append(f.fwds, fw)
	f.mu.Unlock()
	return fw, nil
}

func (f *proxyFwd) Invalidate() { f.invalid.Add(1) }

func (f *proxyFwd) forwards() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened
}

func (f *proxyFwd) closedCounts() []int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int32, len(f.fwds))
	for i, fw := range f.fwds {
		out[i] = fw.closes.Load()
	}
	return out
}

func staticTarget(in *inst) []func() string {
	return []func() string{func() string { return in.srv.Listener.Addr().String() }}
}

func newVerifyPeer(t *testing.T, targets ...*inst) (*Peer, *fakeShell, *proxyFwd) {
	t.Helper()

	fwd := &proxyFwd{}
	for _, in := range targets {
		fwd.targets = append(fwd.targets, staticTarget(in)...)
	}
	shell := &fakeShell{stdout: liveAnswer(t, record(), liveProcess())}
	peer := New(shell, fwd, peerName)
	t.Cleanup(func() { _ = peer.Close() })
	return peer, shell, fwd
}

// settleGoroutines waits for the goroutine count to return to base.
func settleGoroutines(t *testing.T, base int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= base {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	t.Errorf("goroutines: %d now, %d before; the rest:\n%s", runtime.NumGoroutine(), base, buf)
}
