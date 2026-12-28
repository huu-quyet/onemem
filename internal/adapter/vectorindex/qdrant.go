package vectorindex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

type qdrant struct{ client }

// ownerField is the partition key of a point in both products.
const ownerField = "owner"

func (q *qdrant) do(ctx context.Context, timeout time.Duration, op, method, path string, in, out any) (int, error) {
	header := http.Header{}
	if q.key != "" {
		header.Set("Api-Key", q.key)
	}
	status, raw, err := q.call(ctx, timeout, method, path, header, in)
	if err != nil {
		return status, q.failed(op, err)
	}
	if status/100 != 2 {
		var e struct {
			Status struct {
				Error string `json:"error"`
			} `json:"status"`
		}
		_ = json.Unmarshal(raw, &e)
		return status, q.failed(op, fmt.Errorf("HTTP %d %s", status, excerpt(e.Status.Error)))
	}
	if out == nil {
		return status, nil
	}
	if err := json.Unmarshal(raw, &struct {
		Result any `json:"result"`
	}{out}); err != nil {
		return status, q.failed(op, fmt.Errorf("unexpected response: %w", err))
	}
	return status, nil
}

func (q *qdrant) Exists(ctx context.Context, collection string) (bool, error) {
	var out struct {
		Exists bool `json:"exists"`
	}
	_, err := q.do(ctx, changeTimeout, "exists", http.MethodGet, "/collections/"+segment(collection)+"/exists", nil, &out)
	return out.Exists, err
}

func (q *qdrant) Create(ctx context.Context, collection string, dim int) error {
	if err := q.Drop(ctx, collection); err != nil {
		return err
	}
	path := "/collections/" + segment(collection)
	// Every search names one owner, so only the graphs inside an owner are built.
	if _, err := q.do(ctx, changeTimeout, "create", http.MethodPut, path, map[string]any{
		"vectors":     map[string]any{"size": dim, "distance": "Cosine"},
		"hnsw_config": map[string]any{"m": 0, "payload_m": 16},
	}, nil); err != nil {
		return err
	}
	_, err := q.do(ctx, changeTimeout, "create index", http.MethodPut, path+"/index?wait=true", map[string]any{
		"field_name": ownerField, "field_schema": map[string]any{"type": "keyword", "is_tenant": true},
	}, nil)
	return err
}

func (q *qdrant) Drop(ctx context.Context, collection string) error {
	_, err := q.do(ctx, changeTimeout, "drop", http.MethodDelete, "/collections/"+segment(collection), nil, nil)
	return err
}

func (q *qdrant) Upsert(ctx context.Context, collection string, points []domain.VectorPoint) error {
	return inChunks(points, 128, func(part []domain.VectorPoint) error {
		list := make([]map[string]any, len(part))
		for i, p := range part {
			list[i] = map[string]any{"id": p.ID, "vector": p.Vector, "payload": map[string]any{ownerField: p.Owner}}
		}
		return q.change(ctx, "upsert", http.MethodPut, collection, "/points?wait=true", map[string]any{"points": list})
	})
}

func (q *qdrant) Delete(ctx context.Context, collection string, ids []string) error {
	return q.change(ctx, "delete", http.MethodPost, collection, "/points/delete?wait=true", map[string]any{"points": ids})
}

// change waits until the change is applied. "acknowledged" would only mean that
// it is in the log.
func (q *qdrant) change(ctx context.Context, op, method, collection, path string, in any) error {
	var out struct {
		Status string `json:"status"`
	}
	if _, err := q.do(ctx, changeTimeout, op, method, "/collections/"+segment(collection)+path, in, &out); err != nil {
		return err
	}
	if out.Status != "completed" {
		return q.failed(op, fmt.Errorf("status %q", excerpt(out.Status)))
	}
	return nil
}

type qdrantPoint struct {
	ID string `json:"id"`
}

func pointIDs(points []qdrantPoint) []string {
	ids := make([]string, len(points))
	for i, p := range points {
		ids[i] = p.ID
	}
	return ids
}

func (q *qdrant) Search(ctx context.Context, collection, owner string, vec []float32, limit int) ([]string, error) {
	var out struct {
		Points []qdrantPoint `json:"points"`
	}
	_, err := q.do(ctx, q.searchTimeout, "search", http.MethodPost, "/collections/"+segment(collection)+"/points/query", map[string]any{
		"query":        vec,
		"filter":       map[string]any{"must": []any{map[string]any{"key": ownerField, "match": map[string]any{"value": owner}}}},
		"params":       map[string]any{"hnsw_ef": max(limit, 200)},
		"limit":        limit,
		"with_payload": false,
	}, &out)
	return pointIDs(out.Points), err
}

func (q *qdrant) Present(ctx context.Context, collection string, ids []string) ([]string, error) {
	var out []qdrantPoint
	_, err := q.do(ctx, changeTimeout, "lookup", http.MethodPost, "/collections/"+segment(collection)+"/points",
		map[string]any{"ids": ids, "with_payload": false, "with_vector": false}, &out)
	return pointIDs(out), err
}

func (q *qdrant) Count(ctx context.Context, collection string) (int, error) {
	var out struct {
		Count int `json:"count"`
	}
	_, err := q.do(ctx, changeTimeout, "count", http.MethodPost, "/collections/"+segment(collection)+"/points/count", map[string]any{"exact": true}, &out)
	return out.Count, err
}
