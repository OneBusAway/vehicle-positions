package httpx_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequireJSON(t *testing.T) {
	tests := []struct {
		contentType string
		ok          bool
	}{
		{"application/json", true},
		{"application/json; charset=UTF-8", true},
		{"Application/JSON", true},
		{"", false},
		{"text/plain", false},
		{"application/x-www-form-urlencoded", false},
		{"application/json; charset", false},
	}
	for _, tt := range tests {
		t.Run(tt.contentType, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
			r.Header.Set("Content-Type", tt.contentType)
			w := httptest.NewRecorder()

			require.Equal(t, tt.ok, httpx.RequireJSON(w, r))
			if tt.ok {
				assert.Equal(t, http.StatusOK, w.Code, "nothing is written")
				assert.Empty(t, w.Body.String())
				return
			}
			assert.Equal(t, http.StatusUnsupportedMediaType, w.Code)
			assert.JSONEq(t, `{"error":"Content-Type must be application/json"}`, w.Body.String())
		})
	}
}

type decoded struct {
	Name string `json:"name"`
	Size int    `json:"size"`
}

func TestDecodeJSONBody(t *testing.T) {
	const maxBytes = 64
	tests := []struct {
		name   string
		body   string
		want   decoded
		status int // 0 when the body decodes into want
		error  string
	}{
		{"one object", `{"name":"a","size":1}`, decoded{Name: "a", Size: 1}, 0, ""},
		{"one object then space", "{\"name\":\"a\"}\n \t", decoded{Name: "a"}, 0, ""},
		{"JSON null", `null`, decoded{}, http.StatusBadRequest, "invalid JSON: request body must contain a single JSON object"},
		{"JSON null then space", " null \n\t", decoded{}, http.StatusBadRequest, "invalid JSON: request body must contain a single JSON object"},
		{"an unknown field", `{"name":"a","color":"red"}`, decoded{}, http.StatusBadRequest, `invalid JSON: json: unknown field "color"`},
		{"a wrong type", `{"size":"big"}`, decoded{}, http.StatusBadRequest, `invalid JSON: field "size" has invalid type`},
		{"not JSON", `name=a`, decoded{}, http.StatusBadRequest, "invalid JSON: invalid character 'a' in literal null (expecting 'u')"},
		{"empty", ``, decoded{}, http.StatusBadRequest, "invalid JSON: EOF"},
		{"a second object", `{"name":"a"}{"name":"b"}`, decoded{}, http.StatusBadRequest, "invalid JSON: request body must contain a single JSON object and no trailing data"},
		{"trailing junk", `{"name":"a"} x`, decoded{}, http.StatusBadRequest, "invalid JSON: invalid character 'x' looking for beginning of value"},
		{"an object over the cap", `{"name":"` + strings.Repeat("a", maxBytes) + `"}`, decoded{}, http.StatusRequestEntityTooLarge, "request body too large"},
		// The object fits, and only what follows it passes the cap (#937).
		{"trailing bytes over the cap", `{"name":"a"}` + strings.Repeat(" ", maxBytes), decoded{}, http.StatusRequestEntityTooLarge, "request body too large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
			w := httptest.NewRecorder()
			var got decoded

			ok := httpx.DecodeJSONBody(w, r, &got, maxBytes)
			require.Equal(t, tt.status == 0, ok)
			if ok {
				assert.Equal(t, tt.want, got)
				assert.Equal(t, http.StatusOK, w.Code, "nothing is written")
				return
			}
			assert.Equal(t, tt.status, w.Code)
			var reply map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
			assert.Equal(t, tt.error, reply["error"])
		})
	}
}

func TestDecodeJSONBodyWithTooLargeStatus(t *testing.T) {
	const maxBytes = 64
	for _, body := range []string{
		`{"name":"` + strings.Repeat("a", maxBytes) + `"}`,
		`{"name":"a"}` + strings.Repeat(" ", maxBytes),
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		w := httptest.NewRecorder()
		var got decoded

		require.False(t, httpx.DecodeJSONBodyWithTooLargeStatus(w, r, &got, maxBytes, http.StatusBadRequest))
		assert.Equal(t, http.StatusBadRequest, w.Code)
		var reply map[string]string
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
		assert.Equal(t, "request body too large", reply["error"])
	}
}
