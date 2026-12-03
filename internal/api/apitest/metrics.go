package apitest

import (
	"net/http"
	"net/http/httptest"
)

// TestMetricsToken is METRICS_TOKEN for the tests that switch /metrics on.
const TestMetricsToken = "metrics-token-0123456789abcdef0123456789"

// GetMetrics asks h for /metrics, with authorization as the Authorization
// header when it is not empty.
func GetMetrics(h http.Handler, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
