package httpserver

import (
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/huu-quyet/onemem/internal/adapter/webui"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

const (
	uiCookie = "onemem_ui"
	// What memory holds was written by anybody. The page runs only its own files and
	// talks only to this server, so stored text cannot act.
	uiPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
		"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

// uiHandler serves the web interface under /ui/. The browser signs in with a token
// once and then holds a session cookie. api answers with the rights of that token, and
// the interface can only read.
func (s *Server) uiHandler(api http.Handler) http.Handler {
	files := webui.Files()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ui/session", s.handleUISession)
	mux.Handle("POST /ui/session", s.limitIP(http.HandlerFunc(s.handleUISignIn)))
	mux.HandleFunc("DELETE /ui/session", s.handleUISignOut)
	mux.Handle("/ui/api/", s.uiAPI(api))
	mux.Handle("/ui/", uiFiles(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", uiPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if !sameOrigin(r) {
			writeError(w, r, http.StatusForbidden, "forbidden_origin", "the web interface answers only its own pages")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// sameOrigin refuses what another site makes the browser send. Opening a page from a
// link is fine; it changes nothing and the other site cannot read it.
func sameOrigin(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		return err == nil && u.Host == r.Host
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	return r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Mode") == "navigate"
}

// uiNeedsToken is false on a server that serves its one local user without a token.
func (s *Server) uiNeedsToken() bool {
	return s.cfg.AuthMode != config.ModeEmbedded || s.cfg.EmbeddedToken != ""
}

func (s *Server) uiSessionOf(r *http.Request) (uiSession, bool) {
	if !s.uiNeedsToken() {
		return uiSession{}, true
	}
	c, err := r.Cookie(uiCookie)
	if err != nil {
		return uiSession{}, false
	}
	return s.uiSessions.get(c.Value)
}

func (s *Server) handleUISession(w http.ResponseWriter, r *http.Request) {
	session, ok := s.uiSessionOf(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"signed_in": ok, "needs_token": s.uiNeedsToken(), "user": session.user, "version": s.version,
	})
}

func (s *Server) handleUISignIn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
		User  string `json:"user"`
	}
	if !s.decodeBody(w, r, &req) {
		return
	}
	session := uiSession{token: strings.TrimSpace(req.Token), user: strings.TrimSpace(req.User)}
	if session.token == "" || strings.ContainsAny(session.token+session.user, "\r\n") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "token is required")
		return
	}
	checked := false
	s.authenticate(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { checked = true })).ServeHTTP(w, asUISession(r, session, r.URL.Path))
	if !checked {
		return // authenticate has answered
	}
	key := s.uiSessions.add(session.token, session.user)
	if key == "" {
		writeError(w, r, http.StatusServiceUnavailable, "unavailable", "too many people are signed in")
		return
	}
	http.SetCookie(w, uiSessionCookie(r, key, int(uiSessionAge.Seconds())))
	writeJSON(w, http.StatusOK, map[string]any{"signed_in": true})
}

func (s *Server) handleUISignOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(uiCookie); err == nil {
		s.uiSessions.remove(c.Value)
	}
	http.SetCookie(w, uiSessionCookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

func uiSessionCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: uiCookie, Value: value, Path: "/ui/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		// A proxy that ends TLS says so here. A forged value only hides the cookie.
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	}
}

// uiAPI passes the reads of the interface on to the API.
func (s *Server) uiAPI(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.uiSessionOf(r)
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "sign in first")
			return
		}
		target := "/v1/" + strings.TrimPrefix(r.URL.Path, "/ui/api/")
		if r.Method != http.MethodGet && (r.Method != http.MethodPost || target != "/v1/explore") {
			writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "the web interface only reads")
			return
		}
		api.ServeHTTP(w, asUISession(r, session, target))
	})
}

// asUISession is the request with the identity of the session and with no other.
func asUISession(r *http.Request, session uiSession, target string) *http.Request {
	in := r.Clone(r.Context())
	in.URL.Path, in.URL.RawPath = target, ""
	for _, name := range []string{"Authorization", "Cookie", userHeader, groupsHeader} {
		in.Header.Del(name)
	}
	if session.token != "" {
		in.Header.Set("Authorization", "Bearer "+session.token)
	}
	if session.user != "" {
		in.Header.Set(userHeader, session.user)
	}
	return in
}

func uiFiles(files fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "the web interface only reads")
			return
		}
		if files == nil {
			http.Error(w, "This build has no web interface. Build it with \"make build-ui\", or use a release.", http.StatusNotFound)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/ui")
		name = strings.TrimPrefix(name, "/")
		if strings.HasPrefix(name, "assets/") {
			// The names of these files change with their content.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			http.ServeFileFS(w, r, files, name)
			return
		}
		if _, err := fs.Stat(files, name); name == "" || err != nil {
			name = "index.html" // the page reads the rest of the address itself
		}
		page, err := fs.ReadFile(files, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if name == "index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(page)
			return
		}
		http.ServeFileFS(w, r, files, name)
	})
}
