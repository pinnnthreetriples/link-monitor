package peerclip

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/pinnnthreetriples/link-monitor/internal/adapters/localendpoint"
)

// build opens a tunnel to the peer's instance.
//
// A record confirmed earlier is tried first: forwarding over the session
// already held and asking the far end its pid costs milliseconds, where
// [Peer.Record] starts PowerShell on the peer and costs seconds — the delay a
// user sees as "the first paste is still the old text". Nothing is sent to a
// remembered port until the process listening there has named the pid the
// record was confirmed for, which keeps the guarantee Record gives: an item
// never goes to an unrelated program handed a recycled port.
//
// When the remembered record does not hold up the full check runs, and its
// result is remembered in turn. A record fresh from Record needs no whoami: the
// peer's own operating system has just vouched for the process behind it.
func (p *Peer) build(ctx context.Context) (*tunnel, error) {
	if rec, ok := p.remembered(); ok {
		tun, err := p.open(ctx, rec, true)
		if err == nil {
			return tun, nil
		}
		p.forget()
		if !errors.Is(err, errNotThere) {
			return nil, err
		}
	}
	rec, err := p.Record(ctx)
	if err != nil {
		return nil, err
	}
	tun, err := p.open(ctx, rec, false)
	if err != nil {
		return nil, err
	}
	p.remember(rec)
	return tun, nil
}

// open forwards rec's port. With check set it first asks the far end for its
// pid and refuses on a mismatch, reporting [errNotThere] for every way the
// remembered endpoint can fail to answer.
func (p *Peer) open(ctx context.Context, rec localendpoint.Record, check bool) (*tunnel, error) {
	port, err := rec.Port()
	if err != nil {
		return nil, fmt.Errorf("reading %s's endpoint record: %w", p.name, err)
	}
	closer, err := p.forward(ctx, port)
	if err != nil {
		if check {
			return nil, fmt.Errorf("forwarding %s's port %d: %w: %w", p.name, port, errNotThere, err)
		}
		return nil, fmt.Errorf("forwarding %s's port %d: %w", p.name, port, err)
	}
	addr, err := tunnelAddr(closer)
	if err != nil {
		closeQuietly(closer)
		return nil, err
	}
	tun := newTunnel(p.name, rec, closer, addr)
	if check {
		if err := tun.confirm(ctx); err != nil {
			closeQuietly(tun)
			return nil, err
		}
	}
	return tun, nil
}

// forward opens the forward for the Peer's lifetime, but waits for it only as
// long as ctx allows. The forward's life is tied to the context it is opened
// with, so that is the Peer's own and never the item's — yet opening it can
// wait on a connection attempt, and an item must not wait out more than its
// budget for that.
func (p *Peer) forward(ctx context.Context, port int) (io.Closer, error) {
	type opened struct {
		closer io.Closer
		err    error
	}
	done := make(chan opened, 1)
	go func() {
		closer, err := p.fwd.LocalForward(p.base, 0, loopback, port)
		done <- opened{closer, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, fmt.Errorf("opening the forward: %w", r.err)
		}
		return r.closer, nil
	case <-ctx.Done():
		go func() {
			// Nobody is waiting for this forward any more; it must not outlive
			// the attempt that asked for it.
			if r := <-done; r.closer != nil {
				closeQuietly(r.closer)
			}
		}()
		return nil, fmt.Errorf("waiting for the forward to %s: %w", p.name, ctx.Err())
	}
}

// closeQuietly closes a forward that is being thrown away unused. The attempt
// has already failed for its own reason, which is what gets reported; an error
// from closing a thing that never carried anything would add nothing to it.
func closeQuietly(c io.Closer) { _ = c.Close() }

func (p *Peer) remembered() (localendpoint.Record, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known == nil {
		return localendpoint.Record{}, false
	}
	return *p.known, true
}

func (p *Peer) remember(rec localendpoint.Record) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.known = &rec
}

func (p *Peer) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.known = nil
}
