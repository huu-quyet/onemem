package postgres

import (
	"context"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/huu-quyet/onemem/internal/domain"
)

// pendingRegistryScan bounds how many not-yet-embedded rows a vector search
// scores lexically. The embedding worker drains the queue within seconds, so
// the bound only matters right after a bulk import.
const pendingRegistryScan = 200

// PendingRegistryEmbeddings lists skill and procedure versions that still lack
// a vector, oldest first, across every tenant. The read goes through the
// pending_registry_work definer function, which returns
// coordinates only; the worker re-enters each tenant scope before it reads a
// row.
func (s *Store) PendingRegistryEmbeddings(ctx context.Context, limit int) ([]domain.RegistryWorkItem, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT tenant_id, user_id, kind, id FROM onemem.pending_registry_work($1)`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.RegistryWorkItem
	for rows.Next() {
		var w domain.RegistryWorkItem
		if err := rows.Scan(&w.TenantID, &w.UserID, &w.Kind, &w.ID); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// pendingSkillHits scores, lexically, the skills that match the caller's
// filters but have no vector yet. where/args are the filter clause of the
// vector query before the vector argument was appended.
func pendingSkillHits(ctx context.Context, tx pgx.Tx, where string, args []any, text string) ([]domain.SkillHit, error) {
	rows, err := tx.Query(ctx, `SELECT `+skillColumns+` FROM onemem.skills AS r`+where+
		` AND embedding IS NULL ORDER BY created_at DESC LIMIT `+strconv.Itoa(pendingRegistryScan), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.SkillHit
	for rows.Next() {
		sk, err := scanSkill(rows)
		if err != nil {
			return nil, err
		}
		if score := domain.ScoreText(domain.SkillSearchText(sk), text); score > 0 {
			out = append(out, domain.SkillHit{Skill: sk, Score: score})
		}
	}
	return out, rows.Err()
}

// pendingProcedureHits is pendingSkillHits for procedures.
func pendingProcedureHits(ctx context.Context, tx pgx.Tx, where string, args []any, text string) ([]domain.ProcedureHit, error) {
	rows, err := tx.Query(ctx, `SELECT `+procedureColumns+` FROM onemem.procedures AS r`+where+
		` AND embedding IS NULL ORDER BY created_at DESC LIMIT `+strconv.Itoa(pendingRegistryScan), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ProcedureHit
	for rows.Next() {
		p, err := scanProcedure(rows)
		if err != nil {
			return nil, err
		}
		if score := domain.ScoreText(domain.ProcedureSearchText(p), text); score > 0 {
			out = append(out, domain.ProcedureHit{Procedure: p, Score: score})
		}
	}
	return out, rows.Err()
}

// mergeSkillHits joins vector and lexical hits under the ordering the vector
// query uses (score, then name, then newest version) and trims to limit.
func mergeSkillHits(vector, pending []domain.SkillHit, limit int) []domain.SkillHit {
	if len(pending) == 0 {
		return vector
	}
	out := append(vector, pending...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].Skill.Name != out[j].Skill.Name {
			return out[i].Skill.Name < out[j].Skill.Name
		}
		return out[i].Skill.Version > out[j].Skill.Version
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// mergeProcedureHits is mergeSkillHits for procedures.
func mergeProcedureHits(vector, pending []domain.ProcedureHit, limit int) []domain.ProcedureHit {
	if len(pending) == 0 {
		return vector
	}
	out := append(vector, pending...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].Procedure.Name != out[j].Procedure.Name {
			return out[i].Procedure.Name < out[j].Procedure.Name
		}
		return out[i].Procedure.Version > out[j].Procedure.Version
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
