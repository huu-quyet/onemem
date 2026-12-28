package retrieve

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/huu-quyet/onemem/internal/domain/fts"
)

func TestRerankExcerptKeepsShortText(t *testing.T) {
	text := "The staging gateway listens on port 9443."
	if got := rerankExcerpt(text, fts.Terms("gateway port"), 240); got != text {
		t.Fatalf("short text changed: %q", got)
	}
	if got := rerankExcerpt(text, nil, 0); got != text {
		t.Fatalf("zero bound must disable excerpting, got %q", got)
	}
}

func TestRerankExcerptCentresOnQueryTerms(t *testing.T) {
	filler := strings.Repeat("we talked about the weather and lunch plans again. ", 20)
	needle := "The Orchard staging gateway now listens on port 9443."
	text := filler + needle + " " + filler
	got := rerankExcerpt(text, fts.Terms("Which port does the Orchard staging gateway use?"), 160)
	if n := utf8.RuneCountInString(got); n > 160 {
		t.Fatalf("excerpt has %d runes, bound 160", n)
	}
	if !strings.Contains(got, needle) {
		t.Fatalf("excerpt %q lost the matching passage", got)
	}
}

func TestRerankExcerptPrefersMoreDistinctTerms(t *testing.T) {
	// "port" alone appears early; "orchard", "gateway" and "port" together late.
	early := "port port port port. " + strings.Repeat("filler words only here. ", 15)
	late := "orchard gateway port moved."
	text := early + late
	got := rerankExcerpt(text, fts.Terms("orchard gateway port"), 60)
	if !strings.Contains(got, late) {
		t.Fatalf("excerpt %q did not pick the window with the most distinct terms", got)
	}
}

func TestRerankExcerptWithoutTermsTakesLeadingWords(t *testing.T) {
	text := "alpha beta gamma delta epsilon zeta eta theta iota kappa"
	got := rerankExcerpt(text, fts.Terms("nothing matches"), 20)
	if got != "alpha beta gamma" {
		t.Fatalf("excerpt = %q, want leading whole words", got)
	}
}

func TestRerankExcerptIsRuneSafeAndBounded(t *testing.T) {
	text := strings.Repeat("Cổng gateway của dự án Orchard chuyển sang 9443. ", 30)
	for _, bound := range []int{64, 100, 240} {
		got := rerankExcerpt(text, fts.Terms("cổng gateway Orchard"), bound)
		if !utf8.ValidString(got) {
			t.Fatalf("bound %d: invalid UTF-8 in %q", bound, got)
		}
		if n := utf8.RuneCountInString(got); n > bound || n == 0 {
			t.Fatalf("bound %d: excerpt has %d runes", bound, n)
		}
	}
}

func TestRerankExcerptCutsAnOversizedWord(t *testing.T) {
	text := strings.Repeat("x", 500)
	if got := rerankExcerpt(text, nil, 100); utf8.RuneCountInString(got) != 100 {
		t.Fatalf("oversized word cut to %d runes, want 100", utf8.RuneCountInString(got))
	}
}

// TestRerankSendsBoundedExcerpts pins the wiring: the reranker receives
// excerpts within max_doc_chars, while the returned items keep full content.
func TestRerankSendsBoundedExcerpts(t *testing.T) {
	long := strings.Repeat("unrelated chatter about many things. ", 40) + "deploy freeze starts friday"
	fused := []Candidate{
		{ID: "a", Content: long, Fused: 1},
		{ID: "b", Content: "short note", Fused: 0.5},
	}
	stub := &stubReranker{scores: []float64{0.9, 0.1}}
	r := &Retriever{Reranker: stub}
	rp := rerankPolicy()
	rp.MaxDocChars = 80
	got, code := r.rerank(context.Background(), "when does the deploy freeze start", fused, rp, 0.7, 8, "")
	if code != "" {
		t.Fatalf("degraded = %q", code)
	}
	if len(stub.docs) != 2 {
		t.Fatalf("documents sent = %d, want 2", len(stub.docs))
	}
	if n := utf8.RuneCountInString(stub.docs[0]); n > 80 {
		t.Fatalf("document 0 sent with %d runes, bound 80", n)
	}
	if !strings.Contains(stub.docs[0], "deploy freeze starts friday") {
		t.Fatalf("excerpt %q lost the matching passage", stub.docs[0])
	}
	if stub.docs[1] != "short note" {
		t.Fatalf("short document changed: %q", stub.docs[1])
	}
	if got[0].ID != "a" || got[0].Content != long {
		t.Fatal("recalled item must keep its full content")
	}
}

// TestRerankWithNothingToRerankIsNotDegraded: an empty candidate list has no
// order to lose, so the response must not claim the rerank stage failed, and
// no model call is made.
func TestRerankWithNothingToRerankIsNotDegraded(t *testing.T) {
	stub := &stubReranker{scores: []float64{}}
	for name, r := range map[string]*Retriever{"configured": {Reranker: stub}, "unconfigured": {}} {
		got, code := r.rerank(context.Background(), "q", nil, rerankPolicy(), 0.7, 8, "")
		if code != "" {
			t.Fatalf("%s: degraded = %q, want none for an empty candidate list", name, code)
		}
		if len(got) != 0 {
			t.Fatalf("%s: returned %d candidates from nothing", name, len(got))
		}
	}
	if stub.calls != 0 {
		t.Fatalf("reranker called %d times with nothing to rerank", stub.calls)
	}
}
