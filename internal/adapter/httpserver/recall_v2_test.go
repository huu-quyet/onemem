package httpserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func seqPtr(v int64) *int64 { return &v }

func TestForgetLeavesNoTrace(t *testing.T) {
	ts, dbPath := newTestServerAt(t, cache.NewLRU(256), 0)
	const marker = "ZEBRA-QUARANTINE-778899"

	tenantID := auth.SeedTenantID
	userID := auth.SeedUserID
	sessionID := uuid.Must(uuid.NewV7()).String()
	hostID := "host-" + sessionID
	turnID := uuid.Must(uuid.NewV7()).String()

	content := marker + " stays in this session only"
	start := event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      tenantID, UserID: userID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(1),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindSessionStart,
		Session:    &event.Session{Source: "startup"},
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	}
	turn := event.Event{
		SchemaVersion: 1,
		EventID:       turnID,
		TenantID:      tenantID, UserID: userID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(2),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindTurn, Role: event.RoleUser,
		Content:    &content,
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	}
	payload, err := json.Marshal(map[string]any{"events": []event.Event{start, turn}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(ts.URL+"/v1/events", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("append events: %d %s", resp.StatusCode, b)
	}

	// A fact and a candidate cite the forgotten turn; both must be purged.
	db := testpg.SQL(t, dbPath)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO memory_facts (id, tenant_id, user_id, agent_id, scope, kind, statement, confidence, valid_from, source_event_ids, created_at, updated_at)
		VALUES ($1,$2,$3,$4,'user','fact',$5,0.9,$6,$7,$8,$9)`,
		uuid.Must(uuid.NewV7()).String(), tenantID, userID, "claude-code", marker+" fact", now,
		`{`+turnID+`}`, now, now); err != nil {
		t.Fatalf("seed fact: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO memory_candidates (id, tenant_id, user_id, session_id, source_event_ids, proposed_kind, payload, confidence, dedupe_key, status, created_at)
		VALUES ($1,$2,$3,$4,$5,'fact',$6,0.5,$7,'pending',$8)`,
		uuid.Must(uuid.NewV7()).String(), tenantID, userID, sessionID, `{`+turnID+`}`,
		`{"statement":"`+marker+` candidate"}`, "dedupe-"+marker, now); err != nil {
		t.Fatalf("seed candidate: %v", err)
	}

	// One successful recall proves the marker is reachable before forget, and
	// fills the C3 entry that must be invalidated afterwards.
	before := recallMarker(t, ts, marker)
	if !containsMarker(before, marker) {
		t.Fatalf("recall before forget did not return the marker: %v", before)
	}

	resp, err = http.Post(ts.URL+"/v1/forget", "application/json",
		strings.NewReader(`{"selector":{"session_id":"`+sessionID+`"}}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("forget: %d", resp.StatusCode)
	}

	if hits := scanForMarker(t, dbPath, marker); len(hits) > 0 {
		t.Fatalf("marker survives forget in %v", hits)
	}
	if after := recallMarker(t, ts, marker); containsMarker(after, marker) {
		t.Fatalf("recall after forget still returns the marker: %v", after)
	}
}

func recallMarker(t *testing.T, ts *httptest.Server, marker string) []string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"query": marker, "budget_tokens": 4000, "include_context": true,
	})
	resp, err := http.Post(ts.URL+"/v1/recall", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Items   []map[string]any `json:"items"`
		Context struct {
			Rendered string `json:"rendered"`
		} `json:"context"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	texts := []string{out.Context.Rendered}
	for _, it := range out.Items {
		if s, ok := it["content"].(string); ok {
			texts = append(texts, s)
		}
	}
	return texts
}

// TestRecallCacheMissesAfterNote pins the C3 epoch contract: a recall may be
// served from cache only while epoch_hot is unchanged, and writing a note
// bumps the epoch in the same transaction as the fact.
func TestRecallCacheMissesAfterNote(t *testing.T) {
	ts, _ := newTestServerAt(t, cache.NewLRU(256), 0)

	tenantID := auth.SeedTenantID
	userID := auth.SeedUserID
	sessionID := uuid.Must(uuid.NewV7()).String()
	hostID := "host-" + sessionID
	base := "CACHE-EPOCH-BASE-4455"

	start := event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      tenantID, UserID: userID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(1),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindSessionStart,
		Session:    &event.Session{Source: "startup"},
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	}
	turn := event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      tenantID, UserID: userID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(2),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindTurn, Role: event.RoleUser,
		Content:    &base,
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	}
	postEvents(t, ts, start, turn)

	if got := recallC3(t, ts, base); got != "miss" {
		t.Fatalf("first recall cache = %q, want miss", got)
	}
	if got := recallC3(t, ts, base); got != "hit" {
		t.Fatalf("second recall cache = %q, want hit", got)
	}

	note := base + " fresh note"
	postEvents(t, ts, event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      tenantID, UserID: userID, AgentID: "claude-code",
		SessionID: sessionID, BranchID: uuid.Nil.String(), Seq: seqPtr(3),
		Ts: time.Now().UTC().Format(time.RFC3339Nano), Kind: event.KindNote,
		Content:    &note,
		Note:       &event.Note{Tags: []string{"cache"}},
		Provenance: event.Provenance{Adapter: "claude-code/hook", AdapterVersion: "1.0.0", HostSessionID: hostID},
	})

	if got := recallC3(t, ts, base); got != "miss" {
		t.Fatalf("recall after note cache = %q, want miss", got)
	}
}

func postEvents(t *testing.T, ts *httptest.Server, events ...event.Event) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(ts.URL+"/v1/events", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("append events: %d %s", resp.StatusCode, b)
	}
}

func recallC3(t *testing.T, ts *httptest.Server, query string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"query": query, "budget_tokens": 4000})
	resp, err := http.Post(ts.URL+"/v1/recall", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Cache struct {
			C3 string `json:"c3"`
		} `json:"cache"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Cache.C3
}

func containsMarker(texts []string, marker string) bool {
	for _, s := range texts {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// scanForMarker walks every table and text column looking for the marker. It is
// deliberately schema-agnostic: a new derived table must not silently escape
// the forget contract.
func scanForMarker(t *testing.T, dbPath, marker string) []string {
	t.Helper()
	db := testpg.SQL(t, dbPath)
	rows, err := db.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema = 'onemem' AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()

	var hits []string
	for _, table := range tables {
		cols := tableColumns(t, db, table)
		if len(cols) == 0 {
			continue
		}
		where := make([]string, 0, len(cols))
		for _, col := range cols {
			where = append(where, col+"::text LIKE $1")
		}
		var n int
		q := `SELECT count(*) FROM onemem."` + table + `" WHERE ` + strings.Join(where, " OR ")
		if err := db.QueryRow(q, "%"+marker+"%").Scan(&n); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		if n > 0 {
			hits = append(hits, table)
		}
	}
	return hits
}

func tableColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	// Every column is compared as text, so jsonb, arrays and tsvector count too.
	rows, err := db.Query(`SELECT column_name FROM information_schema.columns
		WHERE table_schema = 'onemem' AND table_name = $1`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, `"`+name+`"`)
	}
	return cols
}
