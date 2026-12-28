package extract

import (
	"regexp"
	"slices"
)

// relativeTime matches words whose meaning moves with the day they are read.
var relativeTime = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:today|tonight|tomorrow|yesterday` +
	`|(?:next|last|this)\s+(?:week|weekend|month|year|monday|tuesday|wednesday|thursday|friday|saturday|sunday)` +
	`|\d+\s+(?:days?|weeks?|months?|years?)\s+ago|in\s+\d+\s+(?:days?|weeks?|months?)` +
	`|hôm\s+(?:nay|qua|kia)|(?:ngày|sáng|chiều|tối)\s+mai|(?:sáng|chiều|tối)\s+nay|tối\s+qua|ngày\s+(?:kia|mốt)` +
	`|(?:tuần|tháng)\s+(?:sau|tới|trước|này|rồi)|năm\s+(?:sau|tới|ngoái|nay))(?:$|[^\p{L}\p{N}])`)

var calendarYear = regexp.MustCompile(`\b(?:19|20)\d{2}\b`)

// dropUndated removes a tier 1 statement that says "tomorrow" or the like when
// the model quotes such words from the same turn and states the date they mean.
// The dated statement keeps the higher of the two confidences. With no such statement the words of
// the turn stay: losing what the user asked to keep is worse than a vague day.
func dropUndated(heuristic, model []Candidate, minConfidence float64) []Candidate {
	return slices.DeleteFunc(heuristic, func(h Candidate) bool {
		if !relativeTime.MatchString(h.Statement) {
			return false
		}
		replaced := false
		for i := range model {
			m := &model[i]
			// A preference says more than the day in it: only another profile
			// statement can stand for it.
			if h.Kind == KindProfile && m.Kind != KindProfile {
				continue
			}
			if m.Confidence < minConfidence || m.Grounding == GroundingUngrounded ||
				!relativeTime.MatchString(m.Evidence) ||
				!calendarYear.MatchString(m.Statement) || relativeTime.MatchString(m.Statement) ||
				!slices.ContainsFunc(m.SourceEventIDs, func(id string) bool { return slices.Contains(h.SourceEventIDs, id) }) {
				continue
			}
			m.Confidence = max(m.Confidence, h.Confidence)
			replaced = true
		}
		return replaced
	})
}
