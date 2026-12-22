package policy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestDefaultIsValidAndVersioned(t *testing.T) {
	p := Default()
	if err := Validate(p); err != nil {
		t.Fatal(err)
	}
	v1, err := Version(p)
	if err != nil {
		t.Fatal(err)
	}
	v2, _ := Version(p)
	if v1 != v2 || len(v1) != 12 {
		t.Fatalf("version unstable: %q vs %q", v1, v2)
	}

	p.Context.RecallBudgetTokens = 4000
	v3, _ := Version(p)
	if v3 == v1 {
		t.Fatal("version did not change with budget")
	}
}

func TestParseRejectsUnknownField(t *testing.T) {
	raw, _ := json.Marshal(Default())
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["unknown_key"] = true
	bad, _ := json.Marshal(m)
	if _, _, err := Parse(bad); err == nil {
		t.Fatal("expected unknown field error")
	}
}

func TestValidateRejectsRecallBudgetAboveInput(t *testing.T) {
	p := Default()
	p.Context.RecallBudgetTokens = p.Context.MaxInputTokens + 1
	if err := Validate(p); err == nil || !strings.Contains(err.Error(), "recall_budget") {
		t.Fatalf("expected recall budget error, got %v", err)
	}
}

// Phase 4 added hub compaction, so the mode is now valid. Unknown modes must
// still be rejected.
func TestValidateAcceptsHubCompaction(t *testing.T) {
	p := Default()
	p.Compaction.Mode = "hub"
	if err := Validate(p); err != nil {
		t.Fatalf("expected hub compaction to be accepted, got %v", err)
	}
	p.Compaction.Mode = "truncate"
	if err := Validate(p); err == nil || !strings.Contains(err.Error(), "host, hub or off") {
		t.Fatalf("expected unknown compaction mode rejection, got %v", err)
	}
}

func TestValidateRejectsBlockBudgetOverHundred(t *testing.T) {
	p := Default()
	p.Context.BlockBudgetPct["facts"] = 95
	if err := Validate(p); err == nil {
		t.Fatal("expected block budget sum error")
	}
}

func TestLoadEmptyUsesDefaults(t *testing.T) {
	p, v, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if v == "" || len(p.Context.BlockBudgetPct) == 0 {
		t.Fatalf("unexpected defaults: %q %v", v, p.Context.BlockBudgetPct)
	}
}

// A policy that never configures the optional P2 stages must keep its exact
// hash, otherwise adding the fields would invalidate every C2/C3 entry.
func TestDefaultPolicyHashIsFrozen(t *testing.T) {
	v, err := Version(Default())
	if err != nil {
		t.Fatal(err)
	}
	const want = "7ee62ffc7e92"
	if v != want {
		t.Fatalf("default policy version = %q, want %q", v, want)
	}
}

func TestDefaultDocumentOmitsOptionalStages(t *testing.T) {
	raw, err := json.Marshal(Default())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"rerank"`, `"rewrite"`, `"c6"`} {
		if bytes.Contains(raw, []byte(key)) {
			t.Fatalf("default policy document contains %s: %s", key, raw)
		}
	}
}

func TestEnablingRerankChangesTheVersion(t *testing.T) {
	base := Default()
	withRerank := Default()
	withRerank.Retrieval.Rerank = &RerankPolicy{Enabled: true}
	v1, _ := Version(base)
	v2, _ := Version(withRerank)
	if v1 == v2 {
		t.Fatal("enabling rerank did not change the policy version")
	}
}

func TestValidateRerankBounds(t *testing.T) {
	p := Default()
	p.Retrieval.Rerank = &RerankPolicy{Enabled: true, TopIn: 10, TopOut: 12}
	if err := Validate(p); err == nil || !strings.Contains(err.Error(), "top_out") {
		t.Fatalf("expected top_out bound error, got %v", err)
	}
	p.Retrieval.Rerank = &RerankPolicy{Enabled: true, TimeoutMS: 9000}
	if err := Validate(p); err == nil || !strings.Contains(err.Error(), "timeout_ms") {
		t.Fatalf("expected timeout bound error, got %v", err)
	}
	p.Retrieval.Rerank = &RerankPolicy{Enabled: true}
	if err := Validate(p); err != nil {
		t.Fatalf("defaults must be valid, got %v", err)
	}
	for _, bad := range []int{-1, MinRerankMaxDocChars - 1, MaxRerankMaxDocChars + 1} {
		p.Retrieval.Rerank = &RerankPolicy{Enabled: true, MaxDocChars: bad}
		if err := Validate(p); err == nil || !strings.Contains(err.Error(), "max_doc_chars") {
			t.Fatalf("max_doc_chars %d: expected bound error, got %v", bad, err)
		}
	}
	for _, ok := range []int{MinRerankMaxDocChars, 400, MaxRerankMaxDocChars} {
		p.Retrieval.Rerank = &RerankPolicy{Enabled: true, MaxDocChars: ok}
		if err := Validate(p); err != nil {
			t.Fatalf("max_doc_chars %d must be valid, got %v", ok, err)
		}
	}
}

func TestRerankDocCharsDefault(t *testing.T) {
	if got := (RerankPolicy{}).DocChars(); got != DefaultRerankMaxDocChars {
		t.Fatalf("zero max_doc_chars = %d, want default %d", got, DefaultRerankMaxDocChars)
	}
	if got := (RerankPolicy{MaxDocChars: 400}).DocChars(); got != 400 {
		t.Fatalf("explicit max_doc_chars = %d, want 400", got)
	}
}

// TestRerankDocCharsKeepsTheHash pins the compatibility rule for policy fields:
// a stored rerank policy that never named max_doc_chars hashes as before.
func TestRerankDocCharsKeepsTheHash(t *testing.T) {
	p := Default()
	p.Retrieval.Rerank = &RerankPolicy{Enabled: true, TopIn: 20}
	raw, err := json.Marshal(p.Retrieval.Rerank)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("max_doc_chars")) {
		t.Fatalf("unset max_doc_chars must be omitted: %s", raw)
	}
}

func TestProjectNarrowsRerankDocChars(t *testing.T) {
	tenant := &RerankPolicy{Enabled: true}
	if got := narrowRerank(tenant, &RerankPolicy{Enabled: true, MaxDocChars: 120}).DocChars(); got != 120 {
		t.Fatalf("project 120 under tenant default = %d, want 120", got)
	}
	if got := narrowRerank(tenant, &RerankPolicy{Enabled: true, MaxDocChars: 1000}).DocChars(); got != DefaultRerankMaxDocChars {
		t.Fatalf("project must not widen the tenant bound, got %d", got)
	}
}

func TestValidateRewriteRequiresBudget(t *testing.T) {
	p := Default()
	p.Retrieval.Rewrite = &RewritePolicy{Enabled: true}
	if err := Validate(p); err == nil || !strings.Contains(err.Error(), "budget_tokens_per_day") {
		t.Fatalf("expected budget requirement, got %v", err)
	}
	budget := int64(2000)
	p.Retrieval.Rewrite.BudgetTokensPerDay = &budget
	if err := Validate(p); err != nil {
		t.Fatalf("expected budgeted rewrite to be valid, got %v", err)
	}
}
