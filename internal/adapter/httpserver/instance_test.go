package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huu-quyet/onemem/internal/platform/config"
)

func TestARequestForAnotherInstanceIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, instance, asked string
		status                int
	}{
		{"the one asked for", "run-1", "run-1", http.StatusOK},
		{"a client that does not care", "run-1", "", http.StatusOK},
		{"another run", "run-2", "run-1", http.StatusMisdirectedRequest},
		{"a server without a name", "", "run-1", http.StatusMisdirectedRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{cfg: config.Config{InstanceID: tc.instance}}
			reached := false
			h := s.guardInstance(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
			r := httptest.NewRequest(http.MethodPost, "/v1/memories", nil)
			r.Header.Set(instanceHeader, tc.asked)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || reached != (tc.status == http.StatusOK) || w.Header().Get(instanceHeader) != tc.instance {
				t.Fatalf("status %d, reached %v, instance %q", w.Code, reached, w.Header().Get(instanceHeader))
			}
		})
	}
}
