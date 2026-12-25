package httpserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/huu-quyet/onemem/internal/domain"
)

// scimBad is a refused SCIM request.
type scimBad struct {
	status           int
	scimType, detail string
}

func (b *scimBad) write(w http.ResponseWriter) { scimError(w, b.status, b.scimType, b.detail) }

func badSCIM(scimType, detail string) *scimBad {
	return &scimBad{http.StatusBadRequest, scimType, detail}
}

func decodeSCIM(r *http.Request, into any) *scimBad {
	err := json.NewDecoder(r.Body).Decode(into)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &tooLarge):
		return &scimBad{http.StatusRequestEntityTooLarge, "", "the body is too large"}
	case errors.Is(err, errScimBool):
		return badSCIM("invalidValue", err.Error())
	default:
		return badSCIM("invalidSyntax", "invalid JSON body")
	}
}

type scimUserBody struct {
	ExternalID string    `json:"externalId"`
	UserName   string    `json:"userName"`
	Active     *scimBool `json:"active"`
}

// scimBool also accepts "True" and "False": Entra ID sends booleans as strings.
type scimBool bool

var errScimBool = errors.New("active must be a boolean")

func (b *scimBool) UnmarshalJSON(raw []byte) error {
	switch strings.ToLower(strings.Trim(string(raw), `"`)) {
	case "true":
		*b = true
	case "false":
		*b = false
	default:
		return errScimBool
	}
	return nil
}

// scimChange is what a PUT or PATCH asks for. ExternalID is empty when the
// request does not name it.
type scimChange struct {
	ExternalID, UserName string
	Active               bool
}

type scimPatchOp struct {
	Operations []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	} `json:"Operations"`
}

// apply reads the operations into change. Without a path the value is an object
// of attributes (RFC 7644 §3.5.2). OneMem stores two attributes; the others are
// skipped, as they are on create, because refusing them would also refuse the
// deactivation sent next to them.
func (p scimPatchOp) apply(change *scimChange) *scimBad {
	if len(p.Operations) == 0 {
		return badSCIM("invalidSyntax", "Operations is required")
	}
	for _, o := range p.Operations {
		if !strings.EqualFold(o.Op, "replace") && !strings.EqualFold(o.Op, "add") {
			return badSCIM("invalidSyntax", "only replace and add operations are supported")
		}
		attrs := map[string]json.RawMessage{o.Path: o.Value}
		if strings.TrimSpace(o.Path) == "" {
			attrs = nil
			if err := json.Unmarshal(o.Value, &attrs); err != nil || len(attrs) == 0 {
				return badSCIM("invalidValue", "an operation without a path needs an object of attributes")
			}
		}
		for path, value := range attrs {
			if bad := change.set(path, value); bad != nil {
				return bad
			}
		}
	}
	return nil
}

func (c *scimChange) set(path string, value json.RawMessage) *scimBad {
	path = strings.ToLower(strings.TrimSpace(path))
	path = strings.TrimPrefix(path, strings.ToLower(scimUserSchema)+":")
	switch path {
	case "active":
		var active scimBool
		if err := active.UnmarshalJSON(value); err != nil {
			return badSCIM("invalidValue", err.Error())
		}
		c.Active = bool(active)
	case "username":
		if json.Unmarshal(value, &c.UserName) != nil || strings.TrimSpace(c.UserName) == "" {
			return badSCIM("invalidValue", "userName must be a non-empty string")
		}
	case "externalid":
		if json.Unmarshal(value, &c.ExternalID) != nil || c.ExternalID == "" {
			return badSCIM("mutability", "externalId is immutable")
		}
	}
	return nil
}

// scimFilter is the one form identity providers use to look a user up.
var scimFilter = regexp.MustCompile(`(?i)^\s*(userName|externalId)\s+eq\s+("(?:[^"\\]|\\.)*")\s*$`)

func parseScimQuery(v url.Values) (domain.ScimQuery, *scimBad) {
	q := domain.ScimQuery{StartIndex: 1, Count: maxScimPage}
	if raw := v.Get("startIndex"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return q, badSCIM("invalidValue", "startIndex must be a number")
		}
		q.StartIndex = max(int(n), 1)
	}
	if raw := v.Get("count"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return q, badSCIM("invalidValue", "count must be a number")
		}
		q.Count = min(max(int(n), 0), maxScimPage)
	}
	raw := v.Get("filter")
	if raw == "" {
		return q, nil
	}
	// An ignored filter would answer "every user" to "is this user known?".
	refused := badSCIM("invalidFilter", `only 'userName eq "..."' and 'externalId eq "..."' are supported`)
	m := scimFilter.FindStringSubmatch(raw)
	if m == nil {
		return q, refused
	}
	var value string
	if json.Unmarshal([]byte(m[2]), &value) != nil || value == "" {
		return q, refused
	}
	if strings.EqualFold(m[1], "userName") {
		q.UserName = value
	} else {
		q.ExternalID = value
	}
	return q, nil
}
