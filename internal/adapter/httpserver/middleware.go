package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
)

type ctxKey string

const requestIDKey ctxKey = "request_id"

func requestIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey).(string); ok {
		return v
	}
	return ""
}

// requestID assigns or echoes X-Request-Id.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if id == "" {
			if u, err := uuid.NewV7(); err == nil {
				id = u.String()
			}
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				slog.Error("panic", "request_id", requestIDFrom(r.Context()), "panic", v)
				writeError(w, r, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		slog.Info("http",
			"request_id", requestIDFrom(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// authenticate resolves the principal for every /v1 route. Embedded mode has no
// credential; a missing authenticator is a startup error elsewhere.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.auth.Authenticate(r.Context(), r)
		if err == nil {
			p, err = s.delegate(r, p)
		}
		if err != nil {
			var ae *auth.Error
			if errors.As(err, &ae) {
				writeError(w, r, ae.Status, ae.Code, ae.Message)
				return
			}
			// The credential was not judged. 401 would make a client drop a good
			// token; 503 makes it retry.
			slog.Error("authentication unavailable", "request_id", requestIDFrom(r.Context()), "error", err)
			w.Header().Set("Retry-After", "5")
			writeError(w, r, http.StatusServiceUnavailable, "unavailable", "authentication is temporarily unavailable")
			return
		}
		if s.cfg.RateLimitEnabled {
			rps, burst := s.userLimit(r, p.TenantID)
			if ok, wait := s.userLimiter.take(p.TenantID+"\x00"+p.UserID, rps, burst); !ok {
				writeRateLimited(w, r, wait)
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

// scopeCurate guards writes that change what the hub treats as approved:
// note/decision events and skill/procedure promotion or deprecation.
const scopeCurate = "memory.curate"

// scopeShare allows changing memory owned by an agent or the whole tenant. It is
// separate from memory.curate, which agents commonly hold to record decisions: a
// prompt-injected agent must not be able to write what every user is given.
const scopeShare = "memory.share"

// requireScope rejects a principal without the scope.
func (s *Server) requireScope(scope string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := auth.FromContext(r.Context())
		if !ok || !p.HasScope(scope) {
			writeError(w, r, http.StatusForbidden, "insufficient_scope", "missing scope "+scope)
			return
		}
		next(w, r)
	}
}
