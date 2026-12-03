package app

import (
	"context"
	"errors"
	"time"

	"github.com/pinnnthreetriples/link-monitor/internal/adapters/localendpoint"
	"github.com/pinnnthreetriples/link-monitor/internal/adapters/peerclip"
)

const (
	// clipWarmInterval is how often a healthy peer is re-warmed, so that the
	// tunnel an item needs is already there when it is copied.
	clipWarmInterval = 15 * time.Second
	// clipWarmBackoff is the pause while warming keeps failing: knocking on a
	// peer that is not there every 15 seconds buys nothing.
	clipWarmBackoff = 60 * time.Second
)

// warmLoop keeps a tunnel to the peer ready while sharing is on. It is one
// goroutine and Warm is called from nowhere else, so two warms are never in
// flight at once; it is also not the polling goroutine, so a slow Warm cannot
// delay a clipboard read. TurnOn and startup activation nudge it for an
// immediate warm.
func (c *Clip) warmLoop(ctx context.Context, w PeerWarmer) {
	defer c.wg.Done()

	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-c.warmNow:
		}
		timer.Reset(warmDelay(c.warmOnce(ctx, w)))
	}
}

// warmDelay is how long to wait after a warm that did or did not work.
func warmDelay(worked bool) time.Duration {
	if worked {
		return clipWarmInterval
	}
	return clipWarmBackoff
}

// nudgeWarm asks warmLoop for a warm now. It never blocks: one pending nudge is
// as good as ten.
func (c *Clip) nudgeWarm() {
	select {
	case c.warmNow <- struct{}{}:
	default:
	}
}

// warmOnce is one warm and what it means. It reports whether the peer is
// reachable; not warming at all, because sharing is off or the program is
// shutting down, is not a failure.
//
// A warm that fails for any other reason leaves the state alone and only slows
// the next one: the tally of failed deliveries is for items, never for warming.
func (c *Clip) warmOnce(ctx context.Context, w PeerWarmer) bool {
	if !c.On() {
		return true
	}
	warmCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	err := w.Warm(warmCtx)
	switch {
	case err == nil:
		c.peerReady()
		return true
	case ctx.Err() != nil:
		return true
	case localendpoint.NotRunning(err):
		c.peerGone()
	case errors.Is(err, peerclip.ErrPeerOff):
		c.peerRefused()
	}
	return false
}

// peerReady records a peer that answered a warm: «not running» clears (whoami
// cannot see the peer's sharing switch, so «sharing off there» stays until an
// item says otherwise), so does a delivery failure (the one sentence a failed
// delivery leaves), and any
// item waiting to be retried is due now rather than at the end of its backoff.
func (c *Clip) peerReady() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.peerMissing = false
	if c.failure == msgClipSendFailed {
		c.failure = ""
	}
	if c.retryPending {
		c.retryAt = c.deps.Now()
	}
	if c.screenshotsRetryDelay != 0 {
		c.screenshotsRetryAt = time.Time{}
	}
}
