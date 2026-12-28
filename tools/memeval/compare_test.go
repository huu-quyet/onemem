package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeReportFile(t *testing.T, name string, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func instances(edit func(rows []instanceResult)) map[string]any {
	rows := []instanceResult{
		{Dataset: "d", ID: "q1", Recall: 1, Scored: true, Returned: []string{"x", "y"}},
		{Dataset: "d", ID: "q2", Recall: 0, Scored: true, Returned: []string{}},
		{Dataset: "d", ID: "q3", Abstain: true, Returned: []string{"z"}},
	}
	if edit != nil {
		edit(rows)
	}
	return map[string]any{"instances": rows}
}

func TestCompareReportsWhatChanged(t *testing.T) {
	a := writeReportFile(t, "a.json", instances(nil))
	b := writeReportFile(t, "b.json", instances(func(rows []instanceResult) {
		rows[0].Recall = 0
		rows[1].Recall = 1
		rows[2].Returned = []string{"w"}
	}))
	var out bytes.Buffer
	if err := runCompare([]string{"-fail-on-change", a, b}, &out, &out); !errors.Is(err, errReportsDiffer) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"B - A +0.0 pp", "better in B: 1  q2", "worse in B: 1  q1", "returned items changed: 1  q3", "not scored on both sides: 1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output misses %q:\n%s", want, out.String())
		}
	}
}

func TestCompareAcceptsIdenticalReportsAndRefusesUnrecordedRankings(t *testing.T) {
	a := writeReportFile(t, "a.json", instances(nil))
	var out bytes.Buffer
	if err := runCompare([]string{"-fail-on-change", a, a}, &out, &out); err != nil {
		t.Fatalf("identical reports: %v", err)
	}
	// A report without rankings cannot prove that nothing changed.
	old := writeReportFile(t, "old.json", instances(func(rows []instanceResult) { rows[0].Returned = nil }))
	if err := runCompare([]string{"-fail-on-change", old, old}, &out, &out); err == nil {
		t.Fatal("a report without returned items passed the gate")
	}
}

func TestCompareSelectsOneSystemOfAQAReport(t *testing.T) {
	path := writeReportFile(t, "qa.json", map[string]any{"systems": []qaSystemResult{
		{Name: "none", Rows: []qaRow{{ID: "q", Dataset: "d", Cluster: "q", Graded: true}}},
		{Name: "onemem", Rows: []qaRow{{ID: "q", Dataset: "d", Cluster: "q", Graded: true, Score: 1}}},
	}})
	var out bytes.Buffer
	if err := runCompare([]string{path + "#none", path + "#onemem"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "B - A +100.0 pp") {
		t.Fatalf("output:\n%s", out.String())
	}
	if err := runCompare([]string{path, path}, &out, &out); err == nil || !strings.Contains(err.Error(), "none, onemem") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompareFailsWhenAQuestionStopsBeingScored(t *testing.T) {
	a := writeReportFile(t, "a.json", instances(nil))
	b := writeReportFile(t, "b.json", instances(func(rows []instanceResult) { rows[1].Scored = false }))
	for _, order := range [][]string{{a, b}, {b, a}} {
		var out bytes.Buffer
		if err := runCompare(append([]string{"-fail-on-change"}, order...), &out, &out); !errors.Is(err, errReportsDiffer) {
			t.Fatalf("err = %v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "scored on one side only: 1  q2") {
			t.Errorf("output:\n%s", out.String())
		}
	}
}
