package main

import (
	"context"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

type judgeStub struct {
	text string
	err  error
}

func (s judgeStub) Model() string { return "stub-judge" }
func (s judgeStub) Chat(context.Context, llm.ChatRequest) (llm.ChatResponse, error) {
	return llm.ChatResponse{Text: s.text}, s.err
}

func TestParseJudgeScore(t *testing.T) {
	cases := []struct {
		in      string
		want    float64
		wantErr bool
	}{
		{"1", 1, false},
		{"0.75", 0.75, false},
		{"Score: 0.5", 0.5, false},
		{"1.0 - fully correct", 1, false},
		{"0.9.", 0.9, false},
		{"2", 1, false},  // clamped
		{"-3", 0, false}, // clamped
		{"no number", 0, true},
	}
	for _, tc := range cases {
		got, err := parseJudgeScore(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("parseJudgeScore(%q) = %v, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseJudgeScore(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseJudgeScore(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestChatterJudgeNamesTheModel(t *testing.T) {
	j := ChatterJudge{chatter: judgeStub{text: "0.5"}}
	if got := j.Name(); got != "model:stub-judge" {
		t.Fatalf("Name = %q, want model:stub-judge", got)
	}
	score, err := j.Score(context.Background(), "q", "gold", "answer")
	if err != nil || score != 0.5 {
		t.Fatalf("Score = %v, %v; want 0.5, nil", score, err)
	}
}
