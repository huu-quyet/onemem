package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/httpserver"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/adapter/postgres/migrate"
	"github.com/huu-quyet/onemem/internal/app"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/embedding"
	"github.com/huu-quyet/onemem/internal/usecase/recall"
	"github.com/huu-quyet/onemem/internal/usecase/vectorsync"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
	"github.com/jackc/pgx/v5"
)

const (
	// evalTopK is the request top_k and the policy ceiling, so M1 is a true
	// Recall@10 even though the shipped default policy caps top_k at 8.
	evalTopK = 10
	// evalBudgetTokens is the recall budget a host would reserve for memory.
	evalBudgetTokens = 4000
	batchSize        = 100
	// evalAgentID is the agent every harness event and job is recorded under.
	evalAgentID = "memeval"
)

type options struct {
	DSN           string
	Seed          int64
	Repeats       int
	WorkDir       string
	Keep          bool
	LexicalBase   bool
	Policy        policy.Policy
	PolicyVersion string
	DataDir       string
	// Models holds the optional capabilities; nil fields are not used.
	Models evalModels
	// Extract runs the extraction pipeline after ingest and skips note
	// events, so every fact the run recalls was written by the extractor.
	Extract bool
	// ExtractAccept is the auto-accept confidence floor for -extract.
	ExtractAccept float64
	// Info is the model description copied into the report.
	Info modelsInfo
}

type runGroup struct {
	key       string
	instances []loaders.Instance
	sessions  []loaders.Session
}

type hub struct {
	baseURL string
	client  *http.Client
	close   func(context.Context) error
	backend string
	cleanup string
	st      *postgres.Store
	// realDates sends sessions with their dataset dates through the import mode.
	realDates bool
	// maskedTurns counts dataset texts whose credential-shaped strings were
	// masked before ingest (see maskCredentials).
	maskedTurns int
}

type runner struct {
	ds    *Dataset
	opt   options
	judge Judge
}

func (r *runner) groups() []runGroup {
	index := map[string]int{}
	var groups []runGroup
	for _, inst := range r.ds.Instances {
		key := inst.ID
		if inst.Haystack != "" {
			key = inst.Haystack
		}
		position, ok := index[key]
		if !ok {
			position = len(groups)
			index[key] = position
			groups = append(groups, runGroup{key: key, sessions: r.ds.Sessions(inst)})
		}
		groups[position].instances = append(groups[position].instances, inst)
	}
	return groups
}

// runOnce executes one full pass. Every group (one conversation or one
// LongMemEval instance) gets its own backend database, so runs cannot leak
// state into each other.
func (r *runner) runOnce(ctx context.Context, run int) (runResult, error) {
	var results []instanceResult
	var extraction extractionStats
	var embedded embedCounts
	masked := 0
	start := time.Now()
	// A model reads the day of every turn: the extractor in its prompt, the judge
	// in the rendered context. A cassette is keyed on those requests, so the days
	// come from the dataset and not from the day of the run.
	dated := r.opt.Models.Chatter != nil
	if dated {
		if n := dateSessions(r.ds); n > 0 {
			r.ds.Limitations = append(r.ds.Limitations, fmt.Sprintf(
				"%d sessions have no date in the dataset; they were dated one day apart in dataset order.", n))
		}
	}
	for _, group := range r.groups() {
		if err := ctx.Err(); err != nil {
			return runResult{}, err
		}
		if len(group.sessions) == 0 {
			return runResult{}, fmt.Errorf("group %q has no sessions", group.key)
		}
		h, err := r.startHub(ctx, group.key, run)
		if err != nil {
			return runResult{}, err
		}
		h.realDates = dated
		eventSession := map[string]string{}
		if err := ingestGroup(ctx, h, group, eventSession, !r.opt.Extract); err != nil {
			_ = h.close(ctx)
			return runResult{}, err
		}
		masked += h.maskedTurns
		if r.opt.Extract {
			stats, err := r.extractGroup(ctx, h, group)
			if err != nil {
				_ = h.close(ctx)
				return runResult{}, fmt.Errorf("extract %q: %w", group.key, err)
			}
			extraction.add(stats)
		}
		if catalog := r.ds.registryCatalog(); !catalog.empty() {
			if err := seedRegistry(ctx, h, catalog); err != nil {
				_ = h.close(ctx)
				return runResult{}, fmt.Errorf("seed registry for %q: %w", group.key, err)
			}
		}
		if r.opt.Models.Embedder != nil {
			res, err := r.embedGroup(ctx, h)
			if err != nil {
				_ = h.close(ctx)
				return runResult{}, fmt.Errorf("embed %q: %w", group.key, err)
			}
			embedded.Embedded += res.Embedded
			embedded.Failed += res.Failed
		}
		for _, inst := range group.instances {
			result, err := r.measure(ctx, h, inst, group.key, group.sessions, eventSession)
			if err != nil {
				_ = h.close(ctx)
				return runResult{}, fmt.Errorf("instance %s: %w", inst.ID, err)
			}
			results = append(results, result)
		}
		if err := h.close(ctx); err != nil {
			return runResult{}, fmt.Errorf("close hub for %q: %w", group.key, err)
		}
	}
	rr := buildRun(run, results)
	rr.IngestMS = float64(time.Since(start).Milliseconds())
	rr.MaskedTurns = masked
	if r.opt.Extract {
		rr.Extraction = &extraction
	}
	if r.opt.Models.Embedder != nil {
		rr.Embedded = &embedded
	}
	return rr, nil
}

// extractGroup runs extraction over every session of the group in dataset
// order.
func (r *runner) extractGroup(ctx context.Context, h *hub, group runGroup) (extractionStats, error) {
	ex, err := newExtractor(h.st, r.opt.Models.Chatter, r.opt.Models.Embedder, r.opt.ExtractAccept)
	if err != nil {
		return extractionStats{}, err
	}
	var total extractionStats
	for _, session := range group.sessions {
		stats, err := ex.session(ctx, hubSessionID(group.key, session.ID))
		if err != nil {
			return total, fmt.Errorf("session %s: %w", session.ID, err)
		}
		total.add(stats)
	}
	return total, nil
}

// embedGroup drains the fact and registry embedding queues before any recall,
// so the vector source sees every row the run wrote. A row the model failed
// to embed is counted, not retried forever.
func (r *runner) embedGroup(ctx context.Context, h *hub) (embedding.Result, error) {
	facts, err := embedding.New(h.st, r.opt.Models.Embedder, 64).Backfill(ctx)
	if err != nil {
		return facts, err
	}
	registry, err := embedding.NewRegistry(h.st, r.opt.Models.Embedder, 64).Backfill(ctx)
	if err != nil {
		return facts, err
	}
	facts.Embedded += registry.Embedded
	facts.Failed += registry.Failed
	return facts, copyVectors(ctx, h, r.opt.Models.Embedder.Dim())
}

// copyVectors sends the fact vectors to the index that ONEMEM_VECTOR_BACKEND names,
// so that the recalls after it go through that index.
func copyVectors(ctx context.Context, h *hub, dim int) error {
	v, err := config.LoadVectorBackend()
	if err != nil || !v.External() {
		return err
	}
	idx, err := app.NewVectorIndex(v)
	if err != nil {
		return err
	}
	name := v.Prefix + "_" + h.cleanup
	drop := h.close
	h.close = func(ctx context.Context) error {
		return errors.Join(drop(ctx), idx.Drop(context.WithoutCancel(ctx), name))
	}
	return vectorsync.New(h.st, idx, name, name, dim).Sync(ctx)
}

// ingestGroup posts every session of the group. withNotes=false drops note
// events, which the hub would otherwise project straight into facts.
func ingestGroup(ctx context.Context, h *hub, group runGroup, eventSession map[string]string, withNotes bool) error {
	// P0 rejects events more than 24h from server time, so dataset dates are
	// rebased into the recent past while preserving their relative order.
	base := time.Now().UTC().Add(-6 * time.Hour).Truncate(time.Second)
	if h.realDates {
		// For a session with no date: it must not take the day of the run.
		base = time.Date(2024, 1, 1, 9, 0, 0, 0, time.UTC)
	}
	step := 0
	next := func() time.Time {
		step++
		return base.Add(time.Duration(step) * time.Second)
	}
	for _, session := range group.sessions {
		events := make([]event.Event, 0, len(session.Turns)+len(session.Notes)+1)
		hubSession := hubSessionID(group.key, session.ID)
		if day, err := time.Parse(time.RFC3339, session.Date); h.realDates && err == nil {
			base, step = day.UTC(), 0
		}
		start := newEvent(hubSession, next())
		start.Kind = event.KindSessionStart
		start.Session = &event.Session{Source: event.SourceStartup}
		events = append(events, start)
		for _, turn := range session.Turns {
			content, masked := maskCredentials(turn.Content)
			if masked {
				h.maskedTurns++
			}
			ev := newEvent(hubSession, next())
			ev.Kind = event.KindTurn
			ev.Role = event.Role(normalizeDatasetRole(turn.Role))
			ev.Content = &content
			events = append(events, ev)
		}
		for _, note := range session.Notes {
			if !withNotes || strings.TrimSpace(note) == "" {
				continue
			}
			content, masked := maskCredentials(note)
			if masked {
				h.maskedTurns++
			}
			ev := newEvent(hubSession, next())
			ev.Kind = event.KindNote
			ev.Content = &content
			ev.Note = &event.Note{Tags: []string{"eval"}}
			events = append(events, ev)
		}
		for _, ev := range events {
			eventSession[ev.EventID] = hubSession
		}
		for offset := 0; offset < len(events); offset += batchSize {
			end := offset + batchSize
			if end > len(events) {
				end = len(events)
			}
			if err := h.postEvents(ctx, events[offset:end]); err != nil {
				return fmt.Errorf("ingest session %s: %w", session.ID, err)
			}
		}
	}
	return nil
}

// credentialRe matches the credential shapes a client is expected to mask
// before sending.
var credentialRe = regexp.MustCompile(`(sk-[A-Za-z0-9_\-]{16,}|ghp_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)

// maskCredentials applies client-side credential masking. The hub rejects any
// event that still carries a credential-shaped string (422 secret_detected), so
// dataset text that happens to contain an `sk-…` token is masked instead of
// aborting the run. The masked count is reported so the change is visible.
func maskCredentials(content string) (string, bool) {
	if _, found := event.DetectSecret(content); !found {
		return content, false
	}
	return credentialRe.ReplaceAllString(content, "[redacted:credential]"), true
}

func newEvent(sessionID string, ts time.Time) event.Event {
	return event.Event{
		SchemaVersion: 1,
		EventID:       event.NewUUIDv7(),
		TenantID:      auth.SeedTenantID,
		UserID:        auth.SeedUserID,
		SessionID:     sessionID,
		BranchID:      event.ZeroBranchID,
		Ts:            ts.UTC().Format(time.RFC3339Nano),
		AgentID:       evalAgentID,
		Provenance:    event.Provenance{Adapter: "memeval/harness", AdapterVersion: "0.1.0"},
	}
}

// hubSessionID derives a stable UUID from a dataset session id. The hub
// requires UUID session ids, and deriving them keeps runs reproducible without
// depending on insertion order.
func hubSessionID(groupKey, datasetSessionID string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(groupKey+"\x00"+datasetSessionID)).String()
}

func normalizeDatasetRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "assistant":
		return string(event.RoleAssistant)
	case "system":
		return string(event.RoleSystem)
	case "tool":
		return string(event.RoleTool)
	default:
		return string(event.RoleUser)
	}
}

func (r *runner) measure(ctx context.Context, h *hub, inst loaders.Instance, groupKey string, sessions []loaders.Session, eventSession map[string]string) (instanceResult, error) {
	query := strings.TrimSpace(inst.Question)
	// Windows timer granularity can report a sub-millisecond HTTP round trip as
	// zero, so each instance is measured over recallSamples sequential calls.
	const recallSamples = 3
	var latency time.Duration
	var resp recallResponse
	for sample := 0; sample < recallSamples; sample++ {
		started := time.Now()
		out, err := h.recall(ctx, query)
		latency += time.Since(started)
		if err != nil {
			return instanceResult{}, err
		}
		if sample == 0 {
			resp = out
		}
	}
	latency /= recallSamples
	result := instanceResult{
		Dataset:        inst.Dataset,
		ID:             inst.ID,
		Category:       inst.Category,
		Cluster:        inst.Haystack,
		Returned:       []string{},
		Abstain:        inst.Abstain,
		Gold:           len(inst.GoldSessions),
		Items:          len(resp.Items),
		LatencyMS:      float64(latency.Microseconds()) / 1000,
		FullTokens:     fullContextTokens(inst, sessions),
		InjectedTokens: resp.Context.Tokens,
		Turns:          turnCount(sessions),
		Empty:          len(resp.Items) == 0,
		Degraded:       resp.Degraded,
	}
	if result.InjectedTokens == 0 {
		for _, item := range resp.Items {
			result.InjectedTokens += tokens.Estimate(item.Content)
		}
	}
	if len(resp.Items) > 0 {
		result.Top1HasAns = normalizedContains(resp.Items[0].Content, inst.Answer)
	}
	result.Kinds = map[string]int{}
	for _, item := range resp.Items {
		result.Kinds[item.Kind]++
		result.Returned = append(result.Returned, contentDigest(item.Content))
	}
	if !inst.Abstain && len(inst.GoldSessions) > 0 {
		gold := map[string]bool{}
		for _, id := range inst.GoldSessions {
			gold[hubSessionID(groupKey, id)] = true
		}
		var ranked []string
		for _, item := range resp.Items {
			for _, eventID := range item.Provenance.EventIDs {
				if sessionID, ok := eventSession[eventID]; ok {
					ranked = append(ranked, sessionID)
				}
			}
		}
		result.Hits = recallAt10(gold, ranked)
		result.Recall = float64(result.Hits) / float64(len(gold))
		result.Scored = true
	}
	if len(inst.GoldSkills) > 0 || len(inst.GoldProcedures) > 0 {
		result.RegistryScored = true
		result.RegistrySkillGold = len(inst.GoldSkills)
		result.RegistryProcedureGold = len(inst.GoldProcedures)
		result.SkillHit = skillHit(resp.Context.Rendered, inst.GoldSkills)
		result.ProcedureHit = procedureHit(resp.Context.Rendered, inst.GoldProcedures)
	}
	// A model judge grades an answerable question on the rendered context
	// against the gold answer. An abstention instance is graded on the recalled
	// items only: the rendered context always carries the user-message block
	// (internal/usecase/assemble renders the question itself), so it is never empty and
	// grading it could not tell a hub that recalled nothing relevant from one
	// that recalled a wrong answer. The judge-free companion is
	// abstention_empty_result_rate.
	if _, isNone := r.judge.(NoneJudge); !isNone {
		var (
			score float64
			err   error
			asked bool
		)
		switch {
		case inst.Abstain:
			score, err = r.judge.Abstains(ctx, inst.Question, recalledText(resp.Items))
			asked = true
		case inst.Answer != "":
			score, err = r.judge.Score(ctx, inst.Question, inst.Answer, resp.Context.Rendered)
			asked = true
		}
		if asked {
			if err != nil {
				// A failed grade is counted per metric family and reported;
				// it is never folded into the mean as a zero or dropped silently.
				if ctx.Err() != nil {
					return instanceResult{}, ctx.Err()
				}
				result.JudgeFailed = true
			} else {
				result.JudgeScore = score
				result.JudgeScored = true
			}
		}
		if inst.Category == "knowledge-update" && !inst.Abstain && result.JudgeScored && score >= 0.5 {
			free, err := r.judge.FreeOfOld(ctx, inst.Question, inst.Answer, resp.Context.Rendered)
			switch {
			case ctx.Err() != nil:
				return instanceResult{}, ctx.Err()
			case err != nil:
				result.OldFreeFailed = true
			default:
				result.OldFree = &free
			}
		}
	}
	return result, nil
}

func (r *runner) startHub(ctx context.Context, groupKey string, run int) (*hub, error) {
	key := fmt.Sprintf("%s-r%d", groupKey, run)
	// The process id keeps two evaluations on one server from dropping each
	// other's databases: the first thing startPostgres does is drop its name.
	digest := sha256.Sum256([]byte(key))
	tag := fmt.Sprintf("%s_%d", hex.EncodeToString(digest[:6]), os.Getpid())
	return r.startPostgres(ctx, tag)
}

func (r *runner) startPostgres(ctx context.Context, tag string) (*hub, error) {
	name := "memeval_" + tag
	admin, err := pgx.Connect(ctx, r.opt.DSN)
	if err != nil {
		return nil, fmt.Errorf("connect admin postgres: %w", err)
	}
	if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`); err != nil {
		_ = admin.Close(ctx)
		return nil, fmt.Errorf("drop stale eval database %s: %w", name, err)
	}
	if _, err := admin.Exec(ctx, `CREATE DATABASE "`+name+`"`); err != nil {
		_ = admin.Close(ctx)
		return nil, fmt.Errorf("create eval database %s: %w", name, err)
	}
	_ = admin.Close(ctx)
	dsn, err := replaceDatabase(r.opt.DSN, name)
	if err != nil {
		return nil, err
	}
	if _, err := migrate.RunPostgres(ctx, dsn); err != nil {
		return nil, fmt.Errorf("migrate postgres: %w", err)
	}
	if emb := r.opt.Models.Embedder; emb != nil {
		if err := initPostgresIndex(ctx, dsn, emb.Model(), emb.Dim()); err != nil {
			return nil, err
		}
	}
	st, err := postgres.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	cfg := r.baseConfig()
	cfg.DBURL = dsn
	cfg.DataDir = filepath.Join(r.opt.WorkDir, "hubs", tag)
	return r.serve(ctx, cfg, st, st, "postgres", name)
}

// initPostgresIndex records the embedder's width on a fresh evaluation
// database through the same owner path `onemem embed init` uses.
func initPostgresIndex(ctx context.Context, dsn, model string, dim int) error {
	admin, err := postgres.OpenAdmin(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open postgres admin: %w", err)
	}
	defer admin.Close(ctx)
	if _, err := admin.SetIndexMeta(ctx, model, dim, false); err != nil {
		return fmt.Errorf("init postgres index: %w", err)
	}
	return nil
}

func replaceDatabase(dsn, name string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("parse dsn: %w", err)
	}
	parsed.Path = "/" + name
	return parsed.String(), nil
}

func (r *runner) baseConfig() config.Config {
	return config.Config{
		AuthMode:        config.ModeEmbedded,
		TenantSlug:      "local",
		UserExternalRef: "local",
		CacheDriver:     "none",
		CacheDir:        filepath.Join(r.opt.WorkDir, "cache"),
		MaxBodyBytes:    8 << 20,
		ShutdownTimeout: 5 * time.Second,
		Version:         "memeval",
	}
}

func (r *runner) serve(ctx context.Context, cfg config.Config, st *postgres.Store, dir identity.Directory, backend, cleanup string) (*hub, error) {
	version, err := policy.Version(r.opt.Policy)
	if err != nil {
		st.Close()
		return nil, err
	}
	authn, err := auth.Embedded(ctx, dir, cfg.TenantSlug, cfg.UserExternalRef)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("embedded auth: %w", err)
	}
	// Traces are on by default, so their cost belongs in the measured latency.
	traces := recall.NewTraceLog(st, 24*time.Hour, nil)
	traceCtx, stopTraces := context.WithCancel(context.WithoutCancel(ctx))
	tracesDone := make(chan struct{})
	go func() { defer close(tracesDone); _ = traces.Run(traceCtx) }()
	srv := httpserver.New(cfg, st, r.opt.Policy, version, authn, "memeval").WithRecallTraces(traces)
	if r.opt.Models.Embedder != nil {
		srv.WithEmbedder(r.opt.Models.Embedder)
	}
	if r.opt.Models.Reranker != nil {
		srv.WithReranker(r.opt.Models.Reranker)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		stopTraces()
		<-tracesDone
		st.Close()
		return nil, fmt.Errorf("listen: %w", err)
	}
	handler := srv.Handler()
	if r.opt.LexicalBase {
		handler = lexicalRecall(handler, st, authn, r.opt.Policy)
	}
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = httpServer.Serve(listener) }()
	out := &hub{
		baseURL: "http://" + listener.Addr().String(),
		client:  &http.Client{Timeout: 120 * time.Second},
		backend: backend,
		cleanup: cleanup,
		st:      st,
	}
	out.close = func(ctx context.Context) error {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		var errs []error
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			errs = append(errs, err)
		}
		stopTraces()
		<-tracesDone
		st.Close()
		if r.opt.Keep {
			return joinErrors(errs)
		}
		if err := r.dropDatabase(shutdownCtx, cleanup); err != nil {
			errs = append(errs, err)
		}
		return joinErrors(errs)
	}
	return out, nil
}

func joinErrors(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%v", errs)
}

func (r *runner) dropDatabase(ctx context.Context, name string) error {
	admin, err := pgx.Connect(ctx, r.opt.DSN)
	if err != nil {
		return fmt.Errorf("connect admin postgres: %w", err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`); err != nil {
		return fmt.Errorf("drop eval database %s: %w", name, err)
	}
	return nil
}

func (h *hub) postEvents(ctx context.Context, events []event.Event) error {
	payload, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, h.baseURL+"/v1/events", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if h.realDates {
		request.Header.Set("X-OneMem-Replay", "true")
	}
	response, err := h.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("POST /v1/events: %s: %s", response.Status, strings.TrimSpace(string(body)))
	}
	var receipt struct {
		Accepted []struct {
			EventID string `json:"event_id"`
		} `json:"accepted"`
		Duplicates []struct {
			EventID string `json:"event_id"`
		} `json:"duplicates"`
		Rejected []struct {
			Index   int    `json:"index"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"rejected"`
	}
	if err := json.Unmarshal(body, &receipt); err != nil {
		return fmt.Errorf("decode receipt: %w", err)
	}
	if len(receipt.Rejected) > 0 {
		first := receipt.Rejected[0]
		return fmt.Errorf("event %d rejected: %s: %s", first.Index, first.Code, first.Message)
	}
	if len(receipt.Accepted) != len(events) || len(receipt.Duplicates) != 0 {
		return fmt.Errorf("accepted %d of %d events (%d duplicates)", len(receipt.Accepted), len(events), len(receipt.Duplicates))
	}
	return nil
}

type recallItem struct {
	ID         string  `json:"id"`
	Kind       string  `json:"kind"`
	Content    string  `json:"content"`
	Score      float64 `json:"score"`
	Tokens     int     `json:"tokens"`
	Provenance struct {
		EventIDs []string `json:"event_ids"`
	} `json:"provenance"`
}

type recallResponse struct {
	Items   []recallItem `json:"items"`
	Context struct {
		Rendered string `json:"rendered"`
		Tokens   int    `json:"tokens"`
	} `json:"context"`
	Degraded []string `json:"degraded"`
}

func (h *hub) recall(ctx context.Context, query string) (recallResponse, error) {
	return h.recallRequest(ctx, map[string]any{
		"query":           query,
		"budget_tokens":   evalBudgetTokens,
		"include_context": true,
		"top_k":           evalTopK,
		"kinds":           []string{"fact"},
	})
}

func (h *hub) recallRequest(ctx context.Context, body map[string]any) (recallResponse, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return recallResponse{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, h.baseURL+"/v1/recall", bytes.NewReader(payload))
	if err != nil {
		return recallResponse{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := h.client.Do(request)
	if err != nil {
		return recallResponse{}, err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if response.StatusCode != http.StatusOK {
		return recallResponse{}, fmt.Errorf("POST /v1/recall: %s: %s", response.Status, strings.TrimSpace(string(raw)))
	}
	var out recallResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return recallResponse{}, fmt.Errorf("decode recall response: %w", err)
	}
	return out, nil
}
