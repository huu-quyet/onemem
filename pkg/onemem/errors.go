package onemem

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// APIError is a non-2xx answer from the hub, a request the client refused to send
// for the same reason the hub would, or a transport failure. Code
// carries the hub's machine-readable error code so callers can branch on it
// instead of parsing messages.
type APIError struct {
	Status    int
	Code      string
	Message   string
	RequestID string
	// RetryAfter is the delay the hub asked for (429 Retry-After), or zero.
	RetryAfter time.Duration
	// Err is set when the request never reached the hub.
	Err error
}

func (e *APIError) Error() string {
	if e.Err != nil {
		return "onemem: " + e.Err.Error()
	}
	if e.RequestID != "" {
		return fmt.Sprintf("onemem %d %s: %s (request %s)", e.Status, e.Code, e.Message, e.RequestID)
	}
	return fmt.Sprintf("onemem %d %s: %s", e.Status, e.Code, e.Message)
}

func (e *APIError) Unwrap() error { return e.Err }

// Sentinel errors for errors.Is. Each one matches a class of [*APIError], so a
// caller can branch on the class without knowing every hub code.
var (
	// ErrUnauthorized matches 401: the token is missing, unknown, expired, or revoked.
	ErrUnauthorized = errors.New("onemem: unauthorized")
	// ErrForbidden matches 403: a missing scope (insufficient_scope) or an
	// event that names another tenant or user (tenant_mismatch).
	ErrForbidden = errors.New("onemem: forbidden")
	// ErrNotFound matches 404.
	ErrNotFound = errors.New("onemem: not found")
	// ErrConflict matches 409: seq_conflict, session_mismatch, idempotency_conflict.
	ErrConflict = errors.New("onemem: conflict")
	// ErrInvalid matches 400, 413, and 422: the request or an event is invalid
	// and resending it unchanged cannot succeed.
	ErrInvalid = errors.New("onemem: invalid request")
	// ErrRateLimited matches 429.
	ErrRateLimited = errors.New("onemem: rate limited")
	// ErrUnavailable matches a transport failure or a 502/503/504.
	ErrUnavailable = errors.New("onemem: hub unavailable")
)

// Is maps the error onto the sentinel classes above.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized
	case ErrForbidden:
		return e.Status == http.StatusForbidden
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrConflict:
		return e.Status == http.StatusConflict
	case ErrInvalid:
		return e.Status == http.StatusBadRequest || e.Status == http.StatusRequestEntityTooLarge ||
			e.Status == http.StatusUnprocessableEntity
	case ErrRateLimited:
		return e.Status == http.StatusTooManyRequests
	case ErrUnavailable:
		return e.unavailable()
	}
	return false
}

// unavailable reports a failure that did not come from a decision of the hub:
// the request never got an answer, or a gateway in front of the hub failed.
func (e *APIError) unavailable() bool {
	if e.Status == 0 {
		return e.Code == codeUnreachable
	}
	switch e.Status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// codeUnreachable is the client-side code of a request that got no answer.
const codeUnreachable = "hub_unreachable"

// Code returns the hub error code of err, or "" when err is not an APIError.
func Code(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

// IsNotFound reports whether err is a 404 from the hub (not_found,
// profile_not_found, and the other not-found codes).
func IsNotFound(err error) bool { return errors.Is(err, ErrNotFound) }

// IsRetryable reports whether resending the same request can succeed: the hub
// was unreachable, overloaded, or rate limited the caller. The client already
// retries these within its [RetryPolicy]; this is for callers that queue work.
func IsRetryable(err error) bool {
	return errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRateLimited)
}

// errorEnvelope mirrors the server's error body.
type errorEnvelope struct {
	Error struct {
		Code      string          `json:"code"`
		Message   string          `json:"message"`
		Details   json.RawMessage `json:"details,omitempty"`
		RequestID string          `json:"request_id"`
	} `json:"error"`
}

// decodeError turns a non-2xx response into an APIError. A body that is not
// the hub envelope (a proxy page, for example) keeps its text as the message.
func decodeError(status int, header http.Header, raw []byte) *APIError {
	out := &APIError{Status: status, RetryAfter: parseRetryAfter(header.Get("Retry-After"))}
	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Error.Code == "" {
		out.Code = "http_error"
		out.Message = strings.TrimSpace(string(raw))
		if out.Message == "" {
			out.Message = http.StatusText(status)
		}
		return out
	}
	out.Code = env.Error.Code
	out.Message = env.Error.Message
	out.RequestID = env.Error.RequestID
	return out
}
