package event

import (
	"strings"

	"github.com/google/uuid"
)

// eventNamespace scopes UUIDv5 values derived from host identifiers. It is
// fixed forever: changing it would break dedupe keys for existing adapters.
var eventNamespace = uuid.MustParse("5f0c9a52-3b7e-4d61-9c8a-2e4b6d8f0a13")

// NewUUIDv7 returns a time-ordered UUID for hub-side identifiers.
func NewUUIDv7() string {
	id, err := uuid.NewV7()
	if err != nil {
		// NewV7 only fails if the system entropy source is broken.
		panic("onemem: cannot generate UUIDv7: " + err.Error())
	}
	return id.String()
}

// DeterministicID derives a stable UUIDv5 from host parts. Adapters use it
// when the host exposes no event id, so a retried event keeps the same id.
func DeterministicID(parts ...string) string {
	return uuid.NewSHA1(eventNamespace, []byte(strings.Join(parts, "\x00"))).String()
}
