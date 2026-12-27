package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunCheckGTFS(t *testing.T) {
	const fixture = "../rider/testdata/fixture.zip"
	t.Setenv("GTFS_STATIC_URL", fixture)
	t.Run("catalog and replacement service", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCheckGTFS([]string{"-date", "2026-09-07"}, &stdout, &stderr)
		require.Zero(t, code, stderr.String())
		assert.Empty(t, stderr.String())
		assert.Contains(t, stdout.String(), "Agency: Test (America/Los_Angeles)")
		assert.Contains(t, stdout.String(), "Catalog: 2 routes, 6 stops, 4 usable trip templates")
		assert.Contains(t, stdout.String(), "Trip shapes drawn through stops: 1")
		assert.Contains(t, stdout.String(), "Service on 2026-09-07 (trip templates: 1, routes: 1)")
	})
	t.Run("served schedule", func(t *testing.T) {
		t.Setenv("GTFS_STATIC_URL", "not-the-feed.zip")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.ServeFile(w, r, fixture)
		}))
		t.Cleanup(server.Close)
		var stdout, stderr bytes.Buffer
		code := runCheckGTFS([]string{"-source", server.URL + "/feed.zip"}, &stdout, &stderr)
		require.Zero(t, code, stderr.String())
		assert.Contains(t, stdout.String(), "4 usable trip templates")
	})
	t.Run("no service", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCheckGTFS([]string{"-date", "2026-12-20"}, &stdout, &stderr)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), "no usable trips run on 2026-12-20 (America/Los_Angeles)")
	})
	t.Run("invalid feed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "invalid.zip")
		require.NoError(t, os.WriteFile(path, []byte("not a ZIP"), 0600))
		var stdout, stderr bytes.Buffer
		code := runCheckGTFS([]string{"-source", path}, &stdout, &stderr)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), "parse GTFS")
	})
	t.Run("invalid date", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCheckGTFS([]string{"-date", "2026-02-29"}, &stdout, &stderr)
		assert.Equal(t, 2, code)
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), "-date must be in YYYY-MM-DD form")
	})
	t.Run("missing feed", func(t *testing.T) {
		t.Setenv("GTFS_STATIC_URL", "")
		var stdout, stderr bytes.Buffer
		assert.Equal(t, 2, runCheckGTFS(nil, &stdout, &stderr))
		assert.Contains(t, stderr.String(), "GTFS_STATIC_URL must be set")
	})
}
