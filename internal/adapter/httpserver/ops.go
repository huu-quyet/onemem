package httpserver

import (
	"context"
	"net/http"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"version":  s.version,
		"uptime_s": int(time.Since(s.started).Seconds()),
	})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	checks := map[string]string{"db": "ok", "schema": "ok", "cache": s.cacheState()}
	ready := true
	dbErr := s.store.Ping(ctx)
	checks["auth"] = s.authState(dbErr)
	if dbErr != nil {
		checks["db"], checks["schema"] = "down", "unknown"
		ready = false
	} else if got, err := s.store.SchemaVersion(ctx); err != nil {
		checks["schema"] = "unknown"
		ready = false
	} else if s.wantSchema != 0 && got != s.wantSchema {
		checks["schema"] = "stale"
		ready = false
	}
	if !ready {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable", "checks": checks})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "checks": checks})
}

// authState reports the credential source of the configured auth mode:
//   - embedded: "ok" (no credential; the identity is fixed at startup)
//   - hub_managed: API keys live in the database, so it follows the db check
//     ("ok" or "down")
//   - federated: "ok" while the key set refreshes, "degraded" while the JWKS
//     refresh keeps failing. Cached keys still verify and unknown kids fail
//     closed, so degraded auth is reported but does not fail readiness: pulling
//     every replica out of rotation would turn an IdP outage into a hub outage.
func (s *Server) authState(dbErr error) string {
	switch s.cfg.AuthMode {
	case config.ModeEmbedded:
		return "ok"
	case config.ModeHubManaged:
		if dbErr != nil {
			return "down"
		}
		return "ok"
	}
	if h, ok := s.auth.(auth.HealthReporter); ok {
		if err := h.Health(); err != nil {
			return "degraded"
		}
	}
	return "ok"
}

// cacheState reports ok (a driver is serving), off (disabled by config) or
// degraded (a driver was requested but none is active). Never fails readiness.
func (s *Server) cacheState() string {
	active := s.cache != nil && s.cache.Stats().Driver != "none"
	switch {
	case active:
		return "ok"
	case s.cfg.CacheDriver == "" || s.cfg.CacheDriver == "none":
		return "off"
	default:
		return "degraded"
	}
}
