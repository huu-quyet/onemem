package httpserver

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/usecase/export"
)

// handleExport streams everything the token's user owns: profile, facts, and
// every session with its events. The scope comes from the credential, never
// from the query string, so one user can never export another user's memory.
//
// The format query parameter picks the encoding: json (default) is one
// document, ndjson is one record per line, and markdown is a readable bundle.
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	var contentType, ext string
	switch format {
	case "json":
		contentType, ext = "application/json", "json"
	case "ndjson":
		contentType, ext = "application/x-ndjson", "ndjson"
	case "markdown":
		contentType, ext = "text/markdown; charset=utf-8", "md"
	default:
		writeError(w, r, http.StatusBadRequest, "invalid_request", `format must be "json", "ndjson", or "markdown"`)
		return
	}

	p, _ := auth.FromContext(r.Context())
	b, err := export.Collect(r.Context(), s.store, scopeOf(p))
	if err != nil {
		slog.Error("export failed", "request_id", requestIDFrom(r.Context()), "err", err)
		writeError(w, r, http.StatusInternalServerError, "internal", "export failed")
		return
	}

	s.audit(r, p, "memory.export", "user", p.UserID, map[string]any{"format": format})

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="`+exportFilename(b.GeneratedAt, ext)+`"`)

	var writeErr error
	switch format {
	case "ndjson":
		writeErr = export.WriteNDJSON(w, b)
	case "markdown":
		writeErr = export.WriteMarkdown(w, b)
	default:
		writeErr = export.WriteJSON(w, b)
	}
	if writeErr != nil && !errors.Is(writeErr, http.ErrHandlerTimeout) {
		// The status line is already sent, so the client sees a truncated
		// body; log it rather than pretending the export succeeded.
		slog.Error("export write failed", "request_id", requestIDFrom(r.Context()), "err", writeErr)
	}
}

// exportFilename is the attachment name for a bundle generated at t.
func exportFilename(t time.Time, ext string) string {
	return "onemem-export-" + t.UTC().Format("20060102T150405Z") + "." + ext
}
