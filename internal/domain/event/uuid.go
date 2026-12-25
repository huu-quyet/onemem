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

// HostSessionID maps a client's own session name to the hub session UUID. A UUID
// stays as it is. Every surface uses it, so the same name from the same agent is
// one session whether it arrives through the API, an SDK or MCP.
func HostSessionID(tenantID, userID, agentID, name string) string {
	if id, err := uuid.Parse(name); err == nil && len(name) == 36 {
		return id.String()
	}
	return DeterministicID("session", tenantID, userID, agentID, name)
}

// HubCompactor is the provenance adapter of the summaries the hub writes itself.
const HubCompactor = "hub/compactor"

// ValidAgentID reports whether id can name an agent.
func ValidAgentID(id string) bool { return agentIDRe.MatchString(id) }

// HostSessionStart is the event that opens such a session. Its fixed id makes it
// a duplicate on every later call, so writers can send it each time.
func HostSessionStart(tenantID, userID, agentID, sessionID string) Event {
	return Event{
		SchemaVersion: 1,
		EventID:       DeterministicID("memories-session-start", tenantID, agentID, sessionID),
		TenantID:      tenantID, UserID: userID, AgentID: agentID, SessionID: sessionID,
		Kind:    KindSessionStart,
		Session: &Session{Source: SourceStartup},
	}
}

// DeterministicID derives a stable UUIDv5 from host parts. Adapters use it
// when the host exposes no event id, so a retried event keeps the same id.
func DeterministicID(parts ...string) string {
	return uuid.NewSHA1(eventNamespace, []byte(strings.Join(parts, "\x00"))).String()
}
