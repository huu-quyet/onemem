// Package metrics exposes Prometheus counters, gauges and histograms for the
// hub. Every label value comes from a closed set, so request or memory content
// can never become a label: a value outside the set is
// recorded as "other". A nil *Metrics is a valid no-op, which keeps tests and
// the default (metrics off) free of nil checks at every call site.
package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Cache layers that report hits. Anything else is recorded as "other".
var cacheLayers = map[string]bool{"c2": true, "c3": true, "c4": true, "c5": true, "c6": true}

// Event write outcomes.
var ingestResults = map[string]bool{"accepted": true, "duplicate": true, "rejected": true}

// Model capabilities and the use that fell back to a heuristic.
var capabilities = map[string]bool{"embed": true, "chat": true, "rerank": true}
var fallbackUses = map[string]bool{"summary": true, "rewrite": true, "extract": true}

// Model error codes; mirrors the degrade codes of internal/adapter/modelclient.
var modelErrorCodes = map[string]bool{
	"embedding_dim_mismatch": true, "no_embedding": true, "embed_timeout": true,
	"model_unavailable": true, "model_unauthorized": true, "model_budget_exhausted": true,
}

// Metrics owns the collectors and the registry they are exposed from.
type Metrics struct {
	reg            *prometheus.Registry
	recallDuration prometheus.Histogram
	eventsIngested *prometheus.CounterVec
	cacheHits      *prometheus.CounterVec
	extractBacklog prometheus.Gauge
	vectorBacklog  prometheus.Gauge
	vectorAge      prometheus.Gauge
	modelDuration  *prometheus.HistogramVec
	modelErrors    *prometheus.CounterVec
	modelTokens    *prometheus.CounterVec
	modelFallbacks *prometheus.CounterVec
	tracesDropped  prometheus.Counter
}

// New builds the hub collectors on a private registry.
func New() *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		recallDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "onemem_recall_duration_seconds",
			Help:    "Wall time of POST /v1/recall.",
			Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5},
		}),
		eventsIngested: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "onemem_events_ingested_total",
			Help: "Events handled by POST /v1/events, by outcome.",
		}, []string{"result"}),
		cacheHits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "onemem_cache_hits_total",
			Help: "Cache hits by layer.",
		}, []string{"layer"}),
		extractBacklog: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "onemem_extract_backlog",
			Help: "Extraction candidates and jobs waiting to be processed.",
		}),
		vectorBacklog: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "onemem_vector_index_backlog",
			Help: "Facts whose copy in the external vector index may be stale.",
		}),
		vectorAge: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "onemem_vector_index_oldest_seconds",
			Help: "How long the oldest of them has waited.",
		}),
		modelDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "onemem_model_request_duration_seconds",
			Help:    "Latency of a model call, by capability.",
			Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"capability"}),
		modelErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "onemem_model_errors_total",
			Help: "Failed model calls, by capability and degrade code.",
		}, []string{"capability", "code"}),
		modelTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "onemem_model_tokens_total",
			Help: "Tokens reported by the provider (chat only; embed and rerank report none).",
		}, []string{"capability", "direction"}),
		modelFallbacks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "onemem_model_heuristic_fallback_total",
			Help: "Times a model-backed step fell back to its heuristic, by use.",
		}, []string{"use"}),
		tracesDropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "onemem_recall_traces_dropped_total",
			Help: "Recall traces lost to a full queue or a failed write.",
		}),
	}
	m.reg.MustRegister(m.recallDuration, m.eventsIngested, m.cacheHits, m.extractBacklog, m.vectorBacklog, m.vectorAge,
		m.modelDuration, m.modelErrors, m.modelTokens, m.modelFallbacks, m.tracesDropped)
	return m
}

// Registry is the registry the /metrics handler serves.
func (m *Metrics) Registry() *prometheus.Registry {
	if m == nil {
		return nil
	}
	return m.reg
}

// closed returns v when it is in the allowed set, otherwise "other".
func closed(set map[string]bool, v string) string {
	if set[v] {
		return v
	}
	return "other"
}

// ObserveRecall records one recall.
func (m *Metrics) ObserveRecall(d time.Duration) {
	if m == nil {
		return
	}
	m.recallDuration.Observe(d.Seconds())
}

// EventsIngested adds n events with the given outcome.
func (m *Metrics) EventsIngested(result string, n int) {
	if m == nil || n <= 0 {
		return
	}
	m.eventsIngested.WithLabelValues(closed(ingestResults, result)).Add(float64(n))
}

// TracesDropped adds n recall traces that were not stored.
func (m *Metrics) TracesDropped(n int) {
	if m == nil || n <= 0 {
		return
	}
	m.tracesDropped.Add(float64(n))
}

// CacheHit records a hit on a cache layer ("c2".."c6").
func (m *Metrics) CacheHit(layer string) {
	if m == nil {
		return
	}
	m.cacheHits.WithLabelValues(closed(cacheLayers, layer)).Inc()
}

// SetExtractBacklog sets the current number of waiting extraction items.
func (m *Metrics) SetExtractBacklog(n int) {
	if m == nil {
		return
	}
	m.extractBacklog.Set(float64(n))
}

// SetVectorBacklog sets how far the external vector index is behind.
func (m *Metrics) SetVectorBacklog(waiting int64, oldest time.Duration) {
	if m == nil {
		return
	}
	m.vectorBacklog.Set(float64(waiting))
	m.vectorAge.Set(oldest.Seconds())
}

// HeuristicFallback counts a model-backed step that fell back to its heuristic.
func (m *Metrics) HeuristicFallback(use string) {
	if m == nil {
		return
	}
	m.modelFallbacks.WithLabelValues(closed(fallbackUses, use)).Inc()
}

// observeModel records one model call. code is empty on success.
func (m *Metrics) observeModel(capability string, d time.Duration, code string, failed bool) {
	c := closed(capabilities, capability)
	m.modelDuration.WithLabelValues(c).Observe(d.Seconds())
	if failed {
		m.modelErrors.WithLabelValues(c, closed(modelErrorCodes, code)).Inc()
	}
}

func (m *Metrics) addTokens(capability string, in, out int) {
	c := closed(capabilities, capability)
	if in > 0 {
		m.modelTokens.WithLabelValues(c, "input").Add(float64(in))
	}
	if out > 0 {
		m.modelTokens.WithLabelValues(c, "output").Add(float64(out))
	}
}
