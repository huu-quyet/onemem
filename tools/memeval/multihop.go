package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/adapter/postgres"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/retrieve"
)

// linkedWorld is one user's facts and the questions that need several of them. The
// subject and object are given, so the result says nothing about extraction.
type linkedWorld struct {
	ID    string `json:"id"`
	Facts []struct {
		ID        string `json:"id"`
		Subject   string `json:"subject"`
		Predicate string `json:"predicate"`
		Object    string `json:"object"`
		Statement string `json:"statement"`
	} `json:"facts"`
	Questions []struct {
		ID       string   `json:"id"`
		Chain    string   `json:"chain"`
		Steps    int      `json:"steps"`
		Question string   `json:"question"`
		Gold     []string `json:"gold"`
	} `json:"questions"`
}

// graphArm is one way for recall to use the links between facts.
type graphArm struct {
	name  string
	graph func(*postgres.Store, context.Context, domain.Scope, domain.Query) ([]domain.FactHit, error)
}

func walkArm(depth int) graphArm {
	return graphArm{fmt.Sprintf("walk-%d", depth), func(st *postgres.Store, ctx context.Context, scope domain.Scope, q domain.Query) ([]domain.FactHit, error) {
		linked, err := st.WalkFacts(ctx, scope, domain.WalkQuery{
			About: q.Text, Depth: depth, Limit: q.Limit, MinConfidence: q.MinConfidence, ValidAt: q.ValidAt,
		})
		hits := make([]domain.FactHit, 0, len(linked))
		for _, f := range linked {
			hits = append(hits, f.FactHit)
		}
		return hits, err
	}}
}

var graphArms = []graphArm{
	{"none", func(*postgres.Store, context.Context, domain.Scope, domain.Query) ([]domain.FactHit, error) {
		return nil, nil
	}},
	{"recall", (*postgres.Store).RecallFactsGraph},
	walkArm(2),
	walkArm(3),
}

type armStore struct {
	*postgres.Store
	arm graphArm
}

func (s armStore) RecallFactsGraph(ctx context.Context, scope domain.Scope, q domain.Query) ([]domain.FactHit, error) {
	return s.arm.graph(s.Store, ctx, scope, q)
}

// runMultiHop implements `memeval multihop`: does recall return every fact that a
// question needs, with each way of following the links between facts?
func runMultiHop(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("memeval multihop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("dataset", filepath.Join("test", "eval", "data", "multi-hop.jsonl"), "worlds of linked facts")
	dsn := fs.String("dsn", defaultDSN(), "PostgreSQL admin DSN")
	workDir := fs.String("work-dir", ".tmp/eval-work", "scratch directory")
	embed := fs.Bool("embed", false, "also search by meaning, with the configured embedding model (ONEMEM_EMBEDDING_*)")
	topK := fs.Int("top-k", evalTopK, "items that recall returns")
	if err := fs.Parse(args); err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	worlds, err := loadLinkedWorlds(*path)
	if err != nil {
		return err
	}
	models, err := loadEvalModels(modelNeeds{Embed: *embed}, config.LoadModels)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	pol := policy.Default()
	pol.Retrieval.TopK = *topK
	r := &runner{ds: &Dataset{}, opt: options{DSN: *dsn, WorkDir: *workDir, Policy: pol, Models: models}}

	rows := map[string][]scoredRow{} // by arm; the dataset field holds the number of steps
	took := map[string][]time.Duration{}
	for _, world := range worlds {
		if err := r.multiHopWorld(ctx, world, pol, rows, took); err != nil {
			return fmt.Errorf("%s: %w", world.ID, err)
		}
	}
	for _, steps := range datasetNames(rows["recall"]) {
		fmt.Fprintf(stdout, "== %s: every needed fact in the first %d\n", steps, *topK)
		base := onlyDataset(rows["recall"], steps)
		for _, arm := range graphArms {
			c := compareRows(base, onlyDataset(rows[arm.name], steps))
			fmt.Fprintf(stdout, "%-8s %s  against recall %s  better %d, worse %d\n",
				arm.name, c.B, c.Delta.points(), len(c.Better), len(c.Worse))
		}
	}
	for _, arm := range graphArms {
		d := took[arm.name]
		slices.SortFunc(d, cmp.Compare)
		fmt.Fprintf(stdout, "%-8s whole recall p50 %v, p95 %v\n", arm.name, d[len(d)/2].Round(100*time.Microsecond), d[len(d)*95/100].Round(100*time.Microsecond))
	}
	return nil
}

func loadLinkedWorlds(path string) ([]linkedWorld, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []linkedWorld
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 4<<20)
	for scanner.Scan() {
		var w linkedWorld
		if err := json.Unmarshal(scanner.Bytes(), &w); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, w)
	}
	return out, scanner.Err()
}

func (r *runner) multiHopWorld(ctx context.Context, world linkedWorld, pol policy.Policy, rows map[string][]scoredRow, took map[string][]time.Duration) (err error) {
	h, err := r.startHub(ctx, world.ID, 1)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := h.close(ctx); err == nil {
			err = closeErr
		}
	}()
	scope := domain.Scope{TenantID: auth.SeedTenantID, UserID: auth.SeedUserID, AgentID: evalAgentID}
	stored := map[string]string{} // fact id by its id in the file
	for _, f := range world.Facts {
		if _, err := h.st.InsertCandidate(ctx, scope, domain.CandidateInput{Kind: "fact", DedupeKey: f.ID, Confidence: 0.9}); err != nil {
			return err
		}
		pending, err := h.st.Candidates(ctx, scope, "pending", 10)
		if err != nil {
			return err
		}
		if len(pending) != 1 {
			return fmt.Errorf("fact %s: %d candidates wait, want 1", f.ID, len(pending))
		}
		res, err := h.st.AcceptCandidate(ctx, scope, pending[0].ID, domain.FactInput{
			Statement: f.Statement, Kind: "fact", Subject: f.Subject, Predicate: f.Predicate, Object: f.Object,
			Confidence: 0.9, ValidFrom: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		stored[f.ID] = res.FactID
	}
	if r.opt.Models.Embedder != nil {
		if _, err := r.embedGroup(ctx, h); err != nil {
			return err
		}
	}
	for _, arm := range graphArms {
		retriever := retrieve.Retriever{Store: armStore{h.st, arm}, Embedder: r.opt.Models.Embedder}
		for _, q := range world.Questions {
			started := time.Now()
			res, err := retriever.Recall(ctx, scope, retrieve.Query{Text: q.Question, Facts: true}, pol)
			if err != nil {
				return err
			}
			took[arm.name] = append(took[arm.name], time.Since(started))
			row := scoredRow{ID: q.ID, Dataset: fmt.Sprintf("%d facts", q.Steps), Cluster: q.Chain, Value: 1, Scored: true}
			for _, item := range res.Items {
				row.Returned = append(row.Returned, item.ID)
			}
			for _, gold := range q.Gold {
				if !slices.Contains(row.Returned, stored[gold]) {
					row.Value = 0
				}
			}
			rows[arm.name] = append(rows[arm.name], row)
		}
	}
	return nil
}
