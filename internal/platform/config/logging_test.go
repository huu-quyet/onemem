package config

import (
	"bytes"
	"strings"
	"testing"
)

func TestLogger(t *testing.T) {
	t.Setenv("ONEMEM_LOG_LEVEL", "error")
	t.Setenv("ONEMEM_LOG_FORMAT", "text")
	var buf bytes.Buffer
	log, err := Logger(&buf, "")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hidden")
	log.Error("shown", "k", 1)
	if got := buf.String(); strings.Contains(got, "hidden") || !strings.Contains(got, "msg=shown k=1") {
		t.Errorf("text at error level wrote %q", got)
	}

	buf.Reset()
	if log, err = Logger(&buf, "info"); err != nil {
		t.Fatal(err)
	}
	log.Info("shown")
	if !strings.Contains(buf.String(), "shown") {
		t.Error("the flag did not win over the environment")
	}
	if _, err := Logger(&buf, "loud"); err == nil {
		t.Error("an unknown level was accepted")
	}
	t.Setenv("ONEMEM_LOG_FORMAT", "xml")
	if _, err := Logger(&buf, ""); err == nil {
		t.Error("an unknown format was accepted")
	}
}

func TestUnsupportedSettingsAreRefused(t *testing.T) {
	for name, value := range map[string]string{"ONEMEM_PII_REDACTION": "basic", "ONEMEM_REDIS_URL": "redis://cache"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ONEMEM_AUTH_MODE", "embedded")
			t.Setenv("ONEMEM_DB_URL", "postgres://db")
			if _, err := Load(Overrides{}); err != nil {
				t.Fatalf("without %s: %v", name, err)
			}
			t.Setenv(name, value)
			if _, err := Load(Overrides{}); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("error = %v, want one naming %s", err, name)
			}
		})
	}
}
