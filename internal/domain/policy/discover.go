package policy

import (
	"os"
	"path/filepath"
)

// FileName is the only accepted policy file name (no .onemem.json).
const FileName = "onemem.json"

// Discover resolves the policy file: --policy > ONEMEM_POLICY_FILE > nearest
// onemem.json walking up to the filesystem root. An empty path means "use
// defaults".
func Discover(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if v := os.Getenv("ONEMEM_POLICY_FILE"); v != "" {
		return v
	}
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(dir, FileName)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
