package policy

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestProjectCannotWidenWhatTheTenantLeftUnset(t *testing.T) {
	project := Default()
	project.Extract = &ExtractPolicy{AutoAccept: boolPtr(true), MinConfidence: floatPtr(0.1), ReinforceRate: floatPtr(0.9)}
	burst, rps := 1000, 1000.0
	project.RateLimit = &RateLimit{PerUserRPS: &rps, PerUserBurst: &burst}

	got := Narrow(Default(), project)
	if e := got.Extract; e == nil || e.AutoAccept != nil || e.MinConfidence != nil || e.ReinforceRate != nil {
		t.Fatalf("extract = %+v, want the defaults", got.Extract)
	}
	if got.RateLimit != nil {
		t.Fatalf("rate limit = %+v, want the process default", got.RateLimit)
	}

	project.Extract = &ExtractPolicy{MinConfidence: floatPtr(0.95), ReinforceRate: floatPtr(0.05)}
	got = Narrow(Default(), project)
	if *got.Extract.MinConfidence != 0.95 || *got.Extract.ReinforceRate != 0.05 {
		t.Fatalf("a stricter project was ignored: %+v", got.Extract)
	}
}

func TestZeroBudgetMeansUnlimitedWhenNarrowing(t *testing.T) {
	limit, none := int64(1000), int64(0)
	for _, c := range []struct{ tenant, project, want *int64 }{
		{&limit, &none, &limit}, {&none, &limit, &limit}, {nil, &limit, &limit}, {&limit, nil, &limit},
	} {
		if got := narrowBudget(c.tenant, c.project); got == nil || *got != *c.want {
			t.Errorf("narrowBudget(%v, %v) = %v", c.tenant, c.project, got)
		}
	}
}

type projectOnly struct{ project []byte }

func (projectOnly) TenantPolicy(context.Context, string) ([]byte, bool, error) {
	return nil, false, nil
}
func (s projectOnly) ProjectPolicy(context.Context, string, string) ([]byte, bool, error) {
	return s.project, true, nil
}

func TestProjectPolicyAppliesWithoutATenantRow(t *testing.T) {
	project := Default()
	project.Capture.ExtractEnabled = false
	raw, err := json.Marshal(project)
	if err != nil {
		t.Fatal(err)
	}
	r := NewResolver(Default(), "v1", projectOnly{raw}, time.Minute)
	got := r.ForScope(context.Background(), "t1", "prj_aaaaaaaaaaaaaaaa")
	if got.Policy.Capture.ExtractEnabled || got.Version == "v1" {
		t.Fatalf("project policy ignored: %+v", got)
	}
}
