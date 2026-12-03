package app

import (
	"context"
	"testing"
	"time"
)

// peerState names the one peer state a status is in, so a test can say "exactly
// this and nothing else" in one comparison.
func peerState(st ClipStatus) string {
	switch {
	case st.PeerMissing && st.PeerOff:
		return "both"
	case st.PeerMissing:
		return "missing"
	case st.PeerOff:
		return "off"
	case st.Err != "":
		return "failed"
	default:
		return "clear"
	}
}

// A peer that answered 503 is running and reachable; the refusal is a state the
// window words, not a failed delivery.
func TestAPeerWhoseSharingIsOffIsAStateAndNotAFailure(t *testing.T) {
	t.Parallel()

	clip, here, there := clipUnderTest(0)
	on(t, clip)
	there.refuse(peerSharingOff())

	here.copyText("не примут")
	clip.tick(context.Background())

	st := clip.Status()
	if !st.PeerOff || st.PeerMissing {
		t.Errorf("PeerOff/PeerMissing = %v/%v, want true/false", st.PeerOff, st.PeerMissing)
	}
	if st.Err != "" || st.Counts.Failed != 0 {
		t.Errorf("Err = %q, Failed = %d — a refusal is not a failure", st.Err, st.Counts.Failed)
	}
	if len(st.Events) != 0 {
		t.Errorf("Events = %+v, want no line for a refusal", st.Events)
	}
}

// Exactly one peer state at a time: every outcome sets its own and clears the
// others, whatever came before it.
func TestEveryDeliveryOutcomeSetsItsOwnPeerStateAndClearsTheRest(t *testing.T) {
	t.Parallel()

	clip, here, there := clipUnderTest(0)
	on(t, clip)

	steps := []struct {
		name string
		err  error
		want string
	}{
		{"peer not running", peerNotRunning(), "missing"},
		{"then a generic failure", errBroken, "failed"},
		{"then the peer's sharing off", peerSharingOff(), "off"},
		{"then not running again", peerNotRunning(), "missing"},
		{"then the peer's sharing off", peerSharingOff(), "off"},
		{"then a generic failure", errBroken, "failed"},
		{"then delivered", nil, "clear"},
	}
	for i, step := range steps {
		there.refuse(step.err)
		here.copyText("шаг " + string(rune('a'+i)))
		clip.tick(context.Background())
		if got := peerState(clip.Status()); got != step.want {
			t.Fatalf("%s: state = %q, want %q (status %+v)", step.name, got, step.want, clip.Status())
		}
	}
	if st := clip.Status(); st.Counts.Failed != 2 || st.Counts.Sent != 1 {
		t.Errorf("Counts = %+v, want 2 failed and 1 sent", st.Counts)
	}
}

// The item that met a closed switch goes through once the peer opens it.
func TestAnItemRefusedByAPeerWithSharingOffGoesThroughWhenItIsSwitchedOn(t *testing.T) {
	t.Parallel()

	clip, here, there, at := warmClipUnderTest(0)
	on(t, clip)
	there.refuse(peerSharingOff())
	here.copyText("дождётся")
	clip.tick(context.Background())

	there.refuse(nil)
	*at = at.Add(clipRetryInitial)
	clip.tick(context.Background())

	if got := there.received(); len(got) != 1 || got[0] != "дождётся" {
		t.Fatalf("received %q, want the refused item after the peer switched sharing on", got)
	}
	if st := clip.Status(); st.PeerOff || st.Counts.Sent != 1 {
		t.Errorf("Status() = %+v, want PeerOff cleared and one sent", st)
	}
}

// 1 s, doubling, capped at 10 s.
func TestTheRetryBackoffDoublesFromOneSecondToTenAndStays(t *testing.T) {
	t.Parallel()

	clip, here, there, at := warmClipUnderTest(0)
	on(t, clip)
	there.refuse(errBroken)
	here.copyText("упрямое")

	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 10 * time.Second, 10 * time.Second,
	}
	for i, delay := range want {
		clip.tick(context.Background())
		clip.mu.Lock()
		got, pending := clip.retryAt.Sub(*at), clip.retryPending
		clip.mu.Unlock()
		if !pending || got != delay {
			t.Fatalf("attempt %d: next retry in %v (pending %v), want %v", i+1, got, pending, delay)
		}
		// Just before it is due nothing is attempted; at the moment it is due, it is.
		clip.tick(context.Background())
		*at = at.Add(delay)
	}
}

// Waiting for a peer that has just come back is pointless, so a successful warm
// brings the retry forward to now.
func TestASuccessfulWarmMakesAPendingRetryDueAtOnce(t *testing.T) {
	t.Parallel()

	clip, here, there, _ := warmClipUnderTest(0)
	on(t, clip)
	there.refuse(peerSharingOff())
	here.copyText("ждёт пира")
	clip.tick(context.Background())
	if got := there.received(); len(got) != 0 {
		t.Fatalf("delivered %q to a peer that refused", got)
	}

	there.refuse(nil)
	clip.tick(context.Background())
	if got := there.received(); len(got) != 0 {
		t.Fatalf("retried before the backoff ended and before any warm: %q", got)
	}

	if !clip.warmOnce(context.Background(), there) {
		t.Fatal("warmOnce() = false for a warm that worked")
	}
	// whoami cannot see the peer's sharing switch, so a warm leaves «off» alone;
	// the retry it makes due is what finds out, and its success clears it.
	if st := clip.Status(); !st.PeerOff || st.PeerMissing {
		t.Errorf("Status() = %+v, want «off» kept until an item says otherwise", st)
	}
	clip.tick(context.Background()) // the clock has not moved
	if got := there.received(); len(got) != 1 || got[0] != "ждёт пира" {
		t.Fatalf("received %q, want the waiting item the moment the peer answered", got)
	}
	if st := clip.Status(); st.PeerOff || st.PeerMissing {
		t.Errorf("Status() = %+v, want the peer states cleared by the delivery", st)
	}
}

// A warm that answers also takes away the one sentence a failed delivery left,
// but not a sentence about this machine's own clipboard.
func TestAWarmThatWorksClearsOnlyTheDeliveryFailure(t *testing.T) {
	t.Parallel()

	clip, here, there, _ := warmClipUnderTest(0)
	on(t, clip)
	there.refuse(errBroken)
	here.copyText("не ушло")
	clip.tick(context.Background())
	if clip.Status().Err != msgClipSendFailed {
		t.Fatalf("Err = %q, want the failed-delivery sentence", clip.Status().Err)
	}
	clip.warmOnce(context.Background(), there)
	if st := clip.Status(); st.Err != "" || st.Counts.Failed != 1 {
		t.Errorf("Status() = %+v, want the sentence gone and the count kept", st)
	}

	clip.fail(msgClipReadFailed)
	clip.warmOnce(context.Background(), there)
	if clip.Status().Err != msgClipReadFailed {
		t.Errorf("Err = %q, a warm must not hide a local clipboard fault", clip.Status().Err)
	}
}

// What each outcome of a warm means, and that none of them is a failed item.
func TestWarmOutcomesAreClassifiedLikeDeliveries(t *testing.T) {
	t.Parallel()

	clip, _, there, _ := warmClipUnderTest(0)
	on(t, clip)
	ctx := context.Background()

	there.failWarm(peerNotRunning())
	if clip.warmOnce(ctx, there) || peerState(clip.Status()) != "missing" {
		t.Errorf("not running: state %q, want missing", peerState(clip.Status()))
	}
	there.failWarm(peerSharingOff())
	if clip.warmOnce(ctx, there) || peerState(clip.Status()) != "off" {
		t.Errorf("sharing off: state %q, want off", peerState(clip.Status()))
	}
	there.failWarm(errBroken)
	if clip.warmOnce(ctx, there) {
		t.Error("warmOnce() = true for a failed warm")
	}
	if got := peerState(clip.Status()); got != "off" {
		t.Errorf("a failed warm changed the state to %q, want it left alone", got)
	}
	if st := clip.Status(); st.Counts.Failed != 0 || len(st.Events) != 0 {
		t.Errorf("Status() = %+v, warming never adds a failed item", st)
	}
}

// A warm that works clears «not running», but not «sharing off there»: whoami
// cannot see the peer's switch.
func TestASuccessfulWarmClearsMissingButNotOff(t *testing.T) {
	t.Parallel()

	clip, _, there, _ := warmClipUnderTest(0)
	on(t, clip)
	ctx := context.Background()

	there.failWarm(peerSharingOff())
	clip.warmOnce(ctx, there)
	there.failWarm(nil)
	if !clip.warmOnce(ctx, there) || peerState(clip.Status()) != "off" {
		t.Errorf("worked: state %q, want off kept: whoami cannot see the switch", peerState(clip.Status()))
	}
	there.failWarm(peerNotRunning())
	clip.warmOnce(ctx, there)
	there.failWarm(nil)
	if !clip.warmOnce(ctx, there) || peerState(clip.Status()) != "clear" {
		t.Errorf("worked after missing: state %q, want clear", peerState(clip.Status()))
	}
}

func TestWarmingBacksOffWhileItKeepsFailing(t *testing.T) {
	t.Parallel()

	if got := warmDelay(true); got != 15*time.Second {
		t.Errorf("warmDelay(true) = %v, want 15s", got)
	}
	if got := warmDelay(false); got != 60*time.Second {
		t.Errorf("warmDelay(false) = %v, want 60s", got)
	}
}

func TestNothingIsWarmedWhileSharingIsOff(t *testing.T) {
	t.Parallel()

	clip, _, there, _ := warmClipUnderTest(time.Hour)
	if !clip.warmOnce(context.Background(), there) {
		t.Error("warmOnce() = false with sharing off, want a no-op that is not a failure")
	}
	if calls, _ := there.warmCalls(); calls != 0 {
		t.Errorf("Warm called %d times while sharing was off", calls)
	}
}

// The loop warms once sharing is switched on, never before, and stops with its
// context.
func TestTheWarmLoopWarmsOnlyWhileOnAndStopsWithTheContext(t *testing.T) {
	t.Parallel()

	clip, _, there, _ := warmClipUnderTest(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clip.Start(ctx)

	on(t, clip)
	waitForWarm(t, there)

	cancel()
	waitStopped(t, clip)
	if calls, whileOff := there.warmCalls(); calls == 0 || whileOff != 0 {
		t.Errorf("calls/whileOff = %d/%d, want warms only while on", calls, whileOff)
	}
}

// A warm stuck on a tunnel that never comes up ends with the context, and Wait
// proves nothing is left.
func TestAWarmStuckInTheNetworkEndsWithTheContext(t *testing.T) {
	t.Parallel()

	clip, _, there, _ := warmClipUnderTest(time.Hour)
	there.hold = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clip.Start(ctx)
	on(t, clip)
	waitForWarm(t, there)

	cancel()
	waitStopped(t, clip)
	if st := clip.Status(); st.Counts.Failed != 0 || st.Err != "" {
		t.Errorf("Status() = %+v, want nothing said about a warm cut off at shutdown", st)
	}
}

// Startup activation counts as switching on: it warms too.
func TestStartupActivationWarmsRightAway(t *testing.T) {
	t.Parallel()

	clip, _, there, _ := warmClipUnderTest(time.Hour)
	clip.cfg.EnableOnStart = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clip.Start(ctx)
	waitForWarm(t, there)
	cancel()
	waitStopped(t, clip)
}

func waitForWarm(t *testing.T, there *warmInbox) {
	t.Helper()

	select {
	case <-there.called:
	case <-time.After(5 * time.Second):
		t.Fatal("Warm was not called after sharing was switched on")
	}
}

func waitStopped(t *testing.T, clip *Clip) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		clip.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait() did not return after the context ended")
	}
}
