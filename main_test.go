package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestLogger_LogsFields(t *testing.T) {
	// Not safe for t.Parallel(); uses global logger
	var buf bytes.Buffer
	original := slog.Default()
	t.Cleanup(func() { slog.SetDefault(original) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))

	handler := requestLogger(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)

	var entry map[string]any
	err := json.Unmarshal(buf.Bytes(), &entry)
	require.NoError(t, err)

	assert.Equal(t, "request", entry["msg"])
	assert.Equal(t, "POST", entry["method"])
	assert.Equal(t, "/api/v1/locations", entry["path"])
	assert.Equal(t, float64(http.StatusCreated), entry["status"])
	assert.Contains(t, entry, "duration_ms")
}

func TestRequestLogger_DefaultStatus(t *testing.T) {
	// Not safe for t.Parallel(); uses global logger
	var buf bytes.Buffer
	original := slog.Default()
	t.Cleanup(func() { slog.SetDefault(original) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))

	handler := requestLogger(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No explicit WriteHeader — defaults to 200
		w.Write([]byte("ok"))
	}))

	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	var entry map[string]any
	err := json.Unmarshal(buf.Bytes(), &entry)
	require.NoError(t, err)

	assert.Equal(t, float64(http.StatusOK), entry["status"])
}

func TestStatusRecorder_CapturesStatus(t *testing.T) {
	w := httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

	rec.WriteHeader(http.StatusNotFound)

	assert.Equal(t, http.StatusNotFound, rec.status)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestGTFSSourceFromEnv covers the check that refuses to start the server
// without a schedule: anything that is not a usable source must be reported
// rather than passed on to fail later, after migrations have run.
func TestGTFSSourceFromEnv(t *testing.T) {
	const key = "GTFS_STATIC_URL"

	tests := []struct {
		name    string
		value   string
		set     bool
		wantErr bool
	}{
		{name: "unset", wantErr: true},
		{name: "empty", value: "", set: true, wantErr: true},
		{name: "spaces only", value: "   ", set: true, wantErr: true},
		{name: "tabs and newlines only", value: "\t\n", set: true, wantErr: true},
		{name: "local path", value: "rider/testdata/fixture.zip", set: true},
		{name: "URL", value: "https://agency.example.org/gtfs.zip", set: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// t.Setenv restores the developer's own value afterwards, which is
			// what makes it safe to unset the variable outright below.
			t.Setenv(key, tc.value)
			if !tc.set {
				require.NoError(t, os.Unsetenv(key))
			}

			got, err := gtfsSourceFromEnv()

			if tc.wantErr {
				require.Error(t, err, "a missing schedule must refuse to start the server")
				assert.Contains(t, err.Error(), key, "the error must name the variable")
				assert.Empty(t, got)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.value, got, "a usable source is passed on unchanged")
		})
	}
}
