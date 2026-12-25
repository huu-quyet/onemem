package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

func TestRecallAt10(t *testing.T) {
	gold := map[string]bool{"b": true, "c": true}
	ranked := []string{"a", "b", "b", "c"}
	if hits := recallAt10(gold, ranked); hits != 2 {
		t.Fatalf("hits = %d, want 2 (deduplicated sessions)", hits)
	}
	// Rank is measured after deduplication, so a session first seen at
	// position 12 does not count even if it appears repeatedly before that.
	var deep []string
	for i := 0; i < 10; i++ {
		deep = append(deep, fmt.Sprintf("s%d", i))
	}
	deep = append(deep, "b")
	if hits := recallAt10(gold, deep); hits != 0 {
		t.Fatalf("hits = %d, want 0 beyond rank 10", hits)
	}
	if hits := recallAt10(map[string]bool{}, ranked); hits != 0 {
		t.Fatalf("empty gold produced %d hits", hits)
	}
}

func TestPercentile(t *testing.T) {
	values := []float64{1, 2, 3, 4, 5}
	if got := percentile(values, 50); got != 3 {
		t.Fatalf("p50 = %v, want 3", got)
	}
	if got := percentile(values, 95); got != 5 {
		t.Fatalf("p95 = %v, want 5", got)
	}
	if got := percentile(nil, 95); got != 0 {
		t.Fatalf("empty percentile = %v, want 0", got)
	}
}

func TestBuildRunAggregates(t *testing.T) {
	results := []instanceResult{
		{Dataset: "d", Abstain: false, Gold: 2, Hits: 2, Recall: 1, Scored: true, FullTokens: 100, InjectedTokens: 25, Turns: 4, LatencyMS: 10},
		{Dataset: "d", Abstain: false, Gold: 2, Hits: 1, Recall: 0.5, Scored: true, FullTokens: 300, InjectedTokens: 75, Turns: 4, LatencyMS: 20},
		{Dataset: "d", Abstain: true, Empty: true, LatencyMS: 30},
	}
	run := buildRun(1, results)
	if run.M1Instances != 2 {
		t.Fatalf("scored instances = %d, want 2 (abstention excluded)", run.M1Instances)
	}
	if math.Abs(run.M1-0.75) > 1e-9 {
		t.Fatalf("M1 = %v, want 0.75", run.M1)
	}
	if math.Abs(run.M3Ratio-0.25) > 1e-9 {
		t.Fatalf("M3 = %v, want 0.25", run.M3Ratio)
	}
	if run.M4P95MS <= 0 {
		t.Fatalf("p95 = %v, want positive", run.M4P95MS)
	}
}

func TestCombineDetectsSpread(t *testing.T) {
	runs := []runResult{
		{Run: 1, M1: 0.9, M3Ratio: 0.2, M4P95MS: 10, M4P50MS: 5, M4MeanMS: 6, M1Instances: 10, M3FullPer: 100, M3InjPer: 20},
		{Run: 2, M1: 0.6, M3Ratio: 0.2, M4P95MS: 10, M4P50MS: 5, M4MeanMS: 6, M1Instances: 10, M3FullPer: 100, M3InjPer: 20},
	}
	s := combine(runs, 10, "none")
	if s.M1 == nil || math.Abs(s.M1.SpreadPP-30) > 1e-9 {
		t.Fatalf("spread = %+v, want 30 pp", s.M1)
	}
	report := &Report{Repeats: 2, Metrics: s}
	if err := CheckDeterminism(report); err == nil {
		t.Fatal("expected determinism failure for a 30 pp spread")
	}
	identical := combine(runs[:1], 10, "none")
	if err := CheckDeterminism(&Report{Repeats: 2, Metrics: identical}); err != nil {
		t.Fatalf("single-run summary should pass: %v", err)
	}
}

func TestFullContextExcludesNotes(t *testing.T) {
	inst := loaders.Instance{ID: "i"}
	sessions := []loaders.Session{{
		Turns: []loaders.Turn{{Role: "user", Content: strings.Repeat("a", 400)}},
		Notes: []string{strings.Repeat("b", 400)},
	}}
	full := fullContextTokens(inst, sessions)
	if full == 0 {
		t.Fatal("full context must count turns")
	}
	if full > 200 {
		t.Fatalf("full context = %d tokens, notes must not be part of the baseline", full)
	}
}

func TestWriteReportIsReadableAndRedacted(t *testing.T) {
	dir := t.TempDir()
	report := &Report{
		SchemaVersion: 1,
		Tag:           "unit",
		Backend:       "pg",
		DSN:           redactDSN("postgres://postgres:secret@127.0.0.1:5433/onemem?sslmode=disable"),
		Metrics:       combine(nil, 0, "none"),
		PerDataset:    map[string]summary{},
	}
	if strings.Contains(report.DSN, "secret") {
		t.Fatalf("DSN leaked the password: %s", report.DSN)
	}
	jsonPath, mdPath, err := WriteReport(dir, report)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{jsonPath, mdPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("report is not valid JSON: %v", err)
	}
	if decoded["schema_version"].(float64) != 1 {
		t.Fatalf("schema_version = %v", decoded["schema_version"])
	}
	if filepath.Base(jsonPath) != "eval-"+reportDatePart(jsonPath)+"-unit.json" {
		t.Logf("report path: %s", jsonPath)
	}
}

func reportDatePart(path string) string {
	base := filepath.Base(path)
	parts := strings.Split(base, "-")
	if len(parts) < 4 {
		return ""
	}
	return strings.TrimSuffix(parts[1]+"-"+parts[2]+"-"+parts[3], ".json")
}

func TestLoadDatasetFromDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unit-set.jsonl")
	rows := []map[string]any{
		{
			"id": "x-1", "dataset": "unit", "question": "Which port?",
			"answer": "9", "category": "knowledge-update", "language": "en",
			"sessions": []map[string]any{
				{"id": "x-1-s1", "turns": []map[string]any{{"role": "user", "content": "port 8080"}}, "notes": []string{"port 8080"}},
				{"id": "x-1-s2", "turns": []map[string]any{{"role": "user", "content": "port 9"}}, "notes": []string{"port 9"}},
			},
			"gold_sessions": []string{"x-1-s2"},
		},
	}
	var b strings.Builder
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	ds, err := LoadDataset(path, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds.Instances) != 1 {
		t.Fatalf("instances = %d, want 1", len(ds.Instances))
	}
	if got := len(ds.Sessions(ds.Instances[0])); got != 2 {
		t.Fatalf("sessions = %d, want 2", got)
	}
	if ds.Instances[0].GoldSessions[0] != "x-1-s2" {
		t.Fatalf("gold = %v", ds.Instances[0].GoldSessions)
	}
}

func TestLoadDatasetRejectsMissingGold(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.jsonl")
	row := `{"id":"b","dataset":"d","question":"q","answer":"a","sessions":[{"id":"s1","turns":[{"role":"user","content":"x"}],"notes":["x"]}],"gold_sessions":["ghost"]}`
	if err := os.WriteFile(path, []byte(row+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDataset(path, "", 0); err == nil {
		t.Fatal("expected an error for a gold session that is not in the sessions")
	}
}

func TestTheCommandFailsUnderTheRegistryGate(t *testing.T) {
	report := &Report{}
	if err := checkRegistryGate(report); err != nil {
		t.Fatalf("no registry instances: %v", err)
	}
	for hit, fails := range map[float64]bool{0.69: true, RegistryHitGate: false} {
		report.Metrics.Registry = &registrySummary{Both: metricSummary{Mean: hit}, Gate: RegistryHitGate}
		var out strings.Builder
		printSummary(&out, report)
		if err := checkRegistryGate(report); (err != nil) != fails || strings.Contains(out.String(), "FAIL") != fails {
			t.Errorf("hit %v: err = %v, summary %q", hit, err, out.String())
		}
	}
}

func TestNoneJudgeIsUnavailable(t *testing.T) {
	var judge Judge = NoneJudge{}
	if judge.Name() != "none" {
		t.Fatalf("name = %s", judge.Name())
	}
	if _, err := judge.Score(context.Background(), "q", "g", "a"); err == nil {
		t.Fatal("none judge must not invent a score")
	}
}
