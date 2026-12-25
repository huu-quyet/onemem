package doctor

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/adapter/vectorindex"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// lateCopy is how old a queued change may be before it is worth a warning.
const lateCopy = 5 * time.Minute

// vectorCopyCheck compares the configured vector index with the one the database
// queues changes for. It reports nothing when neither names one.
func vectorCopyCheck(ctx context.Context, conn *pgx.Conn, dsn string, v config.VectorBackend) (Check, bool) {
	c := Check{Name: "vector-copy", Status: StatusWarn}
	var backend, collection string
	var ready bool
	var waiting int64
	var oldest float64
	err := conn.QueryRow(ctx, `SELECT backend, collection, ready FROM onemem.vector_index_state WHERE id = 'default'`).
		Scan(&backend, &collection, &ready)
	if err != nil {
		// The schema check already names a missing migration.
		c.Detail = "vector_index_state unreadable: " + err.Error()
		return c, v.External()
	}
	if !v.External() {
		c.Detail = fmt.Sprintf("ONEMEM_VECTOR_BACKEND is pgvector but the database still queues changes for %s; restart the server", backend)
		return c, backend != ""
	}
	idx, err := vectorindex.New(vectorindex.Options{Backend: v.Backend, URL: v.URL, APIKey: v.APIKey, SearchTimeout: v.Timeout})
	if err != nil {
		c.Status, c.Detail = StatusFail, err.Error()
		return c, true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	name := collection
	if name == "" {
		name = v.Prefix
	}
	exists, err := idx.Exists(ctx, name)
	switch {
	case err != nil:
		c.Status, c.Detail = StatusFail, err.Error()
		return c, true
	case backend != v.Backend:
		c.Detail = fmt.Sprintf("%s answers but has no copy yet; the server builds it when it starts", v.Backend)
		return c, true
	case !exists:
		c.Status, c.Detail = StatusFail, fmt.Sprintf("%s has no collection %s; a running server builds it again within minutes", v.Backend, collection)
		return c, true
	}
	if waiting, oldest, err = vectorQueue(ctx, dsn); err != nil {
		c.Detail = "cannot read the queue: " + err.Error()
		return c, true
	}
	c.Detail = fmt.Sprintf("%s %s ready=%t waiting=%d", backend, collection, ready, waiting)
	if ready && oldest < lateCopy.Seconds() {
		c.Status = StatusOK
	}
	return c, true
}

// vectorQueue asks as the server role. Row level security hides the queue from the
// read-only role, which may not run functions of the owner either.
func vectorQueue(ctx context.Context, dsn string) (waiting int64, oldest float64, err error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "SET ROLE onemem_app"); err != nil {
		return 0, 0, err
	}
	err = conn.QueryRow(ctx, `SELECT waiting, oldest_seconds FROM onemem.vector_queue()`).Scan(&waiting, &oldest)
	return waiting, oldest, err
}
