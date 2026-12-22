// Package audit implements the per-tenant tamper-evident audit hash chain.
//
// Each tenant has its own chain. A row commits to the tenant, its sequence
// number, the previous row's hash, the actor/action/target fields, the detail
// document and its microsecond creation time. Because every hash includes its
// predecessor, changing or removing a row breaks verification at that row.
package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// Version is the chain payload version, part of every hashed document. It is
// bumped only if the canonical form changes.
const Version = 1

const genesisPrefix = "onemem-audit-genesis:v1:"

// Row is one linked audit row. Rows written before the chain existed carry no
// chain columns and are not part of any chain.
type Row struct {
	Seq        int64
	TenantID   string
	ActorType  string
	ActorID    string
	Action     string
	TargetType string
	TargetID   string
	Detail     json.RawMessage
	At         time.Time
	PrevHash   string
	Hash       string
}

// Genesis is the fixed prefix hash every tenant chain starts from. It binds the
// first row to the tenant identity, so rows cannot be replayed across tenants.
func Genesis(tenantID string) string {
	sum := sha256.Sum256([]byte(genesisPrefix + tenantID))
	return hex.EncodeToString(sum[:])
}

type payload struct {
	V          int             `json:"v"`
	Tenant     string          `json:"tenant"`
	Seq        int64           `json:"seq"`
	Prev       string          `json:"prev"`
	ActorType  string          `json:"actor_type"`
	ActorID    string          `json:"actor_id"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Detail     json.RawMessage `json:"detail"`
	AtMicros   int64           `json:"at_micros"`
}

// CanonicalDetail normalizes a JSON document so that object key order and
// number formatting cannot change the hash. A missing document hashes as null.
func CanonicalDetail(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage("null"), nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("audit detail is not valid json: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("audit detail has trailing data")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("canonicalize audit detail: %w", err)
	}
	return b, nil
}

// Hash computes the chain hash for r. r.PrevHash must already be set to the
// previous row's hash (or Genesis for the first row).
func Hash(r Row) (string, error) {
	detail, err := CanonicalDetail(r.Detail)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(payload{
		V:          Version,
		Tenant:     r.TenantID,
		Seq:        r.Seq,
		Prev:       r.PrevHash,
		ActorType:  r.ActorType,
		ActorID:    r.ActorID,
		Action:     r.Action,
		TargetType: r.TargetType,
		TargetID:   r.TargetID,
		Detail:     detail,
		AtMicros:   r.At.UTC().UnixMicro(),
	})
	if err != nil {
		return "", fmt.Errorf("marshal audit payload: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Break describes the first link that failed verification.
type Break struct {
	Seq    int64
	Reason string
}

// Verify walks rows in chain_seq order and returns the head hash plus the first
// broken link, if any. rows must contain only linked rows (hash not null).
func Verify(tenantID string, rows []Row) (string, *Break) {
	prev := Genesis(tenantID)
	want := int64(1)
	for _, r := range rows {
		if r.TenantID != tenantID {
			return "", &Break{Seq: r.Seq, Reason: fmt.Sprintf("row belongs to tenant %s", r.TenantID)}
		}
		if r.Seq != want {
			return "", &Break{Seq: r.Seq, Reason: fmt.Sprintf("expected chain_seq %d, got %d (missing or reordered row)", want, r.Seq)}
		}
		if r.PrevHash != prev {
			return "", &Break{Seq: r.Seq, Reason: fmt.Sprintf("prev_hash %s, want %s", short(r.PrevHash), short(prev))}
		}
		h, err := Hash(r)
		if err != nil {
			return "", &Break{Seq: r.Seq, Reason: err.Error()}
		}
		if h != r.Hash {
			return "", &Break{Seq: r.Seq, Reason: fmt.Sprintf("row hash %s, want %s (row was modified)", short(r.Hash), short(h))}
		}
		prev = r.Hash
		want++
	}
	return prev, nil
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
