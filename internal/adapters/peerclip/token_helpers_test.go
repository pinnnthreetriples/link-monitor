package peerclip

import (
	"io"
	"net/http"
)

// testToken is the API token the fake peer instances expect. It is a fixture.
const testToken = "peer-token-0123456789-abcdefghijklmnopqrstuvwxyz"

// tokenHeaderName is spelled out here, not taken from localendpoint, so that a
// change to the constant on this side cannot silently drift away from the name
// the API reads.
const tokenHeaderName = "X-LinkMonitor-Token"

// authorized is what every fake peer instance does first: answer 401, as the
// real API does, to a request that does not carry the token it published. It
// reports whether the request may go on.
func authorized(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get(tokenHeaderName) == testToken {
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"message":"Нет доступа."}`)
	return false
}
