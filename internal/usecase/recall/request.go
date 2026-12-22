package recall

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// Limits on the token budget a caller may ask for (api.md §1.4).
const (
	MinBudget = 1024
	MaxBudget = 28000
)

// storedFactKinds are the memory_facts.kind values below the kind "fact".
var storedFactKinds = map[string]bool{
	"preference": true, "entity": true, "relation": true, "event": true,
}

// Request is one recall as the caller asked for it. The scope travels
// separately: it comes from the credential, never from the request.
type Request struct {
	Query string
	// Kinds is any of fact, profile, skill, procedure or a stored fact kind;
	// empty means fact and profile.
	Kinds         []string
	TopK          int
	Budget        int
	MinConfidence float64
	Tags          []string
	ValidAt       *time.Time
	// WithContext also renders the prompt blocks.
	WithContext bool
}

// InvalidRequestError explains a request the caller has to change.
type InvalidRequestError struct{ Reason string }

func (e *InvalidRequestError) Error() string { return e.Reason }

func invalid(format string, args ...any) error {
	return &InvalidRequestError{Reason: fmt.Sprintf(format, args...)}
}

// IsInvalidRequest reports whether err is the caller's to fix.
func IsInvalidRequest(err error) bool {
	var target *InvalidRequestError
	return errors.As(err, &target)
}

// plan is a validated request narrowed to what the store can run.
type plan struct {
	query       retrieve.Query
	facts       bool
	profile     bool
	skills      bool
	procedure   bool
	withContext bool
	budget      int
	filters     string
}

// newPlan validates the request against the tenant policy. A caller may only
// narrow the policy: budget and top_k are capped, never raised.
func newPlan(req Request, scope domain.Scope, pol policy.Policy) (plan, error) {
	if !domain.ValidateScopeKey(scope.ScopeKey) {
		return plan{}, invalid("scope.scope_key must be empty or prj_ followed by 16 lowercase hex characters")
	}
	budget := pol.Context.RecallBudgetTokens
	if req.Budget != 0 {
		if req.Budget < MinBudget || req.Budget > MaxBudget {
			return plan{}, invalid("budget_tokens must be between %d and %d", MinBudget, MaxBudget)
		}
		budget = min(budget, req.Budget)
	}
	if req.TopK < 0 {
		return plan{}, invalid("top_k must not be negative")
	}
	if req.MinConfidence < 0 || req.MinConfidence > 1 {
		return plan{}, invalid("filters.min_confidence must be between 0 and 1")
	}
	p := plan{
		query: retrieve.Query{
			Text: req.Query, TopK: req.TopK, MinConfidence: req.MinConfidence, Tags: req.Tags, ValidAt: req.ValidAt,
		},
		budget:      budget,
		withContext: req.WithContext,
		filters:     filtersKey(req),
	}
	kinds := req.Kinds
	if len(kinds) == 0 {
		kinds = []string{"fact", "profile"}
	}
	var narrow []string
	for _, k := range kinds {
		switch {
		case k == "fact":
			p.facts = true
		case k == "profile":
			p.profile = true
		case k == "skill":
			p.skills = true
		case k == "procedure":
			p.procedure = true
		case storedFactKinds[k]:
			narrow = append(narrow, k)
		default:
			return plan{}, invalid("unknown kind %q", k)
		}
	}
	// "fact" means every stored kind, so it leaves the store filter empty.
	if !p.facts && len(narrow) > 0 {
		p.facts = true
		p.query.Kinds = narrow
	}
	return p, nil
}

// filtersKey is the filter segment of a cache key. It must change whenever the
// result set could, so lists are sorted and the validity instant is in UTC.
func filtersKey(req Request) string {
	valid := ""
	if req.ValidAt != nil {
		valid = req.ValidAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("k=%s;t=%s;c=%.4f;v=%s;n=%d",
		strings.Join(slices.Sorted(slices.Values(req.Kinds)), ","),
		strings.Join(slices.Sorted(slices.Values(req.Tags)), ","), req.MinConfidence, valid, req.TopK)
}

// queryHash is the query segment of a cache key: the normalized text plus the
// scope and index version, so a vector backfill or another session cannot reuse
// an entry.
func queryHash(text string, scope domain.Scope, indexVersion string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(text)) + "\x00" +
		scope.AgentID + "\x00" + scope.SessionID + "\x00" + scope.ScopeKey + "\x00" + indexVersion))
	return hex.EncodeToString(sum[:6])
}
