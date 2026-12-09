// Author: Patrick Munis at newwave
// securityheaders.go — application-level security headers on every API
// response (prodsec-skills: http-security-headers). The Caddy edge sets the
// same headers for browser traffic; this middleware is defense-in-depth for
// clients that reach the service directly (in-mesh calls, port-forward,
// misconfigured ingress) and for the DAST suite, which exercises the app
// without the edge.
package main

import "net/http"

// securityHeaders sets the API header floor. Cache-Control: no-store is
// safe globally here: every response from this service is either JSON for an
// authenticated caller or a health probe — none of it is cacheable content.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
