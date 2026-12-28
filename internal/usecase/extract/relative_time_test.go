package extract

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/llm"
)

// sameVectors makes every statement look like every other one.
type sameVectors struct{}

func (sameVectors) Model() string { return "same" }
func (sameVectors) Dim() int      { return 2 }
func (sameVectors) Embed(_ context.Context, _ llm.Kind, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = []float32{1, 0}
	}
	return out, nil
}

// A statement that says "tomorrow" is wrong the day after, so it must not stay
// beside the one the model dated.
func TestADatedStatementReplacesOneWithARelativeTime(t *testing.T) {
	said := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	answer := func(statement, evidence string) string {
		return `{"candidates":[{"kind":"fact","statement":"` + statement + `","confidence":0.9,"source_turns":[0],"evidence":"` + evidence + `"}]}`
	}
	for name, tc := range map[string]struct {
		turn     string
		model    *stubChatter
		embedder llm.Embedder
		want     []string
	}{
		"model dates it": {
			"Remember that the demo is tomorrow", &stubChatter{reply: answer("The demo is on 2026-03-02.", "the demo is tomorrow")}, nil,
			[]string{"The demo is on 2026-03-02."},
		},
		"the two look alike to the embedder": {
			"Remember that the demo is tomorrow", &stubChatter{reply: answer("The demo is on 2026-03-02.", "the demo is tomorrow")}, sameVectors{},
			[]string{"The demo is on 2026-03-02."},
		},
		"Vietnamese": {
			"Ghi nhớ rằng ngày mai có demo", &stubChatter{reply: answer("Demo diễn ra ngày 2026-03-02.", "ngày mai có demo")}, nil,
			[]string{"Demo diễn ra ngày 2026-03-02."},
		},
		"the model is down": {
			"Remember that the demo is tomorrow", &stubChatter{err: stubError("down")}, nil,
			[]string{"the demo is tomorrow"},
		},
		"the model did not date it": {
			"Remember that the demo is tomorrow", &stubChatter{reply: answer("The team has a demo.", "the demo is tomorrow")}, nil,
			[]string{"the demo is tomorrow", "The team has a demo."},
		},
		"the model dated something else": {
			"Remember that the demo is tomorrow and the contract began in 2024", &stubChatter{reply: strings.Replace(answer("The contract began in 2024.", "the contract began in 2024"), "0.9", "0.5", 1)}, nil,
			[]string{"the demo is tomorrow and the contract began in 2024", "The contract began in 2024."},
		},
		"no relative time": {
			"Remember that the demo is in room 4", &stubChatter{reply: answer("The demo was planned in 2026.", "the demo is in room 4")}, nil,
			[]string{"the demo is in room 4", "The demo was planned in 2026."},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := New(Config{Chatter: tc.model, Embedder: tc.embedder})
			w := Window{Turns: []Turn{turn("ev-0", "user", "turn", tc.turn, said)}}
			var got []string
			for _, c := range e.Extract(context.Background(), testScope(), w, nil, nil).Candidates {
				got = append(got, c.Statement)
				// Only the statement that replaces another takes its confidence.
				if name == "the model dated something else" && c.Tier == TierModel && c.Confidence != 0.5 {
					t.Errorf("confidence of %q = %v", c.Statement, c.Confidence)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
