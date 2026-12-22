package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// DefaultDataDir is where downloaded datasets live. The directory is
// gitignored: datasets are never committed.
const DefaultDataDir = ".tmp/eval-data"

// DefaultSets are the hand-written bilingual sets that always ship with the
// repository and need no download.
var DefaultSets = []string{"knowledge-update", "abstention", "skill-procedure", "retrieval-vi-en"}

// DatasetPart records one loaded input file for the report.
type DatasetPart struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Format    string `json:"format"`
	Instances int    `json:"instances"`
}

// Dataset is the normalized evaluation corpus.
type Dataset struct {
	Parts       []DatasetPart
	Instances   []loaders.Instance
	Haystacks   map[string][]loaders.Session
	Limitations []string
}

// LoadDataset resolves a comma-separated dataset spec and parses every part.
// Built-in names resolve against dataDir; a path is used as-is.
func LoadDataset(spec, dataDir string, limit int) (*Dataset, error) {
	names := strings.Split(spec, ",")
	ds := &Dataset{Haystacks: map[string][]loaders.Session{}}
	seenInstances := map[string]bool{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		path, format, err := resolveDatasetPath(name, dataDir)
		if err != nil {
			return nil, err
		}
		part, err := loadPart(path, format, remaining(limit, len(ds.Instances)))
		if err != nil {
			return nil, err
		}
		ds.Parts = append(ds.Parts, DatasetPart{
			Name:      name,
			Path:      path,
			Format:    format,
			Instances: len(part),
		})
		ds.Limitations = append(ds.Limitations, datasetLimitations(format)...)
		for _, inst := range part {
			if seenInstances[inst.ID] {
				return nil, fmt.Errorf("duplicate instance id %q in %s", inst.ID, path)
			}
			seenInstances[inst.ID] = true
			if limit > 0 && len(ds.Instances) >= limit {
				break
			}
			ds.Instances = append(ds.Instances, inst)
		}
		if limit > 0 && len(ds.Instances) >= limit {
			break
		}
	}
	if len(ds.Instances) == 0 {
		return nil, fmt.Errorf("dataset spec %q resolved to zero instances", spec)
	}
	if err := ds.indexHaystacks(); err != nil {
		return nil, err
	}
	return ds, nil
}

func (ds *Dataset) indexHaystacks() error {
	for i := range ds.Instances {
		inst := &ds.Instances[i]
		if inst.Haystack == "" {
			if len(inst.Sessions) == 0 {
				return fmt.Errorf("instance %q has neither sessions nor a haystack key", inst.ID)
			}
			continue
		}
		if len(inst.Sessions) > 0 {
			if _, exists := ds.Haystacks[inst.Haystack]; !exists {
				ds.Haystacks[inst.Haystack] = inst.Sessions
			}
			// Keyed instances are served from the shared map so a conversation
			// with two hundred questions is stored once.
			inst.Sessions = nil
		}
		if len(ds.Haystacks[inst.Haystack]) == 0 {
			return fmt.Errorf("instance %q references haystack %q with no sessions", inst.ID, inst.Haystack)
		}
	}
	return nil
}

// Sessions returns the haystack for an instance.
func (ds *Dataset) Sessions(inst loaders.Instance) []loaders.Session {
	if inst.Haystack != "" {
		return ds.Haystacks[inst.Haystack]
	}
	return inst.Sessions
}

// HaystackKeys returns shared haystack keys in first-seen order.
func (ds *Dataset) HaystackKeys() []string {
	seen := map[string]bool{}
	var keys []string
	for _, inst := range ds.Instances {
		if inst.Haystack == "" || seen[inst.Haystack] {
			continue
		}
		seen[inst.Haystack] = true
		keys = append(keys, inst.Haystack)
	}
	return keys
}

// remaining converts an overall limit into a per-part limit; zero means all.
func remaining(limit, loaded int) int {
	if limit <= 0 {
		return 0
	}
	left := limit - loaded
	if left < 0 {
		return 0
	}
	return left
}

func resolveDatasetPath(name, dataDir string) (path, format string, err error) {
	candidates := []string{name}
	if !strings.ContainsAny(name, `/\`) {
		candidates = append(candidates,
			filepath.Join(dataDir, name),
			filepath.Join(dataDir, name+".json"),
			filepath.Join(dataDir, name+".jsonl"),
			filepath.Join("test", "eval", "data", name+".jsonl"),
		)
	}
	for _, candidate := range candidates {
		info, statErr := os.Stat(candidate)
		if statErr != nil || info.IsDir() {
			continue
		}
		return candidate, detectFormat(candidate), nil
	}
	return "", "", fmt.Errorf("dataset %q not found (looked in %s); see docs/testing.md §15", name, dataDir)
}

func detectFormat(path string) string {
	base := strings.ToLower(filepath.Base(path))
	switch {
	case strings.HasPrefix(base, "longmemeval"):
		return "longmemeval"
	case strings.HasPrefix(base, "locomo"):
		return "locomo"
	case strings.HasPrefix(base, "memoryagentbench"):
		return "memoryagentbench"
	default:
		return "jsonl"
	}
}

func loadPart(path, format string, limit int) ([]loaders.Instance, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open dataset: %w", err)
	}
	defer file.Close()
	switch format {
	case "longmemeval":
		instances, err := loaders.LoadLongMemEval(file, limit)
		if err != nil {
			return nil, err
		}
		return validateInstances(instances, path)
	case "locomo":
		instances, err := loaders.LoadLoCoMo(file, limit)
		if err != nil {
			return nil, err
		}
		return validateInstances(instances, path)
	case "memoryagentbench":
		instances, err := loaders.LoadMemoryAgentBench(file, limit)
		if err != nil {
			return nil, err
		}
		return validateInstances(instances, path)
	default:
		return loadJSONL(file, path)
	}
}

func loadJSONL(file *os.File, path string) ([]loaders.Instance, error) {
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	var instances []loaders.Instance
	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "//") {
			continue
		}
		var inst loaders.Instance
		if err := json.Unmarshal([]byte(text), &inst); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		instances = append(instances, inst)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return validateInstances(instances, path)
}

func validateInstances(instances []loaders.Instance, path string) ([]loaders.Instance, error) {
	for i := range instances {
		inst := &instances[i]
		if inst.ID == "" {
			inst.ID = fmt.Sprintf("%s-i%d", filepath.Base(path), i+1)
		}
		if strings.TrimSpace(inst.Question) == "" {
			return nil, fmt.Errorf("%s: instance %q has an empty question", path, inst.ID)
		}
		// Instances that share a haystack carry their sessions on the first
		// instance of the group; the shared set is validated when it is indexed.
		ids := map[string]bool{}
		for _, session := range inst.Sessions {
			if ids[session.ID] {
				return nil, fmt.Errorf("%s: instance %q repeats session id %q", path, inst.ID, session.ID)
			}
			ids[session.ID] = true
		}
		if len(inst.Sessions) == 0 && inst.Haystack == "" {
			return nil, fmt.Errorf("%s: instance %q has no sessions", path, inst.ID)
		}
		if len(inst.Sessions) > 0 {
			for _, gold := range inst.GoldSessions {
				if !ids[gold] {
					return nil, fmt.Errorf("%s: instance %q references gold session %q not in the haystack", path, inst.ID, gold)
				}
			}
		}
		if inst.Dataset == "" {
			inst.Dataset = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
	}
	return instances, nil
}

func datasetLimitations(format string) []string {
	switch format {
	case "longmemeval":
		return []string{
			"LongMemEval_S: the upstream xiaowu0162/longmemeval release is deprecated in favour of longmemeval-cleaned (MIT); numbers from the original release are indicative and not comparable with cleaned-release leaderboards.",
			"LongMemEval has no note events, so no fact is projected unless -extract runs: fused recall serves it from the event journal, and a -lexical-baseline run (fact index only) scores the empty-retrieval floor.",
		}
	case "locomo":
		return []string{
			"LoCoMo is licensed CC BY-NC 4.0: evaluation-only, never redistributed. Reports record only aggregate metrics, never conversation text.",
		}
	case "memoryagentbench":
		return []string{
			"MemoryAgentBench public Parquet splits store the haystack as one long document without session labels; M1 (session recall) is undefined for them and M6 needs a model-backed judge.",
		}
	}
	return nil
}
