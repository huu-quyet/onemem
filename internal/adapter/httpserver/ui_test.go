package httpserver

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// oneToken accepts a single token for the principal of the embedded user.
type oneToken struct {
	token string
	next  auth.Authenticator
}

func (a *oneToken) Authenticate(ctx context.Context, r *http.Request) (auth.Principal, error) {
	if r.Header.Get("Authorization") != "Bearer "+a.token {
		return auth.Principal{}, auth.Unauthenticated("a valid token is required")
	}
	return a.next.Authenticate(ctx, r)
}

func uiCall(t *testing.T, method, url, body string, header map[string]string, cookies ...*http.Cookie) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res, string(raw)
}

func TestUISessionReadsWithTheRightsOfItsToken(t *testing.T) {
	var srv *Server
	tokens := &oneToken{token: "good"}
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) {
		tokens.next, s.auth, s.cfg.AuthMode, srv = s.auth, tokens, config.ModeHubManaged, s
	})
	if res, _ := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without a session: %d", res.StatusCode)
	}
	if res, _ := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", map[string]string{"Authorization": "Bearer good"}); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a token must not replace the session: %d", res.StatusCode)
	}
	if res, _ := uiCall(t, "POST", ts.URL+"/ui/session", `{"token":"bad"}`, nil); res.StatusCode != http.StatusUnauthorized || len(res.Cookies()) != 0 {
		t.Fatalf("a wrong token: %d, %d cookies", res.StatusCode, len(res.Cookies()))
	}
	res, _ := uiCall(t, "POST", ts.URL+"/ui/session", `{"token":"good"}`, nil)
	if res.StatusCode != http.StatusOK || len(res.Cookies()) != 1 {
		t.Fatalf("sign in: %d", res.StatusCode)
	}
	session := res.Cookies()[0]
	if !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.Path != "/ui/" || strings.Contains(session.Value, "good") {
		t.Fatalf("cookie = %+v", session)
	}
	if res, body := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", nil, session); res.StatusCode != http.StatusOK || !strings.Contains(body, `"agents"`) {
		t.Fatalf("read: %d %s", res.StatusCode, body)
	}
	if res, _ := uiCall(t, "POST", ts.URL+"/ui/api/explore", `{"about":"Atlas"}`, nil, session); res.StatusCode != http.StatusOK {
		t.Fatalf("explore: %d", res.StatusCode)
	}
	for _, write := range []string{"memories", "forget", "events", "skills"} {
		if res, _ := uiCall(t, "POST", ts.URL+"/ui/api/"+write, `{}`, nil, session); res.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: %d", write, res.StatusCode)
		}
	}
	// The cookie is for the interface alone.
	if res, _ := uiCall(t, "GET", ts.URL+"/v1/overview", "", nil, session); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("the API took the cookie: %d", res.StatusCode)
	}

	tokens.token = "rotated"
	if res, _ := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", nil, session); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("a revoked token still reads: %d", res.StatusCode)
	}
	if res, body := uiCall(t, "GET", ts.URL+"/ui/session", "", nil, session); !strings.Contains(body, `"signed_in":false`) || len(res.Cookies()) != 1 || res.Cookies()[0].MaxAge >= 0 {
		t.Errorf("a revoked token is still signed in: %s", body)
	}
	tokens.token = "good"
	if res, _ := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", nil, session); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("the ended session came back: %d", res.StatusCode)
	}
	res, _ = uiCall(t, "POST", ts.URL+"/ui/session", `{"token":"good"}`, map[string]string{"X-Forwarded-Proto": "HTTPS, http"})
	session = res.Cookies()[0]
	if !session.Secure {
		t.Error("the cookie is not Secure behind HTTPS")
	}
	session.Secure = false

	srv.uiSessions.now = func() time.Time { return time.Now().Add(uiSessionAge + time.Minute) }
	if res, _ := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", nil, session); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("an old session still reads: %d", res.StatusCode)
	}
	srv.uiSessions.now = time.Now
	uiCall(t, "DELETE", ts.URL+"/ui/session", "", nil, session)
	if res, _ := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", nil, session); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("a closed session still reads: %d", res.StatusCode)
	}
}

func TestUIAnswersOnlyItsOwnPages(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0)
	for name, tc := range map[string]struct {
		header map[string]string
		want   int
	}{
		"its own page":         {map[string]string{"Origin": ts.URL, "Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		"no browser":           {nil, http.StatusOK},
		"another local port":   {map[string]string{"Origin": "http://127.0.0.1:1"}, http.StatusForbidden},
		"another site":         {map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors"}, http.StatusForbidden},
		"another user's place": {map[string]string{userHeader: "somebody"}, http.StatusOK}, // dropped, not obeyed
	} {
		if res, body := uiCall(t, "GET", ts.URL+"/ui/api/overview", "", tc.header); res.StatusCode != tc.want {
			t.Errorf("%s: %d %s", name, res.StatusCode, body)
		}
	}
	res, _ := uiCall(t, "GET", ts.URL+"/ui/", "", nil)
	if policy := res.Header.Get("Content-Security-Policy"); !strings.Contains(policy, "script-src 'self'") || strings.Contains(policy, "unsafe") {
		t.Errorf("policy = %q", policy)
	}
}

func TestUICanBeTurnedOff(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { s.cfg.UI = false })
	for _, path := range []string{"/ui/", "/ui/session", "/ui/api/overview"} {
		if res, _ := uiCall(t, "GET", ts.URL+path, "", nil); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, res.StatusCode)
		}
	}
}

func TestUIFiles(t *testing.T) {
	files := fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html>page")},
		"assets/app-1.js":  {Data: []byte("code")},
		"icon.svg":         {Data: []byte("<svg/>")},
		"../outside":       {Data: []byte("secret")},
		"assets/nested/.x": {Data: []byte("x")},
	}
	for path, want := range map[string]struct {
		status int
		body   string
	}{
		"/ui/":                    {200, "page"},
		"/ui/sessions/123":        {200, "page"},
		"/ui/index.html":          {200, "page"},
		"/ui/icon.svg":            {200, "<svg/>"},
		"/ui/assets/app-1.js":     {200, "code"},
		"/ui/assets/gone.js":      {404, ""},
		"/ui/assets/../../secret": {200, "page"},
	} {
		w := newRecorder(uiFiles(files), "GET", path)
		if w.Code != want.status || !strings.Contains(w.Body.String(), want.body) {
			t.Errorf("%s = %d %q", path, w.Code, w.Body.String())
		}
	}
	if w := newRecorder(uiFiles(nil), "GET", "/ui/"); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no web interface") {
		t.Errorf("a build without the interface = %d %q", w.Code, w.Body.String())
	}
}

func TestListMemoriesChecksItsQuery(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0)
	for query, want := range map[string]int{
		"":                              200,
		"kind=decision&status=accepted": 200,
		"kind=habit":                    400,
		"kind=lesson&status=accepted":   400,
		"kind=fact&status=pending":      400,
		"ids=not-an-id":                 400,
		"session_id=x":                  400,
		"turn_id=t1":                    400,
		"q=%00":                         400,
		"q=%ff":                         400,
		"cursor=zzz":                    400,
		"session_id=" + claudeSession:   200,
		"kind=candidate&q=%25&ids=" + claudeSession: 200,
	} {
		if res, body := uiCall(t, "GET", ts.URL+"/v1/memories?"+query, "", nil); res.StatusCode != want {
			t.Errorf("%q = %d %s", query, res.StatusCode, body)
		}
	}
}

func newRecorder(h http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func TestUISessionsMakeRoomForOthers(t *testing.T) {
	now := time.Now()
	sessions := newUISessions(func() time.Time { return now })
	alice := sessions.add(uiSession{owner: "alice"})
	var bob []string
	for range maxUserUISessions + 5 {
		now = now.Add(time.Second)
		bob = append(bob, sessions.add(uiSession{owner: "bob"}))
	}
	if _, ok := sessions.get(alice); !ok {
		t.Error("the sessions of one user pushed out another's")
	}
	for i, key := range bob {
		if _, ok := sessions.get(key); ok != (i >= 5) {
			t.Errorf("session %d of bob: open %v", i, ok)
		}
	}
}

func TestUISignInDoesNotCreateAUser(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) {
		a, err := auth.EmbeddedService(context.Background(), s.store.(auth.ServiceDirectory), "local", strings.Repeat("k", 32))
		if err != nil {
			t.Fatal(err)
		}
		s.auth, s.cfg.EmbeddedToken = a, strings.Repeat("k", 32)
	})
	signIn := func() int {
		res, _ := uiCall(t, "POST", ts.URL+"/ui/session", `{"token":"`+strings.Repeat("k", 32)+`","user":"alise"}`, nil)
		return res.StatusCode
	}
	if got := signIn(); got != http.StatusForbidden {
		t.Errorf("an unknown user signs in: %d", got)
	}
	uiCall(t, "GET", ts.URL+"/v1/overview", "", map[string]string{"Authorization": "Bearer " + strings.Repeat("k", 32), userHeader: "alise"})
	if got := signIn(); got != http.StatusOK {
		t.Errorf("a known user: %d", got)
	}
}
