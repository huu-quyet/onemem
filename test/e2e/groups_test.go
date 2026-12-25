package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/testkit/testpg"
)

// TestServiceAssertsGroups sends the groups of a user next to the user. Only a
// service that may act for users is believed, and only inside its own tenant.
func TestServiceAssertsGroups(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.DSN(t)
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	ka, err := auth.NewAPIKey(st)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, config.Config{AuthMode: config.ModeHubManaged, DBURL: dsn, DataDir: t.TempDir()}, st, ka, "")

	token := func(slug, ref, kind string, scopes ...string) string {
		if _, err := admin.CreateUserKind(ctx, slug, ref, ref, kind); err != nil {
			t.Fatal(err)
		}
		tok, _, _, err := admin.CreateToken(ctx, slug, ref, "test", scopes, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	for _, slug := range []string{"acme", "globex"} {
		if _, err := admin.CreateTenant(ctx, slug, slug); err != nil {
			t.Fatal(err)
		}
	}
	all := []string{"memory.read", "memory.write", "memory.curate", "memory.share", "memory.delegate"}
	service, foreign := token("acme", "backend", "service", all...), token("globex", "backend", "service", all...)
	person := token("acme", "alice", "user", all...)
	plain := token("acme", "plain", "service", "memory.read", "memory.curate", "memory.share")

	do := func(tok, method, path, body string, headers http.Header) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, h.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = headers.Clone()
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(raw)
	}
	acting := func(user string, groups ...string) http.Header {
		out := http.Header{"X-Onemem-User": {user}}
		if len(groups) > 0 {
			out["X-Onemem-Groups"] = groups
		}
		return out
	}

	const skill = `{"name":"deploy","owner":"group","owner_group":"/1/ORG1","description":"d","when_to_use":"w","content":"c"}`
	status, body := do(service, http.MethodPost, "/v1/skills", skill, acting("7", "/1/ORG1 /1/ORG1/TEAM"))
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, body)
	}
	var created struct {
		Skill struct{ ID string }
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || created.Skill.ID == "" {
		t.Fatalf("created %s, %v", body, err)
	}
	// Neither the body nor the query can name a group for the caller.
	if status, _ := do(service, http.MethodPost, "/v1/skills", strings.Replace(skill, "{", `{"groups":["/1/ORG1"],`, 1), acting("8")); status == http.StatusCreated {
		t.Error("a group in the body was believed")
	}

	read := "/v1/skills/" + created.Skill.ID
	many := strings.Repeat("g ", 33)
	for name, tc := range map[string]struct {
		token   string
		headers http.Header
		status  int
	}{
		"another member":                {service, acting("8", "/1/ORG1"), http.StatusOK},
		"no group":                      {service, acting("8"), http.StatusNotFound},
		"another group":                 {service, acting("8", "/1/ORG2"), http.StatusNotFound},
		"empty header":                  {service, acting("8", ""), http.StatusNotFound},
		"another tenant":                {foreign, acting("7", "/1/ORG1"), http.StatusNotFound},
		"in the query":                  {service, acting("8"), http.StatusNotFound},
		"without a user":                {service, http.Header{"X-Onemem-Groups": {"/1/ORG1"}}, http.StatusBadRequest},
		"two headers":                   {service, acting("8", "/1/ORG1", "/2"), http.StatusBadRequest},
		"too many":                      {service, acting("8", many), http.StatusBadRequest},
		"not ASCII":                     {service, acting("8", "nhóm"), http.StatusBadRequest},
		"a person":                      {person, acting("8", "/1/ORG1"), http.StatusForbidden},
		"a person for themselves":       {person, http.Header{"X-Onemem-Groups": {"/1/ORG1"}}, http.StatusBadRequest},
		"without the scope":             {plain, acting("8", "/1/ORG1"), http.StatusForbidden},
		"without the scope and no user": {plain, http.Header{"X-Onemem-Groups": {"/1/ORG1"}}, http.StatusForbidden},
	} {
		path := read
		if name == "in the query" {
			path += "?groups=/1/ORG1&owner_group=/1/ORG1"
		}
		if status, body := do(tc.token, http.MethodGet, path, "", tc.headers); status != tc.status {
			t.Errorf("%s = %d %s, want %d", name, status, body, tc.status)
		}
	}
}
