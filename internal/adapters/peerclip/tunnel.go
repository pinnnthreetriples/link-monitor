package peerclip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/pinnnthreetriples/link-monitor/internal/adapters/localendpoint"
)

// whoamiPath answers with the peer instance's pid; see internal/app/httpapi.
const whoamiPath = "api/whoami"

// errTransport marks a failure to carry a request to the instance or to bring
// an answer back, as opposed to an answer. Only this kind of failure — never an
// HTTP status — makes the tunnel suspect and an item worth sending again.
var errTransport = errors.New("peerclip: the tunnel did not carry the request")

// errNotThere marks an endpoint that no longer leads to the instance: a
// remembered record whose port is gone or answers as someone else, or an
// established tunnel whose far end stopped answering as that instance.
var errNotThere = errors.New("peerclip: the endpoint no longer answers as that instance")

// errConnLost is what a tunnel's transport answers when it is asked for a second
// connection; see [tunnel.dial].
var errConnLost = errors.New("peerclip: the connection to the instance was lost")

// errNoWhoami marks a peer whose instance has no whoami route: an older build.
// Only a tunnel opened from a record the peer's own system has just vouched for
// accepts it; anywhere else the pid has to be named.
var errNoWhoami = errors.New("peerclip: the instance has no whoami route")

// errBusy means another request holds the tunnel and the caller chose not to wait.
var errBusy = errors.New("peerclip: the tunnel is carrying another request")

// refuseRedirect is the client's CheckRedirect: the address came out of a
// record on the peer's disk, which is validated as loopback before it is used,
// and a redirect would be a way around that.
func refuseRedirect(*http.Request, []*http.Request) error {
	return errors.New("peerclip: refusing to follow a redirect away from the tunnel")
}

// tunnel is one forward to the peer's instance, the record it was opened for,
// and the HTTP client that rides it. It lives until something fails or the
// Peer is closed, and carries every item in between over one connection, one
// request at a time.
type tunnel struct {
	name   string
	rec    localendpoint.Record
	closer io.Closer
	addr   string
	client *http.Client
	tr     *http.Transport

	// turn is held by the one request using the connection. Requests take turns
	// because the tunnel has a single connection, which is the one whose pid was
	// confirmed.
	turn chan struct{}
	// dialed is set by the first and only connection; see dial.
	dialed atomic.Bool

	closeOnce sync.Once
	closeErr  error
}

// newTunnel wraps a forward listening on addr. The transport dials addr and
// nothing else, whatever host the URL names, and keeps its connection open for
// the next item: no idle timeout of its own, since the tunnel's lifetime bounds
// it.
func newTunnel(name string, rec localendpoint.Record, closer io.Closer, addr string) *tunnel {
	t := &tunnel{name: name, rec: rec, closer: closer, addr: addr, turn: make(chan struct{}, 1)}
	t.tr = &http.Transport{
		DialContext:         t.dial,
		DisableCompression:  true,
		MaxIdleConnsPerHost: 1,
	}
	t.client = &http.Client{Transport: t.tr, CheckRedirect: refuseRedirect}
	return t
}

// Close shuts the connection and the forward. Closing twice reports the first
// result again.
func (t *tunnel) Close() error {
	t.closeOnce.Do(func() {
		t.tr.CloseIdleConnections()
		if err := t.closer.Close(); err != nil {
			t.closeErr = fmt.Errorf("closing the forward to %s: %w", t.name, err)
		}
	})
	return t.closeErr
}

// lock waits for the tunnel's turn, or for ctx.
func (t *tunnel) lock(ctx context.Context) error {
	select {
	case t.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for the tunnel to %s: %w", t.name, ctx.Err())
	}
}

// tryLock takes the tunnel's turn if nobody has it.
func (t *tunnel) tryLock() error {
	select {
	case t.turn <- struct{}{}:
		return nil
	default:
		return errBusy
	}
}

func (t *tunnel) unlock() { <-t.turn }

// dial hands the transport its connection to the forward's local end — once.
//
// The first connection is the one the tunnel was confirmed through: either the
// whoami that follows it at once, or a record the peer's own operating system
// has just vouched for. A second one would be a fresh path to whatever holds the
// port now, which after an instance restart may be an unrelated program, and it
// would carry an item without anyone having asked its pid. So there is no
// second: when the connection is gone — the instance closed it, a request on it
// was cancelled — the next request fails with [errConnLost], the tunnel is torn
// down and rebuilt, and the rebuild confirms the pid again. That keeps "nothing
// is sent to a port until its process has named the pid" true for the whole
// life of the tunnel, and costs a round trip or two only when a connection dies.
func (t *tunnel) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	if t.dialed.Swap(true) {
		return nil, fmt.Errorf("reaching %s's instance: %w", t.name, errConnLost)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", t.addr)
	if err != nil {
		return nil, fmt.Errorf("dialing the forward to %s: %w", t.name, err)
	}
	return conn, nil
}

// confirm asks the far end for its pid and compares it with the record's. Every
// failure carries [errNotThere].
func (t *tunnel) confirm(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+t.addr+"/"+whoamiPath, nil)
	if err != nil {
		return fmt.Errorf("building the whoami request to %s: %w", t.name, err)
	}
	req.Header.Set(localendpoint.TokenHeader, t.rec.Token)
	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("asking %s's instance who it is: %w: %w", t.name, errNotThere, err)
	}
	defer func() { _ = resp.Body.Close() }() // read to answerLimit by checkWhoami
	if err := checkWhoami(resp, t.rec.PID); err != nil {
		return fmt.Errorf("asking %s's instance who it is: %w: %w", t.name, errNotThere, err)
	}
	return nil
}

// checkWhoami reads a whoami answer and compares the pid.
func checkWhoami(resp *http.Response, want int) error {
	var answer struct {
		PID int `json:"pid"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, answerLimit))
	if err != nil {
		return fmt.Errorf("reading the answer: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("answered %s: %w", resp.Status, errNoWhoami)
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(data, &answer) != nil {
		return fmt.Errorf("answered %s, which is not this program's whoami", resp.Status)
	}
	if answer.PID != want {
		return fmt.Errorf("pid %d answered where %d was confirmed", answer.PID, want)
	}
	return nil
}
