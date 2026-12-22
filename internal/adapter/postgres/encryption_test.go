package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/platform/crypto"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

const (
	testTenant = "00000000-0000-0000-0000-000000000001"
	testUser   = "0190f3a2-7c4e-7b21-9d3a-5f6e7a8b9c02"
)

func TestEncryptionSealsEventExtra(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st := openTestStore(t, dsn)
	keyring, err := crypto.NewKeyring(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	st.EnableEncryption(keyring)

	scope := domain.Scope{TenantID: testTenant, UserID: testUser}
	ev := event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      testTenant,
		UserID:        testUser,
		AgentID:       "agent",
		SessionID:     uuid.Must(uuid.NewV7()).String(),
		Kind:          event.KindSessionStart,
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Extra:         map[string]json.RawMessage{"tool": json.RawMessage(`"shell"`), "output": json.RawMessage(`"s3cr3t-value"`)},
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{ev}, false); err != nil {
		t.Fatalf("append: %v", err)
	}

	var raw string
	if err := testpg.SQL(t, dsn).QueryRowContext(ctx, `SELECT extra::text FROM events WHERE id = $1`, ev.EventID).Scan(&raw); err != nil {
		t.Fatalf("read raw extra: %v", err)
	}
	if !strings.Contains(raw, crypto.Prefix) {
		t.Fatalf("extra column is not sealed: %q", raw)
	}
	if strings.Contains(raw, "s3cr3t-value") {
		t.Fatal("extra column leaks plaintext")
	}

	got, err := st.EventsBySession(ctx, scope, ev.SessionID)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("events = %d, want 1", len(got))
	}
	if string(got[0].Extra["output"]) != `"s3cr3t-value"` {
		t.Fatalf("extra did not round-trip: %#v", got[0].Extra)
	}
	if got[0].Content != nil {
		t.Fatalf("content changed: %v", got[0].Content)
	}
}

func TestEncryptionOffStoresPlaintext(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st := openTestStore(t, dsn)
	scope := domain.Scope{TenantID: testTenant, UserID: testUser}
	ev := event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      testTenant,
		UserID:        testUser,
		AgentID:       "agent",
		SessionID:     uuid.Must(uuid.NewV7()).String(),
		Kind:          event.KindSessionStart,
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Extra:         map[string]json.RawMessage{"output": json.RawMessage(`"visible"`)},
	}
	if _, err := st.AppendEvents(ctx, scope, []event.Event{ev}, false); err != nil {
		t.Fatalf("append: %v", err)
	}
	var raw string
	if err := testpg.SQL(t, dsn).QueryRowContext(ctx, `SELECT extra::text FROM events WHERE id = $1`, ev.EventID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, "visible") {
		t.Fatalf("plaintext extra expected, got %q", raw)
	}
}
