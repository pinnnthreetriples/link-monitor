package httpapi

import (
	"context"
	"net/http"
)

// testToken is the secret every test handler is built with. It is a fixture.
const testToken = "test-token-0123456789-abcdefghijklmnopqrstuvwxyz"

// newAPI builds the handler the way the wiring does: with a token. Every test
// that is about a route rather than about the token goes through it, so those
// tests keep asserting what they always did.
func newAPI(deps Deps) http.Handler {
	deps.Token = testToken
	return New(deps)
}

// authorize makes req what the window or a peer's instance would send: the
// token, and a JSON content type on a request that has a body and names none.
func authorize(req *http.Request) *http.Request {
	req.Header.Set(TokenHeader, testToken)
	if req.ContentLength != 0 && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

// cancelledContext is a context that is already done, for driving a handler
// that would otherwise run until its client goes away.
func cancelledContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx, cancel
}
