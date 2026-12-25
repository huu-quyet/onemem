// Command memeval runs a re-runnable evaluation of the memory hub: it loads a
// dataset through the public HTTP API, asks the hub questions through
// /v1/recall, and records session recall, injected tokens and recall latency.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/internal/platform/config"
	"github.com/huu-quyet/onemem/internal/usecase/consolidate"
	"github.com/huu-quyet/onemem/internal/usecase/extract"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "memeval: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "compare":
			return runCompare(args[1:], stdout, stderr)
		case "qa":
			return runQA(args[1:], stdout, stderr)
		case "multihop":
			return runMultiHop(args[1:], stdout, stderr)
		}
	}
	fs := flag.NewFlagSet("memeval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataset := fs.String("dataset", strings.Join(DefaultSets, ","), "comma-separated dataset names or paths")
	dataDir := fs.String("data-dir", DefaultDataDir, "directory holding downloaded datasets")
	dsn := fs.String("dsn", defaultDSN(), "PostgreSQL admin DSN")
	seed := fs.Int64("seed", 42, "fixed seed for generated event timestamps")
	repeats := fs.Int("repeats", 3, "number of repeated passes; reports mean, stddev and spread")
	limit := fs.Int("limit", 0, "maximum instances to evaluate (0 = all)")
	tag := fs.String("tag", "run", "report tag used in the file name (name a baseline explicitly, e.g. -lexical-baseline -tag baseline-p0)")
	outDir := fs.String("out", "reports", "report output directory")
	judgeName := fs.String("judge", "none", "answer judge: none or model (model uses the configured LLM (ONEMEM_LLM_*))")
	lexical := fs.Bool("lexical-baseline", false, "serve /v1/recall through the P0 lexical fact source only (no journal, vectors, fusion or rerank)")
	keep := fs.Bool("keep", false, "keep per-instance databases after the run")
	workDir := fs.String("work-dir", ".tmp/eval-work", "scratch directory for per-instance databases")
	timeout := fs.Duration("timeout", 30*time.Minute, "overall run timeout")
	details := fs.Bool("details", false, "include per-instance results in the JSON report")
	verbose := fs.Bool("verbose", false, "stream hub logs to stderr")
	embed := fs.Bool("embed", false, "serve recall with fact vectors from the configured embedding profile (ONEMEM_EMBEDDING_*, _DIM required)")
	rerank := fs.Bool("rerank", false, "enable policy retrieval.rerank with the configured rerank profile (ONEMEM_RERANK_*)")
	rerankTimeout := fs.Int("rerank-timeout-ms", policy.DefaultRerankTimeoutMS, "retrieval.rerank.timeout_ms for -rerank")
	rerankTopIn := fs.Int("rerank-top-in", policy.DefaultRerankTopIn, "retrieval.rerank.top_in for -rerank")
	rerankDocChars := fs.Int("rerank-max-doc-chars", policy.DefaultRerankMaxDocChars, "retrieval.rerank.max_doc_chars for -rerank: characters of each candidate sent to the reranker")
	extractRun := fs.Bool("extract", false, "run the extraction pipeline with the LLM (ONEMEM_LLM_*) after ingest; note events are not ingested")
	calibrate := fs.Bool("judge-calibration", true, "with -judge model, grade constructed texts of known grade first and print the judge's accuracy next to every judged metric")
	cassettePath := fs.String("cassette", "", "JSON-lines file of model answers: record writes it, replay answers from it without model servers")
	cassetteMode := fs.String("cassette-mode", "", "record, resume (continue an interrupted record) or replay; requires -cassette")
	extractAccept := fs.Float64("extract-accept", consolidate.DefaultRules().MinConfidence, "auto-accept confidence floor for -extract")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *judgeName != "none" && *judgeName != "model" {
		return fmt.Errorf("judge %q is not implemented; use none or model", *judgeName)
	}
	if *repeats < 1 {
		return fmt.Errorf("repeats must be at least 1")
	}
	if *lexical {
		if provider := os.Getenv("ONEMEM_EMBEDDING_PROVIDER"); provider != "" && provider != "none" {
			return fmt.Errorf("-lexical-baseline requires an unset or none embedding provider, found %q", provider)
		}
		if *embed || *rerank {
			return fmt.Errorf("-lexical-baseline serves the P0 lexical path only; it cannot be combined with -embed or -rerank")
		}
	}
	if (*cassettePath == "") != (*cassetteMode == "") {
		return fmt.Errorf("-cassette and -cassette-mode go together")
	}
	if *extractAccept < 0 || *extractAccept > 1 {
		return fmt.Errorf("-extract-accept must be between 0 and 1, got %v", *extractAccept)
	}
	if *dsn == "" {
		return fmt.Errorf("set -dsn or ONEMEM_EVAL_DSN")
	}

	if !*verbose {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	started := time.Now()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	ds, err := LoadDataset(*dataset, *dataDir, *limit)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*workDir, 0o755); err != nil {
		return err
	}
	pol := policy.Default()
	// M1 is Recall@10; the shipped default caps top_k at 8, so the harness
	// raises the policy ceiling and records it in the report.
	pol.Retrieval.TopK = evalTopK
	need := modelNeeds{Embed: *embed, Rerank: *rerank, Chat: *judgeName == "model" || *extractRun}
	var models evalModels
	if *cassetteMode == cassetteReplay {
		cas, err := openCassette(*cassettePath, cassetteReplay)
		if err != nil {
			return err
		}
		if models, err = replayModels(cas, need); err != nil {
			return err
		}
	} else {
		if models, err = loadEvalModels(need, config.LoadModels); err != nil {
			return err
		}
		if *cassetteMode == cassetteRecord || *cassetteMode == cassetteResume {
			cas, err := openCassette(*cassettePath, *cassetteMode)
			if err != nil {
				return err
			}
			defer func() {
				if cerr := cas.Close(); cerr != nil {
					fmt.Fprintf(stderr, "memeval: cassette: %v\n", cerr)
				}
			}()
			if models, err = recordModels(cas, models); err != nil {
				return err
			}
		}
	}
	info := modelsInfo{Cassette: *cassetteMode}
	if models.Embedder != nil {
		info.Embed, info.EmbedDim, info.EmbedTimeoutMS = models.Embedder.Model(), models.Embedder.Dim(), queryTimeoutMS(models.Embedder)
	}
	if models.Reranker != nil {
		// top_out equals the request top-k so M1 stays Recall@10 with and
		// without rerank; the shipped default (8) would make it Recall@8.
		pol.Retrieval.Rerank = &policy.RerankPolicy{Enabled: true, TopIn: *rerankTopIn, TopOut: evalTopK, TimeoutMS: *rerankTimeout, MaxDocChars: *rerankDocChars}
		info.Rerank, info.RerankTopIn, info.RerankTopOut, info.RerankTimeout = models.Reranker.Model(), *rerankTopIn, evalTopK, *rerankTimeout
		info.RerankDocChars = pol.Retrieval.Rerank.DocChars()
	}
	if *extractRun {
		info.Extract, info.ExtractPrompt = models.Chatter.Model(), extract.PromptVersion
		info.ExtractAccept, info.ExtractNoNotes = fmt.Sprintf("confidence >= %.2f", *extractAccept), true
	}
	if err := policy.Validate(pol); err != nil {
		return fmt.Errorf("evaluation policy: %w", err)
	}
	policyVersion, err := policy.Version(pol)
	if err != nil {
		return err
	}
	opts := options{
		DSN:           *dsn,
		Seed:          *seed,
		Repeats:       *repeats,
		WorkDir:       *workDir,
		Keep:          *keep,
		LexicalBase:   *lexical,
		Policy:        pol,
		PolicyVersion: policyVersion,
		DataDir:       *dataDir,
		Models:        models,
		Extract:       *extractRun,
		ExtractAccept: *extractAccept,
		Info:          info,
	}
	fmt.Fprintf(stdout, "dataset %s: %d instances from %d part(s)\n", *dataset, len(ds.Instances), len(ds.Parts))
	for _, part := range ds.Parts {
		fmt.Fprintf(stdout, "  %-20s %6d instances  %s\n", part.Name, part.Instances, part.Path)
	}
	runner := &runner{ds: ds, opt: opts, judge: NoneJudge{}}
	var calibration *judgeCalibration
	if *judgeName == "model" {
		runner.judge = ChatterJudge{chatter: models.Chatter}
		if *calibrate {
			calibration, err = calibrateJudge(ctx, runner.judge, ds)
			if err != nil {
				return fmt.Errorf("judge calibration: %w", err)
			}
			fmt.Fprintf(stdout, "judge calibration: %s\n", calibration.Summary())
		}
	}
	var runs []runResult
	for i := 1; i <= *repeats; i++ {
		result, err := runner.runOnce(ctx, i)
		if err != nil {
			return fmt.Errorf("run %d: %w", i, err)
		}
		runs = append(runs, result)
		printRun(stdout, result)
	}
	report := buildReport(ds, opts, runs, runner.judge.Name(), started)
	report.Tag = *tag
	attachCalibration(report, calibration)
	if *details {
		for _, run := range runs {
			report.Instances = append(report.Instances, run.instances...)
		}
	}
	jsonPath, mdPath, err := WriteReport(*outDir, report)
	if err != nil {
		return err
	}
	printSummary(stdout, report)
	fmt.Fprintf(stdout, "report: %s\n", jsonPath)
	fmt.Fprintf(stdout, "summary: %s\n", mdPath)
	return errors.Join(checkRegistryGate(report), CheckDeterminism(report))
}

// checkRegistryGate fails the command when the summary says FAIL for the
// skill/procedure gate, so a script does not have to read the text.
func checkRegistryGate(report *Report) error {
	if hit := report.Metrics.Registry; hit != nil && !hit.Passes() {
		return fmt.Errorf("skill/procedure hit %.1f%% is under the gate of %.0f%%", hit.Both.Mean*100, hit.Gate*100)
	}
	return nil
}

func defaultDSN() string {
	if dsn := os.Getenv("ONEMEM_EVAL_DSN"); dsn != "" {
		return dsn
	}
	return "postgres://postgres:onemem@127.0.0.1:5433/onemem?sslmode=disable"
}

func printSummary(w io.Writer, report *Report) {
	fmt.Fprintf(w, "\n%s/%s  policy=%s  seed=%d  runs=%d  source=%s\n",
		report.Backend, report.Arch, report.PolicyHash, report.Seed, report.Repeats, report.Source)
	if report.Metrics.M1 != nil {
		fmt.Fprintf(w, "M1 Recall@10: %.1f%% (spread %.1f pp over %d runs)\n", report.Metrics.M1.Mean*100, report.Metrics.M1.SpreadPP, report.Repeats)
		fmt.Fprintf(w, "  95%% interval %s\n", *report.Metrics.M1CI)
	}
	if report.Metrics.M3 != nil {
		fmt.Fprintf(w, "M3 token ratio: %.1f%% of full context (spread %.1f pp)\n",
			report.Metrics.M3.Mean*100, report.Metrics.M3.SpreadPP)
	}
	if report.Metrics.M4 != nil {
		fmt.Fprintf(w, "M4 latency: p95 %.1f ms, p50 %.1f ms\n", report.Metrics.M4.P95MS, report.Metrics.M4.P50MS)
	}
	fmt.Fprintf(w, "judge-backed metrics:\n%s", judgeNote(report.Metrics.Judge))
	if hit := report.Metrics.Registry; hit != nil {
		verdict := "PASS"
		if !hit.Passes() {
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "skill/procedure hit (judge-free): skill %.1f%%, procedure %.1f%%, both %.1f%% over %d instances (gate %.0f%%: %s)\n",
			hit.Skill.Mean*100, hit.Procedure.Mean*100, hit.Both.Mean*100, hit.Instances, hit.Gate*100, verdict)
	}
	names := make([]string, 0, len(report.PerDataset))
	for name := range report.PerDataset {
		names = append(names, name)
	}
	for _, name := range names {
		s := report.PerDataset[name]
		if s.M1 == nil {
			continue
		}
		fmt.Fprintf(w, "  %-18s M1 %.1f%%  instances %d\n", name, s.M1.Mean*100, s.Instances)
	}
}
