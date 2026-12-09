// Author: Patrick Munis at newwave
// ratelimit.go — per-principal token-bucket rate limiting (prodsec-skills:
// rate-limiting). Every authenticated subject gets its own bucket; requests
// without a principal (rejected upstream by authn, but the middleware order
// is defense-in-depth) fall back to a per-source-IP bucket so token
// brute-force and anonymous scraping are throttled too.
//
// Limits are env-tuned (RATE_LIMIT_RPS / RATE_LIMIT_BURST). 0 disables —
// explicit operator choice, never the default. Buckets for principals that
// go quiet are swept so the map stays bounded on long-running replicas.
package main

import (
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rps     rate.Limit
	burst   int
	stop    chan struct{}
}

type bucket struct {
	lim      *rate.Limiter
	lastSeen time.Time
}

func newRateLimiter(rps float64, burst int) *rateLimiter {
	l := &rateLimiter{
		buckets: make(map[string]*bucket),
		rps:     rate.Limit(rps),
		burst:   burst,
		stop:    make(chan struct{}),
	}
	go l.sweep()
	return l
}

// sweep evicts buckets idle for 10 minutes; without it one bucket per unique
// subject/IP is unbounded memory on a long-lived process.
func (l *rateLimiter) sweep() {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case now := <-t.C:
			l.mu.Lock()
			for k, b := range l.buckets {
				if now.Sub(b.lastSeen) > 10*time.Minute {
					delete(l.buckets, k)
				}
			}
			l.mu.Unlock()
		}
	}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{lim: rate.NewLimiter(l.rps, l.burst)}
		l.buckets[key] = b
	}
	b.lastSeen = time.Now()
	l.mu.Unlock()
	return b.lim.Allow()
}

// rateLimitKey prefers the authenticated subject (one budget per identity,
// so one hammering user cannot starve others behind the same NAT); falls
// back to source IP for requests with no principal.
func rateLimitKey(r *http.Request) string {
	if p, ok := r.Context().Value(ctxPrincipal{}).(principal); ok && p.Subject != "" {
		return "sub:" + p.Subject
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return "ip:" + host
	}
	return "ip:" + r.RemoteAddr
}

// rateLimitGlobal adapts the limiter to the server middleware chain; with
// the limiter disabled (nil) it passes straight through. (Distinct from the
// Redis-backed per-key rateLimit in security.go, which throttles specific
// anonymous surfaces; this one is the global per-principal budget.)
func (s *server) rateLimitGlobal(next http.Handler) http.Handler {
	if s.rl == nil {
		return next
	}
	return s.rl.middleware(next)
}

func (l *rateLimiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !l.allow(rateLimitKey(r)) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}
