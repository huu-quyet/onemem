package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

func TestIdentityResolvers(t *testing.T) {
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

	slug := "acme-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	if _, err := admin.CreateTenant(ctx, slug, "Acme"); err != nil {
		t.Fatal(err)
	}
	tenantID, err := st.TenantBySlug(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.CreateUser(ctx, slug, "alice", "Alice"); err != nil {
		t.Fatal(err)
	}
	userID, err := st.UserByExternalRef(ctx, tenantID, "alice")
	if err != nil {
		t.Fatal(err)
	}

	// JIT creates the chain once and is idempotent afterwards.
	issuer := "https://issuer.test"
	ext := "ext-" + slug
	jitTenant, jitUser, err := st.JIT(ctx, issuer, ext, "subject-1")
	if err != nil {
		t.Fatal(err)
	}
	if jitTenant == "" || jitUser == "" {
		t.Fatal("jit returned empty ids")
	}
	link, err := st.Links(ctx, issuer, ext, "subject-1")
	if err != nil {
		t.Fatal(err)
	}
	if link.TenantID != jitTenant || link.UserID != jitUser || link.TenantDisabled || link.UserDisabled {
		t.Fatalf("link = %+v", link)
	}
	againTenant, againUser, err := st.JIT(ctx, issuer, ext, "subject-1")
	if err != nil {
		t.Fatal(err)
	}
	if againTenant != jitTenant || againUser != jitUser {
		t.Fatalf("jit not idempotent: %s/%s vs %s/%s", againTenant, againUser, jitTenant, jitUser)
	}

	// Tokens: create, resolve by prefix, hash comparison, revoke.
	token, prefix, _, err := admin.CreateToken(ctx, slug, "alice", "ci", []string{"memory.read"}, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := st.TokenByPrefix(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(token))
	if string(sum[:]) != string(tok.Hash) {
		t.Fatal("stored hash does not match token")
	}
	if len(tok.Scopes) != 1 || tok.Scopes[0] != "memory.read" {
		t.Fatalf("scopes = %v", tok.Scopes)
	}
	if err := st.TouchToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	if err := admin.RevokeToken(ctx, prefix); err != nil {
		t.Fatal(err)
	}
	tok, err = st.TokenByPrefix(ctx, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Revoked == nil {
		t.Fatal("token not revoked")
	}

	// Disabled users are hidden from embedded resolution but flagged on links.
	if err := admin.DisableUser(ctx, slug, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserByExternalRef(ctx, tenantID, "alice"); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("disabled user resolved: %v", err)
	}
	if _, err := st.TenantBySlug(ctx, slug); err != nil {
		t.Fatalf("tenant lookup: %v", err)
	}
	// Disable the tenant too; the disabled tenant must not resolve.
	if _, err := admin.CreateUser(ctx, slug, "bob", "Bob"); err != nil {
		t.Fatal(err)
	}
	if err := admin.DisableTenant(ctx, slug); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TenantBySlug(ctx, slug); !errors.Is(err, identity.ErrNotFound) {
		t.Fatalf("disabled tenant resolved: %v", err)
	}

	if tenantID == "" || userID == "" {
		t.Fatal(fmt.Errorf("empty seed ids"))
	}
}
