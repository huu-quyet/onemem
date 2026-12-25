package httpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
)

type brokenAuth struct{}

func (brokenAuth) Authenticate(context.Context, *http.Request) (auth.Principal, error) {
	return auth.Principal{}, errors.New("database is down")
}

// A client drops its token on 401, so an outage must not answer with one.
func TestAuthOutageIsNotUnauthenticated(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { s.auth = brokenAuth{} })
	res, _ := getJSON(t, ts, "/v1/sessions")
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" {
		t.Errorf("status = %d, Retry-After = %q", res.StatusCode, res.Header.Get("Retry-After"))
	}
}

// The MCP SDK runs a call in its own goroutine: without a recovery there, this
// test ends the process.
func TestPanicBehindMCPKeepsTheServer(t *testing.T) {
	var srv *Server
	newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { srv = s })
	h := srv.authenticate(srv.mcpHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("bug") })))
	ts := httptest.NewServer(h)
	defer ts.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"recall","arguments":{"query":"x"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
}
