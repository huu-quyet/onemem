package httpserver

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// routeLiteral matches a ServeMux pattern that names a method and a path, which
// is how this package registers every operation. Bare prefix mounts such as
// "/v1/" are not operations and do not match.
var routeLiteral = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) (/[^ ]*)$`)

// servedRoutes parses the package source and returns every registered
// "METHOD /path" pattern. Reading the source instead of a hand-kept list means a
// new route cannot silently slip past the spec.
func servedRoutes(t *testing.T) map[string]bool {
	t.Helper()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	routes := make(map[string]bool)
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil || !routeLiteral.MatchString(value) {
				return true
			}
			// The web interface is not part of the API.
			if _, path, _ := strings.Cut(value, " "); path != "/ui" && !strings.HasPrefix(path, "/ui/") {
				routes[value] = true
			}
			return true
		})
	}
	return routes
}

type openAPIDoc struct {
	OpenAPI string                    `yaml:"openapi"`
	Info    map[string]any            `yaml:"info"`
	Servers []map[string]any          `yaml:"servers"`
	Paths   map[string]map[string]any `yaml:"paths"`
}

var httpMethods = map[string]bool{
	"get": true, "post": true, "put": true, "patch": true, "delete": true,
}

// specRoutes returns every "METHOD /path" operation the OpenAPI document
// declares. Path-level "parameters" entries are not operations.
func specRoutes(t *testing.T) (map[string]bool, map[string]map[string]any) {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read api/openapi.yaml: %v", err)
	}
	var doc openAPIDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse api/openapi.yaml: %v", err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Fatalf("openapi version = %q, want 3.1.x", doc.OpenAPI)
	}
	if doc.Info["title"] == nil || doc.Info["version"] == nil {
		t.Fatal("openapi info needs title and version")
	}

	routes := make(map[string]bool)
	operations := make(map[string]map[string]any)
	for path, item := range doc.Paths {
		if !strings.HasPrefix(path, "/") {
			t.Errorf("path %q does not start with a slash", path)
		}
		for method, op := range item {
			if !httpMethods[strings.ToLower(method)] {
				continue
			}
			key := strings.ToUpper(method) + " " + path
			routes[key] = true
			if operation, ok := op.(map[string]any); ok {
				operations[key] = operation
			}
		}
	}
	return routes, operations
}

// TestOpenAPIMatchesServedRoutes keeps the published spec and the router in
// lockstep in both directions: a served route must be documented, and a
// documented route must be served.
func TestOpenAPIMatchesServedRoutes(t *testing.T) {
	served := servedRoutes(t)
	documented, _ := specRoutes(t)

	if len(served) == 0 {
		t.Fatal("no routes found in the package source")
	}

	for _, route := range sortedKeys(served) {
		if !documented[route] {
			t.Errorf("%s is served but missing from api/openapi.yaml", route)
		}
	}
	for _, route := range sortedKeys(documented) {
		if !served[route] {
			t.Errorf("%s is documented but not served", route)
		}
	}
}

// TestOpenAPIOperationsAreComplete checks the parts of each operation a client
// generator needs: a stable operationId and at least one response.
func TestOpenAPIOperationsAreComplete(t *testing.T) {
	_, operations := specRoutes(t)
	if len(operations) == 0 {
		t.Fatal("no operations parsed from api/openapi.yaml")
	}

	seen := make(map[string]string)
	for _, route := range sortedRouteKeys(operations) {
		op := operations[route]
		id, _ := op["operationId"].(string)
		if id == "" {
			t.Errorf("%s has no operationId", route)
			continue
		}
		if other, ok := seen[id]; ok {
			t.Errorf("operationId %q is used by both %s and %s", id, other, route)
		}
		seen[id] = route
		if responses, ok := op["responses"].(map[string]any); !ok || len(responses) == 0 {
			t.Errorf("%s documents no responses", route)
		}
	}
}

func sortedRouteKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
