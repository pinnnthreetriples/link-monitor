package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinnnthreetriples/link-monitor/internal/app/httpapi"
)

func TestNewTokenIsLongRandomAndHeaderSafe(t *testing.T) {
	t.Parallel()

	a, err := newToken()
	if err != nil {
		t.Fatalf("newToken() = %v", err)
	}
	b, err := newToken()
	if err != nil {
		t.Fatalf("newToken() = %v", err)
	}
	if a == b {
		t.Error("two tokens are equal")
	}
	if len(a) != 43 { // 32 bytes in unpadded base64url
		t.Errorf("token length = %d, want 43", len(a))
	}
	if strings.Trim(a, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		t.Errorf("token has characters outside base64url")
	}
}

// fakeOpener records what it was asked to open and can fail with whatever it
// was given, as the system opener does by quoting the address.
type fakeOpener struct {
	opened []string
	fail   func(string) error
}

func (f *fakeOpener) Open(_ context.Context, rawURL string) error {
	f.opened = append(f.opened, rawURL)
	if f.fail != nil {
		return f.fail(rawURL)
	}
	return nil
}

func TestTokenOpenerAddsTheFragmentToTheInterfaceAddressOnly(t *testing.T) {
	t.Parallel()

	inner := &fakeOpener{}
	o := tokenOpener{inner: inner, uiURL: "http://127.0.0.1:5000/", token: "sekret"}

	if err := o.Open(t.Context(), "http://127.0.0.1:5000/"); err != nil {
		t.Fatalf("Open() = %v", err)
	}
	if err := o.Open(t.Context(), "https://example.com/login"); err != nil {
		t.Fatalf("Open() = %v", err)
	}
	want := []string{"http://127.0.0.1:5000/#t=sekret", "https://example.com/login"}
	if strings.Join(inner.opened, " ") != strings.Join(want, " ") {
		t.Errorf("opened %v, want %v", inner.opened, want)
	}
}

func TestTokenOpenerNeverLetsTheTokenOutInAnError(t *testing.T) {
	t.Parallel()

	inner := &fakeOpener{fail: func(u string) error {
		return errors.New("opening " + u + ": the browser would not start")
	}}
	o := tokenOpener{inner: inner, uiURL: "http://127.0.0.1:5000/", token: "sekret"}

	err := o.Open(t.Context(), "http://127.0.0.1:5000/")
	if err == nil {
		t.Fatal("Open() hid a failure")
	}
	if strings.Contains(err.Error(), "sekret") {
		t.Errorf("the error carries the token: %v", err)
	}
	if !strings.Contains(err.Error(), "would not start") {
		t.Errorf("the error lost its reason: %v", err)
	}
}

func TestOnlyTheAPIAsksForTheToken(t *testing.T) {
	t.Parallel()

	const token = "mount-token-0123456789-abcdefghijklmnopqrstuvwxyz"
	h := mountDeps(httpapi.Deps{Token: token})

	for _, tc := range []struct {
		name   string
		path   string
		header string
		want   int
	}{
		{"the page loads without a token", "/", "", http.StatusOK},
		{"a script loads without a token", "/api.js", "", http.StatusOK},
		{"the API refuses no token", "/api/status", "", http.StatusUnauthorized},
		{"the API refuses a wrong token", "/api/status", "wrong", http.StatusUnauthorized},
		{"the API takes the right token", "/api/status", token, http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5000"+tc.path, nil)
		if tc.header != "" {
			req.Header.Set("X-LinkMonitor-Token", tc.header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: GET %s = %d, want %d", tc.name, tc.path, rec.Code, tc.want)
		}
	}
}

// The server must reap idle connections but must not time out a body read: the
// 100 MB upload route reads for minutes.
func TestTheServerHasAnIdleTimeoutAndNoReadTimeout(t *testing.T) {
	t.Parallel()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening: %v", err)
	}
	server, errs := serve(ln, http.NotFoundHandler())
	if server.IdleTimeout != idleTimeout || server.IdleTimeout <= 0 {
		t.Errorf("IdleTimeout = %v, want %v", server.IdleTimeout, idleTimeout)
	}
	if server.ReadTimeout != 0 || server.WriteTimeout != 0 {
		t.Errorf("ReadTimeout/WriteTimeout = %v/%v, want none", server.ReadTimeout, server.WriteTimeout)
	}
	if err := server.Close(); err != nil {
		t.Errorf("Close() = %v", err)
	}
	if err := <-errs; err != nil {
		t.Errorf("serve reported %v after a clean close", err)
	}
}
