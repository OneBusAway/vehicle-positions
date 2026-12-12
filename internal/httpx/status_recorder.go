package httpx

import (
	"log/slog"
	"net/http"
	"time"
)

// StatusRecorder keeps the status a handler answers with, for the request
// log and the feed health counts.
type StatusRecorder struct {
	http.ResponseWriter
	Status int
	// wroteHeader tracks which status won; net/http ignores later calls.
	wroteHeader bool
}

// WriteHeader keeps the first code and passes it on.
func (r *StatusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.Status = code
	r.ResponseWriter.WriteHeader(code)
}

// Write records an implicit 200 before writing the body.
func (r *StatusRecorder) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the writer StatusRecorder wraps.
// RequestLogger wraps every response in one, and without it a handler that
// moves its write deadline, as an import confirm does, finds the move not
// supported and keeps WRITE_TIMEOUT.
func (r *StatusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// RequestLogger logs each request's method, path, status and duration.
func RequestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &StatusRecorder{ResponseWriter: w, Status: http.StatusOK}
		next.ServeHTTP(rec, r)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.Status,
			"duration_ms", float64(time.Since(start).Microseconds())/1000.0,
		)
	})
}
