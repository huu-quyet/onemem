package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
)

// scoredRow is what a comparison needs from one question of either report kind.
type scoredRow struct {
	ID       string
	Dataset  string
	Cluster  string
	Value    float64
	Scored   bool
	Returned []string
}

// errReportsDiffer makes -fail-on-change usable as a refactoring gate.
var errReportsDiffer = errors.New("the two reports differ")

// comparison pairs two result sets by question id. Only questions scored on
// both sides enter the difference; the rest are counted, never dropped quietly.
type comparison struct {
	A, B      interval
	Delta     interval
	Better    []string
	Worse     []string
	Returned  []string
	OnlyA     []string
	OnlyB     []string
	OneSided  []string
	Unscored  int
	NoRanking int
}

func compareRows(a, b []scoredRow) comparison {
	left := map[string]scoredRow{}
	for _, row := range a {
		left[row.ID] = row
	}
	var out comparison
	var av, bv, dv []observation
	seen := map[string]bool{}
	for _, rb := range b {
		ra, ok := left[rb.ID]
		if !ok {
			out.OnlyB = append(out.OnlyB, rb.ID)
			continue
		}
		seen[rb.ID] = true
		switch {
		case ra.Returned == nil || rb.Returned == nil:
			out.NoRanking++
		case !slices.Equal(ra.Returned, rb.Returned):
			out.Returned = append(out.Returned, rb.ID)
		}
		if ra.Scored != rb.Scored {
			out.OneSided = append(out.OneSided, rb.ID)
		}
		if !ra.Scored || !rb.Scored {
			out.Unscored++
			continue
		}
		av = append(av, observation{rb.Cluster, ra.Value})
		bv = append(bv, observation{rb.Cluster, rb.Value})
		dv = append(dv, observation{rb.Cluster, rb.Value - ra.Value})
		if rb.Value > ra.Value {
			out.Better = append(out.Better, rb.ID)
		} else if rb.Value < ra.Value {
			out.Worse = append(out.Worse, rb.ID)
		}
	}
	for _, row := range a {
		if !seen[row.ID] {
			out.OnlyA = append(out.OnlyA, row.ID)
		}
	}
	out.A, out.B, out.Delta = clusterBootstrap(av), clusterBootstrap(bv), clusterBootstrap(dv)
	for _, ids := range [][]string{out.Better, out.Worse, out.Returned, out.OnlyA, out.OnlyB, out.OneSided} {
		sort.Strings(ids)
	}
	return out
}

func (c comparison) changed() bool {
	return len(c.Better)+len(c.Worse)+len(c.Returned)+len(c.OnlyA)+len(c.OnlyB)+len(c.OneSided) > 0
}

func (c comparison) write(w io.Writer) {
	fmt.Fprintf(w, "A %s\nB %s\nB - A %s\n", c.A, c.B, c.Delta.points())
	list := func(name string, ids []string) {
		fmt.Fprintf(w, "%s: %d", name, len(ids))
		if len(ids) > 0 {
			fmt.Fprintf(w, "  %s", strings.Join(ids, " "))
		}
		fmt.Fprintln(w)
	}
	list("better in B", c.Better)
	list("worse in B", c.Worse)
	list("returned items changed", c.Returned)
	if c.NoRanking > 0 {
		fmt.Fprintf(w, "returned items not recorded for %d questions\n", c.NoRanking)
	}
	if len(c.OnlyA)+len(c.OnlyB) > 0 {
		list("only in A", c.OnlyA)
		list("only in B", c.OnlyB)
	}
	if c.Unscored > 0 {
		fmt.Fprintf(w, "not scored on both sides: %d\n", c.Unscored)
	}
	if len(c.OneSided) > 0 {
		list("scored on one side only", c.OneSided)
	}
}

func (i interval) String() string {
	s := fmt.Sprintf("%.1f%%", i.Mean*100)
	if i.Low != nil {
		s += fmt.Sprintf(" [%.1f, %.1f]", *i.Low*100, *i.High*100)
	}
	return s + fmt.Sprintf(" (n=%d, clusters=%d)", i.N, i.Clusters)
}

func (i interval) points() string {
	s := fmt.Sprintf("%+.1f pp", i.Mean*100)
	if i.Low != nil {
		s += fmt.Sprintf(" [%+.1f, %+.1f]", *i.Low*100, *i.High*100)
	}
	return s
}

// runCompare implements `memeval compare A.json B.json`. A qa report holds
// several systems, so its argument is written path#system.
func runCompare(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("memeval compare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fail := fs.Bool("fail-on-change", false, "exit non-zero when any score or returned item differs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return fmt.Errorf("usage: memeval compare [-fail-on-change] A.json B.json (for a qa report: file.json#system)")
	}
	a, err := loadRows(fs.Arg(0))
	if err != nil {
		return err
	}
	b, err := loadRows(fs.Arg(1))
	if err != nil {
		return err
	}
	changed := false
	for _, name := range datasetNames(a, b) {
		c := compareRows(onlyDataset(a, name), onlyDataset(b, name))
		fmt.Fprintf(stdout, "== %s\n", name)
		c.write(stdout)
		changed = changed || c.changed()
		if *fail && c.NoRanking > 0 {
			return fmt.Errorf("%s: a report has no returned items to compare; rerun it with this version", name)
		}
	}
	if *fail && changed {
		return errReportsDiffer
	}
	return nil
}

func datasetNames(sets ...[]scoredRow) []string {
	seen := map[string]bool{}
	var names []string
	for _, rows := range sets {
		for _, row := range rows {
			if !seen[row.Dataset] {
				seen[row.Dataset] = true
				names = append(names, row.Dataset)
			}
		}
	}
	sort.Strings(names)
	return names
}

func onlyDataset(rows []scoredRow, name string) []scoredRow {
	var out []scoredRow
	for _, row := range rows {
		if row.Dataset == name {
			out = append(out, row)
		}
	}
	return out
}

func loadRows(arg string) ([]scoredRow, error) {
	path, system, _ := strings.Cut(arg, "#")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var report struct {
		Instances []instanceResult `json:"instances"`
		Systems   []qaSystemResult `json:"systems"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(report.Systems) > 0 {
		var names []string
		for _, s := range report.Systems {
			if s.Name == system {
				return qaRows(s.Rows), nil
			}
			names = append(names, s.Name)
		}
		return nil, fmt.Errorf("%s holds systems %s; name one as file.json#system", path, strings.Join(names, ", "))
	}
	if len(report.Instances) == 0 {
		return nil, fmt.Errorf("%s has no per-question results; run memeval with -details", path)
	}
	// Repeated passes hold every id once per pass; the first pass is compared.
	seen := map[string]bool{}
	var rows []scoredRow
	for _, r := range report.Instances {
		if seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		rows = append(rows, scoredRow{ID: r.ID, Dataset: r.Dataset, Cluster: r.cluster(), Value: r.Recall, Scored: r.Scored, Returned: r.Returned})
	}
	return rows, nil
}
