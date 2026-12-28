package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// qaSystems are the systems a qa run knows, in the order a report lists them.
var qaSystems = []string{"none", "vector", "onemem", "full"}

// qaRow is one graded question. Like instanceResult it holds no dataset text.
type qaRow struct {
	ID       string  `json:"id"`
	Dataset  string  `json:"dataset"`
	Category string  `json:"category,omitempty"`
	Cluster  string  `json:"cluster"`
	Abstain  bool    `json:"abstain,omitempty"`
	Score    float64 `json:"score"`
	// Graded is false when the system, the answer model or the judge failed, or
	// the token cap stopped the run; Error says which. Such a row is counted and
	// never scored as zero.
	Graded        bool     `json:"graded"`
	Error         string   `json:"error,omitempty"`
	Returned      []string `json:"returned"`
	ContextTokens int      `json:"context_tokens"`
	Truncated     bool     `json:"truncated,omitempty"`
	Degraded      []string `json:"degraded,omitempty"`
	RecallMS      float64  `json:"recall_ms"`
	AnswerMS      float64  `json:"answer_ms"`
}

type qaSystemResult struct {
	Name       string              `json:"name"`
	Score      interval            `json:"score"`
	ByCategory map[string]interval `json:"by_category"`
	Failed     int                 `json:"failed"`
	Truncated  int                 `json:"truncated,omitempty"`
	// ContextTokens is the mean estimate of the memory text per question. The
	// model counters cover ingest, answers and grades of this system.
	ContextTokens float64          `json:"context_tokens_mean"`
	IngestTokens  int              `json:"ingest_model_tokens"`
	InputTokens   int              `json:"model_input_tokens"`
	OutputTokens  int              `json:"model_output_tokens"`
	RecallP50MS   float64          `json:"recall_p50_ms"`
	RecallP95MS   float64          `json:"recall_p95_ms"`
	AnswerP50MS   float64          `json:"answer_p50_ms"`
	AnswerP95MS   float64          `json:"answer_p95_ms"`
	IngestSeconds float64          `json:"ingest_seconds"`
	Extraction    *extractionStats `json:"extraction,omitempty"`
	Rows          []qaRow          `json:"rows"`
}

type qaReport struct {
	SchemaVersion int              `json:"schema_version"`
	Kind          string           `json:"kind"`
	Tag           string           `json:"tag"`
	GeneratedAt   string           `json:"generated_at"`
	Commit        string           `json:"commit"`
	WorktreeDirty bool             `json:"worktree_dirty"`
	Machine       machineInfo      `json:"machine"`
	AnswerModel   string           `json:"answer_model"`
	JudgeModel    string           `json:"judge_model"`
	PromptVersion string           `json:"prompt_version"`
	Prompts       []string         `json:"prompts"`
	Models        modelsInfo       `json:"models"`
	TopK          int              `json:"top_k"`
	Budget        int              `json:"context_budget_tokens"`
	FullLimit     int              `json:"full_context_limit_tokens"`
	TokenCap      int              `json:"token_cap_per_system"`
	Parallel      int              `json:"parallel"`
	Datasets      []DatasetPart    `json:"datasets"`
	Sampled       int              `json:"sampled_questions"`
	Limitations   []string         `json:"limitations"`
	Calibration   *qaCalibration   `json:"judge_calibration,omitempty"`
	Systems       []qaSystemResult `json:"systems"`
}

func runQA(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("memeval qa", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataset := fs.String("dataset", "knowledge-update", "comma-separated dataset names or paths")
	dataDir := fs.String("data-dir", DefaultDataDir, "directory holding downloaded datasets")
	dsn := fs.String("dsn", defaultDSN(), "PostgreSQL admin DSN for the onemem system")
	systems := fs.String("systems", strings.Join(qaSystems, ","), "systems to run")
	sample := fs.Int("sample", 0, "questions to draw, spread over categories (0 = all); the draw depends only on the question ids")
	topK := fs.Int("top-k", evalTopK, "items a retrieving system may return")
	budget := fs.Int("budget", evalBudgetTokens, "context tokens a retrieving system may return")
	fullLimit := fs.Int("full-limit", 100_000, "token limit of the full-context control; older history is cut")
	tokenCap := fs.Int("token-cap", 20_000_000, "model tokens one system may use before its remaining questions are skipped (0 = none)")
	parallel := fs.Int("parallel", 4, "concurrent model calls and haystacks")
	extractRun := fs.Bool("extract", true, "onemem writes facts with the extraction pipeline, as a configured server does")
	extractAccept := fs.Float64("extract-accept", consolidate.DefaultRules().MinConfidence, "auto-accept confidence floor")
	embed := fs.Bool("embed", true, "onemem serves recall with the configured embedder")
	calibration := fs.Int("calibration", 40, "questions used to check the judge before the run (0 = skip and say so in the report)")
	cassettePath := fs.String("cassette", "", "JSON-lines file of model answers")
	cassetteMode := fs.String("cassette-mode", "", "record, resume or replay; requires -cassette")
	answers := fs.String("answers", "", "write every answer with its grade to this file for reading by hand; it holds dataset text, keep it out of git")
	tag := fs.String("tag", "qa", "report tag used in the file name")
	outDir := fs.String("out", "reports", "report output directory")
	workDir := fs.String("work-dir", ".tmp/eval-work", "scratch directory")
	timeout := fs.Duration("timeout", 6*time.Hour, "overall run timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	names := strings.Split(*systems, ",")
	for _, name := range names {
		if !slices.Contains(qaSystems, name) {
			return fmt.Errorf("system %q is not one of %s", name, strings.Join(qaSystems, ", "))
		}
	}
	if *parallel < 1 || *topK < 1 || *budget < 1 {
		return errors.New("-parallel, -top-k and -budget must be at least 1")
	}
	if (*cassettePath == "") != (*cassetteMode == "") {
		return errors.New("-cassette and -cassette-mode go together")
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	ds, err := LoadDataset(*dataset, *dataDir, 0)
	if err != nil {
		return err
	}
	ds.Instances = sampleInstances(ds.Instances, *sample)
	undated := dateSessions(ds)
	hasOneMem := slices.Contains(names, "onemem")
	need := modelNeeds{Chat: true, Embed: slices.Contains(names, "vector") || hasOneMem && *embed}
	models, closeModels, err := qaModels(need, *cassettePath, *cassetteMode)
	if err != nil {
		return err
	}
	defer func() {
		if err := closeModels(); err != nil {
			fmt.Fprintf(stderr, "memeval: cassette: %v\n", err)
		}
	}()
	run := qaRun{
		ds: ds, models: models, topK: *topK, budget: *budget, fullLimit: *fullLimit,
		tokenCap: *tokenCap, parallel: *parallel, slots: make(chan struct{}, *parallel), stdout: stdout,
	}
	if hasOneMem {
		if run.onemem, err = oneMemOptions(*dsn, *workDir, *topK, models, *embed, *extractRun, *extractAccept); err != nil {
			return err
		}
	}
	if *answers != "" {
		f, err := os.Create(*answers)
		if err != nil {
			return err
		}
		defer f.Close()
		run.answers = json.NewEncoder(f)
		run.answers.SetEscapeHTML(false)
	}

	report := &qaReport{
		SchemaVersion: 1, Kind: "qa", Tag: *tag, Machine: probeMachine(),
		AnswerModel: models.Chatter.Model(), JudgeModel: models.Chatter.Model(),
		PromptVersion: qaPromptVersion, Prompts: []string{answerPrompt, judgeQAPrompt, judgeClaimPrompt},
		Models: modelsInfo{Cassette: *cassetteMode}, TopK: *topK, Budget: *budget, FullLimit: *fullLimit,
		TokenCap: *tokenCap, Parallel: *parallel, Datasets: ds.Parts, Sampled: len(ds.Instances),
		Limitations: append(slices.Clone(ds.Limitations),
			"The answer model also grades. A model may favor its own wording; the calibration line bounds the effect on known answers only.",
			"Every turn carries its speaker as text. The controls get the session date as text too; onemem gets it as the event time.",
			"A note that repeats a turn of its session is left out of the controls.",
			"Latency is measured while other questions run; use the retrieval evaluation for latency claims."),
	}
	if undated > 0 {
		report.Limitations = append(report.Limitations, fmt.Sprintf(
			"%d sessions have no date in the dataset; they were dated one day apart in dataset order, for every system.", undated))
	}
	report.Machine.Hardware = hardwareLabel(os.Getenv)
	report.Commit, report.WorktreeDirty, _ = gitState()
	if models.Embedder != nil {
		report.Models.Embed, report.Models.EmbedDim = models.Embedder.Model(), models.Embedder.Dim()
	}
	if hasOneMem && *extractRun {
		report.Models.Extract = models.Chatter.Model()
		report.Models.ExtractAccept = fmt.Sprintf("confidence >= %.2f", *extractAccept)
	}
	fmt.Fprintf(stdout, "%d questions, systems %s\n", len(ds.Instances), *systems)
	if *calibration > 0 {
		cal, err := calibrateQA(ctx, run.meter(), ds, *calibration)
		if err != nil {
			return fmt.Errorf("judge calibration: %w", err)
		}
		report.Calibration = cal
		fmt.Fprintf(stdout, "judge: %s\n", cal)
		if !cal.passes() {
			return fmt.Errorf("the judge misses the gate (true accept >= %.0f%%, false accept <= %.0f%%): %s", minTrueAccept*100, maxFalseAccept*100, cal)
		}
	}
	for _, name := range names {
		result, err := run.system(ctx, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		report.Systems = append(report.Systems, result)
		fmt.Fprintf(stdout, "%-8s %s  failed %d  context %.0f tokens  model %d in / %d out\n",
			name, result.Score, result.Failed, result.ContextTokens, result.InputTokens, result.OutputTokens)
	}
	report.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	return writeQAReport(*outDir, report, stdout)
}

func qaModels(need modelNeeds, path, mode string) (evalModels, func() error, error) {
	nothing := func() error { return nil }
	if mode == cassetteReplay {
		cas, err := openCassette(path, mode)
		if err != nil {
			return evalModels{}, nothing, err
		}
		models, err := replayModels(cas, need)
		return models, nothing, err
	}
	models, err := loadEvalModels(need, config.LoadModels)
	if err != nil || mode == "" {
		return models, nothing, err
	}
	cas, err := openCassette(path, mode)
	if err != nil {
		return evalModels{}, nothing, err
	}
	models, err = recordModels(cas, models)
	return models, cas.Close, err
}

func oneMemOptions(dsn, workDir string, topK int, models evalModels, embed, extractRun bool, accept float64) (options, error) {
	pol := policy.Default()
	pol.Retrieval.TopK = max(pol.Retrieval.TopK, topK)
	if err := policy.Validate(pol); err != nil {
		return options{}, fmt.Errorf("evaluation policy: %w", err)
	}
	version, err := policy.Version(pol)
	if err != nil {
		return options{}, err
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return options{}, err
	}
	opt := options{DSN: dsn, WorkDir: workDir, Policy: pol, PolicyVersion: version, Extract: extractRun, ExtractAccept: accept}
	if embed {
		opt.Models.Embedder = models.Embedder
	}
	return opt, nil
}

// sampleInstances draws n questions, shared out over dataset and category in
// proportion to their size. The order inside a stratum is that of the id
// digests, so the draw is the same on every machine and for every system.
func sampleInstances(all []loaders.Instance, n int) []loaders.Instance {
	if n <= 0 || n >= len(all) {
		return all
	}
	strata := map[string][]int{}
	var names []string
	for i, inst := range all {
		key := inst.Dataset + "\x00" + inst.Category
		if strata[key] == nil {
			names = append(names, key)
		}
		strata[key] = append(strata[key], i)
	}
	slices.Sort(names)
	type pick struct {
		at   int
		rank float64
	}
	var picks []pick
	for _, name := range names {
		members := strata[name]
		slices.SortFunc(members, func(a, b int) int {
			return cmp.Compare(contentDigest(all[a].ID), contentDigest(all[b].ID))
		})
		for i, at := range members {
			picks = append(picks, pick{at, (float64(i) + 0.5) / float64(len(members))})
		}
	}
	slices.SortStableFunc(picks, func(a, b pick) int { return cmp.Compare(a.rank, b.rank) })
	chosen := make([]int, n)
	for i := range chosen {
		chosen[i] = picks[i].at
	}
	slices.Sort(chosen)
	out := make([]loaders.Instance, n)
	for i, at := range chosen {
		out[i] = all[at]
	}
	return out
}

// qaRun holds what every system of one run shares.
type qaRun struct {
	ds                      *Dataset
	models                  evalModels
	onemem                  options
	topK, budget, fullLimit int
	tokenCap, parallel      int
	slots                   chan struct{}
	stdout                  io.Writer
	answersMu               sync.Mutex
	answers                 *json.Encoder
}

func (q *qaRun) meter() *meteredChatter {
	return &meteredChatter{inner: q.models.Chatter, slots: q.slots, cap: q.tokenCap, wait: 2 * time.Second}
}

func (q *qaRun) build(name string, meter *meteredChatter, stats func(extractionStats)) memorySystem {
	switch name {
	case "vector":
		return &vectorRAG{embedder: q.models.Embedder, topK: q.topK, budget: q.budget}
	case "full":
		return &fullContext{limit: q.fullLimit}
	case "onemem":
		opt := q.onemem
		opt.Models.Chatter = meter
		return &oneMem{runner: &runner{ds: q.ds, opt: opt, judge: NoneJudge{}}, topK: q.topK, budget: q.budget, stats: stats}
	default:
		return noMemory{}
	}
}

// system runs every question through one system. A haystack that fails to load
// or a question that fails to answer is recorded on its rows; only a cancelled
// run stops the whole pass.
func (q *qaRun) system(ctx context.Context, name string) (qaSystemResult, error) {
	meter := q.meter()
	ingestMeter := q.meter()
	groups := (&runner{ds: q.ds}).groups()
	rows := make([][]qaRow, len(groups))
	var (
		mu         sync.Mutex
		extraction extractionStats
		ingest     time.Duration
		done       int
	)
	addStats := func(s extractionStats) {
		mu.Lock()
		defer mu.Unlock()
		extraction.add(s)
	}
	work := make(chan int)
	var wg sync.WaitGroup
	for range q.parallel {
		wg.Go(func() {
			for i := range work {
				group := groups[i]
				if name != "onemem" {
					group.sessions = withoutRepeatedNotes(group.sessions)
				}
				group.sessions = readableSessions(group.sessions, name != "onemem")
				sys := q.build(name, ingestMeter, addStats)
				started := time.Now()
				err := sys.Ingest(ctx, group)
				took := time.Since(started)
				if err != nil {
					rows[i] = failedRows(group.instances, "ingest: "+err.Error())
				} else {
					rows[i] = q.questions(ctx, sys, name, group, meter)
				}
				if err := sys.Reset(ctx); err != nil && ctx.Err() == nil {
					fmt.Fprintf(q.stdout, "%s: release %s: %v\n", name, group.key, err)
				}
				mu.Lock()
				ingest += took
				done += len(group.instances)
				fmt.Fprintf(q.stdout, "%s %d/%d\n", name, done, len(q.ds.Instances))
				mu.Unlock()
			}
		})
	}
	for i := range groups {
		work <- i
	}
	close(work)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return qaSystemResult{}, err
	}
	out := summarizeQA(name, slices.Concat(rows...))
	out.IngestSeconds = ingest.Seconds()
	in, gen := ingestMeter.used()
	out.IngestTokens = in + gen
	out.InputTokens, out.OutputTokens = meter.used()
	if extraction.Jobs > 0 {
		out.Extraction = &extraction
	}
	return out, nil
}

func (q *qaRun) questions(ctx context.Context, sys memorySystem, name string, group runGroup, meter *meteredChatter) []qaRow {
	lastDay := ""
	for _, s := range group.sessions {
		lastDay = max(lastDay, s.Date)
	}
	rows := make([]qaRow, len(group.instances))
	var wg sync.WaitGroup
	limit := make(chan struct{}, q.parallel)
	for i, inst := range group.instances {
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			rows[i] = q.question(ctx, sys, name, inst, cmp.Or(inst.QuestionDate, lastDay), meter)
		})
	}
	wg.Wait()
	return rows
}

func (q *qaRun) question(ctx context.Context, sys memorySystem, name string, inst loaders.Instance, today string, meter *meteredChatter) qaRow {
	row := newQARow(inst)
	started := time.Now()
	mem, err := sys.Recall(ctx, inst.Question)
	row.RecallMS = float64(time.Since(started).Microseconds()) / 1000
	if err != nil {
		row.Error = "recall: " + err.Error()
		return row
	}
	row.Returned, row.Truncated, row.Degraded = mem.Returned, mem.Truncated, mem.Degraded
	row.ContextTokens = estimateTokens(mem.Text)
	started = time.Now()
	reply, err := answerQuestion(ctx, meter, inst, today, mem.Text)
	row.AnswerMS = float64(time.Since(started).Microseconds()) / 1000
	if err != nil {
		row.Error = "answer: " + err.Error()
		return row
	}
	answer := strings.TrimSpace(reply.Text)
	score, err := gradeAnswer(ctx, meter, inst, answer)
	if err != nil {
		row.Error = "judge: " + err.Error()
		return row
	}
	row.Score, row.Graded = score, true
	if q.answers != nil {
		q.answersMu.Lock()
		defer q.answersMu.Unlock()
		if err := q.answers.Encode(map[string]any{
			"system": name, "id": inst.ID, "category": inst.Category, "abstain": inst.Abstain,
			"question": inst.Question, "context": mem.Text, "gold": inst.Answer, "answer": answer, "score": score,
		}); err != nil {
			row.Error = "answers file: " + err.Error()
		}
	}
	return row
}

func newQARow(inst loaders.Instance) qaRow {
	return qaRow{
		ID: inst.ID, Dataset: inst.Dataset, Category: inst.Category,
		Cluster: cmp.Or(inst.Haystack, inst.ID), Abstain: inst.Abstain, Returned: []string{},
	}
}

func failedRows(instances []loaders.Instance, reason string) []qaRow {
	rows := make([]qaRow, len(instances))
	for i, inst := range instances {
		rows[i] = newQARow(inst)
		rows[i].Error = reason
	}
	return rows
}

func summarizeQA(name string, rows []qaRow) qaSystemResult {
	out := qaSystemResult{Name: name, Rows: rows, ByCategory: map[string]interval{}}
	var all []observation
	var recallMS, answerMS, context []float64
	byCategory := map[string][]observation{}
	for _, row := range rows {
		if row.Truncated {
			out.Truncated++
		}
		if !row.Graded {
			out.Failed++
			continue
		}
		o := observation{row.Cluster, row.Score}
		all = append(all, o)
		category := row.Dataset + "/" + cmp.Or(row.Category, "all")
		if row.Abstain {
			category = row.Dataset + "/unanswerable"
		}
		byCategory[category] = append(byCategory[category], o)
		recallMS, answerMS = append(recallMS, row.RecallMS), append(answerMS, row.AnswerMS)
		context = append(context, float64(row.ContextTokens))
	}
	out.Score, out.ContextTokens = clusterBootstrap(all), mean(context)
	for category, obs := range byCategory {
		out.ByCategory[category] = clusterBootstrap(obs)
	}
	out.RecallP50MS, out.RecallP95MS = percentile(recallMS, 50), percentile(recallMS, 95)
	out.AnswerP50MS, out.AnswerP95MS = percentile(answerMS, 50), percentile(answerMS, 95)
	return out
}

func qaRows(rows []qaRow) []scoredRow {
	out := make([]scoredRow, len(rows))
	for i, r := range rows {
		out[i] = scoredRow{ID: r.ID, Dataset: r.Dataset, Cluster: r.Cluster, Value: r.Score, Scored: r.Graded, Returned: r.Returned}
	}
	return out
}

func writeQAReport(dir string, report *qaReport, stdout io.Writer) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(dir, fmt.Sprintf("qa-%s-%s", time.Now().UTC().Format("2006-01-02"), report.Tag))
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(base+".json", append(raw, '\n')); err != nil {
		return err
	}
	if err := writeAtomic(base+".md", []byte(qaMarkdown(report))); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "report: %s.json\nsummary: %s.md\n", base, base)
	return nil
}

func qaMarkdown(r *qaReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Question answering: %s\n\n", r.Tag)
	fmt.Fprintf(&b, "Generated %s from commit `%s`%s. Answer and judge model `%s`, prompts `%s`, %d questions, top-k %d, context budget %d tokens, full context cut at %d tokens.\n\n",
		r.GeneratedAt, r.Commit, dirtyNote(r.WorktreeDirty), r.AnswerModel, r.PromptVersion, r.Sampled, r.TopK, r.Budget, r.FullLimit)
	if r.Calibration == nil {
		b.WriteString("The judge was not calibrated in this run.\n\n")
	} else {
		fmt.Fprintf(&b, "Judge on known answers: %s.\n\n", r.Calibration)
	}
	b.WriteString("| System | Correct, 95% interval | Not graded | Context tokens | Model tokens to write | Model tokens to answer and grade | Recall p50 / p95 (ms) |\n|---|---|---|---|---|---|---|\n")
	for _, s := range r.Systems {
		fmt.Fprintf(&b, "| %s | %s | %d | %.0f | %d | %d | %.1f / %.1f |\n",
			s.Name, s.Score, s.Failed, s.ContextTokens, s.IngestTokens, s.InputTokens+s.OutputTokens, s.RecallP50MS, s.RecallP95MS)
	}
	for _, s := range r.Systems {
		if s.Name != "onemem" {
			continue
		}
		b.WriteString("\n## OneMem against each control\n\n| Control | Difference on the same questions, 95% interval | OneMem only right | Control only right |\n|---|---|---|---|\n")
		for _, other := range r.Systems {
			if other.Name == s.Name {
				continue
			}
			c := compareRows(qaRows(other.Rows), qaRows(s.Rows))
			fmt.Fprintf(&b, "| %s | %s | %d | %d |\n", other.Name, c.Delta.points(), len(c.Better), len(c.Worse))
		}
	}
	categories := map[string]bool{}
	for _, s := range r.Systems {
		for c := range s.ByCategory {
			categories[c] = true
		}
	}
	names := make([]string, 0, len(categories))
	for c := range categories {
		names = append(names, c)
	}
	slices.Sort(names)
	b.WriteString("\n## By category\n\n| Category |")
	for _, s := range r.Systems {
		fmt.Fprintf(&b, " %s |", s.Name)
	}
	b.WriteString("\n|---|" + strings.Repeat("---|", len(r.Systems)) + "\n")
	for _, c := range names {
		fmt.Fprintf(&b, "| %s |", c)
		for _, s := range r.Systems {
			fmt.Fprintf(&b, " %s |", s.ByCategory[c])
		}
		b.WriteString("\n")
	}
	b.WriteString("\n## Limitations\n\n")
	for _, l := range r.Limitations {
		fmt.Fprintf(&b, "- %s\n", l)
	}
	return b.String()
}
