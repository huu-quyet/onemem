// Package httpserver exposes the memory API over HTTP.
package httpserver

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// apiError is the single error envelope: {"error":{code,message,details?,request_id}}.
type apiError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Details   any    `json:"details,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type errorEnvelope struct {
	Error apiError `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{Error: apiError{
		Code: code, Message: message, RequestID: requestIDFrom(r.Context()),
	}})
}

// statusForEventCode maps envelope validation failures onto api.md statuses.
func statusForEventCode(code string) int {
	switch code {
	case "invalid_json":
		return http.StatusBadRequest
	case "content_too_large":
		return http.StatusRequestEntityTooLarge
	case "tenant_mismatch":
		return http.StatusForbidden
	case "event_id_conflict", "seq_conflict", "session_mismatch":
		return http.StatusConflict
	case "secret_detected", "unsupported_content_ref", "timestamp_skew":
		return http.StatusUnprocessableEntity
	default:
		return http.StatusUnprocessableEntity
	}
}

func eventError(err error) (int, string, string, any) {
	var ve *event.Error
	if errors.As(err, &ve) {
		return statusForEventCode(ve.Code), ve.Code, ve.Message, ve.Field
	}
	return http.StatusUnprocessableEntity, "unprocessable_event", err.Error(), nil
}
