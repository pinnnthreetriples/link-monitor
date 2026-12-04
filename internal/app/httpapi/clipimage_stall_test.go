package httpapi

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinnnthreetriples/link-monitor/internal/app"
)

// imageStatus posts a small PNG body to the server and returns the status.
func imageStatus(t *testing.T, srv *httptest.Server) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/clip/image",
		strings.NewReader("synthetic bytes"))
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	authorize(req)
	req.Header.Set("Content-Type", "image/png")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /api/clip/image: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("closing the response body: %v", err)
		}
	}()
	return resp.StatusCode
}

// A client that announces a megabyte and sends one byte must not hold the single
// image slot forever: before the read deadline every later image answered 429
// until the connection happened to die.
func TestAStalledImageUploadReleasesTheSlotAfterTheDeadline(t *testing.T) {
	clip := &imageClipService{fakeClip: fakeClip{status: app.ClipStatus{On: true}}}
	s := newServer(Deps{Clip: clip, Token: testToken})
	s.imageTimeout = 300 * time.Millisecond
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dialing the server: %v", err)
	}
	defer func() { _ = conn.Close() }() // the server has closed it by now; nothing to learn from this error

	// The announced length is never delivered: one byte, then silence.
	if _, err := fmt.Fprintf(conn, "POST /api/clip/image HTTP/1.1\r\nHost: %s\r\n"+
		"%s: %s\r\nContent-Type: image/png\r\nContent-Length: 1048576\r\n\r\nX",
		srv.Listener.Addr(), TokenHeader, testToken); err != nil {
		t.Fatalf("writing the stalled request: %v", err)
	}

	// While the stalled body holds the slot a second image is turned away.
	waitFor(t, "the stalled upload to take the slot", func() bool {
		return imageStatus(t, srv) == http.StatusTooManyRequests
	})

	// The server gives up on it with its own answer, which the client can read.
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("setting the client's deadline: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("reading the server's answer to the stalled upload: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("closing the stalled upload's response: %v", err)
	}
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Errorf("the stalled upload got %d, want 408", resp.StatusCode)
	}

	// And the slot is free again, so the next image goes through.
	waitFor(t, "the slot to be released", func() bool {
		return imageStatus(t, srv) == http.StatusOK
	})
}

// waitFor polls cond until it holds or a generous limit passes. The state it
// waits for is set by another goroutine in the server, so there is no event to
// wait on from here.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
