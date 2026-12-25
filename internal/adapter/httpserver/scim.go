package httpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/identity"
	"github.com/huu-quyet/onemem/internal/platform/config"
)

// SCIM exposes the small part of RFC 7644 that an identity provider needs to
// manage human users of a federated tenant: Users and ServiceProviderConfig,
// nothing else. Tenants, tokens and policies stay CLI/API operations.

const (
	scimUserSchema  = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"
	scimListSchema  = "urn:ietf:params:scim:api:messages:2.0:ListResponse"

	maxScimBody = 1 << 20
	maxScimPage = 200
)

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

func (s *Server) scimUserResource(u domain.ScimUser) scimUserResource {
	r := scimUserResource{
		Schemas: []string{scimUserSchema},
		ID:      u.ID,
		// A user made on first login carries the issuer in its external_ref.
		ExternalID: strings.TrimPrefix(u.ExternalID, identity.JITRef(s.cfg.ScimIssuer, "")),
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

// scimError answers in the shape of RFC 7644 §3.12; scimType is empty when the
// standard names none.
func scimError(w http.ResponseWriter, status int, scimType, detail string) {
	body := map[string]any{
		"schemas": []string{scimErrorSchema},
		"status":  strconv.Itoa(status),
		"detail":  detail,
	}
	if scimType != "" {
		body["scimType"] = scimType
	}
	writeSCIM(w, status, body)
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
func (s *Server) scimTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenantID, err := s.store.TenantBySlug(r.Context(), s.cfg.ScimTenant)
	if err != nil {
		s.scimFailed(w, r, err)
		return "", false
	}
	return tenantID, true
}

// scimRoutes wires the SCIM surface. It is only mounted in federated mode with
// a configured token; every other mode returns 404 for these paths.
func (s *Server) scimRoutes() http.Handler {
	mux := http.NewServeMux()
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.scimAuthorized(r) {
				scimError(w, http.StatusUnauthorized, "", "invalid or missing bearer token")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxScimBody)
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
		"filter":           map[string]any{"supported": true, "maxResults": maxScimPage},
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

// scimFailed maps a store error. The text of an unexpected one stays in the log.
func (s *Server) scimFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrScimNotFound):
		scimError(w, http.StatusNotFound, "", "user not found")
	case errors.Is(err, domain.ErrScimConflict):
		scimError(w, http.StatusConflict, "uniqueness", "externalId already belongs to another user")
	default:
		slog.Error("scim request failed", "request_id", requestIDFrom(r.Context()), "error", err)
		scimError(w, http.StatusInternalServerError, "", "internal error")
	}
}

func scimEnabled(cfg config.Config) bool {
	return cfg.AuthMode == config.ModeFederated && cfg.ScimToken != ""
}
