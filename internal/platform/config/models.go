package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Limits on values that would otherwise turn a typo into an outage.
const (
	// MaxQueryTimeout caps the query embedding deadline: it sits on the recall
	// hot path.
	MaxQueryTimeout = 5 * time.Second
	// MaxModelRetries caps retries of document embeddings and chat calls.
	MaxModelRetries = 5
)

// ModelEndpoint is one model behind an HTTP endpoint: OpenAI-compatible for
// chat and embeddings, Cohere- or TEI-shaped for rerank, which OpenAI does not
// define. Endpoints and credentials live here; policy only carries budgets and
// switches, so a policy change never ships a secret.
type ModelEndpoint struct {
	// BaseURL includes the version segment, for example https://host/v1. An
	// empty value means the capability is off.
	BaseURL string
	Model   string
	APIKey  string
	// AuthHeader names the header that carries the key as it is, for example
	// X-API-Key. Empty means "Authorization: Bearer <key>".
	AuthHeader string
	// Headers are sent with every request, for a gateway that wants to know its
	// caller. They are not a place for credentials: use APIKey.
	Headers map[string]string
	// ExtraBody is merged into every chat or embedding request, for
	// server-specific switches.
	ExtraBody map[string]any

	Timeout         time.Duration
	MaxRetries      int
	RetryBackoff    time.Duration
	CircuitFailures int
	CircuitCooldown time.Duration

	// Embedding only.
	Dim            int
	SendDimensions bool
	MaxInputTokens int
	MaxBatch       int
	QueryTimeout   time.Duration
	QueryPrefix    string
	DocumentPrefix string

	// Chat only.
	MaxTokens   int
	Temperature *float64
	TopP        *float64

	// Embedding and rerank: the route below BaseURL and the wire format. Empty
	// means the default of the capability.
	Path   string
	Format string
}

// Configured reports whether the capability is on.
func (e ModelEndpoint) Configured() bool { return e.BaseURL != "" }

// Models is every model a deployment can configure. LLM serves extraction,
// compaction and query rewrite.
type Models struct {
	LLM       ModelEndpoint
	Embedding ModelEndpoint
	Rerank    ModelEndpoint
}

// LoadModels reads ONEMEM_LLM_*, ONEMEM_EMBEDDING_* and ONEMEM_RERANK_*. Every malformed or unknown variable is an error: a silently
// ignored typo would leave the hub running on a configuration nobody wrote.
func LoadModels() (Models, error) {
	var m Models
	var errs []error
	for _, c := range []struct {
		prefix string
		dst    *ModelEndpoint
		fields func(*endpointEnv)
	}{
		{"ONEMEM_LLM_", &m.LLM, (*endpointEnv).chat},
		{"ONEMEM_EMBEDDING_", &m.Embedding, (*endpointEnv).embedding},
		{"ONEMEM_RERANK_", &m.Rerank, (*endpointEnv).rerank},
	} {
		env := &endpointEnv{prefix: c.prefix, dst: c.dst}
		env.common()
		c.fields(env)
		errs = append(errs, env.finish()...)
	}
	// The names used before the endpoints were split by role: ignoring them
	// would silently turn every model off.
	for _, kv := range os.Environ() {
		if name, value, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ONEMEM_MODEL_") && value != "" {
			errs = append(errs, fmt.Errorf("%s is no longer read; use ONEMEM_LLM_*, ONEMEM_EMBEDDING_* or ONEMEM_RERANK_*", name))
		}
	}
	return m, errors.Join(errs...)
}

// endpointEnv reads the variables of one capability and remembers their names,
// so a variable nobody reads can be reported.
type endpointEnv struct {
	prefix string
	dst    *ModelEndpoint
	known  []string
	errs   []error
}

func (e *endpointEnv) common() {
	e.text("BASE_URL", &e.dst.BaseURL)
	e.text("MODEL", &e.dst.Model)
	e.text("API_KEY", &e.dst.APIKey)
	e.keyFile()
	e.headers()
	e.millis("TIMEOUT_MS", &e.dst.Timeout, 0)
}

func (e *endpointEnv) resilience() {
	e.extraBody()
	e.integer("MAX_RETRIES", &e.dst.MaxRetries, 0, MaxModelRetries)
	e.millis("RETRY_BACKOFF_MS", &e.dst.RetryBackoff, 0)
	e.integer("CIRCUIT_FAILURES", &e.dst.CircuitFailures, -1, 0)
	e.millis("CIRCUIT_COOLDOWN_MS", &e.dst.CircuitCooldown, 0)
	e.integer("MAX_INPUT_TOKENS", &e.dst.MaxInputTokens, 0, 0)
}

func (e *endpointEnv) chat() {
	e.resilience()
	e.integer("MAX_TOKENS", &e.dst.MaxTokens, 0, 0)
	e.float("TEMPERATURE", &e.dst.Temperature)
	e.float("TOP_P", &e.dst.TopP)
}

func (e *endpointEnv) embedding() {
	e.resilience()
	e.route("openai", "batch")
	e.integer("DIM", &e.dst.Dim, 0, 0)
	e.integer("MAX_BATCH", &e.dst.MaxBatch, 0, 0)
	e.millis("QUERY_TIMEOUT_MS", &e.dst.QueryTimeout, MaxQueryTimeout)
	e.verbatim("QUERY_PREFIX", &e.dst.QueryPrefix)
	e.verbatim("DOCUMENT_PREFIX", &e.dst.DocumentPrefix)
	e.dst.SendDimensions = true
	if v := e.get("SEND_DIMENSIONS"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			e.fail("SEND_DIMENSIONS", "%q is not a boolean", v)
		}
		e.dst.SendDimensions = b
	}
}

func (e *endpointEnv) rerank() {
	e.route("cohere", "tei")
}

// route reads the path and the wire format, which must be one of formats.
func (e *endpointEnv) route(formats ...string) {
	e.text("PATH", &e.dst.Path)
	e.text("FORMAT", &e.dst.Format)
	if f := e.dst.Format; f != "" && !slices.Contains(formats, f) {
		e.fail("FORMAT", "%q must be %s", f, strings.Join(formats, " or "))
	}
}

// headers reads AUTH_HEADER and HEADERS. Error messages name the header and
// never its value.
func (e *endpointEnv) headers() {
	e.text("AUTH_HEADER", &e.dst.AuthHeader)
	if h := e.dst.AuthHeader; h != "" && !validHeaderName(h) {
		e.fail("AUTH_HEADER", "%q is not a header name", h)
	}
	v := e.get("HEADERS")
	if v == "" {
		return
	}
	if err := json.Unmarshal([]byte(v), &e.dst.Headers); err != nil {
		e.fail("HEADERS", "must be a JSON object of strings")
		return
	}
	for name, value := range e.dst.Headers {
		switch {
		case !validHeaderName(name):
			e.fail("HEADERS", "%q is not a header name", name)
		case strings.EqualFold(name, "Authorization"), strings.EqualFold(name, "Content-Type"), strings.EqualFold(name, e.dst.AuthHeader):
			e.fail("HEADERS", "%s is set by OneMem; use API_KEY and AUTH_HEADER for the key", name)
		case strings.ContainsAny(value, "\r\n\x00"):
			e.fail("HEADERS", "the value of %s has a line break", name)
		}
	}
}

func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func (e *endpointEnv) get(name string) string {
	e.known = append(e.known, e.prefix+name)
	return strings.TrimSpace(os.Getenv(e.prefix + name))
}

func (e *endpointEnv) fail(name, format string, args ...any) {
	e.errs = append(e.errs, fmt.Errorf(e.prefix+name+": "+format, args...))
}

func (e *endpointEnv) text(name string, dst *string) { *dst = e.get(name) }

// verbatim keeps surrounding spaces: "query: " and "query:" embed differently.
func (e *endpointEnv) verbatim(name string, dst *string) {
	e.get(name)
	*dst = os.Getenv(e.prefix + name)
}

// integer reads a value of at least min; a zero max means no upper bound.
func (e *endpointEnv) integer(name string, dst *int, min, max int) {
	v := e.get(name)
	if v == "" {
		return
	}
	n, err := strconv.Atoi(v)
	switch {
	case err != nil:
		e.fail(name, "%q is not an integer", v)
	case n < min:
		e.fail(name, "%d is below the minimum %d", n, min)
	case max > 0 && n > max:
		e.fail(name, "%d exceeds the limit of %d", n, max)
	default:
		*dst = n
	}
}

func (e *endpointEnv) millis(name string, dst *time.Duration, max time.Duration) {
	var n int
	e.integer(name, &n, 0, int(max/time.Millisecond))
	*dst = time.Duration(n) * time.Millisecond
}

func (e *endpointEnv) float(name string, dst **float64) {
	v := e.get(name)
	if v == "" {
		return
	}
	x, err := strconv.ParseFloat(v, 64)
	if err != nil {
		e.fail(name, "%q is not a number", v)
		return
	}
	*dst = &x
}

func (e *endpointEnv) keyFile() {
	path := e.get("API_KEY_FILE")
	if path == "" {
		return
	}
	if e.dst.APIKey != "" {
		e.fail("API_KEY_FILE", "set either API_KEY or API_KEY_FILE, not both")
		return
	}
	if err := checkPrivateFile(path); err != nil {
		e.fail("API_KEY_FILE", "%w", err)
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		e.fail("API_KEY_FILE", "%w", err)
		return
	}
	e.dst.APIKey = strings.TrimSpace(string(b))
}

func (e *endpointEnv) extraBody() {
	v := e.get("EXTRA_BODY")
	if v == "" {
		return
	}
	if err := json.Unmarshal([]byte(v), &e.dst.ExtraBody); err != nil {
		e.fail("EXTRA_BODY", "must be a JSON object: %w", err)
	}
}

// finish checks the endpoint as a whole and reports variables nobody read.
func (e *endpointEnv) finish() []error {
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, e.prefix) && value != "" && !slices.Contains(e.known, name) {
			e.errs = append(e.errs, fmt.Errorf("%s is not a setting OneMem reads", name))
		}
	}
	if e.dst.BaseURL == "" {
		if e.dst.Model != "" || e.dst.APIKey != "" {
			e.fail("BASE_URL", "is required when a model or key is set")
		}
		return e.errs
	}
	if u, err := url.Parse(e.dst.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		e.fail("BASE_URL", "must be an http(s) URL such as https://host/v1")
	}
	// A TEI rerank server hosts exactly one model and takes no model name.
	if e.dst.Model == "" && e.dst.Format != "tei" {
		e.fail("MODEL", "is required when BASE_URL is set")
	}
	return e.errs
}

// checkPrivateFile refuses a secret-bearing file that other users can read or
// write. Windows has no POSIX mode bits (Go reports 0666 for every writable
// file), so the check is skipped there; NTFS ACLs are the operator's job.
func checkPrivateFile(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; restrict it to the owner (chmod 600)", path, perm)
	}
	return nil
}
