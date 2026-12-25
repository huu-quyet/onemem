package mcp

import (
	"net/http"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTPHandler serves the tools over Streamable HTTP. options describes the caller
// of one request; the caller of this function has authenticated it already.
//
// The handler keeps no MCP session: any replica can answer any request, and there
// is no session id that a second user could reuse.
func HTTPHandler(options func(*http.Request) Options) http.Handler {
	return mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server {
		opts := options(r)
		opts.Stateless = true
		return New(opts).MCP()
	}, &mcpsdk.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// The SDK's check refuses a reverse proxy on the same host. The server has
		// its own: embedded mode, the only one without a token, accepts loopback
		// hosts only.
		DisableLocalhostProtection: true,
	})
}
