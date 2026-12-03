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
// result is remembered in turn. A record fresh from Record is trusted on the
// peer's own word that the process exists, as it always was — unless a
// remembered one has just failed, in which case the port has shown itself to be
// answering as someone else and the fresh record is asked too, so a record that
// names a live process whose listener has moved on cannot send an item to
// whatever now holds the old port.
func (p *Peer) build(ctx context.Context) (*tunnel, error) {
	mode := openTrusted
	if rec, ok := p.remembered(); ok {
		tun, err := p.open(ctx, rec, openRemembered)
		if err == nil {
			return tun, nil
		}
		p.forget()
		if !errors.Is(err, errNotThere) {
			return nil, err
		}
		mode = openReverify
	}
	rec, err := p.Record(ctx)
	if err != nil {
		return nil, err
	}
	tun, err := p.open(ctx, rec, mode)
	if err != nil {
		return nil, err
	}
	p.remember(rec)
	return tun, nil
}

// openMode says how much of a record's word a new tunnel takes.
type openMode int

const (
	// openTrusted takes a record the peer's own system has just vouched for.
	openTrusted openMode = iota
	// openRemembered asks whoami and reports every failure as [errNotThere], so
	// that build falls back to the full check.
	openRemembered
	// openReverify asks whoami of a fresh record after a remembered one failed.
	// An instance with no whoami route (an older build) is accepted as in
	// openTrusted; any other failure is [localendpoint.ErrStale], with no
	// fallback left.
	openReverify
)

// open forwards rec's port and, as mode says, asks the far end for its pid.
func (p *Peer) open(ctx context.Context, rec localendpoint.Record, mode openMode) (*tunnel, error) {
	port, err := rec.Port()
	if err != nil {
		return nil, fmt.Errorf("reading %s's endpoint record: %w", p.name, err)
	}
	closer, err := p.forward(ctx, port)
	if err != nil {
		if mode == openRemembered {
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
	if mode == openTrusted {
		return tun, nil
	}
	err = tun.confirm(ctx)
	switch {
	case err == nil, mode == openReverify && errors.Is(err, errNoWhoami):
		return tun, nil
	case mode == openReverify:
		err = fmt.Errorf("%s's record names a live process that is not the one on port %d: %w: %w",
			p.name, port, localendpoint.ErrStale, err)
	}
	closeQuietly(tun)
	return nil, err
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
