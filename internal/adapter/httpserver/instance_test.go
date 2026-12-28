package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/platform/config"
)

func TestTheServerProvesItsInstanceWithoutTellingIt(t *testing.T) {
	// HMAC-SHA256 of "nonce" keyed by "run-1", as the Python class computes it.
	const proof = "c0f6c71b6f3adc89495cbdf991ec96ecb060497432c6af26f331abec67e593b0"
	for _, tc := range []struct {
		name, instance, challenge string
		answered                  bool
	}{
		{"a challenge", "run-1", "nonce", true},
		{"a client that does not ask", "run-1", "", false},
		{"a server without a name", "", "nonce", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{cfg: config.Config{InstanceID: tc.instance}}
			reached := false
			h := s.proveInstance(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
			r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			r.Header.Set(challengeHeader, tc.challenge)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			got := w.Header().Get(proofHeader)
			if !reached || (got != "") != tc.answered || (tc.answered && got != proof) {
				t.Fatalf("reached %v, proof %q", reached, got)
			}
			for name, values := range w.Header() {
				if tc.instance != "" && strings.Contains(strings.Join(values, " "), tc.instance) {
					t.Fatalf("%s tells the instance", name)
				}
			}
		})
	}
}
