package httpserver

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// A program that starts its own server has to know it, and not another program on
// the same port, before it sends a token or anything a user wrote. It sends a random
// challenge; only the server that was given ONEMEM_INSTANCE_ID can answer it. The id
// is never sent: whoever learned it could answer in place of this server later.
const (
	challengeHeader = "X-OneMem-Challenge"
	proofHeader     = "X-OneMem-Proof"
)

func (s *Server) proveInstance(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if challenge := r.Header.Get(challengeHeader); challenge != "" && s.cfg.InstanceID != "" {
			mac := hmac.New(sha256.New, []byte(s.cfg.InstanceID))
			mac.Write([]byte(challenge))
			w.Header().Set(proofHeader, hex.EncodeToString(mac.Sum(nil)))
		}
		next.ServeHTTP(w, r)
	})
}
