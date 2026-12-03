package peerclip

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// reuseTimeout bounds an attempt over a tunnel that already exists. After a
// laptop sleep the SSH session can be half-open: the first request over it
// hangs until its deadline, and an item budget measured in seconds would be gone
// before the tunnel was rebuilt. A tunnel that is working answers in a round
// trip or two, so a few seconds is a verdict, not a guess.
const reuseTimeout = 3 * time.Second

// ErrClosed means the Peer has been closed and will not open a tunnel again.
var ErrClosed = errors.New("peerclip: the peer client is closed")

// invalidator is what a Forwarder may offer on top of Forwarder: a way to drop
// the session under it. *sshx.Lazy has it. It is optional because a forwarder
// that cannot be reset is no worse off than before.
type invalidator interface{ Invalidate() }

// withTunnel runs fn over the Peer's tunnel, opening it first if there is none.
//
// fn gets the attempt's context, which for a tunnel that already existed is
// bounded by [reuseTimeout], and whether the tunnel is one that has been used
// before. try means not to wait for the tunnel's turn: a busy tunnel answers
// [errBusy]. If the attempt on such a tunnel fails with a transport error — or the
// far end stopped answering as the instance — the tunnel is torn down, rebuilt
// and fn runs once more. After a timeout the session itself is reset first when
// the forwarder can, because a timeout is how a half-open session shows.
//
// The second run may deliver an item the first run already delivered, when the
// answer was lost on the way back. That is acceptable: the receiving instance
// treats a repeated item as the same item. What is never repeated is an HTTP
// answer of any status: it is the instance's decision, and sending the item
// again would not change it.
func (p *Peer) withTunnel(ctx context.Context, try bool,
	fn func(context.Context, *tunnel, bool) error,
) error {
	tun, reused, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	err = p.attempt(ctx, tun, reused, try, fn)
	if err == nil || !reused || !broken(err) || ctx.Err() != nil {
		return err
	}
	tun, reused, err = p.acquire(ctx)
	if err != nil {
		return err
	}
	return p.attempt(ctx, tun, reused, try, fn)
}

// broken reports whether err means the tunnel cannot be trusted any more.
func broken(err error) bool {
	return errors.Is(err, errTransport) || errors.Is(err, errNotThere)
}

// attempt runs fn once and tears the tunnel down if the attempt broke it.
func (p *Peer) attempt(ctx context.Context, tun *tunnel, reused, try bool,
	fn func(context.Context, *tunnel, bool) error,
) error {
	// Waiting for the tunnel's turn is charged to the caller's budget, not to
	// the reuse deadline: a request that waited behind a slow one has not itself
	// shown the tunnel to be dead.
	var err error
	if try {
		err = tun.tryLock()
	} else {
		err = tun.lock(ctx)
	}
	if err != nil {
		return err
	}
	defer tun.unlock()

	actx := ctx
	if reused {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, p.reuse)
		defer cancel()
	}
	err = fn(actx, tun, reused)
	if err == nil || !broken(err) || ctx.Err() != nil {
		// A caller that gave up says nothing about the tunnel.
		return err
	}
	p.discard(tun, reused && actx.Err() != nil)
	return err
}

// discard forgets tun and closes it. With reset set it also asks the forwarder
// to drop its session, once: a second goroutine that watched the same tunnel
// fail finds it already gone and leaves the session its colleague rebuilt alone.
func (p *Peer) discard(tun *tunnel, reset bool) {
	p.mu.Lock()
	first := p.tun == tun
	if first {
		p.tun = nil
	}
	p.mu.Unlock()

	if first && reset {
		if inv, ok := p.fwd.(invalidator); ok {
			inv.Invalidate()
		}
	}
	// The tunnel failed for a reason that has been or will be reported; an error
	// from closing what is already broken would only repeat it.
	_ = tun.Close()
}

// acquire returns the tunnel, building one when there is none. reused says the
// tunnel existed already, as opposed to being built by this call. Several
// callers arriving together build one tunnel between them.
func (p *Peer) acquire(ctx context.Context) (tun *tunnel, reused bool, err error) {
	if tun, err := p.current(); tun != nil || err != nil {
		return tun, true, err
	}
	if err := p.enter(ctx); err != nil {
		return nil, false, fmt.Errorf("waiting to open the tunnel to %s: %w", p.name, err)
	}
	defer p.leave()

	if tun, err := p.current(); tun != nil || err != nil {
		return tun, true, err
	}
	tun, err = p.build(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := p.publish(tun); err != nil {
		return nil, false, err
	}
	return tun, false, nil
}

// current is the tunnel in place, or nil.
func (p *Peer) current() (*tunnel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrClosed
	}
	return p.tun, nil
}

// publish makes tun the Peer's tunnel, unless the Peer was closed while it was
// being built, in which case nothing may be left behind.
func (p *Peer) publish(tun *tunnel) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		closeQuietly(tun)
		return ErrClosed
	}
	p.tun = tun
	p.mu.Unlock()
	return nil
}

// enter takes the build gate, giving up if ctx does. The gate is held across
// network I/O, which mu never is, and a caller in a hurry must not wait out
// somebody else's attempt.
func (p *Peer) enter(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case p.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Peer) leave() { <-p.gate }
