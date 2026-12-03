package sshx

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// Invalidate racing LocalForward, an ordinary call and Close: nothing hangs, no
// forward or session goroutine outlives the test, and a forward opened over an
// invalidated session dies with it while Lazy keeps working afterwards.
func TestVerifyInvalidateRacesForwardsCallsAndClose(t *testing.T) {
	assertNoLeaks(t)
	lazy, server := newLazyAgainst(t, time.Millisecond)
	server.setHandler(func(string) execResult {
		return execResult{stdout: serviceSays(serviceStatusRunning)}
	})
	echo := newEchoServer(t)
	host, port := echo.hostPort(t)

	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			closer, err := lazy.LocalForward(t.Context(), 0, host, port)
			if err == nil {
				_ = closer.Close()
			}
		})
		wg.Go(func() { _, _ = lazy.ServiceRunning(t.Context(), "sshd") })
		wg.Go(lazy.Invalidate)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("deadlock between Invalidate and LocalForward/ServiceRunning")
	}

	// Still usable, and a forward over the invalidated session is gone with it.
	closer, err := lazy.LocalForward(t.Context(), 0, host, port)
	if err != nil {
		t.Fatalf("LocalForward after the storm: %v", err)
	}
	local := closer.(*Forward).Addr().String()
	if got := mustRoundTrip(t, local, "x"); got != "echo: x" {
		t.Fatalf("through the forward: %q", got)
	}
	lazy.Invalidate()
	waitFor(t, "the forward to die with its session", func() bool {
		_, err := roundTrip(local, "y")
		return err != nil
	})
	if err := closer.Close(); err != nil {
		t.Errorf("closing the forward of an invalidated session: %v", err)
	}
	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); err != nil {
		t.Fatalf("Lazy after Invalidate: %v", err)
	}
	if err := lazy.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	lazy.Invalidate()
	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); !errors.Is(err, ErrClosed) {
		t.Errorf("a closed Lazy answered %v, want ErrClosed", err)
	}
}
