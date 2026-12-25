package httpserver

import (
	"net/http"
)

// instanceHeader names one run of the server. A program that starts its own server
// sends it, so that nothing reaches another server that got the same port.
const instanceHeader = "X-OneMem-Instance"

func (s *Server) guardInstance(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.InstanceID != "" {
			w.Header().Set(instanceHeader, s.cfg.InstanceID)
		}
		if want := r.Header.Get(instanceHeader); want != "" && want != s.cfg.InstanceID {
			writeError(w, r, http.StatusMisdirectedRequest, "wrong_instance", "this is another OneMem server")
			return
		}
		next.ServeHTTP(w, r)
	})
}
