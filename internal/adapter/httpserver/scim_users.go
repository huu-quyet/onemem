package httpserver

import (
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/huu-quyet/onemem/internal/domain"
)

func (s *Server) handleSCIMList(w http.ResponseWriter, r *http.Request) {
	q, bad := parseScimQuery(r.URL.Query())
	if bad != nil {
		bad.write(w)
		return
	}
	q.Issuer = s.cfg.ScimIssuer
	tenantID, ok := s.scimTenant(w, r)
	if !ok {
		return
	}
	users, total, err := s.store.ListScimUsers(r.Context(), tenantID, q)
	if err != nil {
		s.scimFailed(w, r, err)
		return
	}
	resp := scimListResponse{
		Schemas: []string{scimListSchema}, TotalResults: total,
		StartIndex: q.StartIndex, ItemsPerPage: len(users), Resources: []scimUserResource{},
	}
	for _, u := range users {
		resp.Resources = append(resp.Resources, s.scimUserResource(u))
	}
	writeSCIM(w, http.StatusOK, resp)
}

// scimUser loads the user of the path, in the bound tenant.
func (s *Server) scimUser(w http.ResponseWriter, r *http.Request) (tenantID string, u domain.ScimUser, ok bool) {
	tenantID, ok = s.scimTenant(w, r)
	if !ok {
		return "", u, false
	}
	id := r.PathValue("id")
	if uuid.Validate(id) != nil {
		s.scimFailed(w, r, domain.ErrScimNotFound)
		return "", u, false
	}
	u, err := s.store.ScimUserByID(r.Context(), tenantID, id)
	if err != nil {
		s.scimFailed(w, r, err)
		return "", u, false
	}
	return tenantID, u, true
}

func (s *Server) handleSCIMGet(w http.ResponseWriter, r *http.Request) {
	if _, u, ok := s.scimUser(w, r); ok {
		writeSCIM(w, http.StatusOK, s.scimUserResource(u))
	}
}

func (s *Server) handleSCIMCreate(w http.ResponseWriter, r *http.Request) {
	var body scimUserBody
	if bad := decodeSCIM(r, &body); bad != nil {
		bad.write(w)
		return
	}
	if strings.TrimSpace(body.ExternalID) == "" || strings.TrimSpace(body.UserName) == "" {
		scimError(w, http.StatusBadRequest, "invalidValue", "externalId and userName are required")
		return
	}
	tenantID, ok := s.scimTenant(w, r)
	if !ok {
		return
	}
	active := body.Active == nil || bool(*body.Active)
	u, err := s.store.CreateScimUser(r.Context(), tenantID, s.cfg.ScimIssuer, body.ExternalID, body.UserName, active)
	if err != nil {
		s.scimFailed(w, r, err)
		return
	}
	w.Header().Set("Location", "/scim/v2/Users/"+u.ID)
	writeSCIM(w, http.StatusCreated, s.scimUserResource(u))
}

// handleSCIMReplace keeps what the body leaves out. RFC 7644 lets a server clear
// it instead, but a missing `active` would then re-enable a disabled user.
func (s *Server) handleSCIMReplace(w http.ResponseWriter, r *http.Request) {
	var body scimUserBody
	if bad := decodeSCIM(r, &body); bad != nil {
		bad.write(w)
		return
	}
	if strings.TrimSpace(body.UserName) == "" {
		scimError(w, http.StatusBadRequest, "invalidValue", "userName is required")
		return
	}
	tenantID, cur, ok := s.scimUser(w, r)
	if !ok {
		return
	}
	change := scimChange{ExternalID: body.ExternalID, UserName: body.UserName, Active: cur.Active}
	if body.Active != nil {
		change.Active = bool(*body.Active)
	}
	s.applySCIM(w, r, tenantID, cur, change)
}

func (s *Server) handleSCIMPatch(w http.ResponseWriter, r *http.Request) {
	var op scimPatchOp
	if bad := decodeSCIM(r, &op); bad != nil {
		bad.write(w)
		return
	}
	tenantID, cur, ok := s.scimUser(w, r)
	if !ok {
		return
	}
	change := scimChange{UserName: cur.UserName, Active: cur.Active}
	if bad := op.apply(&change); bad != nil {
		bad.write(w)
		return
	}
	s.applySCIM(w, r, tenantID, cur, change)
}

func (s *Server) applySCIM(w http.ResponseWriter, r *http.Request, tenantID string, cur domain.ScimUser, change scimChange) {
	if change.ExternalID != "" && change.ExternalID != s.scimUserResource(cur).ExternalID {
		scimError(w, http.StatusBadRequest, "mutability", "externalId is immutable")
		return
	}
	u, err := s.store.UpdateScimUser(r.Context(), tenantID, cur.ID, change.UserName, change.Active)
	if err != nil {
		s.scimFailed(w, r, err)
		return
	}
	writeSCIM(w, http.StatusOK, s.scimUserResource(u))
}

func (s *Server) handleSCIMDelete(w http.ResponseWriter, r *http.Request) {
	tenantID, cur, ok := s.scimUser(w, r)
	if !ok {
		return
	}
	if err := s.store.DisableScimUser(r.Context(), tenantID, cur.ID); err != nil {
		s.scimFailed(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
