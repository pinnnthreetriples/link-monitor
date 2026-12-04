package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/pinnnthreetriples/link-monitor/internal/ui"
)

// tokenBytes is the size of the per-run API secret: 256 bits.
const tokenBytes = 32

// newToken makes the secret every request to the API must carry. It is made
// once, at startup, and lives in this process, in the endpoint record (which
// only this user, SYSTEM and the Administrators can read) and in the window's
// URL fragment. It is never logged and never put in an error message.
func newToken() (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating the API token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// withToken is the address the window and the browser are opened at: the plain
// address with the token in its fragment. A fragment is never sent to a server,
// so it reaches the page's script and nothing else; the page removes it from
// the address bar at once (frontend/api.js).
func withToken(uiURL, token string) string {
	return uiURL + "#t=" + token
}

// tokenOpener opens the interface's own address with the token added and
// anything else as it was given. It stands between the tray and the system
// opener so that the plain address is the one the tray holds and logs, and
// scrubs the token out of anything the system opener reports.
type tokenOpener struct {
	inner ui.Opener
	uiURL string
	token string
}

// Open implements [ui.Opener].
func (o tokenOpener) Open(ctx context.Context, rawURL string) error {
	if rawURL == o.uiURL {
		rawURL = withToken(o.uiURL, o.token)
	}
	if err := o.inner.Open(ctx, rawURL); err != nil {
		// The system opener quotes the address it was given, token included.
		// The chain is dropped on purpose: keeping it would keep the token.
		return errors.New(strings.ReplaceAll(err.Error(), o.token, "[token]"))
	}
	return nil
}
