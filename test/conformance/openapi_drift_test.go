package conformance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/huu-quyet/onemem/pkg/onemem"
)

// The OpenAPI drift test compares api/openapi.yaml with the Go structs the
// hub actually decodes requests into and encodes responses from, field by
// field and in both directions, recursing into nested objects. The handler
// structs are unexported, so they are read from source with go/ast rather than
// reflection; types from other module packages (internal/domain/event, ...) are
// resolved through each file's imports.
//
// Not covered: response envelopes the handlers build as map literals (for
// example {"skill": ..., "request_id": ...}); only their struct members are.
// The route list itself is checked by internal/adapter/httpserver/openapi_test.go.

const modulePath = "github.com/huu-quyet/onemem/"

// specToGo maps each spec schema to the Go type the hub uses for it, as
// "<package dir>.<type>".
var specToGo = map[string]string{
	"ErrorEnvelope":             "internal/adapter/httpserver.errorEnvelope",
	"Event":                     "internal/domain/event.Event",
	"AcceptedEvent":             "internal/adapter/httpserver.acceptedEvent",
	"RejectedEvent":             "internal/adapter/httpserver.eventReject",
	"Receipt":                   "internal/adapter/httpserver.writeReceipt",
	"MemoriesRequest":           "internal/adapter/httpserver.memoriesRequest",
	"MemoryMessage":             "internal/adapter/httpserver.memoryMessage",
	"Entity":                    "internal/domain.Entity",
	"StoredMemory":              "internal/adapter/httpserver.storedMemoryView",
	"AgentActivity":             "internal/adapter/httpserver.agentView",
	"ExploreRequest":            "internal/adapter/httpserver.exploreRequest",
	"LinkedFact":                "internal/adapter/httpserver.linkedFactView",
	"Habit":                     "internal/adapter/httpserver.habitView",
	"RecallTrace":               "internal/adapter/httpserver.traceView",
	"FeedbackRequest":           "internal/adapter/httpserver.feedbackRequest",
	"MemoriesReceipt":           "internal/adapter/httpserver.memoriesReceipt",
	"RecallRequest":             "internal/adapter/httpserver.recallRequest",
	"RecallItem":                "internal/adapter/httpserver.recallItem",
	"RecallResponse":            "internal/adapter/httpserver.recallResponse",
	"ForgetRequest":             "internal/adapter/httpserver.forgetRequest",
	"CompactRequest":            "internal/adapter/httpserver.compactRequest",
	"ProfileUpdateRequest":      "internal/adapter/httpserver.profilePutRequest",
	"Skill":                     "internal/adapter/httpserver.skillView",
	"SkillRequest":              "internal/adapter/httpserver.skillRequest",
	"Procedure":                 "internal/adapter/httpserver.procedureView",
	"ProcedureRequest":          "internal/adapter/httpserver.procedureRequest",
	"RegistryPromoteRequest":    "internal/adapter/httpserver.registryPromoteRequest",
	"ProcedureRun":              "internal/adapter/httpserver.procedureRunView",
	"ProcedureRunRequest":       "internal/adapter/httpserver.procedureRunRequest",
	"ProcedureRunFinishRequest": "internal/adapter/httpserver.procedureRunFinishRequest",
	"Episode":                   "internal/adapter/httpserver.episodeView",
	"SCIMUser":                  "internal/adapter/httpserver.scimUserResource",
	"SCIMListResponse":          "internal/adapter/httpserver.scimListResponse",
}

// goPkg is one parsed package: its struct types and, per file, its imports.
type goPkg struct {
	dir     string
	structs map[string]*ast.StructType
	named   map[string]ast.Expr // non-struct named types: type Kind string
	imports map[*ast.StructType]map[string]string
}

type goSource struct {
	root string
	pkgs map[string]*goPkg
}

func (g *goSource) pkg(t *testing.T, dir string) *goPkg {
	t.Helper()
	if p, ok := g.pkgs[dir]; ok {
		return p
	}
	p := &goPkg{dir: dir, structs: map[string]*ast.StructType{}, named: map[string]ast.Expr{}, imports: map[*ast.StructType]map[string]string{}}
	g.pkgs[dir] = p
	entries, err := os.ReadDir(filepath.Join(g.root, filepath.FromSlash(dir)))
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(g.root, filepath.FromSlash(dir), e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s/%s: %v", dir, e.Name(), err)
		}
		imports := map[string]string{}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			name := filepath.Base(path)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			imports[name] = path
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				p.structs[ts.Name.Name] = st
				p.imports[st] = imports
			} else {
				p.named[ts.Name.Name] = ts.Type
			}
			return false
		})
	}
	return p
}

// goField is one JSON-visible struct field.
type goField struct {
	name string
	typ  ast.Expr
	pkg  *goPkg
	imp  map[string]string
}

func (g *goSource) fields(t *testing.T, p *goPkg, name string) ([]goField, bool) {
	t.Helper()
	st, ok := p.structs[name]
	if !ok {
		return nil, false
	}
	return g.structFields(t, p, st, p.imports[st]), true
}

func (g *goSource) structFields(t *testing.T, p *goPkg, st *ast.StructType, imp map[string]string) []goField {
	var out []goField
	for _, f := range st.Fields.List {
		tag := ""
		if f.Tag != nil {
			raw, _ := strconv.Unquote(f.Tag.Value)
			tag = reflect.StructTag(raw).Get("json")
		}
		jsonName := strings.Split(tag, ",")[0]
		if jsonName == "-" {
			continue
		}
		if len(f.Names) == 0 {
			// Embedded struct: its fields are promoted unless it has a tag.
			if jsonName == "" {
				if id, ok := f.Type.(*ast.Ident); ok {
					if sub, ok := g.fields(t, p, id.Name); ok {
						out = append(out, sub...)
					}
				}
				continue
			}
		}
		for _, n := range f.Names {
			if !n.IsExported() {
				continue
			}
			name := jsonName
			if name == "" {
				name = n.Name
			}
			out = append(out, goField{name: name, typ: f.Type, pkg: p, imp: imp})
		}
		if len(f.Names) == 0 && jsonName != "" {
			out = append(out, goField{name: jsonName, typ: f.Type, pkg: p, imp: imp})
		}
	}
	return out
}

// shape is what a Go type looks like in JSON.
type shape struct {
	kind   string // string, integer, number, boolean, array, object, any
	pkg    *goPkg // for a named struct
	name   string
	elem   *shape
	inline *ast.StructType
	imp    map[string]string
}

func (g *goSource) shapeOf(t *testing.T, e ast.Expr, p *goPkg, imp map[string]string) shape {
	switch x := e.(type) {
	case *ast.StarExpr:
		return g.shapeOf(t, x.X, p, imp)
	case *ast.ArrayType:
		if id, ok := x.Elt.(*ast.Ident); ok && id.Name == "byte" {
			return shape{kind: "string"}
		}
		el := g.shapeOf(t, x.Elt, p, imp)
		return shape{kind: "array", elem: &el}
	case *ast.MapType, *ast.InterfaceType:
		return shape{kind: "object"}
	case *ast.StructType:
		return shape{kind: "object", pkg: p, inline: x, imp: imp}
	case *ast.SelectorExpr:
		pkgName := x.X.(*ast.Ident).Name
		path := imp[pkgName]
		switch path + "." + x.Sel.Name {
		case "time.Time":
			return shape{kind: "string"}
		case "time.Duration":
			return shape{kind: "integer"}
		case "encoding/json.RawMessage":
			return shape{kind: "any"}
		}
		if !strings.HasPrefix(path, modulePath) {
			return shape{kind: "any"}
		}
		other := g.pkg(t, strings.TrimPrefix(path, modulePath))
		return g.named(t, other, x.Sel.Name)
	case *ast.Ident:
		switch x.Name {
		case "string":
			return shape{kind: "string"}
		case "bool":
			return shape{kind: "boolean"}
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
			return shape{kind: "integer"}
		case "float32", "float64":
			return shape{kind: "number"}
		case "any":
			return shape{kind: "any"}
		}
		return g.named(t, p, x.Name)
	}
	return shape{kind: "any"}
}

func (g *goSource) named(t *testing.T, p *goPkg, name string) shape {
	if st, ok := p.structs[name]; ok {
		return shape{kind: "object", pkg: p, name: name, imp: p.imports[st]}
	}
	if under, ok := p.named[name]; ok {
		return g.shapeOf(t, under, p, nil)
	}
	return shape{kind: "any"}
}

// spec is the parsed OpenAPI document.
type spec struct {
	schemas map[string]any
}

func loadSpec(t *testing.T) spec {
	t.Helper()
	raw, err := os.ReadFile(repoPath(t, "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	comps, _ := doc["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	if len(schemas) == 0 {
		t.Fatal("openapi.yaml has no components.schemas")
	}
	return spec{schemas: schemas}
}

// resolve follows $ref and merges allOf.
func (s spec) resolve(node any) map[string]any {
	m, _ := node.(map[string]any)
	if m == nil {
		return nil
	}
	if ref, ok := m["$ref"].(string); ok {
		return s.resolve(s.schemas[strings.TrimPrefix(ref, "#/components/schemas/")])
	}
	if all, ok := m["allOf"].([]any); ok {
		merged := map[string]any{"type": "object"}
		props := map[string]any{}
		for _, part := range all {
			for k, v := range s.props(s.resolve(part)) {
				props[k] = v
			}
		}
		merged["properties"] = props
		return merged
	}
	return m
}

func (s spec) props(m map[string]any) map[string]any {
	p, _ := m["properties"].(map[string]any)
	return p
}

func specTypes(m map[string]any) map[string]bool {
	out := map[string]bool{}
	switch v := m["type"].(type) {
	case string:
		out[v] = true
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				out[s] = true
			}
		}
	}
	return out
}

type drift struct{ list []string }

func (d *drift) add(format string, args ...any) {
	d.list = append(d.list, fmt.Sprintf(format, args...))
}

// compareObject checks a spec object schema against a Go struct, both ways.
func (g *goSource) compareObject(t *testing.T, d *drift, s spec, path string, schema map[string]any, fields []goField) {
	props := s.props(schema)
	if props == nil {
		if ap, ok := schema["additionalProperties"]; ok && ap != false {
			return // a free-form map in the spec
		}
		if len(fields) > 0 {
			d.add("%s: spec has no properties but Go has %d fields", path, len(fields))
		}
		return
	}
	seen := map[string]bool{}
	for _, f := range fields {
		seen[f.name] = true
		prop, ok := props[f.name]
		if !ok {
			d.add("%s.%s: in Go, missing from the spec", path, f.name)
			continue
		}
		g.compareValue(t, d, s, path+"."+f.name, s.resolve(prop), g.shapeOf(t, f.typ, f.pkg, f.imp))
	}
	for name := range props {
		if !seen[name] {
			d.add("%s.%s: in the spec, not in Go", path, name)
		}
	}
}

func (g *goSource) compareValue(t *testing.T, d *drift, s spec, path string, schema map[string]any, sh shape) {
	if schema == nil || sh.kind == "any" {
		return
	}
	types := specTypes(schema)
	if len(types) == 0 {
		return // the spec leaves the value free-form
	}
	want := sh.kind
	if !types[want] && !(want == "integer" && types["number"]) {
		d.add("%s: Go %s, spec %v", path, want, keys(types))
		return
	}
	switch sh.kind {
	case "array":
		if items := s.resolve(schema["items"]); items != nil && sh.elem != nil {
			g.compareValue(t, d, s, path+"[]", items, *sh.elem)
		}
	case "object":
		var fields []goField
		switch {
		case sh.inline != nil:
			fields = g.structFields(t, sh.pkg, sh.inline, sh.imp)
		case sh.pkg != nil:
			fields, _ = g.fields(t, sh.pkg, sh.name)
		default:
			return // a Go map: any keys
		}
		g.compareObject(t, d, s, path, schema, fields)
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestOpenAPIMatchesHandlerStructs is the field-level drift check between the
// published spec and the hub's request and response structs.
func TestOpenAPIMatchesHandlerStructs(t *testing.T) {
	s := loadSpec(t)
	g := &goSource{root: repoPath(t), pkgs: map[string]*goPkg{}}
	d := &drift{}
	names := make([]string, 0, len(specToGo))
	for name := range specToGo {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		schema := s.resolve(s.schemas[name])
		if schema == nil {
			d.add("%s: schema missing from the spec", name)
			continue
		}
		target := specToGo[name]
		dot := strings.LastIndex(target, ".")
		p := g.pkg(t, target[:dot])
		fields, ok := g.fields(t, p, target[dot+1:])
		if !ok {
			d.add("%s: Go type %s not found", name, target)
			continue
		}
		g.compareObject(t, d, s, name, schema, fields)
	}
	for _, line := range d.list {
		t.Error(line)
	}
}

// TestDriftCheckerCatchesDrift proves the checker is not vacuous: a spec
// missing a Go field, carrying an extra one, and mistyping a third is caught.
func TestDriftCheckerCatchesDrift(t *testing.T) {
	s := spec{schemas: map[string]any{
		"AcceptedEvent": map[string]any{"type": "object", "properties": map[string]any{
			"event_id": map[string]any{"type": "string"},
			"seq":      map[string]any{"type": "integer"},
		}},
		"Receipt": map[string]any{"type": "object", "properties": map[string]any{
			"accepted":    map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/AcceptedEvent"}},
			"duplicates":  map[string]any{"type": "string"},
			"rejected":    map[string]any{"type": "array"},
			"received_at": map[string]any{"type": "string"},
			"invented":    map[string]any{"type": "string"},
		}},
	}}
	g := &goSource{root: repoPath(t), pkgs: map[string]*goPkg{}}
	fields, ok := g.fields(t, g.pkg(t, "internal/adapter/httpserver"), "writeReceipt")
	if !ok {
		t.Fatal("writeReceipt not found")
	}
	d := &drift{}
	g.compareObject(t, d, s, "Receipt", s.resolve(s.schemas["Receipt"]), fields)
	got := strings.Join(d.list, "\n")
	for _, want := range []string{"Receipt.request_id: in Go, missing", "Receipt.invented: in the spec, not in Go", "Receipt.duplicates: Go array, spec [string]"} {
		if !strings.Contains(got, want) {
			t.Errorf("checker missed %q; reported:\n%s", want, got)
		}
	}
}

// TestOpenAPICoversTheGoSDK checks that every JSON field the public Go SDK
// sends or reads exists in the spec, so the SDK cannot drift from the API it
// documents. The SDK may model less than the spec, never more.
func TestOpenAPICoversTheGoSDK(t *testing.T) {
	s := loadSpec(t)
	cases := []struct {
		schema string
		value  any
	}{
		{"Receipt", onemem.Receipt{}},
		{"AcceptedEvent", onemem.Accepted{}},
		{"RecallRequest", onemem.RecallRequest{}},
		{"RecallResponse", onemem.RecallResponse{}},
		{"RecallItem", onemem.RecallItem{}},
		{"ForgetRequest", onemem.ForgetRequest{}},
		{"ForgetResponse", onemem.ForgetResult{}},
		{"CompactRequest", onemem.CompactRequest{}},
		{"CompactResponse", onemem.CompactResult{}},
		{"Event", onemem.Event{}},
		{"MemoriesRequest", onemem.RetainRequest{}},
		{"ExploreRequest", onemem.ExploreRequest{}},
		{"LinkedFact", onemem.LinkedFact{}},
		{"Habit", onemem.Habit{}},
		{"FeedbackRequest", onemem.FeedbackRequest{}},
	}
	d := &drift{}
	for _, tc := range cases {
		schema := s.resolve(s.schemas[tc.schema])
		if schema == nil {
			d.add("%s: schema missing from the spec", tc.schema)
			continue
		}
		subset(d, s, tc.schema, schema, reflect.TypeOf(tc.value))
	}
	for _, line := range d.list {
		t.Error(line)
	}
}

// subset reports SDK JSON fields the spec does not have, recursively.
func subset(d *drift, s spec, path string, schema map[string]any, typ reflect.Type) {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		if typ.Kind() == reflect.Slice {
			if items := s.resolve(schema["items"]); items != nil {
				schema = items
			}
		}
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || typ.PkgPath() == "time" {
		return
	}
	props := s.props(schema)
	if props == nil {
		return
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		prop, ok := props[name]
		if !ok {
			d.add("%s.%s: the Go SDK has it, the spec does not", path, name)
			continue
		}
		subset(d, s, path+"."+name, s.resolve(prop), f.Type)
	}
}
