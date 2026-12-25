package httpserver

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// packageFuncs parses the package source and returns its functions by name.
func packageFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := make(map[string]*ast.FuncDecl)
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs[fn.Name.Name] = fn
			}
		}
	}
	return funcs
}

// routeHandlers maps "METHOD /path" to the handle... method registered for it.
func routeHandlers(funcs map[string]*ast.FuncDecl) map[string]string {
	handlers := make(map[string]string)
	ast.Inspect(funcs["Handler"], func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok {
			return true
		}
		route, err := strconv.Unquote(lit.Value)
		if err != nil || !routeLiteral.MatchString(route) {
			return true
		}
		ast.Inspect(call.Args[1], func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "handle") {
				handlers[route] = sel.Sel.Name
			}
			return true
		})
		return true
	})
	return handlers
}

// queryKeys collects the query parameters fn reads, following calls inside the
// package.
func queryKeys(funcs map[string]*ast.FuncDecl, name string, seen, keys map[string]bool) {
	fn := funcs[name]
	if fn == nil || seen[name] {
		return
	}
	seen[name] = true
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		// A table of parameters is a map literal from the name to its target.
		if lit, ok := n.(*ast.CompositeLit); ok {
			if m, ok := lit.Type.(*ast.MapType); ok {
				if _, pointers := m.Value.(*ast.StarExpr); pointers {
					for _, elt := range lit.Elts {
						if key, ok := elt.(*ast.KeyValueExpr).Key.(*ast.BasicLit); ok {
							name, _ := strconv.Unquote(key.Value)
							keys[name] = true
						}
					}
				}
			}
			return true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch f := call.Fun.(type) {
		case *ast.Ident:
			queryKeys(funcs, f.Name, seen, keys)
		case *ast.SelectorExpr:
			if recv, ok := f.X.(*ast.Ident); ok && recv.Name == "s" {
				queryKeys(funcs, f.Sel.Name, seen, keys)
			}
			if f.Sel.Name != "Get" || len(call.Args) != 1 {
				return true
			}
			if recv, ok := f.X.(*ast.SelectorExpr); ok && recv.Sel.Name == "Header" {
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				key, _ := strconv.Unquote(lit.Value)
				keys[key] = true
			}
		}
		return true
	})
}

// TestOpenAPIQueryParametersMatchHandlers compares the query parameters a handler
// reads with the ones its operation documents.
func TestOpenAPIQueryParametersMatchHandlers(t *testing.T) {
	funcs := packageFuncs(t)
	handlers := routeHandlers(funcs)
	_, operations := specRoutes(t)
	if len(handlers) < 30 {
		t.Fatalf("found only %d handlers", len(handlers))
	}
	for _, route := range sortedRouteKeys(handlers) {
		read := make(map[string]bool)
		queryKeys(funcs, handlers[route], map[string]bool{}, read)
		documented := make(map[string]bool)
		params, _ := operations[route]["parameters"].([]any)
		for _, raw := range params {
			if param, _ := raw.(map[string]any); param["in"] == "query" {
				documented[param["name"].(string)] = true
			}
		}
		for _, key := range sortedKeys(read) {
			if !documented[key] {
				t.Errorf("%s reads the query parameter %q, which is not documented", route, key)
			}
		}
		for _, key := range sortedKeys(documented) {
			if !read[key] {
				t.Errorf("%s documents the query parameter %q, which it does not read", route, key)
			}
		}
	}
}

// TestOpenAPIDocumentsWhatEveryRouteCanAnswer covers the answers that come from
// the middleware, which are easy to forget in the description of one route.
func TestOpenAPIDocumentsWhatEveryRouteCanAnswer(t *testing.T) {
	_, operations := specRoutes(t)
	source, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range sortedRouteKeys(operations) {
		if !strings.Contains(route, " /v1/") {
			continue
		}
		op := operations[route]
		want := []string{"401", "403", "429", "503"}
		if op["requestBody"] != nil {
			want = append(want, "400", "413")
		}
		for _, line := range strings.Split(string(source), "\n") {
			if strings.Contains(line, strconv.Quote(route)) && strings.Contains(line, "s.idempotent(") {
				want = append(want, "409")
			}
		}
		responses, _ := op["responses"].(map[string]any)
		for _, code := range want {
			if responses[code] == nil {
				t.Errorf("%s does not document %s", route, code)
			}
		}
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc openAPIDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for path, item := range doc.Paths {
		if !strings.HasPrefix(path, "/v1/") {
			continue
		}
		documented := map[string]bool{}
		params, _ := any(item["parameters"]).([]any)
		for _, raw := range params {
			param, _ := raw.(map[string]any)
			ref, _ := param["$ref"].(string)
			documented[strings.TrimPrefix(ref, "#/components/parameters/")] = true
		}
		if !documented["ActingUser"] || !documented["ActingGroups"] {
			t.Errorf("%s does not document the X-OneMem-User and X-OneMem-Groups headers", path)
		}
	}
}
