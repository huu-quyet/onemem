package auth

import (
	"slices"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestScopesOf(t *testing.T) {
	for name, tc := range map[string]struct {
		claims jwt.MapClaims
		want   []string
		bad    bool
	}{
		"absent": {jwt.MapClaims{}, []string{"memory.read", "memory.write"}, false},
		"empty":  {jwt.MapClaims{"scope": ""}, nil, false},
		"string": {jwt.MapClaims{"scope": "memory.read x"}, []string{"memory.read", "x"}, false},
		"list":   {jwt.MapClaims{"scope": []any{"memory.read"}}, []string{"memory.read"}, false},
		"admin":  {jwt.MapClaims{"scope": "memory.admin memory.read"}, []string{"memory.read"}, false},
		"number": {jwt.MapClaims{"scope": 1.0}, nil, true},
	} {
		got, err := scopesOf(tc.claims)
		if (err != nil) != tc.bad || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
