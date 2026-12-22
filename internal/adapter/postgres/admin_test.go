package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestRotateTokenOverlapAndAudit(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	admin, err := OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	slug := "rot-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	if _, err := admin.CreateTenant(ctx, slug, "Rotation"); err != nil {
		t.Fatal(err)
	}
	tenantID, err := st.TenantBySlug(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.CreateUser(ctx, slug, "alice", "Alice"); err != nil {
		t.Fatal(err)
	}
	_, oldPrefix, _, err := admin.CreateToken(ctx, slug, "alice", "ci", []string{"memory.read", "memory.write"}, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	token, newPrefix, id, oldExpires, err := admin.RotateToken(ctx, oldPrefix, 2*time.Hour, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "om_") || len(newPrefix) != 10 || id == "" {
		t.Fatalf("unexpected new token material: %q %q %q", token, newPrefix, id)
	}
	if newPrefix == oldPrefix {
		t.Fatal("rotation reused the old prefix")
	}
	if oldExpires == nil {
		t.Fatal("old token has no expiry after rotation")
	}
	window := time.Until(*oldExpires)
	if window < time.Hour || window > 3*time.Hour {
		t.Fatalf("old token window = %v, want about 2h", window)
	}

	oldTok, err := st.TokenByPrefix(ctx, oldPrefix)
	if err != nil {
		t.Fatalf("old prefix lookup: %v", err)
	}
	if oldTok.Revoked != nil {
		t.Fatal("old token was revoked during the overlap")
	}
	if oldTok.Expires == nil || oldTok.Expires.After(time.Now().Add(3*time.Hour)) {
		t.Fatalf("old token expiry = %v", oldTok.Expires)
	}
	newTok, err := st.TokenByPrefix(ctx, newPrefix)
	if err != nil {
		t.Fatalf("new prefix lookup: %v", err)
	}
	if newTok.Revoked != nil || newTok.UserID != oldTok.UserID {
		t.Fatalf("new token = %+v", newTok)
	}

	rows, err := admin.AuditChain(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.Action == "token.rotate" && r.TargetID == newPrefix {
			found = true
		}
	}
	if !found {
		t.Fatalf("no token.rotate audit row in %d rows", len(rows))
	}

	// A zero overlap revokes the old key immediately.
	if _, _, _, _, err := admin.RotateToken(ctx, newPrefix, 0, time.Hour); err != nil {
		t.Fatal(err)
	}
	revoked, err := st.TokenByPrefix(ctx, newPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if revoked.Revoked == nil {
		t.Fatal("zero overlap did not revoke the old token")
	}
	if _, _, _, _, err := admin.RotateToken(ctx, "om_missing0", time.Hour, time.Hour); err == nil {
		t.Fatal("rotating an unknown prefix succeeded")
	}
}
