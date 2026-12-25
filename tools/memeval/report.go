package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// reportSchemaVersion changes when the JSON shape changes incompatibly.
const reportSchemaVersion = 1

// machineInfo pins the hardware a number was measured on.
type machineInfo struct {
	CPU        string `json:"cpu"`
	Cores      int    `json:"cores"`
	RAMBytes   uint64 `json:"ram_bytes"`
	OSVersion  string `json:"os_version,omitempty"`
	Hypervisor string `json:"hypervisor,omitempty"`
	// Hardware is the operator's free-text GPU/host label from
	// ONEMEM_EVAL_HARDWARE. The harness cannot probe a GPU portably, so an unset
	// variable is recorded as "unspecified" rather than guessed.
	Hardware string `json:"hardware"`
}

// hardwareEnv names the variable that labels the GPU/host of a run.
const hardwareEnv = "ONEMEM_EVAL_HARDWARE"

// maxHardwareLabel bounds the free-text label copied into the report.
const maxHardwareLabel = 200

// hardwareLabel returns the trimmed ONEMEM_EVAL_HARDWARE value, or "unspecified".
func hardwareLabel(getenv func(string) string) string {
	label := strings.TrimSpace(getenv(hardwareEnv))
	if label == "" {
		return "unspecified"
	}
	if r := []rune(label); len(r) > maxHardwareLabel {
		label = string(r[:maxHardwareLabel])
	}
	return label
}

// Report is the recorded artifact. It never includes dataset text: only
// aggregate metrics, run metadata, and (optionally) per-instance identifiers.
type Report struct {
	SchemaVersion int    `json:"schema_version"`
	Tag           string `json:"tag"`
	GeneratedAt   string `json:"generated_at"`
	Commit        string `json:"commit"`
	WorktreeDirty bool   `json:"worktree_dirty"`
	// WorktreeChanges lists the paths that were dirty at measurement time, so a
	// reader can tell whether the run measured HEAD or an uncommitted edit.
	WorktreeChanges []string    `json:"worktree_changes,omitempty"`
	GoVersion       string      `json:"go_version"`
	OS              string      `json:"os"`
	Arch            string      `json:"arch"`
	Machine         machineInfo `json:"machine"`

	Backend    string `json:"backend"`
	Profile    string `json:"profile"`
	Isolation  string `json:"isolation"`
	DSN        string `json:"dsn,omitempty"`
	PolicyHash string `json:"policy_version"`
	TopK       int    `json:"retrieval_top_k"`
	Budget     int    `json:"recall_budget_tokens"`
	Source     string `json:"retrieval_source"`
	Judge      string `json:"judge"`
	// JudgeCalibration is the judge's accuracy on constructed texts, measured
	// before the runs; nil when no model judge ran or no instance yields one.
	JudgeCalibration *judgeCalibration `json:"judge_calibration,omitempty"`
	// Models names the optional model capabilities the run used.
	Models  modelsInfo `json:"models"`
	Seed    int64      `json:"seed"`
	Repeats int        `json:"repeats"`

	Datasets    []DatasetPart `json:"datasets"`
	Limitations []string      `json:"limitations,omitempty"`

	Metrics    summary            `json:"metrics"`
	PerDataset map[string]summary `json:"per_dataset"`
	Runs       []runResult        `json:"runs"`

	DurationSeconds float64          `json:"duration_seconds"`
	Instances       []instanceResult `json:"instances,omitempty"`
}

func buildReport(ds *Dataset, opt options, runs []runResult, judge string, started time.Time) *Report {
	report := &Report{
		SchemaVersion: reportSchemaVersion,
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		Commit:        "unknown",
		GoVersion:     runtime.Version(),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Machine:       probeMachine(),
		Backend:       "postgres",
		Profile:       "postgres",
		Isolation:     isolationDescription,
		PolicyHash:    opt.PolicyVersion,
		TopK:          evalTopK,
		Budget:        evalBudgetTokens,
		Source:        sourceDescription(runs, opt.Models.Embedder != nil),
		Models:        opt.Info,
		Judge:         judge,
		Seed:          opt.Seed,
		Repeats:       opt.Repeats,
		Datasets:      ds.Parts,
		Limitations:   append(append([]string{}, ds.Limitations...), harnessLimitations...),
		PerDataset:    map[string]summary{},
		Runs:          runs,
	}
	report.Machine.Hardware = hardwareLabel(os.Getenv)
	if len(runs) > 0 && runs[len(runs)-1].MaskedTurns > 0 {
		report.Limitations = append(report.Limitations, fmt.Sprintf(
			"%d dataset texts carried credential-shaped strings (for example `sk-…`); they were masked as `[redacted:credential]` before ingest, as an adapter does, because the hub rejects such events.",
			runs[len(runs)-1].MaskedTurns))
	}
	if opt.LexicalBase {
		// The lexical baseline replaces /v1/recall with the P0 path, so the
		// source is known, not inferred from returned item kinds.
		report.Source = LexicalSource + ": P0 lexical fact index only, no journal, vectors, fusion or rerank"
	}
	report.DSN = redactDSN(opt.DSN)
	if commit, dirty, changes := gitState(); commit != "" {
		report.Commit = commit
		report.WorktreeDirty = dirty
		report.WorktreeChanges = changes
	}
	if len(runs) > 0 {
		report.Metrics = combine(runs, len(runs[0].instances), judge)
	}
	report.PerDataset = datasetSummaries(runs, judge)
	report.DurationSeconds = time.Since(started).Seconds()
	return report
}

// sourceDescription names the retrieval path from the item kinds the hub
// actually returned: a fact-only result is the lexical index, an event item
// means the server fused the journal in as well.
func sourceDescription(runs []runResult, embedder bool) string {
	provider := "embedding provider none"
	if embedder {
		provider = "fact vectors from the configured embedder"
	}
	kinds := map[string]int{}
	for _, run := range runs {
		for kind, n := range run.SourceKinds {
			kinds[kind] += n
		}
	}
	switch {
	case kinds["event"] > 0:
		return "fused: fact + journal (" + provider + ")"
	case kinds["fact"] > 0 || kinds["profile"] > 0:
		return "lexical-fts: fact index only"
	default:
		return "none: no recall items returned"
	}
}

// hardwareOrUnspecified renders reports written before the field existed.
func hardwareOrUnspecified(label string) string {
	if label == "" {
		return "unspecified"
	}
	return label
}

const isolationDescription = "one PostgreSQL database per evaluated instance, created before the pass and dropped after it"

func datasetSummaries(runs []runResult, judge string) map[string]summary {
	names := map[string]bool{}
	for _, run := range runs {
		for _, result := range run.instances {
			names[result.Dataset] = true
		}
	}
	out := map[string]summary{}
	for name := range names {
		var subsets []runResult
		count := 0
		for _, run := range runs {
			var filtered []instanceResult
			for _, result := range run.instances {
				if result.Dataset == name {
					filtered = append(filtered, result)
				}
			}
			if len(filtered) == 0 {
				continue
			}
			subsets = append(subsets, buildRun(run.Run, filtered))
			count = len(filtered)
		}
		out[name] = combine(subsets, count, judge)
	}
	return out
}

func gitState() (commit string, dirty bool, changes []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "", false, nil
	}
	commit = strings.TrimSpace(string(out))
	status, err := exec.CommandContext(ctx, "git", "status", "--porcelain").Output()
	if err != nil {
		return commit, false, nil
	}
	for _, line := range strings.Split(strings.TrimRight(string(status), "\n"), "\n") {
		if path := strings.TrimSpace(line); path != "" {
			changes = append(changes, path)
		}
	}
	return commit, len(changes) > 0, changes
}

func redactDSN(dsn string) string {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return ""
	}
	if parsed.User != nil {
		if _, hasPassword := parsed.User.Password(); hasPassword {
			parsed.User = url.UserPassword(parsed.User.Username(), "redacted")
		}
	}
	return parsed.String()
}

// WriteReport writes the JSON report and a Markdown digest atomically.
func WriteReport(dir string, report *Report) (jsonPath, mdPath string, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	date := time.Now().UTC().Format("2006-01-02")
	tag := report.Tag
	if tag == "" {
		tag = "run"
	}
	jsonPath = filepath.Join(dir, fmt.Sprintf("eval-%s-%s.json", date, tag))
	mdPath = filepath.Join(dir, fmt.Sprintf("eval-%s-%s.md", date, tag))
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := writeAtomic(jsonPath, append(raw, '\n')); err != nil {
		return "", "", err
	}
	if err := writeAtomic(mdPath, []byte(renderMarkdown(report))); err != nil {
		return "", "", err
	}
	return jsonPath, mdPath, nil
}

func writeAtomic(path string, data []byte) error {
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func renderMarkdown(report *Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Evaluation report: %s\n\n", report.Tag)
	fmt.Fprintf(&b, "Generated %s from commit `%s`%s on %s/%s (%s, %d cores, %.1f GiB RAM, hardware: %s), Go %s.\n\n",
		report.GeneratedAt, report.Commit, dirtyNote(report.WorktreeDirty), report.OS, report.Arch,
		report.Machine.CPU, report.Machine.Cores, float64(report.Machine.RAMBytes)/(1<<30),
		hardwareOrUnspecified(report.Machine.Hardware), report.GoVersion)
	if len(report.WorktreeChanges) > 0 {
		fmt.Fprintf(&b, "Dirty paths at measurement time: %s.\n\n", strings.Join(report.WorktreeChanges, ", "))
	}
	fmt.Fprintf(&b, "Backend: **%s** (%s). Policy `%s`, retrieval top-k %d, budget %d tokens, source: %s, judge: %s, seed %d, %d repeated runs.\n\n",
		report.Backend, report.Isolation, report.PolicyHash, report.TopK, report.Budget, report.Source, report.Judge, report.Seed, report.Repeats)
	fmt.Fprintf(&b, "| Metric | Value | Spread | Samples |\n|---|---|---|---|\n")
	if report.Metrics.M1 != nil {
		fmt.Fprintf(&b, "| M1 Recall@10 (session) | %.1f%% | %.1f pp | %d |\n",
			report.Metrics.M1.Mean*100, report.Metrics.M1.SpreadPP, report.Repeats)
	}
	if report.Metrics.M3 != nil {
		fmt.Fprintf(&b, "| M3 token ratio (injected/full) | %.1f%% | %.1f pp | %d |\n",
			report.Metrics.M3.Mean*100, report.Metrics.M3.SpreadPP, report.Repeats)
	}
	if report.Metrics.M4 != nil {
		fmt.Fprintf(&b, "| M4 recall latency p95 | %.1f ms (mean of runs, p50 %.1f ms) | ±%.1f ms | %d |\n",
			report.Metrics.M4.P95MS, report.Metrics.M4.P50MS, report.Metrics.M4.StdDevMS, report.Metrics.M4.Samples)
	}
	fmt.Fprintf(&b, "\n%s\n", judgeNote(report.Metrics.Judge))
	if hit := report.Metrics.Registry; hit != nil {
		fmt.Fprintf(&b, "Skill/procedure hit (judge-free, injected into blocks [2]/[3]): skill %.1f%%, procedure %.1f%%, both %.1f%% over %d instances (gate %.0f%%).\n\n",
			hit.Skill.Mean*100, hit.Procedure.Mean*100, hit.Both.Mean*100, hit.Instances, hit.Gate*100)
	}
	writeModelSection(&b, report)
	if len(report.PerDataset) > 0 {
		fmt.Fprintf(&b, "## Per dataset\n\n| Dataset | Instances | M1 | M3 | M4 p95 (ms) | Judge |\n|---|---|---|---|---|---|\n")
		names := make([]string, 0, len(report.PerDataset))
		for name := range report.PerDataset {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			s := report.PerDataset[name]
			m1, m3, m4 := "n/a", "n/a", "n/a"
			if s.M1 != nil {
				m1 = fmt.Sprintf("%.1f%%", s.M1.Mean*100)
			}
			if s.M3 != nil {
				m3 = fmt.Sprintf("%.1f%%", s.M3.Mean*100)
			}
			if s.M4 != nil {
				m4 = fmt.Sprintf("%.1f", s.M4.P95MS)
			}
			fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %s |\n", name, s.Instances, m1, m3, m4, datasetJudge(s.Judge))
		}
	}
	if len(report.Metrics.Diag) > 0 {
		fmt.Fprintf(&b, "\n## Diagnostics\n\n")
		keys := make([]string, 0, len(report.Metrics.Diag))
		for key := range report.Metrics.Diag {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(&b, "- `%s`: %.3f\n", key, report.Metrics.Diag[key])
		}
	}
	if len(report.Limitations) > 0 {
		fmt.Fprintf(&b, "\n## Limitations\n\n")
		for _, limitation := range report.Limitations {
			fmt.Fprintf(&b, "- %s\n", limitation)
		}
	}
	return b.String()
}

func dirtyNote(dirty bool) string {
	if dirty {
		return " (dirty worktree)"
	}
	return ""
}

// judgeNote renders the three judge-backed metrics, one line each, so a run
// that graded only M5 does not print M2's "not measured" as its headline.
func judgeNote(judge judgeSummary) string {
	line := func(name string, value *string) string {
		v := "not measured"
		if value != nil {
			v = *value
		}
		return fmt.Sprintf("- %s: %s\n", name, v)
	}
	out := line("M2 QA accuracy", judge.M2) + line("M5 update/abstention", judge.M5)
	if judge.OldFree != "" {
		out += "  - accepted knowledge-update answers free of old values: " + judge.OldFree + "\n"
	}
	if judge.AbstentionEmpty != "" {
		out += "  - judge-free abstention empty-result rate: " + judge.AbstentionEmpty + "\n"
	}
	out += line("M6 MemoryAgentBench", judge.M6)
	if judge.Calibration != "" {
		out += "- Judge calibration (known-correct grades on constructed texts): " + judge.Calibration + "\n"
	}
	return out
}

// datasetJudge names the judge-backed metrics a dataset produced, or "n/a"
// when none of its instances was graded.
func datasetJudge(judge judgeSummary) string {
	var parts []string
	for _, f := range []struct {
		name  string
		value *string
	}{{"M2", judge.M2}, {"M5", judge.M5}, {"M6", judge.M6}} {
		if f.value == nil || strings.HasPrefix(*f.value, "not measured: no ") || strings.HasPrefix(*f.value, "not measured: no model-backed") {
			continue
		}
		parts = append(parts, f.name+" "+*f.value)
	}
	if len(parts) == 0 {
		return "n/a"
	}
	if judge.OldFree != "" {
		parts = append(parts, "free of old values "+judge.OldFree)
	}
	if judge.AbstentionEmpty != "" {
		parts = append(parts, "empty result "+judge.AbstentionEmpty)
	}
	if judge.Calibration != "" {
		parts = append(parts, "judge calibration: "+judge.Calibration)
	}
	return strings.Join(parts, "; ")
}

// writeModelSection records the model wiring and the model-backed write path
// of the last run: extraction outcomes, embedded rows and recall degrades.
func writeModelSection(b *strings.Builder, report *Report) {
	m := report.Models
	if m == (modelsInfo{}) && len(report.Runs) == 0 {
		return
	}
	var lines []string
	if m.Embed != "" {
		lines = append(lines, fmt.Sprintf("- Embedding: `%s`, %d dimensions, query deadline %d ms", m.Embed, m.EmbedDim, m.EmbedTimeoutMS))
	}
	if m.Rerank != "" {
		lines = append(lines, fmt.Sprintf("- Rerank: `%s`, top_in %d, top_out %d, timeout %d ms, max_doc_chars %d", m.Rerank, m.RerankTopIn, m.RerankTopOut, m.RerankTimeout, m.RerankDocChars))
	}
	if m.Extract != "" {
		lines = append(lines, fmt.Sprintf("- Extraction: `%s`, prompt `%s`, auto-accept %s, note events skipped: %t", m.Extract, m.ExtractPrompt, m.ExtractAccept, m.ExtractNoNotes))
	}
	if len(report.Runs) > 0 {
		last := report.Runs[len(report.Runs)-1]
		if x := last.Extraction; x != nil {
			lines = append(lines, fmt.Sprintf("- Extraction outcome (last run): %d jobs (%d not done), %d turns, %d candidates, %d accepted, %d held, %d rejected; tiers %s; degraded %s",
				x.Jobs, x.JobsFailed, x.Turns, x.Candidates, x.Accepted, x.Held, x.Rejected, countList(x.Tiers), countList(x.Degraded)))
		}
		if e := last.Embedded; e != nil {
			lines = append(lines, fmt.Sprintf("- Embedded rows (last run): %d written, %d failed", e.Embedded, e.Failed))
		}
		if len(last.Degraded) > 0 {
			lines = append(lines, fmt.Sprintf("- Recall degrade codes (last run, per instance): %s", countList(last.Degraded)))
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(b, "## Models\n\n%s\n\n", strings.Join(lines, "\n"))
}

// countList renders a count map as "a=1, b=2", or "none".
func countList(m map[string]int) string {
	if len(m) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		parts = append(parts, fmt.Sprintf("%s=%d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

// printRun writes one progress line per run.
func printRun(w io.Writer, run runResult) {
	fmt.Fprintf(w, "run %d: M1=%.1f%% over %d instances, M3=%.1f%% of full context (%.0f -> %.0f tokens/turn), M4 p95=%.1f ms mean=%.1f ms\n",
		run.Run, run.M1*100, run.M1Instances, run.M3Ratio*100, run.M3FullPer, run.M3InjPer, run.M4P95MS, run.M4MeanMS)
}

// CheckDeterminism enforces the phase criterion: repeated runs of the same
// dataset must keep M1 and M3 within two percentage points.
func CheckDeterminism(report *Report) error {
	if report.Repeats < 2 {
		return nil
	}
	if report.Metrics.M1 != nil && report.Metrics.M1.SpreadPP > 2.0 {
		return fmt.Errorf("M1 spread %.1f pp exceeds the 2.0 pp run-to-run budget", report.Metrics.M1.SpreadPP)
	}
	if report.Metrics.M3 != nil && report.Metrics.M3.SpreadPP > 2.0 {
		return fmt.Errorf("M3 spread %.1f pp exceeds the 2.0 pp run-to-run budget", report.Metrics.M3.SpreadPP)
	}
	return nil
}

// harnessLimitations records measurement choices that affect comparability.
var harnessLimitations = []string{
	"M4 is the mean of three sequential /v1/recall calls per instance; a single call can fall below the host timer resolution.",
	"Event timestamps are rebased into the six hours before the run because P0 rejects events more than 24h from server time; dataset-relative order is preserved, absolute dates are not.",
	"M3 compares injected context tokens with the full conversation text; the hand-written sets are shorter than the recall budget, so their ratio is not comparable with long conversations.",
	"Facts are projected only from note events, so a fact-only retrieval build scores the empty-retrieval floor on turn-only datasets; retrieval_source records which path the measured run actually used.",
}
