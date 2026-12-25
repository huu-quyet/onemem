package httpserver

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/webui"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

const (
	// What memory holds was written by anybody. The page runs only its own files and
	// talks only to this server, so stored text cannot act.
	uiPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
		"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

type uiRequest struct{}

// fromUI tells a request of the web interface. It must not create the user that somebody
// typed: the interface only reads.
func fromUI(ctx context.Context) bool { return ctx.Value(uiRequest{}) != nil }

// uiCookie names the cookie by port, because browsers send a cookie to every port of a
// host and two servers on one machine would sign each other out.
func uiCookie(r *http.Request) string {
	if u, err := url.Parse("//" + r.Host); err == nil && u.Port() != "" {
		return "onemem_ui_" + u.Port()
	}
	return "onemem_ui"
}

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
	c, err := r.Cookie(uiCookie(r))
	if err != nil {
		return uiSession{}, false
	}
	return s.uiSessions.get(c.Value)
}

func (s *Server) handleUISession(w http.ResponseWriter, r *http.Request) {
	session, ok := s.uiSessionOf(r)
	if ok && s.uiNeedsToken() && s.uiRefused(r, session) {
		s.endUISession(w, r)
		session, ok = uiSession{}, false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"signed_in": ok, "needs_token": s.uiNeedsToken(), "user": session.user, "version": s.version,
	})
}

// uiRefused tells a session whose token expired or was revoked, or whose user was disabled.
// A server that cannot tell now has not refused it.
func (s *Server) uiRefused(r *http.Request, session uiSession) bool {
	in := asUISession(r, session, r.URL.Path)
	p, err := s.auth.Authenticate(in.Context(), in)
	if err == nil {
		_, err = s.delegate(in, p)
	}
	var refused *auth.Error
	return errors.As(err, &refused) && (refused.Status == http.StatusUnauthorized || refused.Status == http.StatusForbidden)
}

func (s *Server) handleUISignIn(w http.ResponseWriter, r *http.Request) {
	if !s.uiNeedsToken() {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "this server needs no sign-in")
		return
	}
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
	s.authenticate(http.HandlerFunc(func(_ http.ResponseWriter, in *http.Request) {
		p, _ := auth.FromContext(in.Context())
		session.owner = p.TenantID + "/" + p.UserID
	})).ServeHTTP(w, asUISession(r, session, r.URL.Path))
	if session.owner == "" {
		return // authenticate has answered
	}
	key := s.uiSessions.add(session)
	http.SetCookie(w, uiSessionCookie(r, key, int(uiSessionAge.Seconds())))
	writeJSON(w, http.StatusOK, map[string]any{"signed_in": true})
}

func (s *Server) handleUISignOut(w http.ResponseWriter, r *http.Request) {
	s.endUISession(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) endUISession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(uiCookie(r)); err == nil {
		s.uiSessions.remove(c.Value)
	}
	http.SetCookie(w, uiSessionCookie(r, "", -1))
}

func uiSessionCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return &http.Cookie{
		Name: uiCookie(r), Value: value, Path: "/ui/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		// A proxy that ends TLS says so here. A forged value only hides the cookie.
		Secure: r.TLS != nil || strings.EqualFold(strings.TrimSpace(proto), "https"),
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
	in := r.Clone(context.WithValue(r.Context(), uiRequest{}, true))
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
