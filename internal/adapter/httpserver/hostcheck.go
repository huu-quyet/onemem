package httpserver

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/huu-quyet/onemem/internal/platform/config"
)

// guardHost blocks DNS rebinding against embedded mode. Embedded has no
// credential: any page that resolves its own hostname to 127.0.0.1 could read
// the local memory if the server accepted arbitrary Host headers. Loopback
// names only, and an Origin that disagrees is refused as well.
func (s *Server) guardHost(next http.Handler) http.Handler {
	if s.cfg.AuthMode != config.ModeEmbedded || s.cfg.AllowInsecure {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			writeError(w, r, http.StatusForbidden, "forbidden_host",
				"embedded mode only accepts loopback hosts, got "+r.Host)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !loopbackOrigin(origin) {
			writeError(w, r, http.StatusForbidden, "forbidden_origin",
				"embedded mode only accepts loopback origins, got "+origin)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loopbackHost accepts a bare host or host:port whose host is a loopback name.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loopbackOrigin checks an Origin header value: scheme http or https and a
// loopback host. The literal "null" origin is refused.
func loopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return loopbackHost(u.Host)
}
