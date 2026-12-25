package consolidate

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// Actions the rules return for one pending candidate.
const (
	ActionAccept = "accept"
	ActionHold   = "hold"
	ActionReject = "reject"
)

// Payload is the JSON the extractor stores in memory_candidates.payload. Keeping
// it as JSON is what lets a new candidate field ship without a migration.
type Payload struct {
	Statement string `json:"statement"`
	Subject   string `json:"subject,omitempty"`
	Predicate string `json:"predicate,omitempty"`
	Object    string `json:"object,omitempty"`
	Tier      string `json:"tier,omitempty"`
	ValidFrom string `json:"valid_from,omitempty"`
	// Evidence, Grounding and GroundingReason carry the extractor's quote gate.
	// A candidate written before extract-v3 has none and is judged as before.
	Evidence        string `json:"evidence,omitempty"`
	Grounding       string `json:"grounding,omitempty"`
	GroundingReason string `json:"grounding_reason,omitempty"`
}

// Rules decide whether a candidate may become a fact without a human. The zero
// value holds everything for review, which is the safe default: a wrong fact is
// worse than a late one.
type Rules struct {
	// AutoAccept applies candidates that clear the bar without review.
	AutoAccept bool
	// MinConfidence is the floor for auto-accept.
	MinConfidence float64
	// Kinds limits auto-accept to these candidate kinds; empty allows all.
	Kinds []string
	// ReinforceRate is passed to the store when a candidate restates a live
	// fact (domain.ReinforceConfidence). Zero uses the default.
	ReinforceRate float64
}

// DefaultRules keeps every candidate pending until someone approves it.
func DefaultRules() Rules {
	return Rules{AutoAccept: false, MinConfidence: policy.DefaultAutoAcceptConfidence}
}

// Decide reports what should happen to one pending candidate and why. The reason
// is recorded on the job stats and in the audit trail, so a silent hold is never
// silent.
func (r Rules) Decide(c domain.Candidate) (action, reason string) {
	if len(c.SourceEventIDs) == 0 {
		return ActionReject, "no_source_events"
	}
	if strings.TrimSpace(c.DedupeKey) == "" {
		return ActionReject, "no_dedupe_key"
	}
	if !r.AutoAccept {
		return ActionHold, "auto_accept_disabled"
	}
	if c.Confidence < r.MinConfidence {
		return ActionHold, "below_auto_accept_threshold"
	}
	var p Payload
	if len(c.Payload) > 0 && json.Unmarshal(c.Payload, &p) == nil && p.Grounding == extract.GroundingUngrounded {
		// The model could not quote the turns it claims: a person reviews it.
		return ActionHold, "ungrounded_" + p.GroundingReason
	}
	if len(r.Kinds) > 0 && !slices.Contains(r.Kinds, c.Kind) {
		return ActionHold, "kind_not_auto_accepted"
	}
	return ActionAccept, "auto_accept"
}

// FactKind maps a candidate kind onto the memory_facts kind that stores it.
// memory_facts has a narrower vocabulary than the extractor: a profile line is a
// preference and a decision is an event, so nothing here widens the fact schema.
func FactKind(kind string) (string, bool) {
	switch kind {
	case extract.KindFact:
		return "fact", true
	case extract.KindProfile:
		return "preference", true
	case extract.KindDecision:
		return "event", true
	default:
		return "", false
	}
}

// Fact builds the memory to write for one candidate. ValidFrom stays zero when
// the candidate names no time: the store then takes the time of its sources.
func Fact(c domain.Candidate) (domain.FactInput, error) {
	kind, ok := FactKind(c.Kind)
	if !ok {
		return domain.FactInput{}, fmt.Errorf("consolidate: unknown candidate kind %q", c.Kind)
	}
	var p Payload
	if len(c.Payload) > 0 {
		if err := json.Unmarshal(c.Payload, &p); err != nil {
			return domain.FactInput{}, fmt.Errorf("consolidate: candidate %s payload: %w", c.ID, err)
		}
	}
	statement := strings.TrimSpace(p.Statement)
	if statement == "" {
		return domain.FactInput{}, fmt.Errorf("consolidate: candidate %s has no statement", c.ID)
	}
	var validFrom time.Time
	if p.ValidFrom != "" {
		if t, err := time.Parse(time.RFC3339Nano, p.ValidFrom); err == nil {
			validFrom = t
		}
	}
	return domain.FactInput{
		Statement:      statement,
		Kind:           kind,
		Subject:        p.Subject,
		Predicate:      p.Predicate,
		Object:         p.Object,
		Confidence:     c.Confidence,
		ValidFrom:      validFrom,
		SourceEventIDs: c.SourceEventIDs,
		SessionID:      c.SessionID,
		PromptVersion:  c.PromptVersion,
		Model:          c.Model,
	}, nil
}

// Statement returns the candidate's statement for display, tolerating a payload
// that cannot be decoded.
func Statement(c domain.Candidate) string {
	var p Payload
	if len(c.Payload) > 0 && json.Unmarshal(c.Payload, &p) == nil {
		if s := strings.TrimSpace(p.Statement); s != "" {
			return s
		}
	}
	return "(no statement)"
}

// EncodePayload is the inverse of Fact's decoding, used when a candidate is
// written.
func EncodePayload(c extract.Candidate) ([]byte, error) {
	return json.Marshal(Payload{
		Statement: c.Statement,
		Subject:   c.Subject,
		Predicate: c.Predicate,
		Object:    c.Object,
		Tier:      c.Tier,

		Evidence:        c.Evidence,
		Grounding:       c.Grounding,
		GroundingReason: c.GroundingReason,
	})
}
