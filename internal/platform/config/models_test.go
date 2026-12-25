package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func setModelEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func TestModelsAreOffByDefault(t *testing.T) {
	m, err := LoadModels()
	if err != nil {
		t.Fatal(err)
	}
	if m.LLM.Configured() || m.Embedding.Configured() || m.Rerank.Configured() {
		t.Fatalf("a model is on with an empty environment: %+v", m)
	}
}

func TestModelsFromEnv(t *testing.T) {
	setModelEnv(t, map[string]string{
		"ONEMEM_LLM_BASE_URL": "https://llm.test/v1", "ONEMEM_LLM_MODEL": "big", "ONEMEM_LLM_API_KEY": "k1",
		"ONEMEM_LLM_EXTRA_BODY":     `{"chat_template_kwargs":{"enable_thinking":false}}`,
		"ONEMEM_EMBEDDING_BASE_URL": "http://127.0.0.1:8081/v1", "ONEMEM_EMBEDDING_MODEL": "emb",
		"ONEMEM_EMBEDDING_DIM": "768", "ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS": "300", "ONEMEM_EMBEDDING_QUERY_PREFIX": "query: ",
		"ONEMEM_RERANK_BASE_URL": "http://tei:80", "ONEMEM_RERANK_FORMAT": "tei",
	})
	m, err := LoadModels()
	if err != nil {
		t.Fatal(err)
	}
	if m.LLM.Model != "big" || m.LLM.APIKey != "k1" || m.LLM.ExtraBody["chat_template_kwargs"] == nil {
		t.Fatalf("llm = %+v", m.LLM)
	}
	e := m.Embedding
	if e.Dim != 768 || e.QueryTimeout != 300*time.Millisecond || e.QueryPrefix != "query: " || !e.SendDimensions {
		t.Fatalf("embedding = %+v", e)
	}
}

func TestModelEnvMistakesAreErrors(t *testing.T) {
	ok := map[string]string{"ONEMEM_EMBEDDING_BASE_URL": "https://e.test/v1", "ONEMEM_EMBEDDING_MODEL": "m"}
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"typo":              {map[string]string{"ONEMEM_LLM_BASEURL": "https://x/v1"}, "ONEMEM_LLM_BASEURL is not a setting"},
		"old name":          {map[string]string{"ONEMEM_MODEL_EMBED_MODEL": "m"}, "no longer read"},
		"wrong capability":  {map[string]string{"ONEMEM_LLM_DIM": "3"}, "ONEMEM_LLM_DIM is not a setting"},
		"model without url": {map[string]string{"ONEMEM_LLM_MODEL": "m"}, "ONEMEM_LLM_BASE_URL"},
		"url without model": {map[string]string{"ONEMEM_LLM_BASE_URL": "https://x/v1"}, "ONEMEM_LLM_MODEL"},
		"url without scheme": {map[string]string{"ONEMEM_LLM_BASE_URL": "x/v1", "ONEMEM_LLM_MODEL": "m"},
			"must be an http(s) URL"},
		"number":        {map[string]string{"ONEMEM_EMBEDDING_DIM": "1024x"}, "not an integer"},
		"negative":      {map[string]string{"ONEMEM_EMBEDDING_DIM": "-1"}, "below the minimum"},
		"hot path":      {map[string]string{"ONEMEM_EMBEDDING_QUERY_TIMEOUT_MS": "60000"}, "exceeds the limit"},
		"retries":       {map[string]string{"ONEMEM_EMBEDDING_MAX_RETRIES": "9"}, "exceeds the limit"},
		"boolean":       {map[string]string{"ONEMEM_EMBEDDING_SEND_DIMENSIONS": "maybe"}, "not a boolean"},
		"extra body":    {map[string]string{"ONEMEM_EMBEDDING_EXTRA_BODY": "[1]"}, "JSON object"},
		"rerank format": {map[string]string{"ONEMEM_RERANK_FORMAT": "teii"}, "cohere or tei"},
		"embed format":  {map[string]string{"ONEMEM_EMBEDDING_FORMAT": "cohere"}, "openai or batch"},
		"auth header":   {map[string]string{"ONEMEM_EMBEDDING_AUTH_HEADER": "X API"}, "not a header name"},
		"headers shape": {map[string]string{"ONEMEM_EMBEDDING_HEADERS": `{"X-Org":1}`}, "JSON object of strings"},
		"headers key":   {map[string]string{"ONEMEM_EMBEDDING_HEADERS": `{"authorization":"x"}`}, "set by OneMem"},
		"headers break": {map[string]string{"ONEMEM_EMBEDDING_HEADERS": `{"X-Org":"a\nb"}`}, "line break"},
	} {
		t.Run(name, func(t *testing.T) {
			setModelEnv(t, ok)
			setModelEnv(t, tc.env)
			if _, err := LoadModels(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestModelKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte("sk-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setModelEnv(t, map[string]string{
		"ONEMEM_LLM_BASE_URL": "https://x/v1", "ONEMEM_LLM_MODEL": "m", "ONEMEM_LLM_API_KEY_FILE": path,
	})
	m, err := LoadModels()
	if err != nil || m.LLM.APIKey != "sk-file" {
		t.Fatalf("key = %q, %v", m.LLM.APIKey, err)
	}
	t.Setenv("ONEMEM_LLM_API_KEY", "also")
	if _, err := LoadModels(); err == nil {
		t.Fatal("two key sources accepted")
	}
	if runtime.GOOS == "windows" {
		return
	}
	t.Setenv("ONEMEM_LLM_API_KEY", "")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadModels(); err == nil {
		t.Fatal("a world-readable key file was accepted")
	}
}
