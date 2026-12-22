package policy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProjectPolicyNarrowsOnly(t *testing.T) {
	tenant := Default()
	tenant.Retrieval.TopK = 12
	tenant.Context.RecallBudgetTokens = 9000
	tenant.Context.MaxInputTokens = 20000
	tenant.Capture.StrictCapture = true
	tenant.Capture.ExtractEnabled = true
	tenant.Extract = &ExtractPolicy{}
	tenant.Extract.AutoAccept = boolPtr(true)
	tenant.Extract.MinConfidence = floatPtr(0.7)

	widening := tenant
	widening.Retrieval.TopK = 40
	widening.Context.RecallBudgetTokens = 28000
	widening.Context.MaxInputTokens = 64000
	widening.Capture.ExtractEnabled = true
	widening.Extract = &ExtractPolicy{}
	widening.Extract.AutoAccept = boolPtr(true)
	widening.Extract.MinConfidence = floatPtr(0.1)

	got := Narrow(tenant, widening)
	if got.Retrieval.TopK != 12 {
		t.Fatalf("top_k = %d, want the tenant's 12", got.Retrieval.TopK)
	}
	if got.Context.RecallBudgetTokens != 9000 {
		t.Fatalf("recall budget = %d, want the tenant's 9000", got.Context.RecallBudgetTokens)
	}
	if got.Context.MaxInputTokens != 20000 {
		t.Fatalf("max input = %d, want the tenant's 20000", got.Context.MaxInputTokens)
	}
	if !got.Capture.StrictCapture || !got.Capture.ExtractEnabled {
		t.Fatalf("capture flags = %+v", got.Capture)
	}
	if got.Extract == nil || got.Extract.MinConfidence == nil || *got.Extract.MinConfidence != 0.7 {
		t.Fatalf("extract floor widened: %+v", got.Extract)
	}
	if !*got.Extract.AutoAccept {
		t.Fatal("project cannot grant auto-accept the tenant disabled")
	}

	tighter := tenant
	tighter.Retrieval.TopK = 4
	tighter.Context.RecallBudgetTokens = 3000
	tighter.Capture.StrictCapture = false
	tighter.Extract = &ExtractPolicy{}
	tighter.Extract.AutoAccept = boolPtr(false)
	tighter.Extract.MinConfidence = floatPtr(0.9)

	got = Narrow(tenant, tighter)
	if got.Retrieval.TopK != 4 || got.Context.RecallBudgetTokens != 3000 {
		t.Fatalf("project tightening lost: %+v", got)
	}
	if got.Capture.StrictCapture {
		t.Fatal("project cannot re-enable strict capture the tenant turned off")
	}
	if *got.Extract.AutoAccept {
		t.Fatal("project cannot re-enable auto-accept")
	}
	if *got.Extract.MinConfidence != 0.9 {
		t.Fatalf("confidence floor = %v, want 0.9", *got.Extract.MinConfidence)
	}

}

func TestCombinedVersionIncludesBothLayers(t *testing.T) {
	a := CombinedVersion("aaaaaaaaaaaa", "")
	if a != "aaaaaaaaaaaa" {
		t.Fatalf("no project = %q, want tenant version", a)
	}
	b := CombinedVersion("aaaaaaaaaaaa", "bbbbbbbbbbbb")
	c := CombinedVersion("aaaaaaaaaaaa", "cccccccccccc")
	d := CombinedVersion("dddddddddddd", "bbbbbbbbbbbb")
	if len(b) != 12 {
		t.Fatalf("combined version = %q, want 12 hex chars", b)
	}
	if b == c || b == d {
		t.Fatalf("combined version does not separate layers: %q %q %q", b, c, d)
	}
}

func TestResolverEvictsBeyondCapacity(t *testing.T) {
	fb := Default()
	r := NewResolver(fb, "v1", tenantSource{"t1": fb}, time.Minute)
	r.capacity = 4
	ctx := context.Background()
	for _, tenant := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		_ = r.For(ctx, tenant)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) > r.capacity {
		t.Fatalf("cache holds %d entries, cap %d", len(r.entries), r.capacity)
	}
	if r.order.Len() != len(r.entries) {
		t.Fatalf("order len %d != entries %d", r.order.Len(), len(r.entries))
	}
}

func TestResolverScopesCacheByProject(t *testing.T) {
	fb := Default()
	r := NewResolver(fb, "v1", scopedSource{}, 0)
	ctx := context.Background()
	a := r.ForScope(ctx, "t1", "prj_00000000deadbeef")
	b := r.ForScope(ctx, "t1", "prj_00000000deadbeee")
	if a.Version == b.Version {
		t.Fatalf("different effective project policies share a version: %s", a.Version)
	}
	if a.Policy.Context.RecallBudgetTokens > fb.Context.RecallBudgetTokens {
		t.Fatal("project widened the recall budget")
	}
}

type tenantSource map[string]Policy

func (s tenantSource) TenantPolicy(_ context.Context, tenantID string) ([]byte, bool, error) {
	p, ok := s[tenantID]
	if !ok {
		return nil, false, nil
	}
	raw, err := json.Marshal(p)
	return raw, true, err
}

// scopedSource serves one tenant policy and a project policy that halves the
// recall budget.
type scopedSource struct{}

func (scopedSource) TenantPolicy(context.Context, string) ([]byte, bool, error) {
	raw, err := json.Marshal(Default())
	return raw, true, err
}

func (scopedSource) ProjectPolicy(_ context.Context, _, scopeKey string) ([]byte, bool, error) {
	p := Default()
	// Two scope keys get materially different budgets so the combined version
	// must differ; both are narrower than the tenant.
	if strings.HasSuffix(scopeKey, "eef") {
		p.Context.RecallBudgetTokens = 4000
	} else {
		p.Context.RecallBudgetTokens = 3000
	}
	raw, err := json.Marshal(p)
	return raw, true, err
}

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }
