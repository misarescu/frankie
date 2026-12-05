package api

import "net/http"

// NoFraming wraps a handler so that every response forbids being framed: Frankie
// is never shown inside another page. A preview runs unreviewed code on a host
// of the same site, and a framed Frankie could be clicked for a reviewer, to
// approve a gate for example (M20.1, D263). Both headers are set because
// browsers differ in which they honor.
func NoFraming(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}
