package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMapPMTilesURL(t *testing.T) {
	accepted := []struct {
		name string
		raw  string
		want string
	}{
		{"https", apitest.TestMapURL, apitest.TestMapURL},
		{"surrounding spaces are trimmed", "  " + apitest.TestMapURL + "\n", apitest.TestMapURL},
		// Android blocks it in release builds, but it is a valid URL and a
		// development server is reachable over it; main logs a warning.
		{"plain http", "http://10.0.2.2:8090/agency.pmtiles", "http://10.0.2.2:8090/agency.pmtiles"},
		{"the scheme in capitals", "HTTPS://maps.example.org/agency.pmtiles", "HTTPS://maps.example.org/agency.pmtiles"},
		{"a query string is kept", apitest.TestMapURL + "?v=20261005", apitest.TestMapURL + "?v=20261005"},
		{"an IPv6 host with a port", "http://[::1]:8090/agency.pmtiles", "http://[::1]:8090/agency.pmtiles"},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMapPMTilesURL(tc.raw)
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, tc.want, *got)
		})
	}

	unset := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"spaces", "   "},
		{"a tab and a newline", "\t\n"},
	}
	for _, tc := range unset {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMapPMTilesURL(tc.raw)
			require.NoError(t, err)
			assert.Nil(t, got, "a blank value means the agency has no map file")
		})
	}

	rejected := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"no scheme", "maps.example.org/agency.pmtiles", "must be an http or https URL with a host"},
		{"a file path", "/srv/maps/agency.pmtiles", "must be an http or https URL with a host"},
		{"ftp", "ftp://maps.example.org/agency.pmtiles", "must be an http or https URL with a host"},
		{"file", "file:///srv/maps/agency.pmtiles", "must be an http or https URL with a host"},
		// The form MapLibre takes in a style, not a URL a phone can download from.
		{"MapLibre's pmtiles prefix", "pmtiles://" + apitest.TestMapURL, "must be an http or https URL with a host"},
		{"no host", "https:///agency.pmtiles", "must be an http or https URL with a host"},
		{"a port but no host", "https://:8080/agency.pmtiles", "must be an http or https URL with a host"},
		{"not a URL", "https://maps.example.org/%zz", "is not a valid URL"},
		{"a username and password", "https://agency:hunter2@maps.example.org/agency.pmtiles", "must not carry a username or password"},
		{"a username alone", "https://agency@maps.example.org/agency.pmtiles", "must not carry a username or password"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMapPMTilesURL(tc.raw)
			require.Error(t, err)
			assert.Nil(t, got)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Contains(t, err.Error(), "MAP_PMTILES_URL", "the operator has to be told which setting is wrong")
		})
	}
}

// The error goes into the startup log, so neither a password nor a token in the
// query string may go with it, whichever check refuses the value.
func TestParseMapPMTilesURL_KeepsCredentialsOutOfTheError(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"the wrong scheme", "ftp://agency:hunter2@maps.example.org/agency.pmtiles"},
		{"a bad escape in the path", "https://agency:hunter2@maps.example.org/%zz"},
		{"a bad port", "https://agency:hunter2@maps.example.org:abc/agency.pmtiles"},
		{"a bad escape in the password", "https://agency:hunter2%zz@maps.example.org/agency.pmtiles"},
		{"a token in the query", "ftp://maps.example.org/agency.pmtiles?sig=hunter2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseMapPMTilesURL(tc.raw)

			require.Error(t, err)
			assert.NotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestHandleMapConfig_ServesTheURL(t *testing.T) {
	mapURL := apitest.TestMapURL
	w := httptest.NewRecorder()

	HandleMapConfig(&mapURL).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/map", nil))

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"pmtiles_url":"`+apitest.TestMapURL+`"}`, w.Body.String())
}

// With no map file the field is null, never left out: the spec lists it as
// required, and it is how a client tells "no map file" apart from a server
// older than the route, which answers 404.
func TestHandleMapConfig_NullWithoutAMapFile(t *testing.T) {
	w := httptest.NewRecorder()

	HandleMapConfig(nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/map", nil))

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"pmtiles_url":null}`, w.Body.String())
}

func TestLogMapPMTilesURL(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantLogged string
		wantWarn   bool
	}{
		{"https", apitest.TestMapURL, apitest.TestMapURL, false},
		{"plain http", "http://10.0.2.2:8090/agency.pmtiles", "http://10.0.2.2:8090/agency.pmtiles", true},
		{"plain http in capitals", "HTTP://maps.example.org/agency.pmtiles", "http://maps.example.org/agency.pmtiles", true},
		// Drivers still get the query; only the log leaves it out.
		{"a token in the query", apitest.TestMapURL + "?sig=hunter2", apitest.TestMapURL, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			original := slog.Default()
			t.Cleanup(func() { slog.SetDefault(original) })
			slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
			mapURL, err := ParseMapPMTilesURL(tc.raw)
			require.NoError(t, err)

			LogMapPMTilesURL(mapURL)

			logged := buf.String()
			assert.Contains(t, logged, `"url":"`+tc.wantLogged+`"`, "the operator must see which file drivers are sent to")
			assert.NotContains(t, logged, "hunter2")
			if tc.wantWarn {
				assert.Contains(t, logged, `"level":"WARN"`)
				assert.Contains(t, logged, "Android blocks cleartext downloads")
			} else {
				assert.NotContains(t, logged, `"level":"WARN"`)
			}
		})
	}

	t.Run("no map file", func(t *testing.T) {
		var buf bytes.Buffer
		original := slog.Default()
		t.Cleanup(func() { slog.SetDefault(original) })
		slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))

		LogMapPMTilesURL(nil)

		assert.Empty(t, buf.String())
	})
}
