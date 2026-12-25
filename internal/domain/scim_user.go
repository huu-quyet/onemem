package domain

import (
	"errors"
	"time"
)

// ErrScimNotFound reports a user id that does not exist in the SCIM scope.
var ErrScimNotFound = errors.New("scim user not found")

// ErrScimConflict reports an external id that already belongs to another user.
var ErrScimConflict = errors.New("scim external id is taken")

// ScimQuery selects users of a tenant. Empty fields do not filter; a user name
// matches without regard to case (RFC 7643 §4.1.1). StartIndex counts from 1.
type ScimQuery struct {
	// Issuer is the identity provider whose ids ExternalID refers to.
	Issuer     string
	ExternalID string
	UserName   string
	StartIndex int
	Count      int
}

// ScimUser is a human identity managed by an identity provider. Service
// principals are never exposed through it.
type ScimUser struct {
	ID         string
	ExternalID string
	UserName   string
	Active     bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
	DisabledAt *time.Time
}
