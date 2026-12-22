package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// allowed lists which layers each layer may import. Dependencies point inward:
// domain knows nobody, use cases know the domain and declare the ports they
// need, adapters implement those ports, and only app and cli choose adapters.
var allowed = map[string][]string{
	"domain":   {"domain"},
	"platform": {"platform", "domain"},
	"usecase":  {"usecase", "domain", "platform/tracing"},
	"adapter":  {"adapter", "usecase", "domain", "platform"},
	"app":      {"adapter", "usecase", "domain", "platform"},
	"cli":      {"app", "adapter", "usecase", "domain", "platform"},
}

func TestImportsPointInward(t *testing.T) {
	const prefix = "github.com/huu-quyet/onemem/internal/"
	files := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		path = filepath.ToSlash(path)
		layer, _, _ := strings.Cut(path, "/")
		if layer == "testkit" {
			return nil
		}
		rules, ok := allowed[layer]
		if !ok {
			t.Errorf("%s is outside every known layer", path)
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		files++
		for _, spec := range f.Imports {
			target, _ := strconv.Unquote(spec.Path.Value)
			rel, internal := strings.CutPrefix(target, prefix)
			if !internal {
				continue
			}
			if !permitted(rules, rel) {
				t.Errorf("%s: layer %s must not import %s", path, layer, rel)
			}
		}
		// The HTTP adapter depends on ports, never on the database adapter.
		if strings.HasPrefix(path, "adapter/httpserver/") {
			for _, spec := range f.Imports {
				if strings.Contains(spec.Path.Value, "adapter/postgres") {
					t.Errorf("%s: httpserver must not import postgres", path)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no source files were checked")
	}
}

func permitted(rules []string, target string) bool {
	for _, rule := range rules {
		if target == rule || strings.HasPrefix(target, rule+"/") {
			return true
		}
	}
	return false
}
