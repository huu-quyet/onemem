package event

// kindRules holds the semantic checks for each of the eight v1 kinds. They are
// pure functions: anything needing the database (tenant/session ownership,
// caused_by lookup) belongs to the store layer.
var kindRules = map[Kind]func(*Event) *Error{
	KindSessionStart: validateSessionStart,
	KindSessionEnd:   validateSessionEnd,
	KindTurn:         validateTurn,
	KindToolCall:     validateToolCall,
	KindToolResult:   validateToolResult,
	KindCompaction:   validateCompaction,
	KindNote:         validateNote,
	KindDecision:     validateDecision,
}

func validateSessionStart(ev *Event) *Error {
	if ev.Session == nil || ev.Session.Source == "" {
		return invalid(CodeMissingField, "session.source", "session_start requires session.source")
	}
	if !validSessionSource(ev.Session.Source) {
		return invalid(CodeInvalidField, "session.source", "unknown source %q", ev.Session.Source)
	}
	if ev.Session.Source == SourceFork && ev.Session.ParentSessionID == "" {
		return invalid(CodeMissingField, "session.parent_session_id", "fork requires parent_session_id")
	}
	if ev.Session.ParentSessionID != "" {
		if _, err := parseUUID(ev.Session.ParentSessionID); err != nil {
			return invalid(CodeInvalidField, "session.parent_session_id", "must be a UUID")
		}
	}
	return nil
}

func validateSessionEnd(ev *Event) *Error {
	if ev.Session == nil || ev.Session.Reason == "" {
		return invalid(CodeMissingField, "session.reason", "session_end requires session.reason")
	}
	return nil
}

func validateTurn(ev *Event) *Error {
	if !ev.Role.Valid() {
		return invalid(CodeMissingField, "role", "turn requires role")
	}
	if ev.Content == nil && ev.ContentRef == nil {
		return invalid(CodeMissingField, "content", "turn requires content or content_ref")
	}
	return nil
}

func validateToolCall(ev *Event) *Error {
	if ev.Tool == nil {
		return invalid(CodeMissingField, "tool", "tool_call requires tool")
	}
	if ev.Tool.CallID == "" {
		return invalid(CodeMissingField, "tool.call_id", "tool.call_id is required")
	}
	if ev.Tool.Name == "" {
		return invalid(CodeMissingField, "tool.name", "tool.name is required")
	}
	if len(ev.Tool.Input) > MaxToolInputBytes && ev.Tool.InputRef == nil {
		return invalid(CodeInvalidField, "tool.input", "tool input over 32 KiB requires tool.input_ref")
	}
	return nil
}

func validateToolResult(ev *Event) *Error {
	if ev.Tool == nil {
		return invalid(CodeMissingField, "tool", "tool_result requires tool")
	}
	if ev.Tool.CallID == "" {
		return invalid(CodeMissingField, "tool.call_id", "tool.call_id is required")
	}
	if ev.Tool.OK == nil {
		return invalid(CodeMissingField, "tool.ok", "tool_result requires tool.ok")
	}
	if !*ev.Tool.OK && (ev.Tool.Error == nil || *ev.Tool.Error == "") {
		return invalid(CodeMissingField, "tool.error", "failed tool_result requires tool.error")
	}
	if ev.Content == nil && ev.ContentRef == nil {
		return invalid(CodeMissingField, "content", "tool_result requires content or content_ref")
	}
	return nil
}

func validateCompaction(ev *Event) *Error {
	c := ev.Compaction
	if c == nil {
		return invalid(CodeMissingField, "compaction", "compaction requires compaction")
	}
	if c.Phase != "pre" && c.Phase != "post" {
		return invalid(CodeInvalidField, "compaction.phase", "must be pre or post")
	}
	if c.Actor != "host" && c.Actor != "hub" {
		return invalid(CodeInvalidField, "compaction.actor", "must be host or hub")
	}
	if !validCompactionTrigger(c.Trigger) {
		return invalid(CodeInvalidField, "compaction.trigger", "unknown trigger %q", c.Trigger)
	}
	if c.Capture != "" && !validCapture(c.Capture) {
		return invalid(CodeInvalidField, "compaction.capture", "must be synchronous or posthoc")
	}
	if c.Strategy != "" && c.Strategy != "host" && c.Strategy != "hub" && c.Strategy != "hybrid" {
		return invalid(CodeInvalidField, "compaction.strategy", "must be host, hub or hybrid")
	}
	if c.Phase == "pre" && (c.CoveredFromSeq == nil || c.CoveredToSeq == nil || c.TokensBefore == nil) {
		return invalid(CodeMissingField, "compaction", "pre requires covered_from_seq, covered_to_seq, tokens_before")
	}
	if c.Phase == "post" && (c.Summary == nil || c.TokensAfter == nil) {
		return invalid(CodeMissingField, "compaction", "post requires summary and tokens_after")
	}
	if c.CoveredFromSeq != nil && c.CoveredToSeq != nil && *c.CoveredFromSeq > *c.CoveredToSeq {
		return invalid(CodeInvalidField, "compaction.covered_from_seq", "must be <= covered_to_seq")
	}
	return nil
}

func validateNote(ev *Event) *Error {
	if ev.Content == nil {
		return invalid(CodeMissingField, "content", "note requires content")
	}
	if ev.Note != nil {
		if len(ev.Note.Tags) > MaxTags {
			return invalid(CodeInvalidField, "note.tags", "at most %d tags", MaxTags)
		}
		if ev.Note.Visibility != "" && ev.Note.Visibility != "private" && ev.Note.Visibility != "shared" {
			return invalid(CodeInvalidField, "note.visibility", "must be private or shared")
		}
	}
	return nil
}

func validateDecision(ev *Event) *Error {
	if ev.Content == nil {
		return invalid(CodeMissingField, "content", "decision requires content")
	}
	if ev.Decision == nil || ev.Decision.Status == "" {
		return invalid(CodeMissingField, "decision.status", "decision requires decision.status")
	}
	if !validDecisionStatus(ev.Decision.Status) {
		return invalid(CodeInvalidField, "decision.status", "unknown status %q", ev.Decision.Status)
	}
	if ev.Decision.SupersedesEventID != "" {
		if _, err := parseUUID(ev.Decision.SupersedesEventID); err != nil {
			return invalid(CodeInvalidField, "decision.supersedes_event_id", "must be a UUID")
		}
	}
	return nil
}

func validSessionSource(s SessionSource) bool {
	switch s {
	case SourceStartup, SourceResume, SourceClear, SourceCompact, SourceFork:
		return true
	}
	return false
}

func validCompactionTrigger(t string) bool {
	switch t {
	case "manual", "auto", "threshold", "overflow", "unknown":
		return true
	}
	return false
}

func validCapture(c string) bool { return c == "synchronous" || c == "posthoc" }

func validDecisionStatus(s string) bool {
	switch s {
	case "proposed", "accepted", "rejected", "superseded":
		return true
	}
	return false
}
