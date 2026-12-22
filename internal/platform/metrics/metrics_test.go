package metrics

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status %d", rec.Code)
	}
	b, _ := io.ReadAll(rec.Body)
	return string(b)
}

func TestExposesTheDocumentedSeries(t *testing.T) {
	m := New()
	m.ObserveRecall(12 * time.Millisecond)
	m.EventsIngested("accepted", 3)
	m.EventsIngested("duplicate", 1)
	m.CacheHit("c3")
	m.SetExtractBacklog(7)
	m.HeuristicFallback("summary")

	body := scrape(t, m)
	for _, want := range []string{
		"onemem_recall_duration_seconds_count 1",
		`onemem_events_ingested_total{result="accepted"} 3`,
		`onemem_events_ingested_total{result="duplicate"} 1`,
		`onemem_cache_hits_total{layer="c3"} 1`,
		"onemem_extract_backlog 7",
		`onemem_model_heuristic_fallback_total{use="summary"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape is missing %q", want)
		}
	}
	// The private registry must not leak runtime or process series.
	if strings.Contains(body, "go_goroutines") || strings.Contains(body, "process_") {
		t.Error("scrape contains non-onemem series")
	}
}

// Label values come from closed sets: anything else, including content that a
// caller might pass by mistake, is recorded as "other".
func TestLabelsNeverCarryCallerText(t *testing.T) {
	m := New()
	secret := "user said: my password is hunter2"
	m.CacheHit(secret)
	m.EventsIngested(secret, 1)
	m.HeuristicFallback(secret)
	m.observeModel(secret, time.Millisecond, secret, true)
	m.addTokens(secret, 1, 1)

	body := scrape(t, m)
	if strings.Contains(body, "hunter2") || strings.Contains(body, "password") {
		t.Fatalf("a label value leaked caller text:\n%s", body)
	}
	for _, want := range []string{
		`onemem_cache_hits_total{layer="other"} 1`,
		`onemem_events_ingested_total{result="other"} 1`,
		`onemem_model_heuristic_fallback_total{use="other"} 1`,
		`onemem_model_errors_total{capability="other",code="other"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape is missing %q", want)
		}
	}
}

func TestNilMetricsIsANoOp(t *testing.T) {
	var m *Metrics
	m.ObserveRecall(time.Second)
	m.EventsIngested("accepted", 1)
	m.CacheHit("c3")
	m.SetExtractBacklog(1)
	m.HeuristicFallback("summary")
	if m.Registry() != nil {
		t.Error("nil metrics must have no registry")
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("nil handler = %d, want 404", rec.Code)
	}
	if got := m.WrapChatter(nil); got != nil {
		t.Error("wrapping nil must stay nil")
	}
}

type stubChat struct {
	resp llm.ChatResponse
	err  error
}

func (stubChat) Model() string { return "stub" }
func (s stubChat) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return s.resp, s.err
}

func TestChatterWrapperCountsTokensAndErrors(t *testing.T) {
	m := New()
	ok := m.WrapChatter(stubChat{resp: llm.ChatResponse{Text: "never exported", InputTokens: 11, OutputTokens: 5}})
	if _, err := ok.Chat(context.Background(), llm.ChatRequest{}); err != nil {
		t.Fatal(err)
	}
	bad := m.WrapChatter(stubChat{err: &llm.Error{Code: llm.CodeUnavailable, Message: "boom with secret text"}})
	if _, err := bad.Chat(context.Background(), llm.ChatRequest{}); err == nil {
		t.Fatal("want error")
	}
	plain := m.WrapChatter(stubChat{err: errors.New("raw provider text")})
	_, _ = plain.Chat(context.Background(), llm.ChatRequest{})

	body := scrape(t, m)
	for _, want := range []string{
		`onemem_model_tokens_total{capability="chat",direction="input"} 11`,
		`onemem_model_tokens_total{capability="chat",direction="output"} 5`,
		`onemem_model_errors_total{capability="chat",code="model_unavailable"} 1`,
		`onemem_model_errors_total{capability="chat",code="other"} 1`,
		`onemem_model_request_duration_seconds_count{capability="chat"} 3`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape is missing %q", want)
		}
	}
	for _, leak := range []string{"never exported", "secret text", "raw provider text"} {
		if strings.Contains(body, leak) {
			t.Errorf("scrape leaked %q", leak)
		}
	}
}
