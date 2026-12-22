package config

import (
	"strings"
	"testing"
)

func TestLoadRejectsMalformedValues(t *testing.T) {
	for key, value := range map[string]string{
		"ONEMEM_RATE_LIMIT_ENABLED": "ture", "ONEMEM_MAX_BODY_BYTES": "8MB",
		"ONEMEM_RATE_LIMIT_IP_BURST": "many", "ONEMEM_RATE_LIMIT_IP_RPS": "fast",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("ONEMEM_AUTH_MODE", "embedded")
			t.Setenv("ONEMEM_DB_URL", "postgres://localhost/none")
			t.Setenv(key, value)
			if _, err := Load(Overrides{}); err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("err = %v, want it to name %s", err, key)
			}
		})
	}
}
