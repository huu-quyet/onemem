package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"
)

const (
	// unknownKIDInterval is how often one unknown key id may force a JWKS
	// fetch. Verification fails closed in between, so a flood of random kids
	// cannot turn the identity provider into an amplifier.
	unknownKIDInterval = 15 * time.Second
	// jwksRefreshInterval is the background refresh period for the key set.
	jwksRefreshInterval = time.Hour
)

// JWKS resolves signing keys from an HTTPS JWKS endpoint or a local PEM file.
// It refuses redirects and any endpoint that resolves to a private, loopback or
// link-local address (SSRF guard).
//
// Remote key sets refresh in the background and also on an unknown key id,
// which lets an identity provider rotate signing keys without a restart. The
// refresh follows one shared rate limiter; when it fails the verifier rejects
// the token instead of accepting a stale or missing key.
type JWKS struct {
	remote keyfunc.Keyfunc
	static jwt.Keyfunc
	// parts holds one key set per entry when the source lists several. Such a
	// JWKS never verifies a token itself: the federated authenticator binds
	// each part to exactly one issuer, so a key of issuer A cannot sign for B.
	parts []*JWKS

	mu      sync.Mutex
	attempt uint64
	lastSeq uint64
	lastErr error
}

// errUnboundKeySets is returned when a multi-source JWKS is asked to verify a
// token directly instead of through its issuer binding.
var errUnboundKeySets = errors.New("jwks: several key sets are configured; each must be bound to its issuer")

// NewJWKS loads a key source. A source starting with "http" is fetched over
// HTTPS; anything else is treated as a PEM file path. A comma-separated list
// loads one independent key set per entry, in order; NewFederated binds entry
// i to the i-th configured issuer.
func NewJWKS(source string) (*JWKS, error) {
	return newJWKSList(source, nil)
}

// newJWKSList loads every comma-separated source as its own key set.
func newJWKSList(source string, client *http.Client) (*JWKS, error) {
	sources, err := splitSources(source)
	if err != nil {
		return nil, err
	}
	if len(sources) == 1 {
		return newJWKS(sources[0], client)
	}
	parts := make([]*JWKS, 0, len(sources))
	for i, src := range sources {
		j, err := newJWKS(src, client)
		if err != nil {
			return nil, fmt.Errorf("jwks source %d: %w", i+1, err)
		}
		parts = append(parts, j)
	}
	return &JWKS{parts: parts}, nil
}

// splitSources keeps order and duplicates: the position of each entry is what
// binds it to an issuer. An empty entry is a configuration error, not a skip,
// because skipping would shift every later binding.
func splitSources(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("jwks: source is required")
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for i, p := range parts {
		src := strings.TrimSpace(p)
		if src == "" {
			return nil, fmt.Errorf("jwks: source %d is empty", i+1)
		}
		out = append(out, src)
	}
	return out, nil
}

// keySets returns the independent key sets in configuration order.
func (j *JWKS) keySets() []*JWKS {
	if len(j.parts) > 0 {
		return j.parts
	}
	return []*JWKS{j}
}

// newJWKS builds a key source. A non-nil client replaces the guarded default
// transport; tests use it to reach a local TLS server.
func newJWKS(source string, client *http.Client) (*JWKS, error) {
	if strings.HasPrefix(source, "https://") {
		if client == nil {
			if err := checkPublicURL(source); err != nil {
				return nil, err
			}
			client = &http.Client{
				Timeout: 10 * time.Second,
				Transport: &http.Transport{
					DialContext: guardDial,
				},
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return fmt.Errorf("jwks: redirects are not allowed")
				},
			}
		}
		j := &JWKS{}
		fetchClient := *client
		base := fetchClient.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		fetchClient.Transport = &fetchTransport{base: base, jwks: j}
		failStartup := false
		kf, err := keyfunc.NewDefaultOverrideCtx(context.Background(), []string{source}, keyfunc.Override{
			Client:                    &fetchClient,
			RefreshInterval:           jwksRefreshInterval,
			HTTPTimeout:               10 * time.Second,
			RateLimitWaitMax:          500 * time.Millisecond,
			NoErrorReturnFirstHTTPReq: &failStartup,
			RefreshUnknownKID:         rate.NewLimiter(rate.Every(unknownKIDInterval), 1),
		})
		if err != nil {
			return nil, fmt.Errorf("jwks: %w", err)
		}
		j.remote = kf
		return j, nil
	}
	if strings.HasPrefix(source, "http://") {
		return nil, fmt.Errorf("jwks: plain http is not allowed")
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		return nil, fmt.Errorf("jwks file: %w", err)
	}
	key, err := parsePEM(raw)
	if err != nil {
		return nil, err
	}
	return &JWKS{static: func(t *jwt.Token) (any, error) {
		switch t.Method.(type) {
		case *jwt.SigningMethodRSA:
			if _, ok := key.(*rsa.PublicKey); !ok {
				return nil, fmt.Errorf("jwks: RSA token but key is %T", key)
			}
		case *jwt.SigningMethodECDSA:
			if _, ok := key.(*ecdsa.PublicKey); !ok {
				return nil, fmt.Errorf("jwks: ECDSA token but key is %T", key)
			}
		default:
			return nil, fmt.Errorf("jwks: unsupported signing method %s", t.Method.Alg())
		}
		return key, nil
	}}, nil
}

// Keyfunc implements jwt.Keyfunc.
func (j *JWKS) Keyfunc(t *jwt.Token) (any, error) {
	if len(j.parts) > 0 {
		return nil, errUnboundKeySets
	}
	if j.remote != nil {
		return j.remote.Keyfunc(t)
	}
	return j.static(t)
}

// fetchTransport records the outcome of every key-set fetch so Health reports
// the refresh path, not the cached verifications that keep working without it.
type fetchTransport struct {
	base http.RoundTripper
	jwks *JWKS
}

func (t *fetchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	seq := t.jwks.nextAttempt()
	resp, err := t.base.RoundTrip(req)
	var fetchErr error
	switch {
	case err != nil:
		fetchErr = err
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		fetchErr = fmt.Errorf("key set fetch: %s", resp.Status)
	}
	t.jwks.recordFetch(seq, fetchErr)
	return resp, err
}

// Health reports whether the remote key set currently has a usable refresh
// path. It follows the last fetch attempt: a later successful fetch clears the
// error, so a transient outage heals itself. Static PEM sources are always
// healthy. A multi-source JWKS reports the first failing key set.
func (j *JWKS) Health() error {
	for i, p := range j.parts {
		if err := p.Health(); err != nil {
			return fmt.Errorf("key set %d: %w", i+1, err)
		}
	}
	if j.remote == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.lastErr != nil {
		return fmt.Errorf("jwks refresh: %w", j.lastErr)
	}
	return nil
}

func (j *JWKS) nextAttempt() uint64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.attempt++
	return j.attempt
}

// recordFetch stores the outcome of a fetch started at seq. Attempts are
// ordered by when they began, not when they finished, so a slow initial fetch
// cannot overwrite the failure of a later one.
func (j *JWKS) recordFetch(seq uint64, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if seq < j.lastSeq {
		return
	}
	j.lastSeq = seq
	j.lastErr = err
}

func parsePEM(raw []byte) (any, error) {
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("jwks file: no PEM block")
	}
	if key, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		switch k := key.(type) {
		case *rsa.PublicKey, *ecdsa.PublicKey:
			return k, nil
		default:
			return nil, fmt.Errorf("jwks file: unsupported key type %T", key)
		}
	}
	if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
		return cert.PublicKey, nil
	}
	return nil, fmt.Errorf("jwks file: not a public key or certificate")
}

func checkPublicURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("jwks url: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("jwks url: scheme must be https")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return fmt.Errorf("jwks url: address %s is not public", host)
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(context.Background(), host)
	if err != nil {
		return fmt.Errorf("jwks url: resolve host: %w", err)
	}
	for _, a := range addrs {
		if !isPublicIP(a.IP) {
			return fmt.Errorf("jwks url: host %s resolves to non-public %s", host, a.IP)
		}
	}
	return nil
}

func guardDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	for _, a := range addrs {
		if !isPublicIP(a.IP) {
			return nil, fmt.Errorf("jwks dial: %s is not public", a.IP)
		}
	}
	return d.DialContext(ctx, network, net.JoinHostPort(addrs[0].IP.String(), port))
}

func isPublicIP(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast())
}
