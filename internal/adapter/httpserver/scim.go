package httpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// SCIM exposes the small part of RFC 7644 that an identity provider needs to
// manage human users of a federated tenant: Users and ServiceProviderConfig,
// nothing else. Tenants, tokens and policies stay CLI/API operations.

const scimUserSchema = "urn:ietf:params:scim:schemas:core:2.0:User"
const scimErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"
const scimListSchema = "urn:ietf:params:scim:api:messages:2.0:ListResponse"

type scimUserResource struct {
	Schemas    []string `json:"schemas"`
	ID         string   `json:"id"`
	ExternalID string   `json:"externalId"`
	UserName   string   `json:"userName"`
	Active     bool     `json:"active"`
	Meta       struct {
		ResourceType string `json:"resourceType"`
		Created      string `json:"created,omitempty"`
		LastModified string `json:"lastModified,omitempty"`
		Location     string `json:"location,omitempty"`
	} `json:"meta"`
}

type scimListResponse struct {
	Schemas      []string           `json:"schemas"`
	TotalResults int                `json:"totalResults"`
	StartIndex   int                `json:"startIndex"`
	ItemsPerPage int                `json:"itemsPerPage"`
	Resources    []scimUserResource `json:"Resources"`
}

type scimPatchOp struct {
	Schemas    []string `json:"schemas"`
	Operations []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	} `json:"Operations"`
}

func (s *Server) scimUserResource(u domain.ScimUser) scimUserResource {
	r := scimUserResource{
		Schemas:    []string{scimUserSchema},
		ID:         u.ID,
		ExternalID: u.ExternalID,
		UserName:   u.UserName,
		Active:     u.Active,
	}
	r.Meta.ResourceType = "User"
	r.Meta.Created = u.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")
	r.Meta.LastModified = u.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
	r.Meta.Location = "/scim/v2/Users/" + u.ID
	return r
}

func writeSCIM(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func scimError(w http.ResponseWriter, status int, detail string) {
	writeSCIM(w, status, map[string]any{
		"schemas": []string{scimErrorSchema},
		"status":  status,
		"detail":  detail,
	})
}

// scimAuthorized checks the tenant-bound bearer before any resource is touched.
func (s *Server) scimAuthorized(r *http.Request) bool {
	if s.cfg.ScimToken == "" {
		return false
	}
	h := r.Header.Get("Authorization")
	parts := strings.SplitN(h, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	got := sha256.Sum256([]byte(parts[1]))
	want := sha256.Sum256([]byte(s.cfg.ScimToken))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// scimTenant resolves the configured tenant slug to its uuid. The SCIM
// credential is bound to exactly one tenant, so no request can select another.
func (s *Server) scimTenant(r *http.Request, w http.ResponseWriter) (Store, string, bool) {
	tenantID, err := s.store.TenantBySlug(r.Context(), s.cfg.ScimTenant)
	if err != nil {
		s.scimFailed(w, err)
		return nil, "", false
	}
	return s.store, tenantID, true
}

// scimRoutes wires the SCIM surface. It is only mounted in federated mode with
// a configured token; every other mode returns 404 for these paths.
func (s *Server) scimRoutes() http.Handler {
	mux := http.NewServeMux()
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.scimAuthorized(r) {
				scimError(w, http.StatusUnauthorized, "invalid or missing bearer token")
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("GET /scim/v2/ServiceProviderConfig", guard(s.handleSCIMMeta))
	mux.HandleFunc("GET /scim/v2/Users", guard(s.handleSCIMList))
	mux.HandleFunc("POST /scim/v2/Users", guard(s.handleSCIMCreate))
	mux.HandleFunc("GET /scim/v2/Users/{id}", guard(s.handleSCIMGet))
	mux.HandleFunc("PUT /scim/v2/Users/{id}", guard(s.handleSCIMReplace))
	mux.HandleFunc("PATCH /scim/v2/Users/{id}", guard(s.handleSCIMPatch))
	mux.HandleFunc("DELETE /scim/v2/Users/{id}", guard(s.handleSCIMDelete))
	return mux
}

func (s *Server) handleSCIMMeta(w http.ResponseWriter, r *http.Request) {
	writeSCIM(w, http.StatusOK, map[string]any{
		"schemas":          []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"documentationUri": "https://github.com/huu-quyet/onemem/blob/main/docs/identity-modes.md",
		"patch":            map[string]bool{"supported": true},
		"bulk":             map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":           map[string]any{"supported": false, "maxResults": 0},
		"changePassword":   map[string]bool{"supported": false},
		"sort":             map[string]bool{"supported": false},
		"etag":             map[string]bool{"supported": false},
		"authenticationSchemes": []map[string]any{{
			"type":    "oauthbearertoken",
			"name":    "Bearer",
			"primary": true,
		}},
	})
}

func (s *Server) handleSCIMList(w http.ResponseWriter, r *http.Request) {
	st, tenantID, ok := s.scimTenant(r, w)
	if !ok {
		return
	}
	users, err := st.ListScimUsers(r.Context(), tenantID)
	if err != nil {
		s.scimFailed(w, err)
		return
	}
	resp := scimListResponse{Schemas: []string{scimListSchema}, StartIndex: 1, ItemsPerPage: len(users)}
	for _, u := range users {
		resp.Resources = append(resp.Resources, s.scimUserResource(u))
	}
	resp.TotalResults = len(resp.Resources)
	writeSCIM(w, http.StatusOK, resp)
}

func (s *Server) handleSCIMGet(w http.ResponseWriter, r *http.Request) {
	st, tenantID, ok := s.scimTenant(r, w)
	if !ok {
		return
	}
	u, err := st.ScimUserByID(r.Context(), tenantID, r.PathValue("id"))
	if err != nil {
		s.scimFailed(w, err)
		return
	}
	writeSCIM(w, http.StatusOK, s.scimUserResource(u))
}

func (s *Server) handleSCIMCreate(w http.ResponseWriter, r *http.Request) {
	st, tenantID, ok := s.scimTenant(r, w)
	if !ok {
		return
	}
	var body struct {
		ExternalID string `json:"externalId"`
		UserName   string `json:"userName"`
		Active     *bool  `json:"active"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		scimError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.ExternalID) == "" || strings.TrimSpace(body.UserName) == "" {
		scimError(w, http.StatusBadRequest, "externalId and userName are required")
		return
	}
	u, err := st.CreateScimUser(r.Context(), tenantID, body.ExternalID, body.UserName, s.cfg.ScimIssuer)
	if err != nil {
		s.scimFailed(w, err)
		return
	}
	if body.Active != nil && !*body.Active {
		if u, err = st.UpdateScimUser(r.Context(), tenantID, u.ID, u.UserName, false); err != nil {
			s.scimFailed(w, err)
			return
		}
	}
	w.Header().Set("Location", "/scim/v2/Users/"+u.ID)
	writeSCIM(w, http.StatusCreated, s.scimUserResource(u))
}

func (s *Server) handleSCIMReplace(w http.ResponseWriter, r *http.Request) {
	st, tenantID, ok := s.scimTenant(r, w)
	if !ok {
		return
	}
	cur, err := st.ScimUserByID(r.Context(), tenantID, r.PathValue("id"))
	if err != nil {
		s.scimFailed(w, err)
		return
	}
	var body struct {
		ExternalID string `json:"externalId"`
		UserName   string `json:"userName"`
		Active     *bool  `json:"active"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		scimError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.ExternalID != cur.ExternalID {
		scimError(w, http.StatusBadRequest, "externalId is immutable")
		return
	}
	if strings.TrimSpace(body.UserName) == "" {
		scimError(w, http.StatusBadRequest, "userName is required")
		return
	}
	active := true
	if body.Active != nil {
		active = *body.Active
	}
	u, err := st.UpdateScimUser(r.Context(), tenantID, cur.ID, body.UserName, active)
	if err != nil {
		s.scimFailed(w, err)
		return
	}
	writeSCIM(w, http.StatusOK, s.scimUserResource(u))
}

func (s *Server) handleSCIMPatch(w http.ResponseWriter, r *http.Request) {
	st, tenantID, ok := s.scimTenant(r, w)
	if !ok {
		return
	}
	cur, err := st.ScimUserByID(r.Context(), tenantID, r.PathValue("id"))
	if err != nil {
		s.scimFailed(w, err)
		return
	}
	var op scimPatchOp
	if err := json.NewDecoder(r.Body).Decode(&op); err != nil {
		scimError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	userName, active := cur.UserName, cur.Active
	for _, o := range op.Operations {
		if !strings.EqualFold(o.Op, "replace") && !strings.EqualFold(o.Op, "add") {
			scimError(w, http.StatusBadRequest, "only replace and add operations are supported")
			return
		}
		path := strings.ToLower(strings.TrimSpace(o.Path))
		switch {
		case path == "externalid" || strings.Contains(path, "externalid"):
			scimError(w, http.StatusBadRequest, "externalId is immutable")
			return
		case path == "active":
			if err := json.Unmarshal(o.Value, &active); err != nil {
				scimError(w, http.StatusBadRequest, "active must be a boolean")
				return
			}
		case path == "username" || path == "displayname":
			if err := json.Unmarshal(o.Value, &userName); err != nil {
				scimError(w, http.StatusBadRequest, "userName must be a string")
				return
			}
		default:
			scimError(w, http.StatusBadRequest, "unsupported path "+o.Path)
			return
		}
	}
	u, err := st.UpdateScimUser(r.Context(), tenantID, cur.ID, userName, active)
	if err != nil {
		s.scimFailed(w, err)
		return
	}
	writeSCIM(w, http.StatusOK, s.scimUserResource(u))
}

func (s *Server) handleSCIMDelete(w http.ResponseWriter, r *http.Request) {
	st, tenantID, ok := s.scimTenant(r, w)
	if !ok {
		return
	}
	if err := st.DisableScimUser(r.Context(), tenantID, r.PathValue("id")); err != nil {
		s.scimFailed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) scimFailed(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrScimNotFound) {
		scimError(w, http.StatusNotFound, "user not found")
		return
	}
	scimError(w, http.StatusConflict, err.Error())
}

func scimEnabled(cfg config.Config) bool {
	return cfg.AuthMode == config.ModeFederated && cfg.ScimToken != ""
}
