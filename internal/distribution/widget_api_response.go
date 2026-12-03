package distribution

import (
	"net/http"
	"strings"
)

// SDK authentication, CORS and rate limiting are shared with older endpoints
// that use text errors. The new public product contract uses JSON throughout.
func widgetAPIResponse(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(&widgetResponse{ResponseWriter: w}, r)
	})
}

type widgetResponse struct {
	http.ResponseWriter
	replaced bool
}

func (w *widgetResponse) WriteHeader(status int) {
	if status < 400 || status != http.StatusTooManyRequests && strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.replaced = true
	w.Header().Del("Content-Length")
	switch status {
	case 400:
		fail(w.ResponseWriter, 400, "validation_failed")
	case 401:
		fail(w.ResponseWriter, 401, "unauthenticated")
	case 403:
		fail(w.ResponseWriter, 403, "permission_denied")
	case 429:
		fail(w.ResponseWriter, 429, "rate_limited")
	default:
		fail(w.ResponseWriter, 503, "source_unavailable")
	}
}
func (w *widgetResponse) Write(p []byte) (int, error) {
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}
