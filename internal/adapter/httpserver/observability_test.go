package httpserver

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/platform/metrics"
	"github.com/huu-quyet/onemem/internal/platform/tracing"
)

// canary is text that exists only in the request body. If it ever appears in a
// metric label or a span attribute, observability is leaking memory content.
const canary = "zq-canary-deploy-rollback-procedure"

func TestMetricsAndSpansCoverIngestAndRecallWithoutContent(t *testing.T) {
	m := metrics.New()
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tracing.NewProvider("test", sdktrace.WithSyncer(exp)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	ts, _ := newTestServerAt(t, cache.NewNop(), 0, func(s *Server) { s.WithMetrics(m) })

	resp, _ := postEventsJSON(t, ts, eventsBody(t, claudeFixtures(t)))
	if resp.StatusCode != 200 {
		t.Fatalf("ingest status = %d", resp.StatusCode)
	}
	if resp, _ := postJSON(t, ts, "/v1/recall", map[string]any{"query": canary, "budget_tokens": 4000}); resp.StatusCode != 200 {
		t.Fatalf("recall status = %d", resp.StatusCode)
	}

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body, _ := io.ReadAll(rec.Result().Body)
	text := string(body)
	for _, want := range []string{
		`onemem_events_ingested_total{result="accepted"} 9`,
		"onemem_recall_duration_seconds_count 1",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("exposition missing %q", want)
		}
	}
	if strings.Contains(text, canary) {
		t.Fatal("request text reached a metric")
	}

	names := map[string]bool{}
	for _, sp := range exp.GetSpans() {
		names[sp.Name] = true
		for _, a := range sp.Attributes {
			if strings.Contains(a.Value.Emit(), canary) {
				t.Fatalf("span %q attribute %s carries request text", sp.Name, a.Key)
			}
		}
	}
	for _, want := range []string{"ingest", "recall"} {
		if !names[want] {
			t.Fatalf("span %q missing; got %v", want, names)
		}
	}
}
