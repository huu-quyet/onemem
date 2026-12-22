// Package tracing wires OpenTelemetry traces to an OTLP/HTTP collector.
//
// Tracing is off unless an endpoint is configured; with no provider installed
// the global tracer is a no-op, so call sites never check whether it is on.
//
// Span attributes are filtered through a closed allowlist. Memory content,
// queries, tokens and tenant or user identifiers must never reach a collector,
// so only the keys below survive; anything else is dropped at Start.
package tracing

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "github.com/huu-quyet/onemem"

// Attribute keys a span may carry. Strings are identifiers or short codes,
// numbers are counts or lengths; none is caller-provided free text.
const (
	KeyRequestID = "onemem.request_id"
	KeyRoute     = "onemem.route"
	KeyStatus    = "onemem.status"
	KeyDegraded  = "onemem.degraded"
	KeyOutcome   = "onemem.outcome"
	KeyJobID     = "onemem.job_id"
	KeyQueryLen  = "onemem.query_len"
	KeyItems     = "onemem.items"
	KeyTokens    = "onemem.tokens"
	KeyEvents    = "onemem.events"
)

var allowed = map[attribute.Key]struct{}{
	KeyRequestID: {}, KeyRoute: {}, KeyStatus: {}, KeyDegraded: {}, KeyOutcome: {},
	KeyJobID: {}, KeyQueryLen: {}, KeyItems: {}, KeyTokens: {}, KeyEvents: {},
}

// maxStringLen bounds string values so a misuse cannot smuggle a document in.
const maxStringLen = 128

// Str, Int and Degraded build allowlisted attributes.
func Str(key, v string) attribute.KeyValue     { return attribute.String(key, v) }
func Int(key string, v int) attribute.KeyValue { return attribute.Int(key, v) }
func Degraded(codes []string) attribute.KeyValue {
	return attribute.String(KeyDegraded, strings.Join(codes, ","))
}

// Filter drops attributes outside the allowlist and truncates long strings.
func Filter(attrs []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, a := range attrs {
		if _, ok := allowed[a.Key]; !ok {
			continue
		}
		if a.Value.Type() == attribute.STRING && len(a.Value.AsString()) > maxStringLen {
			a = attribute.String(string(a.Key), a.Value.AsString()[:maxStringLen])
		}
		out = append(out, a)
	}
	return out
}

// Start opens a span with filtered attributes.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return otel.Tracer(tracerName).Start(ctx, name, trace.WithAttributes(Filter(attrs)...))
}

// SetAttributes adds filtered attributes to an open span.
func SetAttributes(span trace.Span, attrs ...attribute.KeyValue) {
	span.SetAttributes(Filter(attrs)...)
}

// ValidateEndpoint reports whether endpoint is an http(s) URL with a host.
func ValidateEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("tracing: endpoint must be an http(s) URL with a host")
	}
	return nil
}

// Setup installs a global tracer provider exporting to endpoint over OTLP/HTTP.
// An empty endpoint installs nothing and returns a no-op shutdown. The returned
// function flushes pending spans and must be called on exit.
func Setup(ctx context.Context, endpoint, serviceVersion string) (func(context.Context) error, error) {
	if endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}
	if err := ValidateEndpoint(endpoint); err != nil {
		return nil, err
	}
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
	if err != nil {
		return nil, fmt.Errorf("tracing: otlp exporter: %w", err)
	}
	tp := NewProvider(serviceVersion, sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(5*time.Second)))
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// NewProvider builds a provider that carries the service resource; callers add
// the span processor. Tests pass a synchronous processor over an in-memory
// exporter so Setup and tests share one construction path.
func NewProvider(serviceVersion string, opts ...sdktrace.TracerProviderOption) *sdktrace.TracerProvider {
	res := resource.NewSchemaless(
		semconv.ServiceName("onemem"),
		semconv.ServiceVersion(serviceVersion),
	)
	return sdktrace.NewTracerProvider(append([]sdktrace.TracerProviderOption{sdktrace.WithResource(res)}, opts...)...)
}
