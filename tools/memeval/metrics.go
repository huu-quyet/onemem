package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain/tokens"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// Judge scores an answer against a gold answer. M2 (QA accuracy) and M5
// (update/abstention quality) are judge-backed metrics: without a model-backed
// implementation they are reported as not measured instead of being faked.
//
// Score grades an answerable question: 1 when answer states gold. Abstains
// grades an unanswerable one: 1 when retrieved does not answer the question.
// FreeOfOld grades an answer to a knowledge-update question that Score accepted:
// 1 when it states no older or different value next to gold.
type Judge interface {
	Name() string
	Score(ctx context.Context, question, gold, answer string) (float64, error)
	Abstains(ctx context.Context, question, retrieved string) (float64, error)
	FreeOfOld(ctx context.Context, question, gold, answer string) (float64, error)
}

// ErrJudgeUnavailable is returned by the none judge.
var ErrJudgeUnavailable = errors.New("no judge configured: model-backed scoring requires an API key ")

// NoneJudge records that judge-backed metrics were not measured.
type NoneJudge struct{}

// Name implements Judge.
func (NoneJudge) Name() string { return "none" }

// Score implements Judge.
func (NoneJudge) Score(context.Context, string, string, string) (float64, error) {
	return 0, ErrJudgeUnavailable
}

// Abstains implements Judge.
func (NoneJudge) Abstains(context.Context, string, string) (float64, error) {
	return 0, ErrJudgeUnavailable
}

// FreeOfOld implements Judge.
func (NoneJudge) FreeOfOld(context.Context, string, string, string) (float64, error) {
	return 0, ErrJudgeUnavailable
}

// instanceResult is one scored recall. It never contains dataset text: only
// identifiers, counts and timings go into a report.
type instanceResult struct {
	Dataset  string `json:"dataset"`
	ID       string `json:"id"`
	Category string `json:"category,omitempty"`
	// Cluster is the shared haystack of the question, empty when it has its own.
	Cluster string `json:"cluster,omitempty"`
	// Returned identifies the recalled items in order by a digest of their
	// content: row ids are random per run, and dataset text stays out of reports.
	Returned   []string       `json:"returned"`
	Abstain    bool           `json:"abstain,omitempty"`
	Gold       int            `json:"gold_sessions,omitempty"`
	Hits       int            `json:"gold_hits,omitempty"`
	Recall     float64        `json:"recall"`
	Scored     bool           `json:"scored"`
	Empty      bool           `json:"empty_result,omitempty"`
	Items      int            `json:"items"`
	Kinds      map[string]int `json:"-"`
	Top1HasAns bool           `json:"top1_has_answer,omitempty"`

	// JudgeScore and JudgeScored record a model-backed 0..1 grade for
	// judge-scorable instances (a gold answer present, or abstention). They
	// stay out of the JSON report because raw answers are dataset text.
	JudgeScore  float64 `json:"-"`
	JudgeScored bool    `json:"-"`
	// JudgeFailed marks an instance whose grade could not be obtained (model
	// error or an unparsable reply). It is counted, never scored as zero.
	JudgeFailed bool `json:"judge_failed,omitempty"`
	// OldFree is the FreeOfOld grade of an accepted knowledge-update answer,
	// nil when it was not asked or failed.
	OldFree       *float64 `json:"-"`
	OldFreeFailed bool     `json:"old_free_failed,omitempty"`

	// Degraded holds the degrade codes the hub returned for the measured
	// recall (for example rerank_disabled or embed_timeout), so a run that
	// silently fell back to RRF or lexical recall is visible in the report.
	Degraded []string `json:"degraded,omitempty"`

	FullTokens     int `json:"full_context_tokens"`
	InjectedTokens int `json:"injected_tokens"`
	Turns          int `json:"turns"`

	// SkillHit and ProcedureHit record whether the instance's gold registry
	// entry reached the rendered context. They need no model judge: a registry
	// name can only be injected through the skills or procedures block.
	// RegistryScored marks instances whose dataset declares gold registry
	// entries; the two gold counts say which entries the instance expects, so
	// each rate is computed over the instances that declare it.
	RegistryScored        bool `json:"registry_scored,omitempty"`
	RegistrySkillGold     int  `json:"registry_skill_gold,omitempty"`
	RegistryProcedureGold int  `json:"registry_procedure_gold,omitempty"`
	SkillHit              bool `json:"skill_hit,omitempty"`
	ProcedureHit          bool `json:"procedure_hit,omitempty"`

	LatencyMS float64 `json:"latency_ms"`
}

// cluster is the unit the question is resampled with.
func (r instanceResult) cluster() string {
	if r.Cluster != "" {
		return r.Cluster
	}
	return r.ID
}

// contentDigest names an item without revealing its text.
func contentDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:6])
}

// runResult is one full pass over the dataset.
type runResult struct {
	Run          int     `json:"run"`
	M1           float64 `json:"m1_recall_at_10"`
	M1Instances  int     `json:"m1_instances"`
	M1FullRecall float64 `json:"m1_full_recall_rate"`
	M3Ratio      float64 `json:"m3_token_ratio"`
	M3FullPer    float64 `json:"m3_full_tokens_per_turn"`
	M3InjPer     float64 `json:"m3_injected_tokens_per_turn"`
	M4P50MS      float64 `json:"m4_p50_ms"`
	M4P95MS      float64 `json:"m4_p95_ms"`
	M4MeanMS     float64 `json:"m4_mean_ms"`
	IngestMS     float64 `json:"ingest_ms"`
	// SourceKinds counts the recall item kinds the hub actually returned, so a
	// report can say whether it measured the fact index alone or a fused
	// retrieval path.
	SourceKinds map[string]int `json:"source_kinds,omitempty"`
	// Degraded counts recall degrade codes over the run's instances.
	Degraded map[string]int `json:"degraded,omitempty"`
	// Extraction and Embedded record the model-backed write path of a run
	// that enabled -extract or -embed.
	Extraction *extractionStats `json:"extraction,omitempty"`
	Embedded   *embedCounts     `json:"embedded,omitempty"`
	// MaskedTurns counts dataset texts ingested with credential-shaped strings
	// masked, as an adapter would before sending.
	MaskedTurns int `json:"masked_turns,omitempty"`

	// Registry rates are the judge-free skill/procedure hit rates: the share of
	// registry-scored instances whose gold entry was injected into block [2] or
	// [3] of the rendered context.
	RegistrySkillRate     float64 `json:"registry_skill_hit_rate"`
	RegistryProcedureRate float64 `json:"registry_procedure_hit_rate"`
	RegistryBothRate      float64 `json:"registry_both_hit_rate"`
	RegistryInstances     int     `json:"registry_instances"`

	instances []instanceResult

	// judgeScores holds the raw model-backed grades, tagged by the metric
	// family they feed; combine() turns them into the M2/M5/M6 strings.
	judgeScores []judgeScore
	// judgeFailures counts failed grades per metric family.
	judgeFailures map[string]int
	oldFree       []float64
	oldFreeFailed int
}

// embedCounts is how many rows the embedding workers wrote or failed.
type embedCounts struct {
	Embedded int `json:"embedded"`
	Failed   int `json:"failed"`
}

// judgeScore is one model-backed grade tagged with its metric family.
type judgeScore struct {
	Family string
	Score  float64
}

// summary aggregates repeated runs.
type summary struct {
	Runs int `json:"runs"`
	// M1CI is the 95% interval of the last run over questions. Spread between
	// runs says nothing about how many questions back the number.
	M1CI      *interval          `json:"m1_ci95,omitempty"`
	Instances int                `json:"instances"`
	M1        *metricSummary     `json:"m1_recall_at_10,omitempty"`
	M3        *metricSummary     `json:"m3_token_ratio,omitempty"`
	M4        *latencySummary    `json:"m4_latency_ms,omitempty"`
	Registry  *registrySummary   `json:"registry_hit,omitempty"`
	Judge     judgeSummary       `json:"judge_metrics"`
	Diag      map[string]float64 `json:"diagnostics,omitempty"`
}

// RegistryHitGate is the acceptance threshold for skill/procedure injection: a
// gold entry must reach the context for at least seventy percent of instances.
const RegistryHitGate = 0.70

// registrySummary reports the judge-free skill/procedure hit metric.
type registrySummary struct {
	Instances int           `json:"instances"`
	Skill     metricSummary `json:"skill"`
	Procedure metricSummary `json:"procedure"`
	Both      metricSummary `json:"both"`
	Gate      float64       `json:"gate"`
}

// Passes reports whether the mean both-entry rate clears the gate.
func (r registrySummary) Passes() bool { return r.Both.Mean >= r.Gate }

type metricSummary struct {
	Mean     float64 `json:"mean"`
	StdDev   float64 `json:"stddev"`
	Min      float64 `json:"min"`
	Max      float64 `json:"max"`
	SpreadPP float64 `json:"spread_percentage_points"`
}

type latencySummary struct {
	MeanMS   float64 `json:"mean"`
	StdDevMS float64 `json:"stddev"`
	P50MS    float64 `json:"p50"`
	P95MS    float64 `json:"p95"`
	MaxMS    float64 `json:"max"`
	Samples  int     `json:"samples"`
}

type judgeSummary struct {
	Judge string  `json:"judge"`
	M2    *string `json:"m2_qa_accuracy"`
	M5    *string `json:"m5_update_abstention"`
	M6    *string `json:"m6_memoryagentbench"`
	// OldFree is the share of accepted knowledge-update answers that state no
	// old value. M5 accepts an answer that also states one, so it is reported
	// apart; empty when no such answer was graded.
	OldFree string `json:"knowledge_update_free_of_old_values,omitempty"`
	// AbstentionEmpty is the judge-free companion of M5: the share of
	// unanswerable questions for which the hub recalled nothing.
	AbstentionEmpty string `json:"abstention_empty_result,omitempty"`
	// Calibration is how often the same judge gave the known-correct grade on
	// constructed texts (judge_calibration.go); empty when it was not run.
	Calibration string `json:"calibration,omitempty"`
	Note        string `json:"note,omitempty"`
}

func notMeasured(reason string) *string { return &reason }

// fullContextTokens counts the tokens a host would otherwise inject for the
// haystack: every turn plus every note.
func fullContextTokens(_ loaders.Instance, sessions []loaders.Session) int {
	total := 0
	for _, session := range sessions {
		for _, turn := range session.Turns {
			total += tokens.Estimate(turn.Content)
		}

	}
	return total
}

func turnCount(sessions []loaders.Session) int {
	total := 0
	for _, session := range sessions {
		total += len(session.Turns) + len(session.Notes)
	}
	return total
}

// recallAt10 maps recalled fact provenance back to sessions. Facts carry the
// ids of the events that produced them, and the harness knows which session
// each event belongs to, so a hit is a session-level hit without trusting any
// model output.
func recallAt10(gold map[string]bool, ranked []string) (hits int) {
	seen := map[string]bool{}
	rank := 0
	for _, session := range ranked {
		if seen[session] {
			continue
		}
		seen[session] = true
		rank++
		if rank > 10 {
			break
		}
		if gold[session] {
			hits++
		}
	}
	return hits
}

func percentile(values []float64, p int) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	index := (len(sorted) * p) / 100
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values))
}

func stddev(values []float64) float64 {
	if len(values) < 2 {
		return 0
	}
	avg := mean(values)
	square := 0.0
	for _, value := range values {
		diff := value - avg
		square += diff * diff
	}
	return math.Sqrt(square / float64(len(values)-1))
}

func sumInts(values []int) int {
	total := 0
	for _, value := range values {
		total += value
	}
	return total
}

// buildRun folds instance results into run-level metrics.
// judgeFamily names the metric a judged instance feeds. M6 is reserved for the
// MemoryAgentBench loader; everything else is M2 (QA) or M5 (update/abstention)
// by category and abstention flag.
func judgeFamily(result instanceResult) string {
	if result.Dataset == "memoryagentbench" {
		return "M6"
	}
	// M5 covers knowledge update and abstention, and the
	// skill/procedure hit set; M2 is QA
	// accuracy over conversational datasets such as LongMemEval and LoCoMo.
	if result.Abstain || result.Category == "knowledge-update" || result.Category == "skill-procedure" {
		return "M5"
	}
	return "M2"
}

func buildRun(run int, results []instanceResult) runResult {
	rr := runResult{Run: run, instances: results}
	var recalls []float64
	var full, injected, turns []int
	var latencies []float64
	fullRecall := 0
	abstain, abstainEmpty, emptyResults := 0, 0, 0
	for _, result := range results {
		full = append(full, result.FullTokens)
		injected = append(injected, result.InjectedTokens)
		turns = append(turns, result.Turns)
		latencies = append(latencies, result.LatencyMS)
		if result.Scored {
			recalls = append(recalls, result.Recall)
			if result.Recall >= 1 {
				fullRecall++
			}
		}
		if result.Abstain {
			abstain++
			if result.Empty {
				abstainEmpty++
			}
		}
		if result.Empty {
			emptyResults++
		}
		for kind, n := range result.Kinds {
			if rr.SourceKinds == nil {
				rr.SourceKinds = map[string]int{}
			}
			rr.SourceKinds[kind] += n
		}
		for _, code := range result.Degraded {
			if rr.Degraded == nil {
				rr.Degraded = map[string]int{}
			}
			rr.Degraded[code]++
		}
	}
	if len(recalls) > 0 {
		rr.M1 = mean(recalls)
		rr.M1Instances = len(recalls)
		rr.M1FullRecall = float64(fullRecall) / float64(len(recalls))
	}
	totalFull := sumInts(full)
	totalInjected := sumInts(injected)
	if totalFull > 0 {
		rr.M3Ratio = float64(totalInjected) / float64(totalFull)
	}
	totalTurns := sumInts(turns)
	if totalTurns > 0 {
		rr.M3FullPer = float64(totalFull) / float64(totalTurns)
		rr.M3InjPer = float64(totalInjected) / float64(totalTurns)
	}
	rr.M4P50MS = percentile(latencies, 50)
	rr.M4P95MS = percentile(latencies, 95)
	rr.M4MeanMS = mean(latencies)
	skillHits, procedureHits, bothHits := 0, 0, 0
	skillInstances, procedureInstances, bothInstances, registryInstances := 0, 0, 0, 0
	for _, result := range results {
		if !result.RegistryScored {
			continue
		}
		registryInstances++
		if result.RegistrySkillGold > 0 {
			skillInstances++
			if result.SkillHit {
				skillHits++
			}
		}
		if result.RegistryProcedureGold > 0 {
			procedureInstances++
			if result.ProcedureHit {
				procedureHits++
			}
		}
		if result.RegistrySkillGold > 0 && result.RegistryProcedureGold > 0 {
			bothInstances++
			if result.SkillHit && result.ProcedureHit {
				bothHits++
			}
		}
	}
	if registryInstances > 0 {
		rr.RegistryInstances = registryInstances
		if skillInstances > 0 {
			rr.RegistrySkillRate = float64(skillHits) / float64(skillInstances)
		}
		if procedureInstances > 0 {
			rr.RegistryProcedureRate = float64(procedureHits) / float64(procedureInstances)
		}
		if bothInstances > 0 {
			rr.RegistryBothRate = float64(bothHits) / float64(bothInstances)
		}
	}
	for _, result := range results {
		if result.OldFree != nil {
			rr.oldFree = append(rr.oldFree, *result.OldFree)
		}
		if result.OldFreeFailed {
			rr.oldFreeFailed++
		}
		if result.JudgeFailed {
			if rr.judgeFailures == nil {
				rr.judgeFailures = map[string]int{}
			}
			rr.judgeFailures[judgeFamily(result)]++
			continue
		}
		if !result.JudgeScored {
			continue
		}
		rr.judgeScores = append(rr.judgeScores, judgeScore{Family: judgeFamily(result), Score: result.JudgeScore})
	}
	_ = abstain
	_ = abstainEmpty
	_ = emptyResults
	return rr
}

// combine aggregates repeated runs into the report summary.
func combine(runs []runResult, instances int, judgeName string) summary {
	var m1, m3, p95, p50 []float64
	for _, run := range runs {
		if run.M1Instances > 0 {
			m1 = append(m1, run.M1)
		}
		if run.M3Ratio > 0 {
			m3 = append(m3, run.M3Ratio)
		}
		p95 = append(p95, run.M4P95MS)
		p50 = append(p50, run.M4P50MS)
	}
	s := summary{Runs: len(runs), Instances: instances, Diag: map[string]float64{}}
	if len(m1) > 0 {
		s.M1 = &metricSummary{
			Mean: mean(m1), StdDev: stddev(m1),
			Min: minFloat(m1), Max: maxFloat(m1),
			SpreadPP: (maxFloat(m1) - minFloat(m1)) * 100,
		}
	}
	if len(m3) > 0 {
		s.M3 = &metricSummary{
			Mean: mean(m3), StdDev: stddev(m3),
			Min: minFloat(m3), Max: maxFloat(m3),
			SpreadPP: (maxFloat(m3) - minFloat(m3)) * 100,
		}
	}
	s.M4 = &latencySummary{
		MeanMS: mean(p95), StdDevMS: stddev(p95),
		P50MS: mean(p50), P95MS: mean(p95), MaxMS: maxFloat(p95),
		Samples: instances,
	}
	if reg := combineRegistry(runs); reg != nil {
		s.Registry = reg
	}
	reason := "not measured: no model-backed judge is configured (judge=" + judgeName + ")"
	s.Judge = judgeSummary{
		Judge: judgeName,
		M2:    notMeasured(reason),
		M5:    notMeasured(reason),
		M6:    notMeasured(reason),
		Note:  "M2/M5/M6 require a Judge implementation; this run records only judge-free diagnostics.",
	}
	if judgeName != "none" {
		byFamily := map[string][]float64{}
		failed := map[string]int{}
		var oldFree []float64
		oldFreeFailed := 0
		for _, run := range runs {
			oldFree = append(oldFree, run.oldFree...)
			oldFreeFailed += run.oldFreeFailed
			for _, js := range run.judgeScores {
				byFamily[js.Family] = append(byFamily[js.Family], js.Score)
			}
			for family, n := range run.judgeFailures {
				failed[family] += n
			}
		}
		familyValue := func(family string) *string {
			return familyMetric(byFamily[family], failed[family], family, judgeName)
		}
		s.Judge = judgeSummary{
			Judge: judgeName,
			M2:    familyValue("M2"),
			M5:    familyValue("M5"),
			M6:    familyValue("M6"),
			Note:  "Judge scores are 0..1 means per metric family; raw answers stay out of the report.",
		}
		if len(oldFree)+oldFreeFailed > 0 {
			s.Judge.OldFree = *familyMetric(oldFree, oldFreeFailed, "old-value", judgeName)
		}
	}
	if len(runs) > 0 {
		last := runs[len(runs)-1]
		var obs []observation
		for _, result := range last.instances {
			if result.Scored {
				obs = append(obs, observation{result.cluster(), result.Recall})
			}
		}
		if len(obs) > 0 {
			ci := clusterBootstrap(obs)
			s.M1CI = &ci
		}
		abstain, abstainEmpty, empty, ku, kuHit := 0, 0, 0, 0, 0
		for _, result := range last.instances {
			if result.Abstain {
				abstain++
				if result.Empty {
					abstainEmpty++
				}
			}
			if result.Empty {
				empty++
			}
			if result.Category == "knowledge-update" && !result.Abstain {
				ku++
				if result.Top1HasAns {
					kuHit++
				}
			}
		}
		if abstain > 0 {
			s.Diag["abstention_empty_result_rate"] = float64(abstainEmpty) / float64(abstain)
			s.Diag["abstention_samples"] = float64(abstain)
			s.Judge.AbstentionEmpty = fmt.Sprintf("%.1f%% of %d unanswerable questions recalled nothing (last run)",
				float64(abstainEmpty)*100/float64(abstain), abstain)
		}
		if ku > 0 {
			s.Diag["knowledge_update_top1_contains_answer"] = float64(kuHit) / float64(ku)
			s.Diag["knowledge_update_samples"] = float64(ku)
		}
		if len(last.instances) > 0 {
			s.Diag["empty_result_rate"] = float64(empty) / float64(len(last.instances))
		}
	}
	return s
}

// familyMetric renders one judge-backed metric. Failed grades are reported
// next to the mean; they are neither dropped silently nor averaged in as zero.
func familyMetric(scores []float64, failed int, family, judgeName string) *string {
	if len(scores) == 0 {
		if failed > 0 {
			return notMeasured(fmt.Sprintf("not measured: all %d %s grades failed (judge=%s)", failed, family, judgeName))
		}
		return notMeasured("not measured: no " + family + " instance was judged")
	}
	v := fmt.Sprintf("%.1f%% over %d graded instances (judge=%s)", mean(scores)*100, len(scores), judgeName)
	if failed > 0 {
		v += fmt.Sprintf("; %d grades failed and are excluded", failed)
	}
	return &v
}

// combineRegistry aggregates the judge-free registry hit rates across runs. It
// returns nil when no run measured a dataset that declares registry entries.
func combineRegistry(runs []runResult) *registrySummary {
	var skill, procedure, both []float64
	instances := 0
	for _, run := range runs {
		if run.RegistryInstances == 0 {
			continue
		}
		instances = run.RegistryInstances
		skill = append(skill, run.RegistrySkillRate)
		procedure = append(procedure, run.RegistryProcedureRate)
		both = append(both, run.RegistryBothRate)
	}
	if len(both) == 0 {
		return nil
	}
	return &registrySummary{
		Instances: instances,
		Skill:     summarize(skill),
		Procedure: summarize(procedure),
		Both:      summarize(both),
		Gate:      RegistryHitGate,
	}
}

// summarize folds one metric's per-run values into the reported statistics.
func summarize(values []float64) metricSummary {
	return metricSummary{
		Mean: mean(values), StdDev: stddev(values),
		Min: minFloat(values), Max: maxFloat(values),
		SpreadPP: (maxFloat(values) - minFloat(values)) * 100,
	}
}

func minFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	low := values[0]
	for _, value := range values[1:] {
		if value < low {
			low = value
		}
	}
	return low
}

func maxFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	high := values[0]
	for _, value := range values[1:] {
		if value > high {
			high = value
		}
	}
	return high
}

func normalizedContains(haystack, needle string) bool {
	needle = strings.TrimSpace(needle)
	if needle == "" {
		return false
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}
