package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain/policy"
	"github.com/huu-quyet/onemem/tools/memeval/loaders"
)

// registryCatalog is every skill and procedure the loaded dataset declares.
// Each hub receives the whole catalog so a gold entry is selected against real
// distractors instead of being the only candidate.
type registryCatalog struct {
	Skills     []loaders.Skill
	Procedures []loaders.Procedure
}

func (ds *Dataset) registryCatalog() registryCatalog {
	var out registryCatalog
	for _, inst := range ds.Instances {
		out.Skills = append(out.Skills, inst.Skills...)
		out.Procedures = append(out.Procedures, inst.Procedures...)
	}
	return out
}

func (c registryCatalog) empty() bool {
	return len(c.Skills) == 0 && len(c.Procedures) == 0
}

// seedRegistry loads the catalog through the public HTTP API: every skill is
// created as a draft and promoted with confirmation, every procedure is created
// as a shadow runbook, given the promotion gate's worth of successful runs, and
// then promoted. The harness therefore measures the same review path an
// operator uses, not a fixture written straight into the database.
func seedRegistry(ctx context.Context, h *hub, catalog registryCatalog) error {
	for _, skill := range catalog.Skills {
		var created struct {
			Skill struct {
				ID string `json:"id"`
			} `json:"skill"`
		}
		if err := h.postJSON(ctx, "/v1/skills", map[string]any{
			"name":        skill.Name,
			"description": skill.Description,
			"when_to_use": skill.WhenToUse,
			"content":     skill.Content,
			"domains":     skill.Domains,
			"status":      "draft",
		}, &created); err != nil {
			return fmt.Errorf("seed skill %q: %w", skill.Name, err)
		}
		if err := h.postJSON(ctx, "/v1/skills/"+created.Skill.ID+"/promote", map[string]any{"confirm": true}, nil); err != nil {
			return fmt.Errorf("promote skill %q: %w", skill.Name, err)
		}
	}
	for _, procedure := range catalog.Procedures {
		var created struct {
			Procedure struct {
				ID string `json:"id"`
			} `json:"procedure"`
		}
		if err := h.postJSON(ctx, "/v1/procedures", map[string]any{
			"name":    procedure.Name,
			"goal":    procedure.Goal,
			"steps":   procedure.Steps,
			"guards":  procedure.Guards,
			"domains": procedure.Domains,
			"status":  "shadow",
		}, &created); err != nil {
			return fmt.Errorf("seed procedure %q: %w", procedure.Name, err)
		}
		if err := seedShadowRuns(ctx, h, created.Procedure.ID, procedure.Name); err != nil {
			return err
		}
		if err := h.postJSON(ctx, "/v1/procedures/"+created.Procedure.ID+"/promote", map[string]any{"confirm": true}, nil); err != nil {
			return fmt.Errorf("promote procedure %q: %w", procedure.Name, err)
		}
	}
	return nil
}

// seedShadowRuns clears the promotion gate with successful shadow runs.
func seedShadowRuns(ctx context.Context, h *hub, procedureID, name string) error {
	for run := 0; run < policy.DefaultPromoteMinRuns; run++ {
		var started struct {
			Run struct {
				ID string `json:"id"`
			} `json:"run"`
		}
		if err := h.postJSON(ctx, "/v1/procedure_runs", map[string]any{"procedure_id": procedureID}, &started); err != nil {
			return fmt.Errorf("start shadow run for %q: %w", name, err)
		}
		if err := h.postJSON(ctx, "/v1/procedure_runs/"+started.Run.ID+"/finish", map[string]any{"status": "succeeded"}, nil); err != nil {
			return fmt.Errorf("finish shadow run for %q: %w", name, err)
		}
	}
	return nil
}

// skillHit reports whether a gold skill was injected into the skills block.
// renderSkills writes one line per entry as "- <name>: <description>", so the
// match is anchored on that layout instead of a bare name: a runbook name keeps
// the skill name as a prefix, and a bare match would score the procedure block
// as a skill hit.
func skillHit(rendered string, gold []string) bool {
	for _, name := range gold {
		if name == "" {
			continue
		}
		if strings.Contains(rendered, "- "+name+": ") {
			return true
		}
	}
	return false
}

// procedureHit reports whether a gold procedure was injected into the procedure
// block, whose first line is "<name> — <goal>".
func procedureHit(rendered string, gold []string) bool {
	for _, name := range gold {
		if name == "" {
			continue
		}
		if strings.Contains(rendered, name+" — ") {
			return true
		}
	}
	return false
}

// postJSON sends a JSON request and decodes the response into out when out is
// not nil.
func (h *hub) postJSON(ctx context.Context, path string, payload, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, h.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := h.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("POST %s: %s: %s", path, response.Status, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s response: %w", path, err)
	}
	return nil
}
