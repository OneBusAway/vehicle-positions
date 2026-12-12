package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAcceptsGzip(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   bool
	}{
		{"gzip", true},
		{"gzip, deflate, br, zstd", true},
		{"br, GZIP", true},
		{"deflate,gzip;q=0.5", true},
		{"gzip; q=1", true},
		{"gzip;Q=0.001", true},
		{"", false},
		{"identity", false},
		{"br, deflate", false},
		{"gzip;q=0", false},
		{"gzip; q=0.000", false},
		{"gzip;Q=0", false},
		{"gzip;q=none", false},
		{"gzip;q=1e999", false},
		{"gzip;q=1.1", false},
		{"gzip;q=2", false},
		{"gzip;q=+Inf", false},
		{"gzip;q=Inf", false},
		{"gzip;q=NaN", false},
		{"gzipped", false},
		{"x-gzip", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", tc.header)
		assert.Equal(t, tc.want, AcceptsGzip(r), "Accept-Encoding: %s", tc.header)
	}

	// A client may send the header more than once.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Add("Accept-Encoding", "br")
	r.Header.Add("Accept-Encoding", "gzip")
	assert.True(t, AcceptsGzip(r))
}
