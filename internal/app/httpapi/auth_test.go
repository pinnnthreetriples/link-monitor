package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// send is one request to h with exactly the headers given, and no others: unlike
// do, it adds neither the token nor a content type.
func send(h http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:8731"+target, strings.NewReader(body))
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEveryRouteRefusesARequestWithoutTheToken(t *testing.T) {
	t.Parallel()

	files := &fakeFiles{}
	h := newAPI(Deps{Status: newFakeStatus(), Files: files, DefaultPeer: "peer"})
	jsonBody := map[string]string{"Content-Type": "application/json"}

	for _, tc := range []struct {
		name    string
		method  string
		path    string
		body    string
		headers map[string]string
	}{
		{
			"state-changing route, no token", http.MethodPost, "/api/files/send",
			`{"path":"C:\\a.txt"}`, jsonBody,
		},
		{
			"state-changing route, wrong token", http.MethodPost, "/api/files/send", `{"path":"C:\\a.txt"}`,
			map[string]string{"Content-Type": "application/json", TokenHeader: testToken + "x"},
		},
		{
			"state-changing route, a prefix of the token", http.MethodPost, "/api/files/send", `{"path":"C:\\a.txt"}`,
			map[string]string{"Content-Type": "application/json", TokenHeader: testToken[:10]},
		},
		{"read route, no token", http.MethodGet, "/api/status", "", nil},
		{
			"read route, wrong token", http.MethodGet, "/api/status", "",
			map[string]string{TokenHeader: "nope"},
		},
		{"an unknown path is refused before it is found missing", http.MethodGet, "/api/nothing", "", nil},
		{
			"the query parameter only works on the event stream", http.MethodGet,
			"/api/status?token=" + testToken, "", nil,
		},
		{
			"the query parameter does not work for a POST to the event stream", http.MethodPost,
			"/api/events?token=" + testToken, "", nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := send(h, tc.method, tc.path, tc.body, tc.headers)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s = %d, want 401: %s", tc.method, tc.path, rec.Code, rec.Body)
			}
			var got errorBody
			decode(t, rec, &got)
			if !isRussian(got.Message) {
				t.Errorf("the 401 message %q is not Russian", got.Message)
			}
			if strings.Contains(rec.Body.String(), testToken) {
				t.Error("the 401 body contains the token")
			}
		})
	}
	if files.sentPath != "" {
		t.Errorf("a refused request still reached Files.Send(%q)", files.sentPath)
	}
}

func TestTheRightTokenIsAccepted(t *testing.T) {
	t.Parallel()

	files := &fakeFiles{}
	h := newAPI(Deps{Status: newFakeStatus(), Files: files, DefaultPeer: "peer"})

	rec := send(h, http.MethodGet, "/api/status", "", map[string]string{TokenHeader: testToken})
	if rec.Code != http.StatusOK {
		t.Errorf("GET /api/status with the token = %d, want 200: %s", rec.Code, rec.Body)
	}
	rec = send(h, http.MethodPost, "/api/files/send", `{"path":"C:\\a.txt"}`,
		map[string]string{TokenHeader: testToken, "Content-Type": "application/json; charset=utf-8"})
	if rec.Code != http.StatusOK || files.sentPath != `C:\a.txt` {
		t.Errorf("POST /api/files/send with the token = %d (sent %q): %s", rec.Code, files.sentPath, rec.Body)
	}
}

// A handler built with no token must serve nobody: a wiring that forgets the
// secret fails closed instead of exposing the API.
func TestAHandlerWithNoTokenRefusesEverything(t *testing.T) {
	t.Parallel()

	h := New(Deps{Status: newFakeStatus()})
	for _, header := range []string{"", "anything"} {
		rec := send(h, http.MethodGet, "/api/status", "", map[string]string{TokenHeader: header})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q against an unconfigured handler = %d, want 401", header, rec.Code)
		}
	}
	rec := send(h, http.MethodGet, "/api/events?token=", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("an empty query token against an unconfigured handler = %d, want 401", rec.Code)
	}
}

func TestTheEventStreamTakesTheTokenAsAQueryParameter(t *testing.T) {
	t.Parallel()

	h := newAPI(Deps{Status: newFakeStatus()})

	if rec := send(h, http.MethodGet, "/api/events", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/events with no token = %d, want 401", rec.Code)
	}
	if rec := send(h, http.MethodGet, "/api/events?token=wrong", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/events with a wrong ?token = %d, want 401", rec.Code)
	}

	// The stream never ends by itself, so ask for it with a context that is
	// already cancelled: the handler writes the first frame and returns.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8731/api/events?token="+testToken, nil)
	ctx, cancel := cancelledContext()
	defer cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Errorf("GET /api/events with the right ?token = %d, want 200: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q, want an event stream", ct)
	}
}

func TestABrowserRequestFromAnotherSiteIsRefusedEvenWithTheToken(t *testing.T) {
	t.Parallel()

	h := newAPI(Deps{Status: newFakeStatus()})
	for _, tc := range []struct {
		site string
		want int
	}{
		{"cross-site", http.StatusForbidden},
		{"same-site", http.StatusForbidden},
		{"Cross-Site", http.StatusForbidden},
		{"same-origin", http.StatusOK},
		{"none", http.StatusOK},
		{"", http.StatusOK},
	} {
		rec := send(h, http.MethodGet, "/api/status", "",
			map[string]string{TokenHeader: testToken, "Sec-Fetch-Site": tc.site})
		if rec.Code != tc.want {
			t.Errorf("Sec-Fetch-Site %q = %d, want %d", tc.site, rec.Code, tc.want)
		}
	}
}

func TestABodyThatIsNotDeclaredJSONIsRefused(t *testing.T) {
	t.Parallel()

	files := &fakeFiles{}
	h := newAPI(Deps{Files: files, Forwards: &fakeForwards{}, DefaultPeer: "peer"})
	body := `{"path":"C:\\a.txt"}`

	for _, tc := range []struct {
		name        string
		method      string
		path        string
		contentType string
		want        int
	}{
		{
			"text/plain is what a cross-origin form can send", http.MethodPost, "/api/files/send",
			"text/plain", http.StatusUnsupportedMediaType,
		},
		{
			"a form post", http.MethodPost, "/api/files/send",
			"application/x-www-form-urlencoded", http.StatusUnsupportedMediaType,
		},
		{"no content type at all", http.MethodPost, "/api/files/send", "", http.StatusUnsupportedMediaType},
		{
			"a DELETE with a body is held to the same rule", http.MethodDelete, "/api/forward",
			"text/plain", http.StatusUnsupportedMediaType,
		},
		{"JSON", http.MethodPost, "/api/files/send", "application/json", http.StatusOK},
		{
			"JSON with a charset", http.MethodPost, "/api/files/send",
			"application/json; charset=UTF-8", http.StatusOK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := send(h, tc.method, tc.path, body, map[string]string{
				TokenHeader: testToken, "Content-Type": tc.contentType,
			})
			if rec.Code != tc.want {
				t.Fatalf("%s %s as %q = %d, want %d: %s", tc.method, tc.path,
					tc.contentType, rec.Code, tc.want, rec.Body)
			}
		})
	}
	if files.sentPath == "" {
		t.Error("the JSON requests did not reach Files.Send")
	}
}

// Routes that take no body keep working with no content type, which is what the
// window sends for them.
func TestARequestWithNoBodyNeedsNoContentType(t *testing.T) {
	t.Parallel()

	h := newAPI(Deps{Files: &fakeFiles{}})
	rec := send(h, http.MethodPost, "/api/files/receive", "", map[string]string{TokenHeader: testToken})
	if rec.Code != http.StatusOK {
		t.Errorf("POST /api/files/receive with no body = %d, want 200: %s", rec.Code, rec.Body)
	}
}
