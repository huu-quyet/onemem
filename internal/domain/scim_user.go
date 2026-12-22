package domain

import (
	"errors"
	"time"
)

// ErrScimNotFound reports a user id that does not exist in the SCIM scope.
var ErrScimNotFound = errors.New("scim user not found")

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
