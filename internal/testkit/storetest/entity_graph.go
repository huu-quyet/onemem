package storetest

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// RunEntityGraph pins the fact_graph source end to end on a real store:
// accepting a candidate links its subject and object as entities, and recall
// spreads two levels from an entity the query names, the nearer facts first.
func RunEntityGraph(t *testing.T, open Factory) {
	ctx := context.Background()
	st := open(t)
	scope := scopeFor("graph-test")
	run := strings.ReplaceAll(strconv.FormatInt(time.Now().UnixNano(), 36), "-", "")
	atlas := "Atlas" + run
	pg := "Pgdb" + run

	accept := func(key, statement, subject, object string) string {
		t.Helper()
		if _, err := st.InsertCandidate(ctx, scope, domain.CandidateInput{
			Kind: "fact", Payload: []byte(`{"statement":"` + statement + `"}`),
			DedupeKey: key + run, Confidence: 0.9,
		}); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
		pending, err := st.Candidates(ctx, scope, "pending", 500)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, c := range pending {
			if c.DedupeKey == key+run {
				res, err := st.AcceptCandidate(ctx, scope, c.ID, domain.FactInput{
					Statement: statement, Kind: "fact", Subject: subject, Predicate: "uses",
					Object: object, Confidence: 0.9, ValidFrom: time.Now().UTC(),
				})
				if err != nil {
					t.Fatalf("accept %s: %v", key, err)
				}
				return res.FactID
			}
		}
		t.Fatalf("candidate %s not found", key)
		return ""
	}
	// Hop 0 from "Atlas": the fact naming it. Hop 1: a fact that shares the
	// database with it but never mentions Atlas.
	direct := accept("g-direct-", "the project stores data in the database", atlas, pg)
	sibling := accept("g-sibling-", "backups run nightly", pg, "")
	unrelated := accept("g-unrelated-", "lunch is at noon", "Canteen"+run, "")
	// The person themselves is not a node, so this fact stays out of reach.
	self := accept("g-self-", "the user likes green tea", "the user", "")

	hits, err := st.RecallFactsGraph(ctx, scope, domain.Query{Text: atlas, Limit: 10})
	if err != nil {
		t.Fatalf("graph recall: %v", err)
	}
	got := make([]string, 0, len(hits))
	for _, h := range hits {
		got = append(got, h.ID)
	}
	if len(got) != 2 || got[0] != direct || got[1] != sibling {
		t.Fatalf("graph hits = %v, want [direct %s, sibling %s] (unrelated %s, self %s)", got, direct, sibling, unrelated, self)
	}

	// Tenancy: another user of the same tenant sees nothing of this graph.
	other := scope
	other.UserID = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9cff"
	leak, err := st.RecallFactsGraph(ctx, other, domain.Query{Text: atlas, Limit: 10})
	if err != nil {
		t.Fatalf("graph recall (other user): %v", err)
	}
	if len(leak) != 0 {
		t.Fatalf("graph leaked %d facts to another user", len(leak))
	}

	// Forgetting the only fact that names Atlas removes the entity with it: a
	// name is derived content and must not keep answering queries.
	if _, err := st.Forget(ctx, scope, domain.ForgetSelector{FactIDs: []string{direct}}, false); err != nil {
		t.Fatalf("forget: %v", err)
	}
	after, err := st.RecallFactsGraph(ctx, scope, domain.Query{Text: atlas, Limit: 10})
	if err != nil {
		t.Fatalf("graph recall after forget: %v", err)
	}
	if len(after) != 0 {
		t.Fatalf("forgotten entity still reaches %d facts", len(after))
	}
	// The shared database entity survives: another fact still names it.
	still, err := st.RecallFactsGraph(ctx, scope, domain.Query{Text: pg, Limit: 10})
	if err != nil || len(still) != 1 || still[0].ID != sibling {
		t.Fatalf("surviving entity recall = %v, %v; want the sibling fact", still, err)
	}
}
