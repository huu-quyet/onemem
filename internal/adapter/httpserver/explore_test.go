package httpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain"
)

func TestExploreChecksItsQuestion(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"a name":                 {`{"about":"Atlas"}`, http.StatusOK},
		"500 characters":         {`{"about":"` + strings.Repeat("đ", 500) + `"}`, http.StatusOK},
		"more":                   {`{"about":"` + strings.Repeat("đ", 501) + `"}`, http.StatusBadRequest},
		"nothing":                {`{"about":"  "}`, http.StatusBadRequest},
		"a NUL byte":             {`{"about":"Atlas\u0000"}`, http.StatusBadRequest},
		"too deep":               {`{"about":"Atlas","depth":4}`, http.StatusBadRequest},
		"too many":               {`{"about":"Atlas","limit":51}`, http.StatusBadRequest},
		"another project's form": {`{"about":"Atlas","scope_key":"x"}`, http.StatusBadRequest},
	} {
		res, err := http.Post(ts.URL+"/v1/explore", "application/json", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%s: %d, want %d", name, res.StatusCode, tc.want)
		}
	}
}

// slowWalk is a store whose walks never end in time.
type slowWalk struct{ Store }

func (slowWalk) WalkFacts(context.Context, domain.Scope, domain.WalkQuery) ([]domain.LinkedFact, error) {
	return nil, domain.ErrTooSlow
}

// The same question would take as long again, so the answer must not be one that
// clients resend, as they do with 503.
func TestExploreThatTakesTooLongIsNotToBeResent(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { s.store = slowWalk{s.store} })
	status, body := registryDo(t, ts, http.MethodPost, "/v1/explore", map[string]any{"about": "Atlas"})
	if status != http.StatusBadRequest {
		t.Errorf("status %d, want %d: %v", status, http.StatusBadRequest, body)
	}
}
