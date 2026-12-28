package vectorindex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

type milvus struct{ client }

// strong makes a read see every write that was answered before it.
const strong = "Strong"

// do posts one request. Milvus answers a failure with HTTP 200 and a code.
func (m *milvus) do(ctx context.Context, timeout time.Duration, op, path string, in map[string]any, out any) error {
	header := http.Header{}
	if m.key != "" {
		header.Set("Authorization", "Bearer "+m.key)
	}
	status, raw, err := m.call(ctx, timeout, http.MethodPost, "/v2/vectordb"+path, header, in)
	if err != nil {
		return m.failed(op, err)
	}
	var envelope struct {
		Code    *int            `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil {
		return m.failed(op, fmt.Errorf("HTTP %d without a Milvus response", status))
	}
	if status/100 != 2 || *envelope.Code != 0 {
		return m.failed(op, fmt.Errorf("HTTP %d code %d %s", status, *envelope.Code, excerpt(envelope.Message)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return m.failed(op, fmt.Errorf("unexpected response: %w", err))
	}
	return nil
}

func (m *milvus) Exists(ctx context.Context, collection string) (bool, error) {
	var out struct {
		Has bool `json:"has"`
	}
	err := m.do(ctx, changeTimeout, "exists", "/collections/has", map[string]any{"collectionName": collection}, &out)
	return out.Has, err
}

func (m *milvus) Create(ctx context.Context, collection string, dim int) error {
	if err := m.Drop(ctx, collection); err != nil {
		return err
	}
	text := func(name string, size int, more ...string) map[string]any {
		f := map[string]any{"fieldName": name, "dataType": "VarChar", "elementTypeParams": map[string]any{"max_length": size}}
		for _, flag := range more {
			f[flag] = true
		}
		return f
	}
	// The index in the same request also loads the collection for searches.
	return m.do(ctx, changeTimeout, "create", "/collections/create", map[string]any{
		"collectionName": collection,
		"schema": map[string]any{"autoId": false, "enableDynamicField": false, "fields": []any{
			text("id", 36, "isPrimary"),
			text(ownerField, 73, "isPartitionKey"),
			map[string]any{"fieldName": "vector", "dataType": "FloatVector", "elementTypeParams": map[string]any{"dim": strconv.Itoa(dim)}},
		}},
		"indexParams": []any{map[string]any{
			"fieldName": "vector", "indexName": "vector", "metricType": "COSINE", "indexType": "HNSW",
			"params": map[string]any{"M": 16, "efConstruction": 128},
		}},
		"params": map[string]any{"partitionsNum": 64, "consistencyLevel": strong},
	}, nil)
}

func (m *milvus) Drop(ctx context.Context, collection string) error {
	return m.do(ctx, changeTimeout, "drop", "/collections/drop", map[string]any{"collectionName": collection}, nil)
}

func (m *milvus) Upsert(ctx context.Context, collection string, points []domain.VectorPoint) error {
	return inChunks(points, 128, func(part []domain.VectorPoint) error {
		data := make([]map[string]any, len(part))
		for i, p := range part {
			data[i] = map[string]any{"id": p.ID, ownerField: p.Owner, "vector": p.Vector}
		}
		return m.do(ctx, changeTimeout, "upsert", "/entities/upsert", map[string]any{"collectionName": collection, "data": data}, nil)
	})
}

func (m *milvus) Delete(ctx context.Context, collection string, ids []string) error {
	filter, err := idFilter(ids)
	if err != nil {
		return m.failed("delete", err)
	}
	return m.do(ctx, changeTimeout, "delete", "/entities/delete", map[string]any{"collectionName": collection, "filter": filter}, nil)
}

// idFilter writes ids into a filter expression. Only UUIDs may enter one: any
// other text could change what it means.
func idFilter(ids []string) (string, error) {
	quoted := make([]string, len(ids))
	for i, id := range ids {
		if !domain.IsUUID(id) {
			return "", fmt.Errorf("%q is not a fact id", id)
		}
		quoted[i] = strconv.Quote(id)
	}
	return "id in [" + strings.Join(quoted, ",") + "]", nil
}

type milvusRow struct {
	ID string `json:"id"`
}

func rowIDs(rows []milvusRow) []string {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}

func (m *milvus) Search(ctx context.Context, collection, owner string, vec []float32, limit int) ([]string, error) {
	tenant, user, _ := strings.Cut(owner, "/")
	if !domain.IsUUID(tenant) || !domain.IsUUID(user) {
		return nil, m.failed("search", fmt.Errorf("%q is not an owner", owner))
	}
	var out []milvusRow
	err := m.do(ctx, m.searchTimeout, "search", "/entities/search", map[string]any{
		"collectionName":   collection,
		"data":             [][]float32{vec},
		"annsField":        "vector",
		"filter":           ownerField + " == " + strconv.Quote(owner),
		"limit":            limit,
		"outputFields":     []string{"id"},
		"searchParams":     map[string]any{"params": map[string]any{"ef": max(limit, 200)}},
		"consistencyLevel": strong,
	}, &out)
	return rowIDs(out), err
}

func (m *milvus) Present(ctx context.Context, collection string, ids []string) ([]string, error) {
	filter, err := idFilter(ids)
	if err != nil {
		return nil, m.failed("lookup", err)
	}
	var out []milvusRow
	err = m.do(ctx, changeTimeout, "lookup", "/entities/query", map[string]any{
		"collectionName": collection, "filter": filter, "outputFields": []string{"id"}, "limit": max(len(ids), 1), "consistencyLevel": strong,
	}, &out)
	return rowIDs(out), err
}

func (m *milvus) Count(ctx context.Context, collection string) (int, error) {
	var out []struct {
		Count int `json:"count(*)"`
	}
	if err := m.do(ctx, changeTimeout, "count", "/entities/query", map[string]any{
		"collectionName": collection, "filter": "", "outputFields": []string{"count(*)"}, "consistencyLevel": strong,
	}, &out); err != nil {
		return 0, err
	}
	if len(out) != 1 {
		return 0, m.failed("count", fmt.Errorf("%d rows", len(out)))
	}
	return out[0].Count, nil
}
