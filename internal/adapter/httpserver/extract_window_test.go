package httpserver

import (
	"testing"
	"time"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func TestExtractionWindowOfAnUnorderedBatch(t *testing.T) {
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(id string, kind event.Kind, minutes int) event.Event {
		return event.Event{EventID: id, SessionID: "s", Kind: kind, Ts: base.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339Nano)}
	}
	events := []event.Event{at("end", event.KindSessionEnd, 9), at("b", event.KindTurn, 5), at("a", event.KindTurn, 1), at("dup", event.KindTurn, 0), at("c", event.KindNote, 3)}
	accepted := map[string]struct{}{"end": {}, "a": {}, "b": {}, "c": {}}
	other := at("o", event.KindTurn, 7)
	other.SessionID = "s2"
	events, accepted["o"] = append(events, other), struct{}{}
	jobs := extractionJobs(events, accepted)
	if len(jobs) != 2 || jobs[0].Trigger != "session_end" || jobs[0].SessionID != "s" || jobs[1].SessionID != "s2" || jobs[1].Trigger != "turn" {
		t.Fatalf("jobs = %+v", jobs)
	}
	if !jobs[0].WindowStart.Equal(base.Add(time.Minute)) || !jobs[0].WindowEnd.Equal(base.Add(5*time.Minute)) {
		t.Fatalf("window = %s..%s", jobs[0].WindowStart, jobs[0].WindowEnd)
	}
	if jobs := extractionJobs(events, nil); len(jobs) != 0 {
		t.Fatalf("a batch of duplicates queued %+v", jobs)
	}
}
