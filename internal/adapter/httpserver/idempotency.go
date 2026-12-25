package httpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
)

const (
	idempotencyHeader = "Idempotency-Key"
	idempotencyTTL    = 24 * time.Hour
	maxIdempotencyKey = 255
)

// idempotent makes a mutating endpoint safe to retry (api.md "Idempotency").
// Without the header the handler runs untouched. With it: the first request
// runs and its 2xx response is stored for 24 h; the same key with the same
// payload replays that response; the same key with another payload is 409.
//
// Only finished successes are stored, so a client that fixed a 4xx can retry
// under the same key. Two concurrent first requests may both execute; forget
// and compact are themselves idempotent and the store keeps the first result.
func (s *Server) idempotent(endpoint string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(idempotencyHeader)
		if key == "" {
			next(w, r)
			return
		}
		p, ok := auth.FromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "missing principal")
			return
		}
		if len(key) > maxIdempotencyKey {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Idempotency-Key is longer than 255 bytes")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBodyBytes))
		if err != nil {
			writeBodyError(w, r, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		sum := requestHash(raw)
		scope := scopeOf(p)

		rec, found, err := s.store.LookupIdempotency(r.Context(), scope, endpoint, key)
		if err != nil {
			slog.Error("idempotency lookup", "endpoint", endpoint, "err", err)
			writeError(w, r, http.StatusInternalServerError, "internal", "idempotency lookup failed")
			return
		}
		if found {
			if !bytes.Equal(rec.RequestSHA256, sum) {
				writeError(w, r, http.StatusConflict, "idempotency_conflict",
					"Idempotency-Key was already used with a different request")
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Idempotency-Replayed", "true")
			w.WriteHeader(rec.Status)
			_, _ = w.Write(rec.Body)
			return
		}

		cw := &captureWriter{ResponseWriter: w, status: http.StatusOK}
		next(cw, r)
		if cw.status < 200 || cw.status >= 300 || cw.status == http.StatusAccepted {
			// 202 names a job of this process that is gone after a restart, so a
			// replay would point at nothing. The job queue deduplicates instead.
			return
		}
		err = s.store.SaveIdempotency(r.Context(), scope, endpoint, key,
			domain.IdempotencyRecord{RequestSHA256: sum, Status: cw.status, Body: cw.body.Bytes()}, idempotencyTTL)
		if err != nil {
			// The operation already happened; a failed save only loses the replay.
			slog.Error("idempotency save", "endpoint", endpoint, "err", err)
		}
	}
}

// requestHash hashes the JSON value, not its bytes, so key order and whitespace
// do not turn a faithful retry into a conflict. Non-JSON falls back to raw bytes
// (the handler rejects it with 400 anyway, and 4xx is never stored).
func requestHash(raw []byte) []byte {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err == nil {
		if canonical, err := json.Marshal(v); err == nil {
			raw = canonical
		}
	}
	sum := sha256.Sum256(raw)
	return sum[:]
}

// captureWriter tees the response so it can be stored after the handler ran.
type captureWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (c *captureWriter) WriteHeader(status int) {
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *captureWriter) Write(b []byte) (int, error) {
	c.body.Write(b)
	return c.ResponseWriter.Write(b)
}
