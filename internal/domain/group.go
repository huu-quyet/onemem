package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// maxExternalRef is the longest user or group id a caller may use.
const maxExternalRef = 200

// ErrGroupNotFound reports a group the caller does not belong to. Whether the
// group exists is not said.
var ErrGroupNotFound = errors.New("group_not_found")

// ValidExternalRef reports whether ref can name a user or a group: 1 to 200
// printable ASCII characters without spaces.
func ValidExternalRef(ref string) bool {
	if ref == "" || len(ref) > maxExternalRef {
		return false
	}
	for i := range len(ref) {
		if ref[i] <= ' ' || ref[i] > '~' {
			return false
		}
	}
	return true
}

// GroupRefs is a set of group refs, sorted and joined by the space that no ref
// contains. It is a string so that a Scope stays comparable.
type GroupRefs string

// NewGroupRefs builds the set of the given refs.
func NewGroupRefs(refs []string) (GroupRefs, error) {
	for _, ref := range refs {
		if !ValidExternalRef(ref) {
			return "", fmt.Errorf("group %q must be 1 to %d printable ASCII characters without spaces", ref, maxExternalRef)
		}
	}
	sorted := slices.Compact(slices.Sorted(slices.Values(refs)))
	return GroupRefs(strings.Join(sorted, " ")), nil
}

// Has reports whether ref is in the set.
func (g GroupRefs) Has(ref string) bool { return slices.Contains(strings.Fields(string(g)), ref) }

// cacheKey is a fixed-length stand-in for the set: refs may hold the separator
// of a cache key.
func (g GroupRefs) cacheKey() string {
	if g == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(g))
	return hex.EncodeToString(sum[:16])
}
