package tracing

import (
	"net/http"

	"go.opentelemetry.io/otel/codes"
)

// statusRecorder captures the status code written by the wrapped handler.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Middleware opens one server span per request. The span name and route
// attribute use the matched mux pattern (for example "POST /v1/recall"), never
// the raw path, so ids in the URL cannot become high-cardinality span names.
// requestID returns the request id already assigned to the request, or "".
func Middleware(requestID func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, span := Start(r.Context(), "http.request")
			defer span.End()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			inner := r.WithContext(ctx)
			next.ServeHTTP(rec, inner)

			// The mux records the matched pattern on the request it served.
			route := inner.Pattern
			if route == "" {
				route = "unmatched"
			}
			span.SetName(route)
			SetAttributes(span, Str(KeyRoute, route), Int(KeyStatus, rec.status))
			if requestID != nil {
				SetAttributes(span, Str(KeyRequestID, requestID(r)))
			}
			if rec.status >= 500 {
				span.SetStatus(codes.Error, "server error")
			}
		})
	}
}
