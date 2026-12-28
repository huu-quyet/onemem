// Package vectorindex keeps copies of the fact vectors in Qdrant or Milvus. Both
// speak JSON over HTTP, so neither needs a client library in the binary.
package vectorindex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/huu-quyet/onemem/internal/domain"
)

// The supported products.
const (
	Qdrant = "qdrant"
	Milvus = "milvus"
)

// Options locate one server.
type Options struct {
	Backend string
	URL     string
	// APIKey is the key of Qdrant, or the token of Milvus: an API key or
	// "user:password". Empty sends none.
	APIKey string
	// SearchTimeout bounds a search, which a recall waits for.
	SearchTimeout time.Duration
}

// changeTimeout bounds everything else. Nobody waits for it.
const changeTimeout = 60 * time.Second

// maxResponse is far above the largest page of ids asked for.
const maxResponse = 8 << 20

// New returns the client of one backend. It does not connect.
func New(o Options) (domain.VectorIndex, error) {
	c := client{backend: o.Backend, base: strings.TrimRight(o.URL, "/"), key: o.APIKey, searchTimeout: o.SearchTimeout,
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	switch o.Backend {
	case Qdrant:
		return &qdrant{c}, nil
	case Milvus:
		return &milvus{c}, nil
	}
	return nil, fmt.Errorf("vector backend %q is not supported (use pgvector, qdrant or milvus)", o.Backend)
}

type client struct {
	backend, base, key string
	searchTimeout      time.Duration
	http               *http.Client
}

func (c *client) Backend() string { return c.backend }

// failed marks an error as one recall can work around. It names the operation and
// never the key.
func (c *client) failed(op string, err error) error {
	return fmt.Errorf("%w: %s: %s: %w", domain.ErrVectorIndex, c.backend, op, err)
}

// call sends one JSON request and returns the status and the body.
func (c *client) call(ctx context.Context, timeout time.Duration, method, path string, header http.Header, in any) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, nil, err
	}
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	return resp.StatusCode, raw, err
}

func segment(name string) string { return url.PathEscape(name) }

// excerpt keeps a foreign message short enough for a log line.
func excerpt(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}

// inChunks calls fn with at most n items at a time: a request with many wide
// vectors would pass the size limit of the server.
func inChunks[T any](items []T, n int, fn func([]T) error) error {
	for len(items) > 0 {
		k := min(n, len(items))
		if err := fn(items[:k]); err != nil {
			return err
		}
		items = items[k:]
	}
	return nil
}
