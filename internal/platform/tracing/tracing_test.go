package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func install(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := NewProvider("test", sdktrace.WithSyncer(exp))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return exp
}

func TestFilterDropsAnythingOutsideTheAllowlist(t *testing.T) {
	exp := install(t)
	_, span := Start(context.Background(), "recall",
		Int(KeyQueryLen, 12),
		attribute.String("query", "my secret statement"),
		attribute.String("onemem.tenant_id", "tenant-1"),
		attribute.String("user.email", "a@b.c"),
		Degraded([]string{"no_embedding", "rerank_timeout"}),
	)
	span.End()

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	got := map[string]bool{}
	for _, a := range spans[0].Attributes {
		got[string(a.Key)] = true
		if strings.Contains(a.Value.Emit(), "secret") || strings.Contains(a.Value.Emit(), "tenant-1") {
			t.Fatalf("attribute %s leaked caller content: %s", a.Key, a.Value.Emit())
		}
	}
	if !got[KeyQueryLen] || !got[KeyDegraded] {
		t.Fatalf("allowlisted attributes missing: %v", got)
	}
	if len(got) != 2 {
		t.Fatalf("unexpected attributes survived: %v", got)
	}
}

func TestLongStringValuesAreTruncated(t *testing.T) {
	attrs := Filter([]attribute.KeyValue{Str(KeyOutcome, strings.Repeat("x", 5000))})
	if len(attrs) != 1 || len(attrs[0].Value.AsString()) != maxStringLen {
		t.Fatalf("value not truncated: %v", attrs)
	}
}

func TestMiddlewareNamesSpanAfterRouteNotPath(t *testing.T) {
	exp := install(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	h := Middleware(func(*http.Request) string { return "req-1" })(mux)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/sessions/0190f3a2-secret-id", nil))

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	if spans[0].Name != "GET /v1/sessions/{id}" {
		t.Fatalf("span name = %q, want the route pattern", spans[0].Name)
	}
	for _, a := range spans[0].Attributes {
		if strings.Contains(a.Value.Emit(), "secret-id") {
			t.Fatalf("raw path reached attribute %s", a.Key)
		}
		if a.Key == KeyStatus && a.Value.AsInt64() != http.StatusTeapot {
			t.Fatalf("status = %d", a.Value.AsInt64())
		}
	}
}

func TestSetupWithoutEndpointIsNoop(t *testing.T) {
	shutdown, err := Setup(context.Background(), "", "test")
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestSetupRejectsBadEndpoint(t *testing.T) {
	for _, ep := range []string{"collector:4318", "ftp://x", "http://"} {
		if _, err := Setup(context.Background(), ep, "test"); err == nil {
			t.Fatalf("endpoint %q accepted", ep)
		}
	}
}
