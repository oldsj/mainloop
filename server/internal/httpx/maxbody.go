package httpx

import (
	"errors"
	"net/http"
)

// MaxBody caps request bodies at limit bytes. A body that grows past the cap makes reads fail
// with *http.MaxBytesError, which the layer that reads it maps to 413 (see IsBodyTooLarge).
func MaxBody(limit int64) func(http.Handler) http.Handler {
	return MaxBodyFor(func(*http.Request) int64 { return limit })
}

// MaxBodyFor is MaxBody with the cap chosen per request, for a route that takes larger bodies than
// the rest.
func MaxBodyFor(limitOf func(*http.Request) int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limit := limitOf(r)
			if r.ContentLength > limit {
				WriteError(w, http.StatusRequestEntityTooLarge, "Request body too large")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}

// IsBodyTooLarge reports whether err comes from a body that went past the MaxBody cap.
func IsBodyTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}
