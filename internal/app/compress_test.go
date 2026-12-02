package app

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gunzip is the body of a response sent with Content-Encoding: gzip.
func gunzip(t *testing.T, body []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(body))
	require.NoError(t, err)
	plain, err := io.ReadAll(zr)
	require.NoError(t, err)
	return string(plain)
}

// The production handler is the one wrapped: a page and the admin API reach
// a browser compressed.
func TestNewHandler_SendsTheAdminSiteCompressed(t *testing.T) {
	h := newSiteHandler(t)
	get := func(path string) *httptest.ResponseRecorder {
		return getPage(t, h, path, "Accept-Encoding", "gzip")
	}

	for _, path := range []string{"/admin/login", "/admin/more", "/admin/map"} {
		w := get(path)
		require.Equal(t, http.StatusOK, w.Code, path)
		require.Equal(t, "gzip", w.Header().Get("Content-Encoding"), path)
		assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"), path)
		assert.Contains(t, gunzip(t, w.Body.Bytes()), "</html>", path)
	}

	health := get("/api/v1/admin/health")
	require.Equal(t, http.StatusOK, health.Code)
	require.Equal(t, "gzip", health.Header().Get("Content-Encoding"))
	assert.Contains(t, gunzip(t, health.Body.Bytes()), `"reports"`)
}

// The schedule's routes, through the production handler: an answer the
// client holds is a 304, and only for a client that is signed in.
func TestNewHandler_LetsAClientKeepTheSchedule(t *testing.T) {
	h := newSiteHandler(t)

	trip := getPage(t, h, "/api/v1/gtfs/trips/T1")
	require.Equal(t, http.StatusOK, trip.Code)
	assert.Contains(t, trip.Body.String(), `"id":"T1"`)
	etag := trip.Header().Get("ETag")
	require.NotEmpty(t, etag)
	again := getPage(t, h, "/api/v1/gtfs/trips/T1", "If-None-Match", etag)
	assert.Equal(t, http.StatusNotModified, again.Code)
	assert.Empty(t, again.Body.String())

	health := getPage(t, h, "/api/v1/admin/health")
	require.Equal(t, http.StatusOK, health.Code)
	assert.Empty(t, health.Header().Get("ETag"), "a poll's answer is not kept")

	// Signed out, the schedule is refused before there is anything to keep.
	signedOut := request(h, http.MethodGet, "/api/v1/gtfs/trips/T1", "If-None-Match", etag)
	assert.Equal(t, http.StatusUnauthorized, signedOut.Code)
	assert.Empty(t, signedOut.Header().Get("ETag"))
}
