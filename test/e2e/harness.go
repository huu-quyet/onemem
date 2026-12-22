package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/cache"
	"github.com/huu-quyet/onemem/internal/adapter/httpserver"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

type harness struct {
	t      *testing.T
	srv    *httptest.Server
	st     *postgres.Store
	pol    policy.Policy
	token  string
	tenant string
	user   string
}

func newHarness(t *testing.T, cfg config.Config, st *postgres.Store, a auth.Authenticator, token string) *harness {
	t.Helper()
	return newHarnessWithCache(t, cfg, st, a, token, nil)
}

// newHarnessWithCache is newHarness with an explicit cache driver, so a test can
// exercise the C3 hit path instead of the cache-less server the other tests use.
func newHarnessWithCache(t *testing.T, cfg config.Config, st *postgres.Store, a auth.Authenticator, token string, c cache.Cache) *harness {
	t.Helper()
	if cfg.MaxBodyBytes == 0 {
		cfg.MaxBodyBytes = 8 << 20
	}
	pol := policy.Default()
	pv, err := policy.Version(pol)
	if err != nil {
		t.Fatalf("policy version: %v", err)
	}
	srv := httpserver.New(cfg, st, pol, pv, a, "test")
	if c != nil {
		srv = srv.WithCache(c)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &harness{t: t, srv: ts, st: st, pol: pol, token: token}
}

func (h *harness) do(method, path string, body any) (int, []byte) {
	return h.doWith(method, path, body, false)
}

// doReplay sends a request in replay mode, which skips the 24h timestamp skew
// check so recorded fixtures stay replayable as the wall clock moves on.
func (h *harness) doReplay(method, path string, body any) (int, []byte) {
	return h.doWith(method, path, body, true)
}

func (h *harness) doWith(method, path string, body any, replay bool) (int, []byte) {
	h.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, h.srv.URL+path, rdr)
	if err != nil {
		h.t.Fatalf("request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.token != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	if replay {
		req.Header.Set("X-OneMem-Replay", "true")
	}
	res, err := h.srv.Client().Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, raw
}

func (h *harness) postEvents(evs ...event.Event) (int, receipt) {
	h.t.Helper()
	status, body := h.do(http.MethodPost, "/v1/events", map[string]any{"events": evs})
	var r receipt
	_ = json.Unmarshal(body, &r)
	if status != 200 {
		h.t.Logf("events %d: %s", status, body)
	}
	return status, r
}

func (h *harness) postEventsRaw(evs [][]byte) (int, receipt) {
	h.t.Helper()
	raw := make([]json.RawMessage, len(evs))
	for i, b := range evs {
		raw[i] = json.RawMessage(b)
	}
	status, body := h.doReplay(http.MethodPost, "/v1/events", map[string]any{"events": raw})
	var r receipt
	_ = json.Unmarshal(body, &r)
	if status != 200 {
		h.t.Logf("events %d: %s", status, body)
	}
	return status, r
}

func fixturesDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for i := 0; i < 6; i++ {
		candidate := filepath.Join(dir, "docs", "fixtures")
		if _, err := os.Stat(filepath.Join(candidate, "event-session-start.json")); err == nil {
			return candidate
		}
		dir = filepath.Dir(dir)
	}
	t.Fatalf("docs/fixtures not found")
	return ""
}

func (h *harness) recall(query string) (int, recallResponse) {
	h.t.Helper()
	status, body := h.do(http.MethodPost, "/v1/recall", map[string]any{
		"query": query, "budget_tokens": 4000, "include_context": true,
	})
	var r recallResponse
	if err := json.Unmarshal(body, &r); err != nil {
		h.t.Fatalf("recall decode: %v (%s)", err, body)
	}
	return status, r
}

type receipt struct {
	Accepted []struct {
		EventID string `json:"event_id"`
		Seq     int64  `json:"seq"`
	} `json:"accepted"`
	Duplicates []struct {
		EventID string `json:"event_id"`
		Seq     int64  `json:"seq"`
	} `json:"duplicates"`
	Rejected []struct {
		Index   int    `json:"index"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"rejected"`
}

type recallResponse struct {
	Items []struct {
		ID         string  `json:"id"`
		Kind       string  `json:"kind"`
		Content    string  `json:"content"`
		Score      float64 `json:"score"`
		Confidence float64 `json:"confidence"`
		Provenance struct {
			EventIDs []string `json:"event_ids"`
		} `json:"provenance"`
	} `json:"items"`
	Context struct {
		Rendered string `json:"rendered"`
		Blocks   []struct {
			ID     string `json:"id"`
			Tokens int    `json:"tokens"`
		} `json:"blocks"`
	} `json:"context"`
	Cache struct {
		C3 string `json:"c3"`
	} `json:"cache"`
	Degraded []string `json:"degraded"`
}

type session struct {
	tenant, user, agent, id string
	lastSeq                 int64
}

func newSession(tenant, user, agent string) session {
	return session{tenant: tenant, user: user, agent: agent, id: uuid.Must(uuid.NewV7()).String()}
}

func (s session) event(kind event.Kind, opts ...func(*event.Event)) event.Event {
	ev := event.Event{
		SchemaVersion: 1,
		EventID:       uuid.Must(uuid.NewV7()).String(),
		TenantID:      s.tenant,
		UserID:        s.user,
		AgentID:       s.agent,
		SessionID:     s.id,
		Ts:            time.Now().UTC().Format(time.RFC3339Nano),
		Kind:          kind,
		Provenance:    event.Provenance{Adapter: "e2e/test", AdapterVersion: "0.0.1"},
	}
	for _, o := range opts {
		o(&ev)
	}
	return ev
}

func startEvent(s session, source string) event.Event {
	return s.event(event.KindSessionStart, func(e *event.Event) {
		src := event.SessionSource(source)
		e.Session = &event.Session{Source: src}
	})
}

func turnEvent(s session, role event.Role, content string) event.Event {
	return s.event(event.KindTurn, func(e *event.Event) {
		e.Role = role
		e.Content = &content
	})
}

func noteEvent(s session, content string) event.Event {
	return s.event(event.KindNote, func(e *event.Event) {
		e.Content = &content
	})
}

func mustStatus(t *testing.T, got, want int, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: status %d, want %d", what, got, want)
	}
}

func mustAccepted(t *testing.T, r receipt, n int) {
	t.Helper()
	if len(r.Accepted) != n || len(r.Rejected) != 0 {
		t.Fatalf("accepted %d rejected %v, want %d", len(r.Accepted), r.Rejected, n)
	}
}

func ptrInt(v int64) *int64 { return &v }
