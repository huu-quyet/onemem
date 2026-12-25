package event

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Validation codes of the event contract. Keep them stable: clients
// branch on the code, not on the message.
const (
	CodeInvalidJSON              = "invalid_json"
	CodeUnsupportedSchemaVersion = "unsupported_schema_version"
	CodeUnsupportedKind          = "unsupported_kind"
	CodeMissingField             = "missing_field"
	CodeInvalidField             = "invalid_field"
	CodeContentTooLarge          = "content_too_large"
	CodeTenantMismatch           = "tenant_mismatch"
	CodeSessionMismatch          = "session_mismatch"
	CodeEventIDConflict          = "event_id_conflict"
	CodeSeqConflict              = "seq_conflict"
	CodeTimestampSkew            = "timestamp_skew"
	CodeUnsupportedContentRef    = "unsupported_content_ref"
	CodeSecretDetected           = "secret_detected"
)

// Options controls checks that depend on ingestion context.
type Options struct {
	// Replay skips wall-clock skew checks for historical fixtures.
	Replay bool
	// Now overrides time.Now for tests.
	Now time.Time
}

var (
	agentIDRe         = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	sha256Re          = regexp.MustCompile(`^[a-f0-9]{64}$`)
	refURIRe          = regexp.MustCompile(`^(artifact|file|s3|gs|https?)://.+$`)
	missingPropertyRe = regexp.MustCompile(`missing property '([^']+)'`)
)

// Parse validates raw against the v1 contract and returns the typed event.
// Order: JSON → schema → identity shapes → kind semantics → size → secrets.
func Parse(raw []byte, opts Options) (*Event, error) {
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, invalid(CodeInvalidJSON, "", "body is not a JSON object")
	}
	if v, ok := probe["schema_version"]; !ok {
		return nil, invalid(CodeMissingField, "schema_version", "schema_version is required")
	} else if n, ok := v.(float64); !ok || n != 1 {
		return nil, invalid(CodeUnsupportedSchemaVersion, "schema_version", "only schema_version 1 is supported")
	}
	if k, ok := probe["kind"].(string); ok && !Kind(k).Valid() {
		return nil, invalid(CodeUnsupportedKind, "kind", "unknown kind %q", k)
	}

	sch, err := Schema()
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, invalid(CodeInvalidJSON, "", "body is not valid JSON")
	}
	if err := sch.Validate(doc); err != nil {
		return nil, classifySchemaError(err)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var ev Event
	if err := dec.Decode(&ev); err != nil {
		return nil, invalid(CodeInvalidField, "", "decode event: %v", err)
	}
	if err := ev.Validate(opts); err != nil {
		return nil, err
	}
	if err := envelopeSize(raw, &ev); err != nil {
		return nil, err
	}
	if field, kind, found := SecretInEvent(&ev); found {
		return nil, invalid(CodeSecretDetected, field, "event contains a %s credential", kind)
	}
	return &ev, nil
}

// Validate runs identity, kind and field checks on a decoded event.
func (ev *Event) Validate(opts Options) error {
	if ev.SchemaVersion != 1 {
		return invalid(CodeUnsupportedSchemaVersion, "schema_version", "only schema_version 1 is supported")
	}
	if !ev.Kind.Valid() {
		return invalid(CodeUnsupportedKind, "kind", "unknown kind %q", ev.Kind)
	}
	for field, value := range map[string]string{
		"event_id": ev.EventID, "tenant_id": ev.TenantID, "user_id": ev.UserID,
		"session_id": ev.SessionID,
	} {
		if value == "" {
			return invalid(CodeMissingField, field, "%s is required", field)
		}
		if _, err := parseUUID(value); err != nil {
			return invalid(CodeInvalidField, field, "must be a UUID")
		}
	}
	if !agentIDRe.MatchString(ev.AgentID) {
		return invalid(CodeInvalidField, "agent_id", "must match ^[a-z][a-z0-9-]{1,31}$")
	}
	if ev.BranchID == "" {
		ev.BranchID = ZeroBranchID
	} else if ev.BranchID != ZeroBranchID {
		return invalid(CodeInvalidField, "branch_id", "branch_id must be %s: branches are not supported", ZeroBranchID)
	}
	if ev.Seq != nil && *ev.Seq < 0 {
		return invalid(CodeInvalidField, "seq", "seq must be >= 0")
	}
	if ev.ParentRunID != "" && (ev.RunID == "" || ev.RunID == ev.ParentRunID) {
		return invalid(CodeInvalidField, "parent_run_id", "needs a run_id that differs from it")
	}
	if ev.Ts == "" {
		return invalid(CodeMissingField, "ts", "ts is required")
	}
	ts, err := time.Parse(time.RFC3339Nano, ev.Ts)
	if err != nil {
		return invalid(CodeInvalidField, "ts", "must be RFC3339")
	}
	if !opts.Replay {
		now := opts.Now
		if now.IsZero() {
			now = time.Now()
		}
		if d := now.Sub(ts); d > MaxSkewHours*time.Hour || d < -MaxSkewHours*time.Hour {
			return invalid(CodeTimestampSkew, "ts", "timestamp is more than %dh from server time", MaxSkewHours)
		}
	}
	if ev.CausedBy != nil {
		if _, err := parseUUID(*ev.CausedBy); err != nil {
			return invalid(CodeInvalidField, "caused_by", "must be a UUID")
		}
	}
	if ev.Content != nil && len([]byte(*ev.Content)) > MaxContentBytes {
		return invalid(CodeContentTooLarge, "content", "content exceeds 256 KiB")
	}
	if ev.ContentRef != nil {
		if err := validateContentRef(ev.ContentRef, "content_ref"); err != nil {
			return err
		}
	}
	if ev.Provenance.Adapter == "" {
		return invalid(CodeMissingField, "provenance.adapter", "provenance.adapter is required")
	}
	if len(ev.Extra) > MaxExtraKeys {
		return invalid(CodeInvalidField, "extra", "at most %d extra keys", MaxExtraKeys)
	}
	for k := range ev.Extra {
		if !strings.HasPrefix(k, "host.") && !strings.HasPrefix(k, "x-") {
			return invalid(CodeInvalidField, "extra."+k, "extra keys must start with host. or x-")
		}
	}
	if size, err := ExtraSize(ev); err != nil {
		return invalid(CodeInvalidField, "extra", "cannot measure extra: %v", err)
	} else if size > MaxExtraBytes {
		return invalid(CodeInvalidField, "extra", "extra exceeds 8 KiB")
	}

	if rule, ok := kindRules[ev.Kind]; ok {
		if err := rule(ev); err != nil {
			return err
		}
	}
	return nil
}

func parseUUID(s string) (uuid.UUID, error) { return uuid.Parse(s) }

func envelopeSize(raw []byte, ev *Event) error {
	size := len(raw)
	if ev.Content != nil {
		size -= len(*ev.Content)
	}
	if size > MaxEnvelopeBytes {
		return invalid(CodeInvalidField, "envelope", "envelope exceeds 8 KiB excluding content")
	}
	return nil
}

func validateContentRef(ref *ContentRef, field string) error {
	if ref.URI == "" || ref.Sha256 == "" {
		return invalid(CodeMissingField, field, "uri and sha256 are required")
	}
	if !refURIRe.MatchString(ref.URI) {
		return invalid(CodeUnsupportedContentRef, field+".uri", "unsupported URI scheme")
	}
	if !sha256Re.MatchString(ref.Sha256) {
		return invalid(CodeInvalidField, field+".sha256", "must be 64 lowercase hex characters")
	}
	if ref.Bytes < 0 {
		return invalid(CodeInvalidField, field+".bytes", "bytes must be >= 0")
	}
	return nil
}

func classifySchemaError(err error) *Error {
	var ve *jsonschema.ValidationError
	if !asValidation(err, &ve) {
		return invalid(CodeInvalidField, "", "schema validation failed")
	}
	// v6 wraps the failing keywords in Causes; the root only says "validation
	// failed". Walk down and classify the deepest causes we can name.
	leaves := leafErrors(ve)
	var msgs []string
	for _, leaf := range leaves {
		msgs = append(msgs, leaf.Error())
	}
	all := strings.Join(msgs, "\n")

	if m := missingPropertyRe.FindStringSubmatch(all); m != nil {
		return invalid(CodeMissingField, m[1], "missing property %q", m[1])
	}
	if strings.Contains(all, "maxLength") && strings.Contains(all, "content") {
		return invalid(CodeContentTooLarge, "content", "content exceeds 256 KiB")
	}
	field := ""
	if len(leaves) > 0 {
		field = strings.Join(leaves[0].InstanceLocation, ".")
	}
	msg := all
	if msg == "" {
		msg = ve.Error()
	}
	return invalid(CodeInvalidField, field, "%s", msg)
}

func leafErrors(ve *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(ve.Causes) == 0 {
		return []*jsonschema.ValidationError{ve}
	}
	var out []*jsonschema.ValidationError
	for _, c := range ve.Causes {
		out = append(out, leafErrors(c)...)
	}
	return out
}

func asValidation(err error, target **jsonschema.ValidationError) bool {
	if ve, ok := err.(*jsonschema.ValidationError); ok {
		*target = ve
		return true
	}
	return false
}
