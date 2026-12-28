package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"time"
)

// VectorPG keeps vector search inside PostgreSQL.
const VectorPG = "pgvector"

// VectorBackend says which index proposes facts to a semantic search. PostgreSQL
// holds the vectors in every case.
type VectorBackend struct {
	Backend string
	URL     string
	APIKey  string
	// Prefix starts the name of every collection. Servers may share an index, but one
	// whose database is a physical copy of another's needs its own prefix.
	Prefix string
	// Timeout bounds one search, which a recall waits for.
	Timeout time.Duration
}

// External reports whether vectors are copied out of PostgreSQL.
func (v VectorBackend) External() bool { return v.Backend != "" && v.Backend != VectorPG }

var collectionPrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// LoadVectorBackend reads the vector index settings alone, for commands that need no server.
func LoadVectorBackend() (VectorBackend, error) {
	v := VectorBackend{
		Backend: env("ONEMEM_VECTOR_BACKEND", VectorPG),
		URL:     os.Getenv("ONEMEM_VECTOR_URL"),
		APIKey:  os.Getenv("ONEMEM_VECTOR_API_KEY"),
		Prefix:  env("ONEMEM_VECTOR_COLLECTION_PREFIX", "onemem"),
		Timeout: time.Second,
	}
	switch v.Backend {
	case VectorPG:
		if v.URL != "" {
			return v, errors.New("ONEMEM_VECTOR_URL is set but ONEMEM_VECTOR_BACKEND is pgvector: set it to qdrant or milvus")
		}
		return v, nil
	case "qdrant", "milvus":
	default:
		return v, fmt.Errorf("ONEMEM_VECTOR_BACKEND %q is not supported (use pgvector, qdrant or milvus)", v.Backend)
	}
	// The value is not repeated: a URL may carry a password.
	if u, err := url.Parse(v.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return v, fmt.Errorf("ONEMEM_VECTOR_URL must be an http(s) URL without a user, for %s; the key goes in ONEMEM_VECTOR_API_KEY", v.Backend)
	}
	if !collectionPrefix.MatchString(v.Prefix) {
		return v, errors.New("ONEMEM_VECTOR_COLLECTION_PREFIX must be a letter or _ followed by at most 62 letters, digits or _")
	}
	if s := os.Getenv("ONEMEM_VECTOR_TIMEOUT"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 || d > 30*time.Second {
			return v, fmt.Errorf("ONEMEM_VECTOR_TIMEOUT: %q is not a duration between 0 and 30s", s)
		}
		v.Timeout = d
	}
	return v, nil
}
