package event_test

import (
	"encoding/json"
	"testing"

	"github.com/huu-quyet/onemem/internal/domain/event"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func unmarshal(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
}

func TestErrorHTTPStatus(t *testing.T) {
	cases := []struct {
		code   string
		status int
		api    string
	}{
		{event.CodeInvalidJSON, 400, "invalid_request"},
		{event.CodeContentTooLarge, 413, "payload_too_large"},
		{event.CodeTenantMismatch, 403, "tenant_mismatch"},
		{event.CodeSeqConflict, 409, "seq_conflict"},
		{event.CodeEventIDConflict, 409, "idempotency_conflict"},
		{event.CodeSecretDetected, 422, "unprocessable_event"},
	}
	for _, tc := range cases {
		e := &event.Error{Code: tc.code, Message: "x"}
		if got := e.HTTPStatus(); got != tc.status {
			t.Errorf("%s status = %d want %d", tc.code, got, tc.status)
		}
		if got := e.APIErrorCode(); got != tc.api {
			t.Errorf("%s api code = %s want %s", tc.code, got, tc.api)
		}
	}
}
