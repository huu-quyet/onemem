package httpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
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
