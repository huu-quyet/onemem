package httpserver

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/huu-quyet/onemem/internal/adapter/auth"
	"github.com/huu-quyet/onemem/internal/domain"
	"github.com/huu-quyet/onemem/internal/domain/identity"
)

const (
	// userHeader names the user a service acts for, by external_ref.
	userHeader = "X-OneMem-User"
	// scopeDelegate lets a service principal act for the users of its tenant.
	scopeDelegate = "memory.delegate"
	// groupsHeader names the groups of that user, separated by spaces.
	groupsHeader = "X-OneMem-Groups"
	maxGroups    = 32
)

// delegate swaps a service principal for the user named in the request, so
// everything behind it reads and writes that user's memory only. A request
// without the header keeps its own identity, unless the principal must name one.
func (s *Server) delegate(r *http.Request, p auth.Principal) (auth.Principal, error) {
	values, groupValues := r.Header.Values(userHeader), r.Header.Values(groupsHeader)
	if len(values) == 0 && len(groupValues) == 0 {
		if p.NamesUser {
			return p, &auth.Error{Code: "invalid_request", Status: http.StatusBadRequest, Message: "name the user in " + userHeader}
		}
		return p, nil
	}
	// memory.admin does not imply this: the scope has to be granted by name.
	if !slices.Contains(p.Scopes, scopeDelegate) {
		return p, &auth.Error{Code: "insufficient_scope", Status: http.StatusForbidden, Message: "missing scope " + scopeDelegate}
	}
	if len(values) != 1 || !domain.ValidExternalRef(values[0]) {
		return p, &auth.Error{Code: "invalid_request", Status: http.StatusBadRequest,
			Message: userHeader + " must be one id of 1 to 200 printable ASCII characters without spaces"}
	}
	if p.NamesUser && values[0] == s.cfg.UserExternalRef {
		// Its memory was written without users, by whoever ran the program.
		return p, &auth.Error{Code: "invalid_request", Status: http.StatusBadRequest,
			Message: userHeader + " names the user of embedded mode without users; choose another id"}
	}
	groups, err := assertedGroups(groupValues)
	if err != nil {
		return p, &auth.Error{Code: "invalid_request", Status: http.StatusBadRequest, Message: groupsHeader + ": " + err.Error()}
	}
	userID, err := s.store.DelegatedUser(r.Context(), p.TenantID, p.UserID, values[0], !fromUI(r.Context()))
	switch {
	case errors.Is(err, identity.ErrUnknownUser):
		return p, &auth.Error{Code: "unknown_user", Status: http.StatusForbidden, Message: "nothing is stored for this user"}
	case errors.Is(err, identity.ErrNotService):
		return p, &auth.Error{Code: "insufficient_scope", Status: http.StatusForbidden, Message: "only a service principal may act for a user"}
	case errors.Is(err, identity.ErrNotFound):
		return p, &auth.Error{Code: "insufficient_scope", Status: http.StatusForbidden, Message: "a service may not act as another service"}
	case errors.Is(err, identity.ErrDisabled):
		return p, auth.UserDisabled()
	case err != nil:
		return p, err
	}
	// The groups in the service's own credential are not those of the user.
	p.ServiceID, p.UserID, p.Groups = p.UserID, userID, groups
	return p, nil
}

func assertedGroups(values []string) (domain.GroupRefs, error) {
	if len(values) == 0 {
		return "", nil
	}
	if len(values) > 1 {
		return "", errors.New("send one header, with the groups separated by spaces")
	}
	refs := strings.Fields(values[0])
	if len(refs) > maxGroups {
		return "", fmt.Errorf("at most %d groups", maxGroups)
	}
	return domain.NewGroupRefs(refs)
}
