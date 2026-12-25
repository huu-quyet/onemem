package httpserver

import (
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// tokenBucket is one key's remaining budget. Buckets remember the rate they
// were created with so a policy change replaces the budget instead of leaving a
// stale one in place.
type tokenBucket struct {
	tokens float64
	rps    float64
	burst  float64
	last   time.Time
}

// rateLimiter is a token bucket per key. It is deliberately in-process: a
// hub-managed deployment with several replicas limits each replica, and the
// per-(tenant,user) keys keep one caller from exhausting another's budget.
type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	now     func() time.Time
	lastGC  time.Time
}

func newRateLimiter(now func() time.Time) *rateLimiter {
	return &rateLimiter{buckets: make(map[string]*tokenBucket), now: now}
}

// take consumes one token. A non-positive rate or an empty burst means the
// caller did not configure a limit, so the request passes.
func (l *rateLimiter) take(key string, rps, burst float64) (bool, time.Duration) {
	if rps <= 0 || burst < 1 {
		return true, 0
	}
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.buckets[key]
	if b == nil || b.rps != rps || b.burst != burst {
		b = &tokenBucket{tokens: burst, rps: rps, burst: burst, last: now}
		l.buckets[key] = b
	} else if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = math.Min(b.burst, b.tokens+elapsed*b.rps)
		b.last = now
	}

	l.collect(now)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	need := (1 - b.tokens) / b.rps
	return false, time.Duration(math.Ceil(need*1000)) * time.Millisecond
}

// collect drops idle buckets once a minute so a churn of IPs or users cannot
// grow the map without bound.
func (l *rateLimiter) collect(now time.Time) {
	if len(l.buckets) < 1024 || now.Sub(l.lastGC) < time.Minute {
		return
	}
	l.lastGC = now
	for key, b := range l.buckets {
		if now.Sub(b.last) > 10*time.Minute {
			delete(l.buckets, key)
		}
	}
}

// clientIP returns the address the pre-auth bucket is keyed by. It starts at
// the transport peer and only follows X-Forwarded-For while the current hop is
// a configured trusted proxy, walking right to left; the first untrusted hop is
// the client. A caller that is not behind a trusted proxy cannot pick its own
// bucket by sending the header.
func clientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil || !inNets(peer, trusted) {
		return host
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	client := peer
	for i := len(hops) - 1; i >= 0 && inNets(client, trusted); i-- {
		ip := net.ParseIP(strings.Trim(strings.TrimSpace(hops[i]), "[]"))
		if ip == nil {
			// A malformed hop ends the walk: the last trusted address is the
			// most specific key that is still not caller-controlled.
			break
		}
		client = ip
	}
	return client.String()
}

// ipBucket is the key of an address. One IPv6 host is usually given a /64 and can
// send from any address in it, so the whole network shares a bucket.
func ipBucket(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Unmap().Is4() {
		return ip
	}
	network, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return network.String()
}

func inNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseTrustedProxies parses a comma-separated list of CIDRs or bare IPs (a
// bare IP is a single-host network). An empty spec trusts no proxy.
func ParseTrustedProxies(spec string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, part := range strings.Split(spec, ",") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				return nil, fmt.Errorf("trusted proxy %q is not an IP or CIDR", entry)
			}
			bits := 128
			if ip.To4() != nil {
				ip, bits = ip.To4(), 32
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, n, err := net.ParseCIDR(entry)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: %w", entry, err)
		}
		out = append(out, n)
	}
	return out, nil
}

// limitIP is the pre-auth bucket. It runs before authentication so an
// unauthenticated flood cannot force token or key lookups.
func (s *Server) limitIP(next http.Handler) http.Handler {
	if !s.cfg.RateLimitEnabled {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok, wait := s.ipLimiter.take(ipBucket(clientIP(r, s.trustedProxies)), s.cfg.RateLimitIPRPS, float64(s.cfg.RateLimitIPBurst))
		if !ok {
			writeRateLimited(w, r, wait)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// userLimit returns the effective per-(tenant,user) budget, letting a tenant
// policy override the process default with pointer fields.
func (s *Server) userLimit(r *http.Request, tenantID string) (float64, float64) {
	rps := s.cfg.RateLimitUserRPS
	burst := float64(s.cfg.RateLimitUserBurst)
	if rl := s.policies.For(r.Context(), tenantID).Policy.RateLimit; rl != nil {
		if rl.PerUserRPS != nil {
			rps = *rl.PerUserRPS
		}
		if rl.PerUserBurst != nil {
			burst = float64(*rl.PerUserBurst)
		}
	}
	return rps, burst
}

func writeRateLimited(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	secs := int(math.Ceil(wait.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeError(w, r, http.StatusTooManyRequests, "rate_limited", "rate limit exceeded; retry later")
}
