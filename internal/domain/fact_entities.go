package domain

import (
	"strings"
	"unicode/utf8"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

// EntityRef is one entity a fact mentions, derived from its subject and object
// when the fact is written. It feeds the fact_graph recall source.
type EntityRef struct {
	ID   string
	Name string
	Type string
	Role string // subject | object
}

// Entity graph spreading activation weights: a fact linked to an entity the
// query names scores 1, a fact reached through a sibling entity scores
// GraphHopDecay. Hindsight uses the same idea with a learned decay; this keeps
// it fixed and two levels deep so the query stays a bounded CTE.
const GraphHopDecay = 0.5

// maxEntityRunes and maxEntityWords bound what counts as an entity name. A
// longer object is a value ("prefers short answers with examples"), not a
// thing other facts could share.
const (
	maxEntityRunes = 80
	maxEntityWords = 6
)

// selfRefs are subjects that mean the person themselves. Linking them would
// join every fact about the user into one node and make every hop a full scan
// of the profile, so they are left out of the graph.
var selfRefs = map[string]bool{
	"i": true, "me": true, "my": true, "user": true, "the user": true, "we": true, "you": true,
	"tôi": true, "mình": true, "người dùng": true, "anh": true, "chị": true, "em": true,
}

// FactEntities returns the entities to link to a fact. Ids are deterministic in
// (tenant, user, type, folded name), so the same name in two facts is one node
// and re-linking is idempotent.
func FactEntities(tenantID, userID, subject, object string) []EntityRef {
	var out []EntityRef
	seen := map[string]bool{}
	for _, c := range []struct{ name, role string }{{subject, "subject"}, {object, "object"}} {
		name := strings.Join(strings.Fields(c.name), " ")
		key := strings.ToLower(name)
		if name == "" || selfRefs[key] || utf8.RuneCountInString(name) > maxEntityRunes ||
			len(strings.Fields(name)) > maxEntityWords {
			continue
		}
		id := event.DeterministicID("entity", tenantID, userID, "thing", key)
		if seen[id+c.role] {
			continue
		}
		seen[id+c.role] = true
		out = append(out, EntityRef{ID: id, Name: name, Type: "thing", Role: c.role})
	}
	return out
}
