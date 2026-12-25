package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
)

// writtenFact is the outcome of writeFact.
type writtenFact struct {
	outcome, id, supersededID string
}

// writeFact stores one fact. The same
// statement strengthens the fact that already says so. Another value of a
// single-valued predicate ends the older value where the newer one starts, by
// the time of the evidence and not of its arrival: a session imported late
// cannot replace what was learned since. The ended fact keeps tx_to NULL,
// because the hub still believes it held then.
//
// The caller has locked the sources and the user row, which gave it now.
func writeFact(ctx context.Context, tx pgx.Tx, scope domain.Scope, in domain.FactInput, src evidence, sources []string, candidateID string, now time.Time) (writtenFact, error) {
	in.Statement = strings.TrimSpace(in.Statement)
	if in.Statement == "" {
		return writtenFact{}, errors.New("store: candidate has an empty statement")
	}
	if in.Kind == "" {
		in.Kind = "fact"
	}
	if in.ValidFrom.IsZero() {
		in.ValidFrom = src.latest
	}
	// A client clock that runs ahead must not create a fact of the future.
	from := in.ValidFrom.Truncate(time.Microsecond) // the precision PostgreSQL stores
	if from.IsZero() || from.After(now) {
		from = now
	}

	merged, err := mergeFact(ctx, tx, scope, in, src, sources, from)
	if err != nil || merged != "" {
		return writtenFact{outcome: domain.OutcomeMerged, id: merged}, err
	}
	slot, err := takeSlot(ctx, tx, scope, in, src, from)
	if err != nil {
		return writtenFact{}, err
	}
	out := writtenFact{outcome: domain.OutcomeInserted, id: event.NewUUIDv7(), supersededID: slot.replaced}
	if out.supersededID != "" {
		out.outcome = domain.OutcomeSuperseded
	}
	extra, err := factExtra(in, candidateID)
	if err != nil {
		return writtenFact{}, err
	}
	rowScope, rowKey := domain.RowScope(src.scopeKey)
	_, err = tx.Exec(ctx, `
INSERT INTO onemem.memory_facts
  (id, tenant_id, user_id, agent_id, scope, scope_key, kind, subject, predicate, object, statement,
   confidence, valid_from, valid_to, supersedes_id, source_event_ids, extra, privacy)
VALUES ($1, $2, $3, nullif($4, ''), $5, $6, $7, nullif($8, ''), nullif($9, ''), nullif($10, ''), $11,
        $12, $13, $14, nullif($15, '')::uuid, $16::text[]::uuid[], $17::jsonb,
        CASE WHEN $18 = '' THEN NULL ELSE jsonb_build_object('retention_class', $18::text) END)`,
		out.id, scope.TenantID, scope.UserID, in.AgentID, rowScope, rowKey, in.Kind, in.Subject, in.Predicate,
		in.Object, in.Statement, in.Confidence, slot.from, slot.to, slot.replaced, textArray(sources), extra,
		src.retention)
	if err != nil {
		return writtenFact{}, err
	}
	return out, linkFactEntities(ctx, tx, scope, out.id, in)
}

// mergeFact strengthens the fact that already makes the statement, and returns
// its id or "". A project never strengthens another project's fact nor a
// user-wide one. A fact that has ended is matched only by evidence from its own
// period, so extracting an old conversation again does not bring it back.
func mergeFact(ctx context.Context, tx pgx.Tx, scope domain.Scope, in domain.FactInput, src evidence, sources []string, at time.Time) (string, error) {
	rowScope, rowKey := domain.RowScope(src.scopeKey)
	var (
		id, retention string
		conf          float64
		have, tags    []string
	)
	err := tx.QueryRow(ctx, `
SELECT id::text, confidence, source_event_ids::text[], coalesce(privacy->>'retention_class', ''),
       `+factTags+`
  FROM onemem.memory_facts
 WHERE tenant_id = $1 AND user_id = $2 AND kind = $3 AND statement = $4
   AND scope = $5 AND scope_key = $6 AND tx_to IS NULL
   AND (valid_to IS NULL OR (valid_from <= $7::timestamptz + interval '1 millisecond' AND valid_to > $7))
 ORDER BY valid_to IS NOT NULL, created_at DESC
 LIMIT 1
   FOR UPDATE`, scope.TenantID, scope.UserID, in.Kind, in.Statement, rowScope, rowKey, at).
		Scan(&id, &conf, &have, &retention, &tags)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, tag := range in.Tags {
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}
	conf = domain.ReinforceConfidence(conf, in.Confidence, domain.NewEvidence(have, sources), in.ReinforceRate)
	_, err = tx.Exec(ctx, `
UPDATE onemem.memory_facts
   SET confidence = $4::float8,
       source_event_ids = $5::text[]::uuid[],
       privacy = CASE WHEN $6 = '' THEN privacy
                 ELSE coalesce(privacy, '{}'::jsonb) || jsonb_build_object('retention_class', $6::text) END,
       extra = CASE WHEN cardinality($7::text[]) = 0 THEN extra
               ELSE coalesce(extra, '{}'::jsonb) || jsonb_build_object('tags', $7::text[]) END,
       updated_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
		scope.TenantID, scope.UserID, id, conf, mergeSources(have, sources),
		stricterRetention(retention, src.retention), textArray(tags))
	return id, err
}

// slot is the period a new fact holds. to is nil while it is current.
type slot struct {
	from     time.Time
	to       *time.Time
	replaced string
}

// takeSlot fits a value of a single-valued predicate between the other values
// of that predicate, ending the one that held at its start.
func takeSlot(ctx context.Context, tx pgx.Tx, scope domain.Scope, in domain.FactInput, src evidence, from time.Time) (slot, error) {
	out := slot{from: from}
	if in.Subject == "" || in.Predicate == "" || domain.MultiValuedPredicate(in.Predicate) {
		return out, nil
	}
	rowScope, rowKey := domain.RowScope(src.scopeKey)
	rows, err := tx.Query(ctx, `
SELECT id::text, valid_from
  FROM onemem.memory_facts
 WHERE tenant_id = $1 AND user_id = $2 AND subject = $3 AND predicate = $4
   AND coalesce(object, '') <> $5 AND scope = $6 AND scope_key = $7
   AND tx_to IS NULL AND (valid_to IS NULL OR valid_to > $8)
 ORDER BY valid_from, id
   FOR UPDATE`, scope.TenantID, scope.UserID, in.Subject, in.Predicate, in.Object, rowScope, rowKey, from)
	if err != nil {
		return out, err
	}
	type value struct {
		ID   string
		From time.Time
	}
	others, err := pgx.CollectRows(rows, pgx.RowToStructByPos[value])
	if err != nil {
		return out, err
	}
	var ended []string
	for _, o := range others {
		if o.From.Equal(out.from) {
			// Two values in one instant: the one stored later is the correction.
			out.from = out.from.Add(time.Microsecond)
		}
		if !o.From.Before(out.from) {
			next := o.From
			out.to = &next
			break
		}
		ended = append(ended, o.ID)
		out.replaced = o.ID
	}
	if len(ended) == 0 {
		return out, nil
	}
	_, err = tx.Exec(ctx, `
UPDATE onemem.memory_facts SET valid_to = $3, updated_at = now()
 WHERE tenant_id = $1 AND user_id = $2 AND id = ANY($4::text[]::uuid[])`,
		scope.TenantID, scope.UserID, out.from, ended)
	return out, err
}

// factTags reads the tags of a fact row, never NULL.
const factTags = `coalesce((SELECT array_agg(t) FROM jsonb_array_elements_text(extra->'tags') AS t), '{}')`

// factExtra records the tags and the extractor provenance on the fact, so a
// later prompt change can be traced against the memories it produced.
func factExtra(in domain.FactInput, candidateID string) ([]byte, error) {
	extra := map[string]any{}
	if in.PromptVersion != "" {
		extra["prompt_version"] = in.PromptVersion
	}
	if in.Model != "" {
		extra["model"] = in.Model
	}
	if candidateID != "" {
		extra["candidate_id"] = candidateID
	}
	if len(in.Tags) > 0 {
		extra["tags"] = in.Tags
	}
	return jsonPayload(extra)
}

// mergeSources merges provenance without duplicates, bounded by the fact
// column limit.
func mergeSources(dst, extra []string) []string {
	// Never nil: a nil slice is sent as NULL and source_event_ids is NOT NULL.
	out := append([]string{}, dst...)
	for _, id := range extra {
		if len(out) >= 128 {
			break
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}
