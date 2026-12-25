package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

func TestLoadLongMemEval(t *testing.T) {
	raw := `[{
		"question_id": "q1",
		"question_type": "single-session-user",
		"question": "Where did I put the spare key?",
		"answer": "In the blue drawer",
		"question_date": "2023/05/20 (Sat) 02:21",
		"haystack_session_ids": ["s-1", "s-2"],
		"haystack_dates": ["2023/05/01 (Mon) 10:00", "2023/05/02 (Tue) 11:00"],
		"haystack_sessions": [
			[{"role": "user", "content": "I keep the spare key in the blue drawer."}],
			[{"role": "user", "content": "The garden needs water."}, {"role": "assistant", "content": "Noted."}]
		],
		"answer_session_ids": ["s-1"]
	}]`
	instances, err := loaders.LoadLongMemEval(strings.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 {
		t.Fatalf("instances = %d, want 1", len(instances))
	}
	inst := instances[0]
	if inst.GoldSessions[0] != "s-1" {
		t.Fatalf("gold = %v", inst.GoldSessions)
	}
	if len(inst.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(inst.Sessions))
	}
	if inst.Sessions[0].Turns[0].Role != "user" {
		t.Fatalf("role = %q", inst.Sessions[0].Turns[0].Role)
	}
	if inst.Answer != "In the blue drawer" {
		t.Fatalf("answer = %q", inst.Answer)
	}
	if inst.Haystack == "" {
		t.Fatal("haystack key must be set so instances sharing a haystack reuse one hub")
	}
}

func TestLoadLongMemEvalMarksUnanswerableQuestions(t *testing.T) {
	raw := `[{"question_id":"q1","question":"a?","answer":"a","haystack_session_ids":["s"],"haystack_sessions":[[{"role":"user","content":"x"}]],"answer_session_ids":["s"]},
	         {"question_id":"q2_abs","question":"b?","answer":"not mentioned","haystack_session_ids":["s"],"haystack_sessions":[[{"role":"user","content":"y"}]],"answer_session_ids":["s"]}]`
	instances, err := loaders.LoadLongMemEval(strings.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if instances[0].Abstain || len(instances[0].GoldSessions) != 1 {
		t.Fatalf("q1 = %+v, want an answerable question", instances[0])
	}
	if !instances[1].Abstain || len(instances[1].GoldSessions) != 0 {
		t.Fatalf("q2_abs = %+v, want an abstention without gold sessions", instances[1])
	}
}

func TestLoadLongMemEvalHonoursLimit(t *testing.T) {
	raw := `[{"question_id":"q1","question":"a?","answer":"a","haystack_sessions":[[{"role":"user","content":"x"}]],"answer_session_ids":[]},
	         {"question_id":"q2","question":"b?","answer":"b","haystack_sessions":[[{"role":"user","content":"y"}]],"answer_session_ids":[]}]`
	instances, err := loaders.LoadLongMemEval(strings.NewReader(raw), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 {
		t.Fatalf("instances = %d, want 1", len(instances))
	}
}

func TestLoadLongMemEvalDropsVerbatimRepeatedSessions(t *testing.T) {
	raw := `[{"question_id":"q1","question":"q?","answer":"a",
		"haystack_session_ids":["s-1","s-2","s-1","s-2"],
		"haystack_sessions":[
			[{"role":"user","content":"same"}],
			[{"role":"user","content":"first"}],
			[{"role":"user","content":"same"}],
			[{"role":"user","content":"changed"}]
		],
		"answer_session_ids":["s-2"]}]`
	instances, err := loaders.LoadLongMemEval(strings.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range instances[0].Sessions {
		ids = append(ids, s.ID)
	}
	if got, want := strings.Join(ids, ","), "s-1,s-2,s-2#3"; got != want {
		t.Fatalf("session ids = %s, want %s", got, want)
	}
	// The harness validator rejects repeated ids; the loaded instance must pass.
	if _, err := validateInstances(instances, "longmemeval_s_cleaned.json"); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func longMemEvalArray(contents ...string) string {
	parts := make([]string, 0, len(contents))
	for i, content := range contents {
		parts = append(parts, fmt.Sprintf(
			`{"question_id":"q%d","question":"q?","answer":"a","haystack_sessions":[[{"role":"user","content":%q}]],"answer_session_ids":[]}`,
			i, content))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestLoadLongMemEvalCapsTheFile(t *testing.T) {
	raw := longMemEvalArray("one", "two", "three")
	size := int64(len(raw))

	got, err := loaders.LoadLongMemEvalCapped(strings.NewReader(raw), 0, loaders.LongMemEvalCaps{MaxTotalBytes: size})
	if err != nil || len(got) != 3 {
		t.Fatalf("file exactly at the cap: %d instances, %v", len(got), err)
	}
	_, err = loaders.LoadLongMemEvalCapped(strings.NewReader(raw), 0, loaders.LongMemEvalCaps{MaxTotalBytes: size - 1})
	if !errors.Is(err, loaders.ErrLongMemEvalTooLarge) {
		t.Fatalf("file over the cap: err = %v, want ErrLongMemEvalTooLarge", err)
	}
	// A limit that stops early never reads to the cap.
	got, err = loaders.LoadLongMemEvalCapped(strings.NewReader(raw+strings.Repeat(" ", 1<<16)), 1,
		loaders.LongMemEvalCaps{MaxTotalBytes: size})
	if err != nil || len(got) != 1 {
		t.Fatalf("limited read: %d instances, %v", len(got), err)
	}
}

func TestLoadLongMemEvalCapsOneInstance(t *testing.T) {
	small := longMemEvalArray("short", "also short")
	caps := loaders.LongMemEvalCaps{MaxInstanceBytes: 1024}
	if got, err := loaders.LoadLongMemEvalCapped(strings.NewReader(small), 0, caps); err != nil || len(got) != 2 {
		t.Fatalf("small instances: %d, %v", len(got), err)
	}
	big := longMemEvalArray("short", strings.Repeat("x", 8192), "short")
	_, err := loaders.LoadLongMemEvalCapped(strings.NewReader(big), 0, caps)
	if !errors.Is(err, loaders.ErrLongMemEvalTooLarge) {
		t.Fatalf("oversized instance: err = %v, want ErrLongMemEvalTooLarge", err)
	}
}

func TestLoadLoCoMo(t *testing.T) {
	raw := `[{
		"sample_id": "conv-1",
		"conversation": {
			"speaker_a": "Ana",
			"speaker_b": "Ben",
			"session_1_date_time": "1:56 pm on 8 May, 2023",
			"session_1": [
				{"speaker": "Ana", "dia_id": "D1:1", "text": "I adopted a greyhound named Comet."},
				{"speaker": "Ben", "dia_id": "D1:2", "text": "Lovely, how old?"}
			],
			"session_2_date_time": "2:10 pm on 9 May, 2023",
			"session_2": [
				{"speaker": "Ana", "dia_id": "D2:1", "text": "Comet is three years old."}
			],
			"session_3": [
				{"speaker": "Ben", "dia_id": "D3:1", "text": "No date on this one."}
			]
		},
		"qa": [
			{"question": "What is the dog called?", "answer": "Comet", "evidence": ["D1:1"], "category": 1},
			{"question": "What is the capital of France?", "answer": "", "evidence": [], "category": 5}
		]
	}]`
	instances, err := loaders.LoadLoCoMo(strings.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 2 {
		t.Fatalf("instances = %d, want 2 (one per QA pair)", len(instances))
	}
	first := instances[0]
	if len(first.GoldSessions) != 1 || first.GoldSessions[0] != "locomo-conv-1-s1" {
		t.Fatalf("gold = %v, want locomo-conv-1-s1", first.GoldSessions)
	}
	if len(first.Sessions) != 3 {
		t.Fatalf("sessions = %d, want 3", len(first.Sessions))
	}
	if instances[1].Category != "adversarial" || !instances[1].Abstain {
		t.Fatalf("category 5 must be an abstention: %+v", instances[1])
	}
	if len(instances[0].Haystack) == 0 {
		t.Fatal("conversation must be shared through the haystack key")
	}
}

func TestLoadMemoryAgentBench(t *testing.T) {
	raw := `{"split":"Accurate_Retrieval","context":"First paragraph.\nSecond paragraph.\nThird paragraph.","questions":["q1","q2"],"answers":[["a1"],["a2"]],"metadata":{"haystack_sessions":null,"question_types":["single","multi"]}}`
	instances, err := loaders.LoadMemoryAgentBench(strings.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 2 {
		t.Fatalf("instances = %d, want 2", len(instances))
	}
	if len(instances[0].GoldSessions) != 0 {
		t.Fatalf("gold = %v, want none when the dataset has no session labels", instances[0].GoldSessions)
	}
	if len(instances[0].Sessions) == 0 || len(instances[0].Sessions[0].Turns) != 3 {
		t.Fatalf("paragraph fallback produced %+v", instances[0].Sessions)
	}
}

func TestMemoryAgentBenchRejectsOversizedContext(t *testing.T) {
	big := strings.Repeat("x", (2<<20)+10)
	raw := `{"split":"Long_Range_Understanding","context":"` + big + `","questions":["q"],"answers":[["a"]],"metadata":{}}`
	if _, err := loaders.LoadMemoryAgentBench(strings.NewReader(raw), 0); err == nil {
		t.Fatal("expected an error for a context larger than the loader limit")
	}
}

func TestLoadMemoryAgentBenchWithSessionLabels(t *testing.T) {
	raw := `{"split":"Conflict_Resolution","context":"ignored","questions":["q"],"answers":[["a"]],"metadata":{"question_types":["conflict"],"haystack_sessions":[[{"role":"user","content":"gold fact","has_answer":true},{"role":"assistant","content":"chatter","has_answer":false}],[{"role":"user","content":"other"}]]}}`
	instances, err := loaders.LoadMemoryAgentBench(strings.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 {
		t.Fatalf("instances = %d, want 1", len(instances))
	}
	if len(instances[0].GoldSessions) != 1 {
		t.Fatalf("gold = %v, want the session with a has_answer turn", instances[0].GoldSessions)
	}
	if len(instances[0].Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(instances[0].Sessions))
	}
}
