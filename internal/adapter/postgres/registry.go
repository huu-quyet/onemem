package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/event"
	"github.com/huu-quyet/onemem/internal/domain/fts"
)

// skillColumns is the read projection shared by every skill query. Arrays are
// read as text[] so both backends scan the same Go types.
const skillColumns = `id::text, owner_kind, owner_agent, coalesce(owner_group, ''), name, version, description, when_to_use, content,
	coalesce(content_ref::text, ''), tags, agent_ids, domains, status,
	coalesce(supersedes_id::text, ''), source_event_ids::text[],
	coalesce(embedding_model, ''), created_at, updated_at`

const procedureColumns = `id::text, owner_kind, owner_agent, coalesce(owner_group, ''), name, version, goal, steps,
	preconditions, success_criteria, guards, branches,
	domains, agents, status, shadow_runs, shadow_successes, shadow_success_rate,
	source_event_ids::text[], coalesce(embedding_model, ''), created_at, updated_at`

// skillBody is the text the lexical index and the embedding model see.
const skillBody = `name || ' ' || description || ' ' || when_to_use || ' ' || content`

// procedureBody is the text the lexical index and the embedding model see.
// Guards are excluded: array_to_string is not immutable, so it cannot appear in
// an index expression. Guards are rendered whole instead of being searched.
const procedureBody = `name || ' ' || goal || ' ' || steps::text`

// PutSkill appends a new version of a skill.
func (s *Store) PutSkill(ctx context.Context, scope domain.Scope, in domain.SkillInput) (domain.Skill, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return domain.Skill{}, fmt.Errorf("%w: skill name is empty", domain.ErrBadRegistryState)
	}
	status := in.Status
	if status == "" {
		status = domain.RegistryDraft
	}
	if status != domain.RegistryDraft && status != domain.RegistryShadow {
		return domain.Skill{}, fmt.Errorf("%w: a new skill must be draft or shadow, not %q",
			domain.ErrBadRegistryState, status)
	}
	owner, err := ownerFor(scope, in.Owner)
	if err != nil {
		return domain.Skill{}, err
	}

	var out domain.Skill
	err = s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		if err := joinGroup(ctx, tx, scope, owner); err != nil {
			return err
		}
		id := event.NewUUIDv7()
		var contentRef any
		if len(in.ContentRef) > 0 {
			contentRef = string(in.ContentRef)
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO onemem.skills
			  (id, tenant_id, user_id, name, version, description, when_to_use, content,
			   content_ref, tags, status, supersedes_id, source_event_ids, agent_ids, domains,
			   owner_kind, owner_agent, created_by, owner_group)
			SELECT $1, $2, $3, $4, coalesce(prev.version, 0) + 1, $5, $6, $7,
			       $8::jsonb, $9::text[], $10, prev.id, $11::text[]::uuid[],
			       $12::text[], $13::text[], $14, $15, $16, $17
			  FROM (SELECT 1) AS one
			  LEFT JOIN LATERAL (
			        SELECT id, version FROM onemem.skills
			         WHERE tenant_id = $2 AND owner_kind = $14 AND owner_agent = $15
			           AND owner_group IS NOT DISTINCT FROM $17::text
			           AND user_id IS NOT DISTINCT FROM $3::uuid AND name = $4
			         ORDER BY version DESC LIMIT 1) AS prev ON true`,
			id, scope.TenantID, owner.user, name, in.Description, in.WhenToUse, in.Content,
			contentRef, textArray(in.Tags), status, stringsToUUIDs(in.SourceEventIDs),
			textArray(in.AgentIDs), textArray(in.Domains), owner.kind, owner.agent, userArg(scope), owner.group)
		if err != nil {
			return err
		}
		out, err = readSkill(ctx, tx, scope, id)
		return err
	})
	return out, err
}

// readSkill loads one skill version by id inside the caller's transaction.
func readSkill(ctx context.Context, tx pgx.Tx, scope domain.Scope, id string) (domain.Skill, error) {
	row := tx.QueryRow(ctx, `SELECT `+skillColumns+`
		  FROM onemem.skills WHERE `+readableRow+` AND id = $3`,
		scope.TenantID, userArg(scope), id)
	sk, err := scanSkill(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Skill{}, domain.ErrNotFound
	}
	return sk, err
}

// scanSkill reads skillColumns; extra receives the columns selected after them.
func scanSkill(row rowScanner, extra ...any) (domain.Skill, error) {
	var sk domain.Skill
	err := row.Scan(append([]any{&sk.ID, &sk.Owner.Kind, &sk.Owner.AgentID, &sk.Owner.GroupRef, &sk.Name, &sk.Version, &sk.Description, &sk.WhenToUse,
		&sk.Content, &sk.ContentRef, &sk.Tags, &sk.AgentIDs, &sk.Domains, &sk.Status,
		&sk.SupersedesID, &sk.SourceEventIDs, &sk.EmbeddingModel, &sk.CreatedAt, &sk.UpdatedAt}, extra...)...)
	return sk, err
}

// SkillByID reads one skill version.
func (s *Store) SkillByID(ctx context.Context, scope domain.Scope, id string) (domain.Skill, error) {
	var out domain.Skill
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var err error
		out, err = readSkill(ctx, tx, scope, id)
		return err
	})
	return out, err
}

// ListSkills lists skill versions newest first.
func (s *Store) ListSkills(ctx context.Context, scope domain.Scope, q domain.RegistryQuery) ([]domain.Skill, error) {
	var out []domain.Skill
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		args := []any{scope.TenantID, userArg(scope)}
		where := ` WHERE ` + readableRow
		where, args = appendRegistryFilters(where, args, q, "agent_ids", "domains")
		args = append(args, clampLimit(q.Limit))
		rows, err := tx.Query(ctx, `SELECT `+skillColumns+` FROM onemem.skills`+where+
			` ORDER BY name, version DESC LIMIT $`+fmt.Sprint(len(args)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sk, err := scanSkill(rows)
			if err != nil {
				return err
			}
			out = append(out, sk)
		}
		return rows.Err()
	})
	return out, err
}

// SearchSkills ranks skills lexically, or by cosine similarity when vec is set.
// The lexical pass requires every term first and falls back to any term, the
// same way fact retrieval does, so a near miss still ranks instead of vanishing.
func (s *Store) SearchSkills(ctx context.Context, scope domain.Scope, q domain.RegistryQuery, text string, vec []float32) ([]domain.SkillHit, error) {
	terms := fts.Terms(text)
	if len(vec) == 0 && len(terms) == 0 {
		return nil, nil
	}
	search := func(anyTerm bool) ([]domain.SkillHit, error) {
		var out []domain.SkillHit
		err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
			args := []any{scope.TenantID, userArg(scope)}
			where := ` WHERE ` + readableRow
			where, args = appendRegistryFilters(where, args, q, "agent_ids", "domains")
			where, args = selectable(where, args, "onemem.skills", "agent_ids", q.AgentID)
			filterWhere, filterArgs := where, append([]any(nil), args...)

			score := `ts_rank(to_tsvector('simple', ` + skillBody + `), to_tsquery('simple', $` +
				fmt.Sprint(len(args)+1) + `))`
			if len(vec) > 0 {
				args = append(args, vectorLiteral(vec))
				score = `1 - (embedding <=> $` + fmt.Sprint(len(args)) + `::vector)`
				where += ` AND embedding IS NOT NULL`
			} else {
				args = append(args, fts.PGQuery(terms, anyTerm))
				where += ` AND to_tsvector('simple', ` + skillBody + `) @@ to_tsquery('simple', $` +
					fmt.Sprint(len(args)) + `)`
			}
			limit := q.Limit
			if limit <= 0 {
				limit = 5
			}
			args = append(args, limit)

			rows, err := tx.Query(ctx, `SELECT `+skillColumns+`, `+score+` AS score
			  FROM onemem.skills AS r`+where+`
			 ORDER BY score DESC, name, version DESC LIMIT $`+fmt.Sprint(len(args)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var h domain.SkillHit
				if h.Skill, err = scanSkill(rows, &h.Score); err != nil {
					return err
				}
				out = append(out, h)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			rows.Close()
			if len(vec) == 0 {
				return nil
			}
			// Rows the embedding worker has not reached yet degrade to the
			// lexical score instead of disappearing from a vector search.
			pending, err := pendingSkillHits(ctx, tx, filterWhere, filterArgs, text)
			if err != nil {
				return err
			}
			out = mergeSkillHits(out, pending, limit)
			return nil
		})
		return out, err
	}

	out, err := search(false)
	if err == nil && len(out) == 0 && len(vec) == 0 && len(terms) > 1 {
		out, err = search(true)
	}
	return out, err
}

// SetSkillEmbedding stores the vector of one live skill version that has none
// yet. A deprecated version, an already embedded one, or another user's row
// reports ErrNotFound, so a slow worker cannot overwrite newer state.
func (s *Store) SetSkillEmbedding(ctx context.Context, scope domain.Scope, id, model string, vec []float32) error {
	if err := domain.CheckRegistryEmbedding(scope, id, vec); err != nil {
		return err
	}
	if !domain.IsUUID(id) {
		return domain.ErrNotFound
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.skills SET embedding = $3::vector, embedding_model = $4
			 WHERE `+readableRow+` AND id = $5
			   AND embedding IS NULL AND status <> 'deprecated'`,
			scope.TenantID, userArg(scope), vectorLiteral(vec), model, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

// PromoteSkill activates one draft or shadow version and retires the previous
// active version of the same name.
func (s *Store) PromoteSkill(ctx context.Context, scope domain.Scope, id string) (domain.Skill, error) {
	return s.transitionSkill(ctx, scope, id, domain.RegistryActive)
}

// DeprecateSkill retires one skill version.
func (s *Store) DeprecateSkill(ctx context.Context, scope domain.Scope, id string) (domain.Skill, error) {
	return s.transitionSkill(ctx, scope, id, domain.RegistryDeprecated)
}

func (s *Store) transitionSkill(ctx context.Context, scope domain.Scope, id, target string) (domain.Skill, error) {
	var out domain.Skill
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var (
			name, status string
			owner        rowOwner
		)
		err := tx.QueryRow(ctx, `
			SELECT name, status, owner_kind, owner_agent, owner_group, user_id::text FROM onemem.skills
			 WHERE `+readableRow+` AND id = $3 FOR UPDATE`,
			scope.TenantID, userArg(scope), id).Scan(&name, &status, &owner.kind, &owner.agent, &owner.group, &owner.user)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if owner.owner().Shared() && !scope.CanShare {
			return domain.ErrShareRequired
		}
		if status == target {
			out, err = readSkill(ctx, tx, scope, id)
			return err
		}
		switch target {
		case domain.RegistryActive:
			if status != domain.RegistryDraft && status != domain.RegistryShadow {
				return fmt.Errorf("%w: cannot activate a skill in state %q",
					domain.ErrBadRegistryState, status)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE onemem.skills SET status = 'deprecated'
				 WHERE tenant_id = $1 AND user_id IS NOT DISTINCT FROM $2::uuid AND name = $3
				   AND status = 'active' AND id <> $4 AND owner_kind = $5 AND owner_agent = $6
				   AND owner_group IS NOT DISTINCT FROM $7::text`,
				scope.TenantID, owner.user, name, id, owner.kind, owner.agent, owner.group); err != nil {
				return err
			}
		case domain.RegistryDeprecated:
			if status == domain.RegistryDeprecated {
				out, err = readSkill(ctx, tx, scope, id)
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE onemem.skills SET status = $3
			 WHERE tenant_id = $1 AND id = $2`,
			scope.TenantID, id, target); err != nil {
			return err
		}
		out, err = readSkill(ctx, tx, scope, id)
		return err
	})
	return out, err
}

// PutProcedure appends a new version of a procedure.
func (s *Store) PutProcedure(ctx context.Context, scope domain.Scope, in domain.ProcedureInput) (domain.Procedure, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return domain.Procedure{}, fmt.Errorf("%w: procedure name is empty", domain.ErrBadRegistryState)
	}
	if len(in.Steps) == 0 {
		return domain.Procedure{}, fmt.Errorf("%w: procedure steps are empty", domain.ErrBadRegistryState)
	}
	status := in.Status
	if status == "" {
		status = domain.RegistryDraft
	}
	if status != domain.RegistryDraft && status != domain.RegistryShadow {
		return domain.Procedure{}, fmt.Errorf("%w: a new procedure must be draft or shadow, not %q",
			domain.ErrBadRegistryState, status)
	}
	owner, err := ownerFor(scope, in.Owner)
	if err != nil {
		return domain.Procedure{}, err
	}

	var out domain.Procedure
	err = s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		if err := joinGroup(ctx, tx, scope, owner); err != nil {
			return err
		}
		id := event.NewUUIDv7()
		var err error
		_, err = tx.Exec(ctx, `
			INSERT INTO onemem.procedures
			  (id, tenant_id, user_id, name, version, goal, steps, preconditions,
			   success_criteria, guards, branches, domains, agents, status,
			   source_event_ids, owner_kind, owner_agent, created_by, owner_group)
			SELECT $1, $2, $3, $4, coalesce(prev.version, 0) + 1, $5, $6::jsonb,
			       $7::jsonb, $8::jsonb, $9::text[], $10::text[], $11::text[],
			       $12::text[], $13, $14::text[]::uuid[], $15, $16, $17, $18
			  FROM (SELECT 1) AS one
			  LEFT JOIN LATERAL (
			        SELECT version FROM onemem.procedures
			         WHERE tenant_id = $2 AND owner_kind = $15 AND owner_agent = $16
			           AND owner_group IS NOT DISTINCT FROM $18::text
			           AND user_id IS NOT DISTINCT FROM $3::uuid AND name = $4
			         ORDER BY version DESC LIMIT 1) AS prev ON true`,
			id, scope.TenantID, owner.user, name, in.Goal,
			jsonArray(in.Steps), jsonArray(in.Preconditions), jsonArray(in.SuccessCriteria),
			textArray(in.Guards), textArray(in.Branches), textArray(in.Domains), textArray(in.Agents), status,
			stringsToUUIDs(in.SourceEventIDs), owner.kind, owner.agent, userArg(scope), owner.group)
		if err != nil {
			return err
		}
		out, err = readProcedure(ctx, tx, scope, id)
		return err
	})
	return out, err
}

func readProcedure(ctx context.Context, tx pgx.Tx, scope domain.Scope, id string) (domain.Procedure, error) {
	row := tx.QueryRow(ctx, `SELECT `+procedureColumns+`
		  FROM onemem.procedures WHERE `+readableRow+` AND id = $3`,
		scope.TenantID, userArg(scope), id)
	p, err := scanProcedure(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Procedure{}, domain.ErrNotFound
	}
	return p, err
}

// scanProcedure reads procedureColumns; extra receives the columns after them.
func scanProcedure(row rowScanner, extra ...any) (domain.Procedure, error) {
	var (
		p        domain.Procedure
		branches []string
		steps    []string
		precond  []string
		criteria []string
	)
	err := row.Scan(append([]any{&p.ID, &p.Owner.Kind, &p.Owner.AgentID, &p.Owner.GroupRef, &p.Name, &p.Version, &p.Goal, &steps, &precond, &criteria,
		&p.Guards, &branches, &p.Domains, &p.Agents, &p.Status, &p.ShadowRuns,
		&p.ShadowSuccesses, &p.ShadowSuccessRate, &p.SourceEventIDs, &p.EmbeddingModel,
		&p.CreatedAt, &p.UpdatedAt}, extra...)...)
	if err != nil {
		return domain.Procedure{}, err
	}
	p.Steps = steps
	p.Preconditions = precond
	p.SuccessCriteria = criteria
	p.Branches = branches
	return p, nil
}

// ProcedureByID reads one procedure version.
func (s *Store) ProcedureByID(ctx context.Context, scope domain.Scope, id string) (domain.Procedure, error) {
	var out domain.Procedure
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var err error
		out, err = readProcedure(ctx, tx, scope, id)
		return err
	})
	return out, err
}

// ListProcedures lists procedure versions newest first.
func (s *Store) ListProcedures(ctx context.Context, scope domain.Scope, q domain.RegistryQuery) ([]domain.Procedure, error) {
	var out []domain.Procedure
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		args := []any{scope.TenantID, userArg(scope)}
		where := ` WHERE ` + readableRow
		where, args = appendRegistryFilters(where, args, q, "agents", "domains")
		args = append(args, clampLimit(q.Limit))
		rows, err := tx.Query(ctx, `SELECT `+procedureColumns+` FROM onemem.procedures`+where+
			` ORDER BY name, version DESC LIMIT $`+fmt.Sprint(len(args)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanProcedure(rows)
			if err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// SearchProcedures ranks procedures lexically, or by cosine similarity when vec
// is set. It uses the same all-terms-then-any-term fallback as SearchSkills.
func (s *Store) SearchProcedures(ctx context.Context, scope domain.Scope, q domain.RegistryQuery, text string, vec []float32) ([]domain.ProcedureHit, error) {
	terms := fts.Terms(text)
	if len(vec) == 0 && len(terms) == 0 {
		return nil, nil
	}
	search := func(anyTerm bool) ([]domain.ProcedureHit, error) {
		var out []domain.ProcedureHit
		err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
			args := []any{scope.TenantID, userArg(scope)}
			where := ` WHERE ` + readableRow
			where, args = appendRegistryFilters(where, args, q, "agents", "domains")
			where, args = selectable(where, args, "onemem.procedures", "agents", q.AgentID)
			filterWhere, filterArgs := where, append([]any(nil), args...)

			score := `ts_rank(to_tsvector('simple', ` + procedureBody + `), to_tsquery('simple', $` +
				fmt.Sprint(len(args)+1) + `))`
			if len(vec) > 0 {
				args = append(args, vectorLiteral(vec))
				score = `1 - (embedding <=> $` + fmt.Sprint(len(args)) + `::vector)`
				where += ` AND embedding IS NOT NULL`
			} else {
				args = append(args, fts.PGQuery(terms, anyTerm))
				where += ` AND to_tsvector('simple', ` + procedureBody + `) @@ to_tsquery('simple', $` +
					fmt.Sprint(len(args)) + `)`
			}
			limit := q.Limit
			if limit <= 0 {
				limit = 5
			}
			args = append(args, limit)

			rows, err := tx.Query(ctx, `SELECT `+procedureColumns+`, `+score+` AS score
			  FROM onemem.procedures AS r`+where+`
			 ORDER BY score DESC, name, version DESC LIMIT $`+fmt.Sprint(len(args)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var h domain.ProcedureHit
				if h.Procedure, err = scanProcedure(rows, &h.Score); err != nil {
					return err
				}
				out = append(out, h)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			rows.Close()
			if len(vec) == 0 {
				return nil
			}
			// Rows the embedding worker has not reached yet degrade to the
			// lexical score instead of disappearing from a vector search.
			pending, err := pendingProcedureHits(ctx, tx, filterWhere, filterArgs, text)
			if err != nil {
				return err
			}
			out = mergeProcedureHits(out, pending, limit)
			return nil
		})
		return out, err
	}

	out, err := search(false)
	if err == nil && len(out) == 0 && len(vec) == 0 && len(terms) > 1 {
		out, err = search(true)
	}
	return out, err
}

// SetProcedureEmbedding stores the vector of one live procedure version that
// has none yet, under the same guards as SetSkillEmbedding.
func (s *Store) SetProcedureEmbedding(ctx context.Context, scope domain.Scope, id, model string, vec []float32) error {
	if err := domain.CheckRegistryEmbedding(scope, id, vec); err != nil {
		return err
	}
	if !domain.IsUUID(id) {
		return domain.ErrNotFound
	}
	return s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE onemem.procedures SET embedding = $3::vector, embedding_model = $4
			 WHERE `+readableRow+` AND id = $5
			   AND embedding IS NULL AND status <> 'deprecated'`,
			scope.TenantID, userArg(scope), vectorLiteral(vec), model, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

// PromoteProcedure activates one draft or shadow version. Either must show at
// least gate.MinRuns measured runs at gate.MinRate success, and a shared one success
// from gate.MinUsers users. Only a shadow version can accrue runs, so a draft passes
// only a zero gate.
func (s *Store) PromoteProcedure(ctx context.Context, scope domain.Scope, id string, gate domain.PromoteGate) (domain.Procedure, error) {
	return s.transitionProcedure(ctx, scope, id, domain.RegistryActive, gate)
}

// DeprecateProcedure retires one procedure version.
func (s *Store) DeprecateProcedure(ctx context.Context, scope domain.Scope, id string) (domain.Procedure, error) {
	return s.transitionProcedure(ctx, scope, id, domain.RegistryDeprecated, domain.PromoteGate{})
}

func (s *Store) transitionProcedure(ctx context.Context, scope domain.Scope, id, target string, gate domain.PromoteGate) (domain.Procedure, error) {
	var out domain.Procedure
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var (
			name, status string
			runs         int
			rate         float64
			owner        rowOwner
		)
		err := tx.QueryRow(ctx, `
			SELECT name, status, shadow_runs, shadow_success_rate, owner_kind, owner_agent, owner_group, user_id::text
			  FROM onemem.procedures
			 WHERE `+readableRow+` AND id = $3 FOR UPDATE`,
			scope.TenantID, userArg(scope), id).Scan(&name, &status, &runs, &rate, &owner.kind, &owner.agent, &owner.group, &owner.user)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if owner.owner().Shared() && !scope.CanShare {
			return domain.ErrShareRequired
		}
		if status == target {
			out, err = readProcedure(ctx, tx, scope, id)
			return err
		}
		if target == domain.RegistryActive {
			if status != domain.RegistryDraft && status != domain.RegistryShadow {
				return fmt.Errorf("%w: cannot activate a procedure in state %q",
					domain.ErrBadRegistryState, status)
			}
			// The gate applies to drafts too: a draft cannot start runs, so it
			// carries no evidence and must pass through shadow unless the
			// policy sets the gate to zero.
			if runs < gate.MinRuns || rate < gate.MinRate {
				return fmt.Errorf("%w: %s evidence %d runs at %.2f is below the gate of %d runs at %.2f; run it in shadow first",
					domain.ErrBadRegistryState, status, runs, rate, gate.MinRuns, gate.MinRate)
			}
			if owner.owner().Shared() && gate.MinUsers > 0 {
				var users int
				if err := tx.QueryRow(ctx, `
					SELECT count(DISTINCT user_id) FROM onemem.procedure_runs
					 WHERE tenant_id = $1 AND procedure_id = $2 AND status = 'succeeded'`,
					scope.TenantID, id).Scan(&users); err != nil {
					return err
				}
				if users < gate.MinUsers {
					return fmt.Errorf("%w: it worked for %d users and a shared procedure needs %d",
						domain.ErrBadRegistryState, users, gate.MinUsers)
				}
			}
			if _, err := tx.Exec(ctx, `
				UPDATE onemem.procedures SET status = 'deprecated'
				 WHERE tenant_id = $1 AND user_id IS NOT DISTINCT FROM $2::uuid AND name = $3
				   AND status = 'active' AND id <> $4 AND owner_kind = $5 AND owner_agent = $6
				   AND owner_group IS NOT DISTINCT FROM $7::text`,
				scope.TenantID, owner.user, name, id, owner.kind, owner.agent, owner.group); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE onemem.procedures SET status = $3
			 WHERE tenant_id = $1 AND id = $2`,
			scope.TenantID, id, target); err != nil {
			return err
		}
		out, err = readProcedure(ctx, tx, scope, id)
		return err
	})
	return out, err
}

// StartProcedureRun records a run in state running.
func (s *Store) StartProcedureRun(ctx context.Context, scope domain.Scope, in domain.ProcedureRunInput) (domain.ProcedureRun, error) {
	var out domain.ProcedureRun
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `
			SELECT status FROM onemem.procedures
			 WHERE `+readableRow+` AND id = $3`,
			scope.TenantID, scope.UserID, in.ProcedureID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		if status != domain.RegistryShadow && status != domain.RegistryActive {
			return fmt.Errorf("%w: cannot run a procedure in state %q", domain.ErrBadRegistryState, status)
		}

		runID := event.NewUUIDv7()
		if _, err := tx.Exec(ctx, `
			INSERT INTO onemem.procedure_runs
			  (id, tenant_id, user_id, procedure_id, session_id, status, event_ids)
			VALUES ($1, $2, $3, $4, NULLIF($5, '')::uuid, 'running', $6::text[]::uuid[])`,
			runID, scope.TenantID, scope.UserID, in.ProcedureID, in.SessionID,
			stringsToUUIDs(in.EventIDs)); err != nil {
			return err
		}
		out, err = readRun(ctx, tx, scope, runID)
		return err
	})
	return out, err
}

// FinishProcedureRun closes one run and moves the procedure's shadow counters.
func (s *Store) FinishProcedureRun(ctx context.Context, scope domain.Scope, runID string, in domain.ProcedureRunFinish) (domain.ProcedureRun, error) {
	status := in.Status
	switch status {
	case "succeeded", "failed", "abandoned":
	default:
		return domain.ProcedureRun{}, fmt.Errorf("%w: unknown run outcome %q",
			domain.ErrBadRegistryState, status)
	}

	var out domain.ProcedureRun
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		var procedureID string
		err := tx.QueryRow(ctx, `
			UPDATE onemem.procedure_runs
			   SET status = $4,
			       outcome = $5::jsonb,
			       event_ids = CASE WHEN cardinality($6::text[]) > 0
			                        THEN $6::text[]::uuid[] ELSE event_ids END,
			       finished_at = now()
			 WHERE tenant_id = $1 AND user_id = $2 AND id = $3 AND status = 'running'
			 RETURNING procedure_id::text`,
			scope.TenantID, scope.UserID, runID, status, jsonOrNil(in.Outcome),
			stringsToUUIDs(in.EventIDs)).Scan(&procedureID)
		if errors.Is(err, pgx.ErrNoRows) {
			// Already finished (or never started): return the stored row.
			out, err = readRun(ctx, tx, scope, runID)
			return err
		}
		if err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
			UPDATE onemem.procedures
			   SET shadow_runs = shadow_runs + 1,
			       shadow_successes = shadow_successes + CASE WHEN $4 = 'succeeded' THEN 1 ELSE 0 END,
			       shadow_success_rate = ((shadow_successes + CASE WHEN $4 = 'succeeded' THEN 1 ELSE 0 END)::float8
			                              / (shadow_runs + 1)),
			       updated_at = now()
			 WHERE `+readableRow+` AND id = $3 AND status = 'shadow'`,
			scope.TenantID, scope.UserID, procedureID, status); err != nil {
			return err
		}
		out, err = readRun(ctx, tx, scope, runID)
		return err
	})
	return out, err
}

// ProcedureRuns lists runs of one procedure, newest first.
func (s *Store) ProcedureRuns(ctx context.Context, scope domain.Scope, procedureID string, limit int) ([]domain.ProcedureRun, error) {
	var out []domain.ProcedureRun
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id::text, procedure_id::text, coalesce(session_id::text, ''), status,
			       coalesce(outcome::text, ''), event_ids::text[], started_at, finished_at
			  FROM onemem.procedure_runs
			 WHERE tenant_id = $1 AND user_id = $2 AND procedure_id = $3
			 ORDER BY started_at DESC LIMIT $4`,
			scope.TenantID, scope.UserID, procedureID, clampLimit(limit))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				return err
			}
			out = append(out, run)
		}
		return rows.Err()
	})
	return out, err
}

func readRun(ctx context.Context, tx pgx.Tx, scope domain.Scope, runID string) (domain.ProcedureRun, error) {
	row := tx.QueryRow(ctx, `
		SELECT id::text, procedure_id::text, coalesce(session_id::text, ''), status,
		       coalesce(outcome::text, ''), event_ids::text[], started_at, finished_at
		  FROM onemem.procedure_runs
		 WHERE tenant_id = $1 AND user_id = $2 AND id = $3`,
		scope.TenantID, scope.UserID, runID)
	run, err := scanRun(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProcedureRun{}, domain.ErrNotFound
	}
	return run, err
}

func scanRun(row rowScanner) (domain.ProcedureRun, error) {
	var (
		run      domain.ProcedureRun
		outcome  string
		finished *time.Time
	)
	if err := row.Scan(&run.ID, &run.ProcedureID, &run.SessionID, &run.Status, &outcome,
		&run.EventIDs, &run.StartedAt, &finished); err != nil {
		return domain.ProcedureRun{}, err
	}
	if outcome != "" {
		run.Outcome = []byte(outcome)
	}
	run.FinishedAt = finished
	return run, nil
}

// ReplaceEpisodes rebuilds the task windows of one session.
func (s *Store) ReplaceEpisodes(ctx context.Context, scope domain.Scope, sessionID string, eps []domain.EpisodeInput) (int, error) {
	stored := 0
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		// The caller read the turns in an earlier transaction. An episode whose
		// turn was forgotten since would bring its text back.
		var cited []string
		for i := range eps {
			cited = append(cited, eps[i].EventIDs...)
		}
		// All at once, because locks taken in another order than a forget takes
		// them would deadlock with it.
		if _, err := lockEvidence(ctx, tx, scope, cited); err != nil {
			return err
		}
		live := make([]domain.EpisodeInput, 0, len(eps))
		for i := range eps {
			src, err := lockEvidence(ctx, tx, scope, eps[i].EventIDs)
			if err != nil {
				return err
			}
			if !src.redacted {
				live = append(live, eps[i])
			}
		}
		eps, stored = live, len(live)
		if _, err := tx.Exec(ctx, `
			DELETE FROM onemem.episodes
			 WHERE tenant_id = $1 AND user_id = $2 AND session_id = NULLIF($3, '')::uuid`,
			scope.TenantID, scope.UserID, sessionID); err != nil {
			return err
		}
		for i := range eps {
			ep := &eps[i]
			if _, err := tx.Exec(ctx, `
				INSERT INTO onemem.episodes
				  (id, tenant_id, user_id, agent_id, session_id, goal, actions, outcome,
				   event_ids, started_at, ended_at, created_at, updated_at)
				VALUES ($1, $2, $3, $4, NULLIF($5, '')::uuid, $6, $7::jsonb, $8,
				        $9::text[]::uuid[], $10, $11, $10, $11)
				ON CONFLICT (id) DO UPDATE
				   SET goal = EXCLUDED.goal, actions = EXCLUDED.actions,
				       outcome = EXCLUDED.outcome, event_ids = EXCLUDED.event_ids,
				       ended_at = EXCLUDED.ended_at, updated_at = EXCLUDED.updated_at`,
				ep.ID, scope.TenantID, scope.UserID, ep.AgentID, ep.SessionID, ep.Goal,
				jsonArray(ep.Actions), ep.Outcome, stringsToUUIDs(ep.EventIDs),
				ep.StartedAt.UTC(), ep.EndedAt.UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return stored, nil
}

// ListEpisodes lists task windows newest first.
func (s *Store) ListEpisodes(ctx context.Context, scope domain.Scope, q domain.EpisodeQuery) ([]domain.Episode, error) {
	var out []domain.Episode
	err := s.withTenant(ctx, scope, func(tx pgx.Tx) error {
		args := []any{scope.TenantID, scope.UserID}
		where := ` WHERE tenant_id = $1 AND user_id = $2`
		if q.SessionID != "" {
			args = append(args, q.SessionID)
			where += ` AND session_id = $` + fmt.Sprint(len(args)) + `::uuid`
		}
		args = append(args, clampLimit(q.Limit))
		rows, err := tx.Query(ctx, `
			SELECT id::text, agent_id, coalesce(session_id::text, ''), goal, actions,
			       outcome, event_ids::text[], started_at, ended_at
			  FROM onemem.episodes`+where+`
			 ORDER BY started_at DESC LIMIT $`+fmt.Sprint(len(args)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				ep      domain.Episode
				actions []string
			)
			if err := rows.Scan(&ep.ID, &ep.AgentID, &ep.SessionID, &ep.Goal, &actions,
				&ep.Outcome, &ep.EventIDs, &ep.StartedAt, &ep.EndedAt); err != nil {
				return err
			}
			ep.Actions = actions
			out = append(out, ep)
		}
		return rows.Err()
	})
	return out, err
}

// appendRegistryFilters adds the registry filters to a WHERE clause that already
// constrains the tenant and the readable owners.
func appendRegistryFilters(where string, args []any, q domain.RegistryQuery, agentColumn, domainColumn string) (string, []any) {
	if len(q.Statuses) > 0 {
		args = append(args, q.Statuses)
		where += ` AND status = ANY($` + fmt.Sprint(len(args)) + `::text[])`
	}
	if name := strings.TrimSpace(q.Name); name != "" {
		args = append(args, name)
		where += ` AND name = $` + fmt.Sprint(len(args))
	}
	if agent := strings.TrimSpace(q.AgentID); agent != "" && agentColumn != "" {
		args = append(args, agent)
		where += fmt.Sprintf(` AND (cardinality(%s) = 0 OR $%d = ANY(%s)) AND owner_agent IN ('', $%d)`,
			agentColumn, len(args), agentColumn, len(args))
	}
	if len(q.Domains) > 0 && domainColumn != "" {
		args = append(args, q.Domains)
		where += fmt.Sprintf(` AND (cardinality(%s) = 0 OR %s && $%d::text[])`,
			domainColumn, domainColumn, len(args))
	}
	return where, args
}

// stringsToUUIDs keeps the array casts readable at the call sites.
func stringsToUUIDs(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// textArray keeps a nil slice from reaching a NOT NULL text[] column as NULL.
func textArray(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

// jsonArray renders a string slice as a JSON array for a jsonb column.
func jsonArray(items []string) string {
	if items == nil {
		return "[]"
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// jsonOrNil renders optional JSON, keeping SQL NULL when the caller passed none.
func jsonOrNil(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}
