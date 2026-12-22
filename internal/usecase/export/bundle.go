package export

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// Bundle is one user's export in a single document. It carries only rows the
// store returned for that user's scope, so a second user's sessions can never
// appear.
type Bundle struct {
	TenantID    string           `json:"tenant_id"`
	UserID      string           `json:"user_id"`
	GeneratedAt time.Time        `json:"generated_at"`
	Facts       []domain.FactHit `json:"facts"`
	Sessions    []Session        `json:"sessions"`
	Profile     *domain.Profile  `json:"profile,omitempty"`
}

// Session is one session with the events it holds.
type Session struct {
	ID            string        `json:"id"`
	AgentID       string        `json:"agent_id"`
	HostSessionID string        `json:"host_session_id,omitempty"`
	Source        string        `json:"source,omitempty"`
	Status        string        `json:"status,omitempty"`
	StartedAt     time.Time     `json:"started_at"`
	EndedAt       *time.Time    `json:"ended_at,omitempty"`
	Events        []event.Event `json:"events"`
}

// Collect reads every fact and session of scope, with events, into one bundle.
func Collect(ctx context.Context, st Store, scope domain.Scope) (Bundle, error) {
	facts, err := st.ListFacts(ctx, scope)
	if err != nil {
		return Bundle{}, fmt.Errorf("export: list facts: %w", err)
	}
	sessions, err := st.ListSessions(ctx, scope)
	if err != nil {
		return Bundle{}, fmt.Errorf("export: list sessions: %w", err)
	}
	b := Bundle{
		TenantID:    scope.TenantID,
		UserID:      scope.UserID,
		GeneratedAt: time.Now().UTC(),
		Facts:       facts,
		Sessions:    make([]Session, 0, len(sessions)),
	}
	for _, s := range sessions {
		if s.UserID != scope.UserID || s.TenantID != scope.TenantID {
			// The store already filters; this keeps the invariant local too.
			continue
		}
		evs, err := st.EventsBySession(ctx, scope, s.ID)
		if err != nil {
			return Bundle{}, fmt.Errorf("export: events for session %s: %w", s.ID, err)
		}
		b.Sessions = append(b.Sessions, Session{
			ID:            s.ID,
			AgentID:       s.AgentID,
			HostSessionID: s.HostSessionID,
			Source:        s.Source,
			Status:        s.Status,
			StartedAt:     s.StartedAt,
			EndedAt:       s.EndedAt,
			Events:        evs,
		})
	}
	if prof, ok, err := st.ActiveProfile(ctx, scope); err == nil && ok {
		b.Profile = &prof
	}
	return b, nil
}

// WriteJSON encodes the whole bundle as one JSON document.
func WriteJSON(w io.Writer, b Bundle) error { return json.NewEncoder(w).Encode(b) }

// WriteNDJSON writes one record per line so a consumer can stream a large
// export without holding it all in memory. Every line carries a "type".
func WriteNDJSON(w io.Writer, b Bundle) error {
	enc := json.NewEncoder(w)
	for _, s := range b.Sessions {
		if err := enc.Encode(ndRecord{Type: "session", Session: s.ID, AgentID: s.AgentID, HostSessionID: s.HostSessionID, Source: s.Source, Status: s.Status, StartedAt: &s.StartedAt, EndedAt: s.EndedAt}); err != nil {
			return err
		}
		for i := range s.Events {
			if err := enc.Encode(ndRecord{Type: "event", Session: s.ID, Event: &s.Events[i]}); err != nil {
				return err
			}
		}
	}
	for i := range b.Facts {
		if err := enc.Encode(ndRecord{Type: "fact", Fact: &b.Facts[i]}); err != nil {
			return err
		}
	}
	if b.Profile != nil {
		if err := enc.Encode(ndRecord{Type: "profile", Profile: b.Profile}); err != nil {
			return err
		}
	}
	return nil
}

// ndRecord is one line of the NDJSON export. Unused fields are omitted, so a
// line is tagged by its type.
type ndRecord struct {
	Type          string          `json:"type"`
	Session       string          `json:"session,omitempty"`
	AgentID       string          `json:"agent_id,omitempty"`
	HostSessionID string          `json:"host_session_id,omitempty"`
	Source        string          `json:"source,omitempty"`
	Status        string          `json:"status,omitempty"`
	StartedAt     *time.Time      `json:"started_at,omitempty"`
	EndedAt       *time.Time      `json:"ended_at,omitempty"`
	Event         *event.Event    `json:"event,omitempty"`
	Fact          *domain.FactHit `json:"fact,omitempty"`
	Profile       *domain.Profile `json:"profile,omitempty"`
}

// WriteMarkdown renders the bundle as one readable document: the profile, the
// facts with their front matter, then a session index. It is for humans; use
// JSON when a script reads the result.
func WriteMarkdown(w io.Writer, b Bundle) error {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# memory export\n\ntenant: %s\nuser: %s\ngenerated: %s\n\n", b.TenantID, b.UserID, b.GeneratedAt.Format(time.RFC3339))
	if b.Profile != nil {
		sb.WriteString("## profile\n\n")
		sb.WriteString(b.Profile.Rendered)
		sb.WriteString("\n\n")
	}
	sb.WriteString("## facts\n\n")
	facts := b.Facts
	sort.SliceStable(facts, func(i, j int) bool { return facts[i].ValidFrom.Before(facts[j].ValidFrom) })
	for _, f := range facts {
		fmt.Fprintf(&sb, "### %s\n\n---\nid: %s\nkind: %s\nvalid_from: %s\nconfidence: %.2f\n---\n\n%s\n\n",
			f.ID, f.ID, f.Kind, f.ValidFrom.UTC().Format(time.RFC3339), f.Confidence, f.Statement)
	}
	sb.WriteString("## sessions\n\n")
	for _, s := range b.Sessions {
		fmt.Fprintf(&sb, "- %s (%s, %d events, started %s)\n", s.ID, s.AgentID, len(s.Events), s.StartedAt.UTC().Format(time.RFC3339))
	}
	_, err := io.WriteString(w, sb.String())
	return err
}
