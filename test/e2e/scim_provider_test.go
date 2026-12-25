package e2e

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestSCIMAsProvidersUseIt covers what Entra ID and Okta send, and a person who
// logged in before SCIM knew them.
func TestSCIMAsProvidersUseIt(t *testing.T) {
	dsn, ctx := testpg.DSN(t), context.Background()
	const slug, iss, tok = "scim-idp", "https://idp.scim.test", "scim-test-token"
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if err := admin.ImportTenant(ctx, "0192a000-0000-7000-8000-0000000000ca", slug, "S", "0192a000-0000-7000-8000-0000000000cb", "owner", iss, slug); err != nil {
		t.Fatal(err)
	}
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	a, err := auth.Embedded(ctx, st, slug, "owner")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, config.Config{AuthMode: config.ModeFederated, DBURL: dsn, DataDir: t.TempDir(), ScimToken: tok, ScimTenant: slug, ScimIssuer: iss}, st, a, tok)
	do := func(want int, method, path string, body any) map[string]any {
		t.Helper()
		status, raw := h.do(method, path, body)
		if status != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, status, raw, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(raw, &out)
		return out
	}
	const users = "/scim/v2/Users"

	_, jit, err := st.JIT(ctx, iss, slug, "alice")
	if err != nil {
		t.Fatal(err)
	}
	u := do(201, "POST", users, map[string]any{"externalId": "alice", "userName": "alice@x"})
	if u["id"] != jit || u["externalId"] != "alice" {
		t.Fatalf("SCIM made a second user: %v, login uses %s", u, jit)
	}
	do(204, "DELETE", users+"/"+jit, nil)
	if l, err := st.Links(ctx, iss, slug, "alice"); err != nil || !l.UserDisabled {
		t.Fatalf("a removed person can still log in: %+v, %v", l, err)
	}
	if u = do(200, "PUT", users+"/"+jit, map[string]any{"externalId": "alice", "userName": "alice@y"}); u["active"] != false {
		t.Error("a PUT without active re-enabled the user")
	}

	bob := do(201, "POST", users, map[string]any{"externalId": "bob", "userName": "Bob@x"})["id"].(string)
	do(409, "POST", users, map[string]any{"externalId": "bob", "userName": "bob@x"})
	patch := func(op map[string]any) any {
		t.Helper()
		return do(200, "PATCH", users+"/"+bob, map[string]any{"Operations": []any{op}})["active"]
	}
	if patch(map[string]any{"op": "replace", "value": map[string]any{"active": false}}) != false {
		t.Error("a PATCH without path did not disable")
	}
	if patch(map[string]any{"op": "Replace", "path": "active", "value": "True"}) != true {
		t.Error("a string boolean was not read")
	}
	if got := do(200, "GET", users+"?filter=userName%20eq%20%22bob@x%22", nil); got["totalResults"] != 1.0 {
		t.Errorf("filter by userName: %v", got)
	}
	if got := do(200, "GET", users+"?filter=externalId%20eq%20%22alice%22", nil); got["totalResults"] != 1.0 {
		t.Errorf("filter by externalId: %v", got)
	}
	do(400, "GET", users+"?filter=active%20eq%20true", nil)
	do(404, "GET", users+"/not-a-uuid", nil)
}
