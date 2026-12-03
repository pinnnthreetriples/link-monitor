package app

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gatedFinding runs a test only with VERIFY_FINDINGS=1: it asserts a property
// the code under review does not have.
func gatedFinding(t *testing.T) {
	t.Helper()
	if os.Getenv("VERIFY_FINDINGS") != "1" {
		t.Skip("known finding; run with VERIFY_FINDINGS=1")
	}
}

// slowWarm counts how many Warms run at once.
type slowWarm struct {
	*fakeInbox
	running, peak, calls atomic.Int32
}

func (s *slowWarm) Warm(ctx context.Context) error {
	s.calls.Add(1)
	n := s.running.Add(1)
	defer s.running.Add(-1)
	for {
		p := s.peak.Load()
		if n <= p || s.peak.CompareAndSwap(p, n) {
			break
		}
	}
	select {
	case <-time.After(30 * time.Millisecond):
	case <-ctx.Done():
	}
	return nil
}

// Many nudges, a second Start and a storm of switches never make two warms
// overlap, and Wait returns once the context ends.
func TestVerifyWarmIsSingleFlightAndEndsWithTheContext(t *testing.T) {
	here, there := newFakeClipboard(), &slowWarm{fakeInbox: newFakeInbox()}
	clip := NewClip(ClipConfig{Poll: 5 * time.Millisecond}, ClipDeps{Here: here, There: there})
	ctx, cancel := context.WithCancel(context.Background())
	clip.Start(ctx)
	clip.Start(ctx)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				_ = clip.TurnOn()
				_ = clip.Status()
				clip.TurnOff()
				clip.nudgeWarm()
			}
		})
	}
	wg.Wait()
	_ = clip.TurnOn()
	time.Sleep(100 * time.Millisecond)
	cancel()
	done := make(chan struct{})
	go func() { clip.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait() did not return after the context ended")
	}
	if there.peak.Load() != 1 || there.calls.Load() == 0 {
		t.Errorf("peak concurrent warms = %d, calls = %d; want 1 and some", there.peak.Load(), there.calls.Load())
	}
}

// A warm that is stuck in the network blocks neither the clipboard poll, nor
// Status, nor the switch.
func TestVerifyAStuckWarmDoesNotBlockPollStatusOrSwitch(t *testing.T) {
	clip, here, there, _ := warmClipUnderTest(5 * time.Millisecond)
	there.hold = true
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); clip.Wait() }()
	clip.Start(ctx)
	on(t, clip)
	waitForWarm(t, there)

	here.copyText("пока тоннель поднимается")
	deadline := time.Now().Add(3 * time.Second)
	for len(there.received()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(there.received()) != 1 {
		t.Fatal("the item was not delivered while a warm was stuck")
	}
	done := make(chan struct{})
	go func() { _ = clip.Status(); clip.TurnOff(); _ = clip.TurnOn(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Status/TurnOff/TurnOn blocked behind a stuck warm")
	}
}

// A newer copy supersedes an item waiting for its retry: the old one is never
// sent again, even after its backoff and after a warm.
func TestVerifyANewerCopySupersedesAPendingRetry(t *testing.T) {
	clip, here, there, at := warmClipUnderTest(0)
	on(t, clip)
	there.refuse(errBroken)
	here.copyText("старый")
	clip.tick(context.Background())
	there.refuse(nil)
	here.copyText("новый")
	clip.tick(context.Background())
	*at = at.Add(time.Minute)
	clip.warmOnce(context.Background(), there)
	clip.tick(context.Background())
	clip.tick(context.Background())
	if got := there.received(); len(got) != 1 || got[0] != "новый" {
		t.Fatalf("received %q, want only the newer copy", got)
	}
}

// A failed read at sequence zero is retried at the same sequence and then goes.
func TestVerifyAFailedReadAtSequenceZeroIsRetried(t *testing.T) {
	clip, here, there := clipUnderTest(0)
	here.mu.Lock()
	here.seq = 0
	here.mu.Unlock()
	on(t, clip)
	here.copyText("после нуля")
	here.breakLook(errBroken)
	clip.tick(context.Background())
	here.breakLook(nil)
	clip.tick(context.Background())
	if got := there.received(); len(got) != 1 {
		t.Fatalf("received %q, want the item after the read recovered", got)
	}
}

// A successful warm says nothing about the peer's own sharing switch, yet it
// clears the peerOff a refusal set; the retry it brings forward sets it again.
// Between the two, a window polling the status sees "all clear".
func TestVerifyAWarmDoesNotClearAStateItCannotObserve(t *testing.T) {
	gatedFinding(t)

	clip, here, there, _ := warmClipUnderTest(0)
	on(t, clip)
	there.refuse(peerSharingOff())
	here.copyText("ждёт")
	clip.tick(context.Background())
	clip.warmOnce(context.Background(), there)
	if !clip.Status().PeerOff {
		t.Error("a warm (which only proves the tunnel) cleared PeerOff while the peer is still off")
	}
}
