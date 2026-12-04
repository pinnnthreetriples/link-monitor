// Package peerclip carries one clipboard item to the program's own instance on
// the peer.
//
// # Why it cannot be done the way the shared folder does it
//
// The shared folder needs nothing on the peer but sshd: SFTP reads and writes
// files, and a file does not care which Windows session wrote it. A clipboard
// does. It belongs to an interactive session, and everything run over SSH lands
// in the session OpenSSH gives it — not the user's — so a copy of this program
// started over SSH would set a clipboard nobody can see. The peer's *own*
// instance, the one running in the user's session behind the tray icon, is the
// only thing that can put an item on the peer's clipboard. This package's whole
// job is to reach it.
//
// # How it reaches it
//
// The instance publishes where it listens — see
// internal/adapters/localendpoint — on 127.0.0.1 with a port the operating
// system handed out, which is unreachable from anywhere but that machine. So:
//
//  1. Read the peer's endpoint record over the SSH session this program already
//     holds, and hand the bytes to [localendpoint.Parse], which applies the
//     same rules a reader of the local file gets.
//  2. Ask the peer's own operating system about the pid in it, and put that
//     answer through [localendpoint.Record.Confirm]. A record that names a
//     process the peer is not running is refused there, exactly as a stale
//     local record is — which is what stops this program from posting a
//     clipboard item to whatever unrelated program has since been handed that
//     recycled loopback port.
//  3. Forward that port over the same SSH session, with sshx's LocalForward,
//     and POST the item to the instance through the tunnel.
//
// # What stays open between items
//
// The tunnel, once open, is kept: opening one costs several round trips on a
// link where a round trip is a quarter of a second, and a clipboard item has to
// feel instant. The Peer holds one forward, bound to a context of its own and
// not to any item's, and one HTTP connection over it, so a warm item is a
// single request and its answer. [Peer.Warm] proves the tunnel is still alive
// between items, and [Peer.Close] ends it; nothing else of ours is left
// running on either machine.
//
// A kept tunnel is not trusted blindly:
//
//   - Its pid was confirmed when it was opened, and it has one connection and
//     never a second: a lost connection means the tunnel is rebuilt and the pid
//     asked again, so a restarted instance whose port went to an unrelated
//     program gets no item.
//   - A transport failure on a tunnel that was already open tears it down,
//     rebuilds it — the remembered record first, the full check on the peer
//     only if that fails — and sends the item once more. The retry can deliver
//     an item twice, which the receiver tolerates; an HTTP answer of any status
//     is never retried.
//   - An attempt over an existing tunnel gets a few seconds of its own, so a
//     half-open session cannot use up the item's whole budget; when one times
//     out the session is reset too, if the forwarder can.
//
// # What is never here
//
// The item's bytes go into one JSON body and out again. Nothing in this package
// logs, and no error it builds carries any of the content — not the text, not a
// prefix, not its length. See tools/gates for the check that keeps it that way.
package peerclip

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/pinnnthreetriples/link-monitor/internal/adapters/localendpoint"
	"github.com/pinnnthreetriples/link-monitor/internal/core/clipshare"
)

// receivePath is the route the peer's instance takes an item on. It is a
// constant here and in internal/app/httpapi because the two ends of one wire
// have to agree, and the contract test there pins it.
const receivePath = "api/clip/receive"

// loopback is the address the forward's far end dials, on the peer. The peer's
// API refuses to listen anywhere else.
const loopback = "127.0.0.1"

// answerLimit caps the answer read back from the peer's instance. The API
// answers with two fields and one Russian sentence; anything larger is not
// that API on the far end.
const answerLimit = 64 << 10

// Shell runs a PowerShell script on the peer. *sshx.Lazy implements it, and it
// is the only way this package learns anything about that machine.
type Shell interface {
	RunPowerShell(ctx context.Context, script string) (stdout, stderr string, exitCode int, err error)
}

// Forwarder opens an ssh -L style tunnel over the session already held.
// *sshx.Lazy implements it.
type Forwarder interface {
	LocalForward(ctx context.Context, localPort int, remoteHost string, remotePort int) (io.Closer, error)
}

// Peer is the instance on the other machine. It opens its tunnel when the first
// item or [Peer.Warm] needs it and keeps it until something fails or
// [Peer.Close].
type Peer struct {
	shell Shell
	fwd   Forwarder
	name  string

	// base is the context every forward is opened with: the tunnel lives as long
	// as the Peer, not as long as the item that happened to open it. Close
	// cancels it.
	base   context.Context
	cancel context.CancelFunc

	// reuse is reuseTimeout; a field so that a test need not wait out seconds.
	reuse time.Duration

	// gate lets one caller at a time build a tunnel; see acquire.
	gate chan struct{}

	// mu guards everything below and is never held across I/O.
	mu sync.Mutex
	// known is the last record confirmed by [Peer.Record], kept so that
	// rebuilding a tunnel does not pay for a PowerShell start on the peer.
	known  *localendpoint.Record
	tun    *tunnel
	closed bool
}

// New describes the peer's instance. name is what the UI calls that machine.
// Nothing is contacted until the first item or [Peer.Warm].
func New(shell Shell, fwd Forwarder, name string) *Peer {
	base, cancel := context.WithCancel(context.Background())
	return &Peer{
		shell:  shell,
		fwd:    fwd,
		name:   name,
		base:   base,
		cancel: cancel,
		gate:   make(chan struct{}, 1),
		reuse:  reuseTimeout,
	}
}

// Name is what the UI calls the peer.
func (p *Peer) Name() string { return p.name }

// Deliver puts one item on the peer's clipboard, through the peer's own
// instance.
//
// A peer with no instance running is reported with [localendpoint.ErrNoRecord]
// or [localendpoint.ErrStale] in the chain, so the caller can tell it from a
// failure — [localendpoint.NotRunning] answers both — and say the honest thing:
// the program has to be running on both machines, and that is a normal state
// rather than a fault.
func (p *Peer) Deliver(ctx context.Context, text []byte) error {
	return p.withTunnel(ctx, false, len(text), func(actx context.Context, t *tunnel, _ bool) error {
		return p.post(actx, t, text)
	})
}

// Warm makes sure a tunnel is open and alive, so that the next item does not pay
// for opening one. A tunnel that exists is proven with one whoami through it; if
// that fails the tunnel is rebuilt, exactly as a failed item would rebuild it.
// Errors are classified as Deliver's are: a peer with no instance running
// answers [localendpoint.NotRunning].
func (p *Peer) Warm(ctx context.Context) error {
	err := p.withTunnel(ctx, true, 0, func(actx context.Context, t *tunnel, _ bool) error {
		// Also on a tunnel just opened from a fresh record: the record was checked
		// against the peer's process list, but the tunnel may now sit unused until
		// the next item, and whoami pins its one connection to that pid. Without
		// it an instance restarting meanwhile could hand its port to a stranger.
		return t.confirm(actx)
	})
	if errors.Is(err, errBusy) {
		return nil // a request is on the tunnel right now, which is proof enough
	}
	return err
}

// Close ends the tunnel and every connection over it, and stops the Peer opening
// another: later calls answer [ErrClosed]. Closing twice is not an error.
func (p *Peer) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	tun := p.tun
	p.tun = nil
	p.mu.Unlock()

	p.cancel()
	if tun == nil {
		return nil
	}
	return tun.Close()
}

// tunnelAddr is the loopback address the forward is listening on, which is
// where the request goes.
func tunnelAddr(tunnel io.Closer) (string, error) {
	reporter, ok := tunnel.(interface{ Addr() net.Addr })
	if !ok {
		return "", errors.New("peerclip: the port forward will not say what it listens on")
	}
	addr := reporter.Addr()
	if addr == nil {
		return "", errors.New("peerclip: the port forward is listening on nothing")
	}
	return addr.String(), nil
}

// post sends one item through the tunnel to the peer's instance.
func (p *Peer) post(ctx context.Context, t *tunnel, text []byte) error {
	body, err := encodeItem(text)
	if err != nil {
		return err
	}
	defer clipshare.Zero(body)

	url := "http://" + t.addr + "/" + receivePath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("building the request to %s: %w", p.name, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(localendpoint.TokenHeader, t.rec.Token)

	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("handing the item to %s's instance: %w: %w", p.name, errTransport, err)
	}
	defer func() {
		// The body is read to answerLimit below; closing it loses nothing.
		_ = resp.Body.Close()
	}()
	return p.readAnswer(resp)
}

// encodeItem is the wire body: one field, and never anything else.
//
// json.Marshal of a map of strings cannot fail, and the error is still
// checked and wrapped rather than discarded — but it is wrapped without the
// value, which is the one thing a failure here would be tempted to include.
func encodeItem(text []byte) ([]byte, error) {
	body, err := json.Marshal(map[string]string{"text": string(text)})
	if err != nil {
		return nil, errors.New("peerclip: the clipboard item could not be encoded as JSON")
	}
	return body, nil
}

// readAnswer turns the instance's reply into an error or a nil. The sentence it
// carries is the peer instance's own Russian message about what it did with the
// item; it is never the item.
func (p *Peer) readAnswer(resp *http.Response) error {
	var answer struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, answerLimit))
	if err != nil {
		return fmt.Errorf("reading %s's answer: %w: %w", p.name, errTransport, err)
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return fmt.Errorf("%s answered %s, which is not this program's API: %w",
			p.name, resp.Status, err)
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return fmt.Errorf("%s refused the item: %s: %s: %w", p.name, resp.Status, answer.Message, ErrPeerOff)
	}
	if resp.StatusCode != http.StatusOK || !answer.OK {
		return fmt.Errorf("%s refused the item: %s: %s", p.name, resp.Status, answer.Message)
	}
	return nil
}

// ErrPeerOff means the peer's instance is running and reachable but its shared
// clipboard is paused or cannot reach its own clipboard, which it answers with
// 503. It is neither "not running" nor a transport fault, and the sender says
// so instead of reporting the program missing.
var ErrPeerOff = errors.New("peerclip: the peer's shared clipboard is off")
