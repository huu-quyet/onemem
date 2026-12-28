package config

import (
	"strings"
	"testing"
	"time"
)

func TestVectorBackend(t *testing.T) {
	setBaseEnv(t)
	set := func(pairs ...string) {
		for _, name := range []string{"BACKEND", "URL", "API_KEY", "COLLECTION_PREFIX", "TIMEOUT"} {
			t.Setenv("ONEMEM_VECTOR_"+name, "")
		}
		for i := 0; i < len(pairs); i += 2 {
			t.Setenv("ONEMEM_VECTOR_"+pairs[i], pairs[i+1])
		}
	}
	set()
	if cfg, err := Load(Overrides{}); err != nil || cfg.Vectors.External() {
		t.Fatalf("default = %+v, %v", cfg.Vectors, err)
	}
	set("BACKEND", "qdrant", "URL", "https://q.example:6333", "API_KEY", "k", "TIMEOUT", "250ms")
	cfg, err := Load(Overrides{})
	want := VectorBackend{Backend: "qdrant", URL: "https://q.example:6333", APIKey: "k", Prefix: "onemem", Timeout: 250 * time.Millisecond}
	if err != nil || cfg.Vectors != want || !cfg.Vectors.External() {
		t.Fatalf("vectors = %+v, %v", cfg.Vectors, err)
	}
	for _, bad := range [][]string{
		{"BACKEND", "redis"},
		{"BACKEND", "qdrant"},
		{"URL", "http://q"}, // a backend was meant
		{"BACKEND", "qdrant", "URL", "q:6333"},
		{"BACKEND", "milvus", "URL", "http://root:secret@m:19530"},
		{"BACKEND", "milvus", "URL", "http://m", "COLLECTION_PREFIX", "one-mem"},
		{"BACKEND", "milvus", "URL", "http://m", "TIMEOUT", "5"},
	} {
		set(bad...)
		if _, err := Load(Overrides{}); err == nil || !strings.Contains(err.Error(), "ONEMEM_VECTOR_") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%v: %v", bad, err)
		}
	}
}
