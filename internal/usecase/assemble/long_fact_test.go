package assemble

import (
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/policy"
)

func TestALongFactDoesNotKeepShorterOnesOut(t *testing.T) {
	pol := policy.Default()
	pol.Context.MaxInputTokens = 1024
	got := Build(Input{Policy: pol, Facts: []Fact{
		{ID: "big", Kind: "fact", Content: strings.Repeat("long words ", 200)},
		{ID: "small", Kind: "fact", Content: "SMALL"},
	}})
	if !strings.Contains(got.Rendered, "SMALL") || strings.Contains(got.Rendered, "long words") {
		t.Fatalf("rendered = %s", got.Rendered)
	}
}
