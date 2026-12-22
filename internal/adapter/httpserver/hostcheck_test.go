package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huu-quyet/onemem/internal/platform/config"
)

func TestGuardHostRejectsDNSRebinding(t *testing.T) {
	s := &Server{cfg: config.Config{AuthMode: config.ModeEmbedded}}
	h := s.guardHost(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	cases := []struct {
		name   string
		host   string
		origin string
		want   int
	}{
		{"loopback ip", "127.0.0.1:8080", "", http.StatusNoContent},
		{"localhost", "localhost:8080", "", http.StatusNoContent},
		{"ipv6 loopback", "[::1]:8080", "", http.StatusNoContent},
		{"rebound name", "evil.example:8080", "", http.StatusForbidden},
		{"private address", "10.0.0.5:8080", "", http.StatusForbidden},
		{"origin rebound", "127.0.0.1:8080", "http://evil.example", http.StatusForbidden},
		{"origin loopback", "127.0.0.1:8080", "http://localhost:3000", http.StatusNoContent},
		{"origin null", "127.0.0.1:8080", "null", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestGuardHostInactiveOutsideEmbedded(t *testing.T) {
	for _, cfg := range []config.Config{
		{AuthMode: config.ModeFederated},
		{AuthMode: config.ModeEmbedded, AllowInsecure: true},
	} {
		s := &Server{cfg: cfg}
		h := s.guardHost(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Host = "hub.internal:8080"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("mode %s: status %d", cfg.AuthMode, rec.Code)
		}
	}
}
