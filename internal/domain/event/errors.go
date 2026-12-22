package event

import "fmt"

// Error is a contract violation from docs/event-envelope.md §4. The Code is
// stable for clients; Field is a dotted JSON path when the violation maps to a
// single field.
type Error struct {
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

// ValidationError is kept as an alias while the package matures.
type ValidationError = Error

func (e *Error) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s: %s (%s)", e.Code, e.Message, e.Field)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func invalid(code, field, format string, args ...any) *Error {
	return &Error{Code: code, Field: field, Message: fmt.Sprintf(format, args...)}
}

// HTTPStatus maps an event error to the API status from docs/api.md §Errors.
func (e *Error) HTTPStatus() int {
	switch e.Code {
	case CodeInvalidJSON, CodeInvalidField, CodeMissingField,
		CodeUnsupportedSchemaVersion, CodeUnsupportedKind:
		return 400
	case CodeContentTooLarge:
		return 413
	case CodeTenantMismatch:
		return 403
	case CodeEventIDConflict, CodeSeqConflict:
		return 409
	case CodeTimestampSkew, CodeSecretDetected, CodeSessionMismatch,
		CodeUnsupportedContentRef:
		return 422
	default:
		return 422
	}
}

// APIErrorCode returns the wire-level error code used inside {"error":{...}}.
// Several envelope codes collapse into the same API code.
func (e *Error) APIErrorCode() string {
	switch e.HTTPStatus() {
	case 400:
		return "invalid_request"
	case 403:
		if e.Code == CodeTenantMismatch {
			return "tenant_mismatch"
		}
		return "forbidden"
	case 409:
		if e.Code == CodeEventIDConflict {
			return "idempotency_conflict"
		}
		return "seq_conflict"
	case 413:
		return "payload_too_large"
	default:
		return "unprocessable_event"
	}
}
