package recall

import (
	"context"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/tokens"
)

// Kind of a recalled habit summary.
const kindHabit = "habit"

const (
	// habitWindow keeps an old project or colleague from outranking the current
	// one for ever.
	habitWindow = 90 * 24 * time.Hour
	// habitMinTurns: something used once is not a habit.
	habitMinTurns = 2
	habitsPerKind = 5
	habitAliases  = 3
)

// habits summarizes what the user usually works with, one item per kind. It does
// not depend on the query, so it is read fresh and stays out of the caches. The
// habits come from every agent of the user, as facts do. The names are given
// without counts, so the text only changes when the ranking does.
func (s *Service) habits(ctx context.Context, scope domain.Scope) ([]Item, error) {
	since := s.now().Add(-habitWindow)
	rows, err := s.Store.Habits(ctx, scope, domain.HabitQuery{
		Since: &since, MinCount: habitMinTurns, PerKind: habitsPerKind,
	})
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, h := range rows {
		id := kindHabit + ":" + h.Kind
		if len(out) == 0 || out[len(out)-1].ID != id {
			out = append(out, Item{ID: id, Kind: kindHabit, Score: 1, Confidence: 1,
				Content: "Frequent " + strings.ReplaceAll(h.Kind, "_", " ") + ": "})
		} else {
			out[len(out)-1].Content += ", "
		}
		item := &out[len(out)-1]
		item.Content += h.Name
		if len(h.Aliases) > 0 {
			item.Content += " (also called " + strings.Join(h.Aliases[:min(len(h.Aliases), habitAliases)], ", ") + ")"
		}
		item.EventIDs = append(item.EventIDs, h.EventID)
	}
	for i := range out {
		out[i].Tokens = tokens.Estimate(out[i].Content)
	}
	return out, nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}
