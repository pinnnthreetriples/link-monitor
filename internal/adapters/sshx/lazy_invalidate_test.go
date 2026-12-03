package sshx

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// Invalidate is what a caller does when a request over the session timed out
// but the keepalive has not yet said it is dead: the next call must dial again
// instead of reusing it.
func TestLazyInvalidateMakesTheNextCallDialAgain(t *testing.T) {
	assertNoLeaks(t)
	lazy, server := newLazyAgainst(t, time.Millisecond)
	server.setHandler(func(string) execResult {
		return execResult{stdout: serviceSays(serviceStatusRunning)}
	})

	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); err != nil {
		t.Fatalf("first call: %v", err)
	}
	lazy.Invalidate()
	if lazy.sessionAlive() {
		t.Fatal("Invalidate left the session in place")
	}
	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); err != nil {
		t.Fatalf("the call after Invalidate: %v", err)
	}
	if got := server.dials(); got != 2 {
		t.Errorf("the peer saw %d dials, want 2: one before Invalidate and one after", got)
	}
}

// Invalidating a client that never connected, or one that was closed, is a
// no-op, and it does not stop the client reconnecting the way Close does.
func TestLazyInvalidateWithoutASessionIsHarmless(t *testing.T) {
	assertNoLeaks(t)
	lazy, server := newLazyAgainst(t, time.Millisecond)
	server.setHandler(func(string) execResult {
		return execResult{stdout: serviceSays(serviceStatusRunning)}
	})

	lazy.Invalidate()
	lazy.Invalidate()
	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); err != nil {
		t.Fatalf("Invalidate on a client that never connected broke it: %v", err)
	}
	if err := lazy.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	lazy.Invalidate() // after Close: nothing to drop, and nothing may panic
}

// Invalidate races with callers using the session; run under -race this is
// the check that it takes mu like everything else.
func TestLazyInvalidateIsSafeAgainstConcurrentCalls(t *testing.T) {
	assertNoLeaks(t)
	lazy, server := newLazyAgainst(t, time.Millisecond)
	server.setHandler(func(string) execResult {
		return execResult{stdout: serviceSays(serviceStatusRunning)}
	})

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			// A call racing an Invalidate may fail or succeed; only the absence
			// of a data race or a hang is being asserted.
			_, _ = lazy.ServiceRunning(t.Context(), "sshd")
		}()
		go func() {
			defer wg.Done()
			lazy.Invalidate()
		}()
	}
	wg.Wait()
	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); err != nil {
		t.Fatalf("the client is unusable after concurrent Invalidates: %v", err)
	}
}

// Ping answers from the session already held and never dials one.
func TestLazyPingUsesTheCurrentSessionAndNeverDials(t *testing.T) {
	assertNoLeaks(t)
	lazy, server := newLazyAgainst(t, time.Millisecond)
	server.setHandler(func(string) execResult {
		return execResult{stdout: serviceSays(serviceStatusRunning)}
	})

	if err := lazy.Ping(t.Context()); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Ping before any session = %v, want ErrNoSession", err)
	}
	if got := server.dials(); got != 0 {
		t.Fatalf("Ping dialled: the peer saw %d dials", got)
	}

	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if err := lazy.Ping(t.Context()); err != nil {
		t.Errorf("Ping on a live session = %v", err)
	}
	if got := server.dials(); got != 1 {
		t.Errorf("the peer saw %d dials, want 1", got)
	}

	lazy.Invalidate()
	if err := lazy.Ping(t.Context()); !errors.Is(err, ErrNoSession) {
		t.Errorf("Ping after Invalidate = %v, want ErrNoSession", err)
	}
	if got := server.dials(); got != 1 {
		t.Errorf("Ping after Invalidate dialled: %d dials", got)
	}

	if err := lazy.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := lazy.Ping(t.Context()); !errors.Is(err, ErrClosed) {
		t.Errorf("Ping after Close = %v, want ErrClosed", err)
	}
}

// A session whose transport was cut is reported as such, not as an answer.
func TestLazyPingReportsADeadSession(t *testing.T) {
	assertNoLeaks(t)
	lazy, server := newLazyAgainst(t, time.Millisecond)
	server.setHandler(func(string) execResult {
		return execResult{stdout: serviceSays(serviceStatusRunning)}
	})
	if _, err := lazy.ServiceRunning(t.Context(), "sshd"); err != nil {
		t.Fatalf("first call: %v", err)
	}
	killTransport(t, lazy, server)
	if err := lazy.Ping(t.Context()); err == nil {
		t.Error("Ping on a dead session = nil")
	}
}
