package retrieve

import (
	"math"
	"strings"
	"testing"
	"time"
)

func cand(id, source string, opts ...func(*Candidate)) Candidate {
	c := Candidate{ID: id, Kind: "fact", Source: source, Content: "content " + id}
	for _, o := range opts {
		o(&c)
	}
	return c
}

func TestFuseRewardsAgreementAcrossSources(t *testing.T) {
	lexical := []Candidate{cand("a", "fact_fts"), cand("b", "fact_fts"), cand("c", "fact_fts")}
	vector := []Candidate{cand("c", "fact_vector"), cand("d", "fact_vector")}
	got := Fuse(60, lexical, vector)

	// c: 1/63+1/61; a: 1/61; b and d tie at 1/62 and fall back to id order.
	if strings.Join(ids(got), ",") != "c,a,b,d" {
		t.Fatalf("order = %v, want c (both sources) first", ids(got))
	}
	want := 1.0/63 + 1.0/61
	if math.Abs(got[0].Fused-want) > 1e-12 {
		t.Fatalf("fused(c) = %v, want %v", got[0].Fused, want)
	}
	if got[0].Source != "fact_fts+fact_vector" {
		t.Fatalf("source = %q", got[0].Source)
	}
	if got[0].Rank != 3 {
		t.Fatalf("rank = %d, want the first-seen rank 3", got[0].Rank)
	}
}

func TestFuseDefaultsKAndSkipsEmptyIDs(t *testing.T) {
	got := Fuse(0, []Candidate{cand("", "x"), cand("a", "x")})
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("got %v", ids(got))
	}
	// k < 1 falls back to 60; "a" is at position 2 of its list.
	if math.Abs(got[0].Fused-1.0/62) > 1e-12 {
		t.Fatalf("fused = %v, want 1/62", got[0].Fused)
	}
}

func TestFuseKeepsRicherPayloadAndBreaksTiesByID(t *testing.T) {
	low := cand("a", "s1", func(c *Candidate) { c.Score = 0.1; c.Content = "short" })
	high := cand("a", "s2", func(c *Candidate) { c.Score = 0.9; c.Content = "rich"; c.Vector = []float32{1} })
	got := Fuse(60, []Candidate{low}, []Candidate{high})
	if got[0].Content != "rich" || len(got[0].Vector) != 1 {
		t.Fatalf("payload = %+v, want the higher-scored copy", got[0])
	}
	tie := Fuse(60, []Candidate{cand("z", "s")}, []Candidate{cand("y", "s")})
	if strings.Join(ids(tie), ",") != "y,z" {
		t.Fatalf("tie order = %v, want id order", ids(tie))
	}
}

// A fourth source plugs into Fuse without any change to the fusion code.
func TestFuseAcceptsAnExtraSource(t *testing.T) {
	got := Fuse(60,
		[]Candidate{cand("a", "fact_fts")},
		[]Candidate{cand("b", "event_fts")},
		[]Candidate{cand("c", "fact_vector")},
		[]Candidate{cand("b", "graph")},
	)
	if got[0].ID != "b" || got[0].Source != "event_fts+graph" {
		t.Fatalf("got %v / %q", ids(got), got[0].Source)
	}
}

func TestFilterTemporalCurrentView(t *testing.T) {
	ended := time.Now().Add(-time.Hour)
	in := []Candidate{
		cand("live", "s"),
		cand("ended", "s", func(c *Candidate) { c.ValidTo = &ended }),
	}
	got := FilterTemporal(in, nil)
	if strings.Join(ids(got), ",") != "live" {
		t.Fatalf("current view = %v", ids(got))
	}
}

func TestFilterTemporalAsOf(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	t2 := t1.Add(24 * time.Hour)
	in := []Candidate{
		cand("old", "s", func(c *Candidate) { c.ValidFrom = t0; c.ValidTo = &t1 }),
		cand("new", "s", func(c *Candidate) { c.ValidFrom = t1 }),
		cand("future", "s", func(c *Candidate) { c.ValidFrom = t2 }),
		cand("journal", "event_fts"), // no validity window
	}
	at := t0.Add(time.Hour)
	if got := ids(FilterTemporal(append([]Candidate(nil), in...), &at)); strings.Join(got, ",") != "old" {
		t.Fatalf("as of t0+1h = %v, want old", got)
	}
	// valid_to is exclusive: at exactly t1 the old fact has ended.
	if got := ids(FilterTemporal(append([]Candidate(nil), in...), &t1)); strings.Join(got, ",") != "new" {
		t.Fatalf("as of t1 = %v, want new", got)
	}
}

func TestFilterKinds(t *testing.T) {
	in := []Candidate{
		cand("p", "s", func(c *Candidate) { c.Kind = "preference" }),
		cand("e", "s", func(c *Candidate) { c.Kind = "event" }),
		cand("f", "s"),
	}
	if got := FilterKinds(append([]Candidate(nil), in...), nil); len(got) != 3 {
		t.Fatalf("empty filter dropped rows: %v", ids(got))
	}
	if got := ids(FilterKinds(append([]Candidate(nil), in...), []string{"preference", "fact"})); strings.Join(got, ",") != "p,f" {
		t.Fatalf("kinds = %v", got)
	}
}

func TestFilterTagsNeedsEveryTagCaseInsensitive(t *testing.T) {
	in := []Candidate{
		cand("both", "s", func(c *Candidate) { c.Tags = []string{"Go", "db"} }),
		cand("one", "s", func(c *Candidate) { c.Tags = []string{"go"} }),
		cand("journal", "event_fts"),
	}
	if got := ids(FilterTags(append([]Candidate(nil), in...), []string{"go", "DB"})); strings.Join(got, ",") != "both" {
		t.Fatalf("tags = %v", got)
	}
	if got := FilterTags(append([]Candidate(nil), in...), nil); len(got) != 3 {
		t.Fatalf("empty tag filter dropped rows")
	}
}

func TestTiesDoNotDependOnTheID(t *testing.T) {
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	say := func(text string, at time.Time) func(*Candidate) {
		return func(c *Candidate) { c.Content, c.ValidFrom = text, at }
	}
	for _, names := range [][3]string{{"1", "2", "3"}, {"3", "2", "1"}} {
		got := Fuse(60,
			[]Candidate{cand(names[0], "x", say("beta", day))},
			[]Candidate{cand(names[1], "y", say("alpha", day))},
			[]Candidate{cand(names[2], "z", say("zeta", day.AddDate(0, 0, 1)))})
		if got[0].Content != "zeta" || got[1].Content != "alpha" || got[2].Content != "beta" {
			t.Fatalf("ids %v: %s, %s, %s; want the newest, then by text", names, got[0].Content, got[1].Content, got[2].Content)
		}
	}
}

func TestMMRDiversifiesWithVectors(t *testing.T) {
	in := []Candidate{
		cand("a", "s", func(c *Candidate) { c.Fused = 0.05; c.Vector = []float32{1, 0} }),
		cand("a-dup", "s", func(c *Candidate) { c.Fused = 0.049; c.Vector = []float32{1, 0} }),
		cand("b", "s", func(c *Candidate) { c.Fused = 0.03; c.Vector = []float32{0, 1} }),
	}
	got := MMR(in, 2, 0.5)
	if strings.Join(ids(got), ",") != "a,b" {
		t.Fatalf("mmr = %v, want the near-duplicate skipped", ids(got))
	}
	// lambda = 1 is pure relevance.
	if got := MMR(in, 2, 1); strings.Join(ids(got), ",") != "a,a-dup" {
		t.Fatalf("lambda 1 = %v", ids(got))
	}
}

// Two memories on one topic are alike without being duplicates. The scores are
// those of a real fusion: ranks 1, 2 and 40 of one list.
func TestMMRDoesNotTradeAStrongMatchForAnUnrelatedOne(t *testing.T) {
	in := []Candidate{
		cand("a", "s", func(c *Candidate) { c.Fused = 1.0 / 61; c.Vector = []float32{1, 0} }),
		cand("same-topic", "s", func(c *Candidate) { c.Fused = 1.0 / 62; c.Vector = []float32{0.6, 0.8} }),
		cand("unrelated", "s", func(c *Candidate) { c.Fused = 1.0 / 100; c.Vector = []float32{0.2, -0.98} }),
	}
	if got := MMR(in, 2, 0.7); strings.Join(ids(got), ",") != "a,same-topic" {
		t.Fatalf("mmr = %v, want the second best match", ids(got))
	}
}

func TestMMRFallsBackToJaccardWithoutVectors(t *testing.T) {
	in := []Candidate{
		cand("a", "s", func(c *Candidate) { c.Fused = 0.05; c.Content = "the user prefers postgres for storage" }),
		cand("a2", "s", func(c *Candidate) { c.Fused = 0.049; c.Content = "The user prefers Postgres for storage." }),
		cand("b", "s", func(c *Candidate) { c.Fused = 0.03; c.Content = "deploys run on fridays" }),
	}
	got := MMR(in, 2, 0.5)
	if strings.Join(ids(got), ",") != "a,b" {
		t.Fatalf("mmr = %v, want the textual duplicate skipped", ids(got))
	}
	if j := jaccard(in[0].Content, in[1].Content); j != 1 {
		t.Fatalf("jaccard of normalized duplicates = %v, want 1", j)
	}
}

func TestMMRBounds(t *testing.T) {
	in := []Candidate{cand("a", "s"), cand("b", "s")}
	if got := MMR(in, 0, 0.7); got != nil {
		t.Fatalf("k=0 returned %v", ids(got))
	}
	if got := MMR(in, 5, 0.7); len(got) != 2 {
		t.Fatalf("k beyond input = %v", ids(got))
	}
	// An out-of-range lambda falls back to 0.7 instead of inverting the rank.
	if got := MMR([]Candidate{
		cand("a", "s", func(c *Candidate) { c.Fused = 0.05 }),
		cand("b", "s", func(c *Candidate) { c.Fused = 0.01 }),
	}, 1, 7); got[0].ID != "a" {
		t.Fatalf("bad lambda picked %v", ids(got))
	}
}
