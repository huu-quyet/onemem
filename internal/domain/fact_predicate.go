package domain

import "strings"

// multiValued lists the predicates a subject may hold several values of at
// once. For any other predicate a new value replaces the old one, so a missing
// entry here ends a fact that is still true: add to the list when in doubt.
var multiValued = map[string]bool{
	"preference": true, "prefers": true, "prefer": true, "likes": true, "like": true,
	"loves": true, "love": true, "enjoys": true, "dislikes": true, "dislike": true, "hates": true,
	"avoids": true, "wants": true, "needs": true, "interested_in": true, "always": true, "never": true,
	"uses": true, "use": true, "used": true, "knows": true, "speaks": true, "has": true, "owns": true,
	"includes": true, "contains": true, "supports": true, "depends_on": true, "requires": true,
	"member_of": true, "works_with": true, "works_on": true, "related_to": true, "part_of": true,
	"visited": true, "attended": true, "bought": true, "read": true, "watched": true, "tried": true,
	"plays": true, "friend_of": true, "allergic_to": true, "is": true, "said": true, "did": true,
	"thích": true, "không_thích": true, "muốn": true, "cần": true, "có": true, "biết": true,
	"dùng": true, "sử_dụng": true, "là": true,
}

// MultiValuedPredicate reports whether two objects of the predicate can be true
// together, in which case neither replaces the other.
func MultiValuedPredicate(predicate string) bool {
	key := strings.ToLower(strings.Join(strings.FieldsFunc(predicate, func(r rune) bool {
		return r == ' ' || r == '-' || r == '_' || r == '.'
	}), "_"))
	return multiValued[key]
}
