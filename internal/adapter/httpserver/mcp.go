package httpserver

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/mcp"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/pkg/onemem"
)

const (
	// agentHeader names the agent behind an MCP connection. It labels what the
	// agent writes; it grants nothing.
	agentHeader     = "X-OneMem-Agent"
	defaultMCPAgent = "mcp-client"
)

// mcpHandler serves the MCP tools over HTTP. Each tool call goes through the
// /v1 routes with the principal of the MCP request, so scopes, validation and
// audit are the ones of the API and exist once.
func (s *Server) mcpHandler(v1 http.Handler) http.Handler {
	tools := mcp.HTTPHandler(func(r *http.Request) mcp.Options {
		p, _ := auth.FromContext(r.Context())
		client, err := onemem.NewClient("http://onemem.internal", "",
			onemem.WithRetry(onemem.NoRetry),
			onemem.WithHTTPClient(&http.Client{Transport: inProcess{handler: v1, principal: p, requestID: requestIDFrom(r.Context())}}))
		if err != nil {
			panic(err) // the URL is a constant
		}
		return mcp.Options{
			Backend: client, TenantID: p.TenantID, UserID: p.UserID,
			AgentID: firstNonEmpty(r.Header.Get(agentHeader), p.AgentID, defaultMCPAgent), Version: s.version,
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if agent := r.Header.Get(agentHeader); agent != "" && !event.ValidAgentID(agent) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", agentHeader+" must match ^[a-z][a-z0-9-]{1,31}$")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes)
		tools.ServeHTTP(w, r)
	})
}

// inProcess is an http.RoundTripper that calls a handler as one principal.
type inProcess struct {
	handler   http.Handler
	principal auth.Principal
	requestID string
}

func (t inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := context.WithValue(auth.WithPrincipal(req.Context(), t.principal), requestIDKey, t.requestID)
	in := req.Clone(ctx)
	if in.Body == nil {
		in.Body = http.NoBody
	}
	defer in.Body.Close()
	res := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	t.handler.ServeHTTP(res, in)
	return &http.Response{
		StatusCode: res.status, Status: http.StatusText(res.status),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: res.header, Body: io.NopCloser(&res.body), ContentLength: int64(res.body.Len()), Request: req,
	}, nil
}

type bufferedResponse struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (w *bufferedResponse) Header() http.Header         { return w.header }
func (w *bufferedResponse) WriteHeader(status int)      { w.status = status }
func (w *bufferedResponse) Write(b []byte) (int, error) { return w.body.Write(b) }
