package auth

import (
	"errors"
	"net/http"
)

// Error is a fail-closed authentication or authorization error with the stable
// code and HTTP status listed in docs/identity-modes.md.
type Error struct {
	Code    string
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func authErr(code string, status int, msg string) *Error {
	return &Error{Code: code, Status: status, Message: msg}
}

var (
	// ErrUnauthenticated is returned when no valid credential was presented.
	ErrUnauthenticated = errors.New("unauthenticated")
	// ErrForbidden is returned for an authenticated principal denied by scope.
	ErrForbidden = errors.New("forbidden")
)

// Exported error constructors, used by the middleware to map to HTTP bodies.
func Unauthenticated(msg string) *Error {
	return authErr("unauthenticated", http.StatusUnauthorized, msg)
}
func TokenExpired() *Error { return authErr("token_expired", http.StatusUnauthorized, "token expired") }
func InvalidAudience() *Error {
	return authErr("invalid_audience", http.StatusUnauthorized, "invalid audience")
}
func InvalidIssuer() *Error {
	return authErr("invalid_issuer", http.StatusUnauthorized, "invalid issuer")
}
func TenantMissing() *Error {
	return authErr("tenant_missing", http.StatusUnauthorized, "tenant claim missing")
}
func TenantDisabled() *Error {
	return authErr("tenant_disabled", http.StatusForbidden, "tenant disabled")
}
func UserDisabled() *Error { return authErr("user_disabled", http.StatusForbidden, "user disabled") }
func InsufficientScope() *Error {
	return authErr("insufficient_scope", http.StatusForbidden, "insufficient scope")
}
func TenantMismatch() *Error {
	return authErr("tenant_mismatch", http.StatusForbidden, "tenant mismatch")
}
func TokenRevoked() *Error { return authErr("token_revoked", http.StatusUnauthorized, "token revoked") }

// JITDenied refuses to provision a tenant whose external id does not match the
// configured allowlist pattern.
func JITDenied() *Error {
	return authErr("jit_denied", http.StatusForbidden, "tenant is not allowed to provision")
}

func JITConflict() *Error { return authErr("jit_conflict", http.StatusConflict, "identity conflict") }
