package consolidate

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

// TestAcceptAdvancesHotEpoch checks that both accept paths advance epoch_hot.
// The merge path rewrites an existing fact instead of inserting one, so it is
// the path most likely to forget.
func TestAcceptAdvancesHotEpoch(t *testing.T) {
	st := openStore(t)
	scope := workerScope()
	session := seed(t, st, scope)
	ctx := context.Background()

	_, hot0, err := st.Epochs(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	created, err := st.InsertCandidate(ctx, scope, domain.CandidateInput{
		SessionID:     session,
		Kind:          "fact",
		Payload:       []byte(`{"statement":"probe fact"}`),
		Confidence:    0.9,
		DedupeKey:     "probe",
		PromptVersion: extract.PromptVersion,
	})
	if err != nil || !created {
		t.Fatalf("insert created=%v err=%v", created, err)
	}
	res, err := Accept(ctx, st, scope, probeCandidate(t, st, scope, "probe"))
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	_, hot1, err := st.Epochs(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	if hot1 <= hot0 {
		t.Fatalf("insert path: hot epoch %d -> %d", hot0, hot1)
	}
	t.Logf("insert outcome=%s hot %d -> %d", res.Outcome, hot0, hot1)

	facts, err := st.ListFacts(ctx, scope)
	if err != nil || len(facts) == 0 {
		t.Fatalf("list facts: %v (%d)", err, len(facts))
	}
	payload, err := json.Marshal(Payload{Statement: facts[0].Statement})
	if err != nil {
		t.Fatal(err)
	}
	created, err = st.InsertCandidate(ctx, scope, domain.CandidateInput{
		SessionID:      session,
		Kind:           "fact",
		Payload:        payload,
		Confidence:     0.95,
		DedupeKey:      "probe-merge",
		PromptVersion:  extract.PromptVersion,
		SourceEventIDs: facts[0].SourceEventIDs,
	})
	if err != nil || !created {
		t.Fatalf("insert merge created=%v err=%v", created, err)
	}
	mergeRes, err := Accept(ctx, st, scope, probeCandidate(t, st, scope, "probe-merge"))
	if err != nil {
		t.Fatalf("merge accept: %v", err)
	}
	_, hot2, err := st.Epochs(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("merge outcome=%s hot %d -> %d", mergeRes.Outcome, hot1, hot2)
	if hot2 <= hot1 {
		t.Fatalf("merge path did not advance the hot epoch: %d -> %d", hot1, hot2)
	}
}

func probeCandidate(t *testing.T, st *postgres.Store, scope domain.Scope, key string) domain.Candidate {
	t.Helper()
	cands, err := st.Candidates(context.Background(), scope, "pending", 50)
	if err != nil {
		t.Fatalf("candidates: %v", err)
	}
	for _, c := range cands {
		if c.DedupeKey == key {
			return c
		}
	}
	t.Fatalf("candidate %q not found", key)
	return domain.Candidate{}
}
