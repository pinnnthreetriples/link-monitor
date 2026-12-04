package httpapi

import (
	"crypto/subtle"
	"mime"
	"net/http"
	"strings"
)

// TokenHeader is the header every request to the API carries the per-run secret
// in. The Explorer verb and the peer's instance send the same name; it is
// repeated rather than shared because an adapter may not import this package,
// and their tests pin the spelling.
const TokenHeader = "X-LinkMonitor-Token"

// eventsPath is the one route that also takes the token as a query parameter:
// the browser's EventSource cannot set a request header.
const eventsPath = "/api/events"

// guardToken refuses every request that does not carry the secret.
//
// The comparison is constant-time, so the response time does not say how many
// leading characters of a guess were right. An empty secret refuses everything:
// there is no state in which this guard lets a request through unchecked.
func guardToken(token string, next http.Handler) http.Handler {
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(presentedToken(r))
		if len(want) == 0 || subtle.ConstantTimeCompare(got, want) != 1 {
			writeError(w, http.StatusUnauthorized, msgNoToken)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// presentedToken is what the request offers as the secret: the header, or for
// the event stream alone, the query parameter.
func presentedToken(r *http.Request) string {
	if v := r.Header.Get(TokenHeader); v != "" {
		return v
	}
	if r.Method == http.MethodGet && r.URL.Path == eventsPath {
		return r.URL.Query().Get("token")
	}
	return ""
}

// guardFetchSite refuses a request a browser labelled as coming from another
// site. Browsers send Sec-Fetch-Site on every request and a page cannot forge
// or remove it; a request from the app's own window says "same-origin", and a
// client that is not a browser — the verb, the peer's instance — says nothing.
func guardFetchSite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
		case "cross-site", "same-site":
			writeError(w, http.StatusForbidden, msgBadOrigin)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// bodyRoutes are the routes whose body is not JSON, by path. The upload is a
// multipart form, and the image route takes image/png and checks that itself.
var bodyRoutes = map[string]bool{
	"/api/files/upload": true,
	"/api/clip/image":   true,
}

// guardJSON requires a body on POST and DELETE to be declared application/json.
//
// A cross-origin <form> or fetch can only send text/plain, form-encoded or
// multipart without a CORS preflight, so refusing those is what keeps such a
// request from ever being parsed. A request with no body is let through: the
// UI sends none for the routes that take no fields, and there is nothing in it
// to misread.
func guardJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hasBody := r.ContentLength != 0 // -1 is a body of unknown length
		if (r.Method == http.MethodPost || r.Method == http.MethodDelete) &&
			hasBody && !bodyRoutes[r.URL.Path] && !isJSON(r.Header.Get("Content-Type")) {
			writeError(w, http.StatusUnsupportedMediaType, msgNeedJSON)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isJSON reports whether a Content-Type header names application/json, with or
// without parameters such as charset.
func isJSON(header string) bool {
	mediaType, _, err := mime.ParseMediaType(header)
	return err == nil && mediaType == "application/json"
}
