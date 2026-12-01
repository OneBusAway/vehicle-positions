package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRefuseUnstorableURL(t *testing.T) {
	tests := []struct {
		target string
		want   int
	}{
		{"/api/v1/admin/vehicles", http.StatusNoContent},
		{"/api/v1/admin/vehicles?q=%E0%A4%AC&agency_tag=metro", http.StatusNoContent},
		{"/api/v1/admin/vehicles?q=%00", http.StatusBadRequest},
		{"/api/v1/admin/vehicles?q=ok&q=%ff", http.StatusBadRequest},
		{"/admin/vehicles?q=%ff", http.StatusBadRequest},
		{"/admin/vehicles?q=%E0%A4%AC", http.StatusNoContent},
		{"/admin/vehicles/%00/edit", http.StatusNotFound},
		{"/admin/vehicles/%ff/edit", http.StatusNotFound},
		{"/admin/vehicles/%E0%A4%AC/edit", http.StatusNoContent},
		// The API's own check of an id answers 400, so it is left to it.
		{"/api/v1/admin/vehicles/%00", http.StatusNoContent},
		// Outside the admin API and pages, no query value goes to the database.
		{"/gtfs-rt/vehicle-positions?format=%ff", http.StatusNoContent},
		{"/api/v1/rider/trips/T1/status?x=%ff", http.StatusNoContent},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			h := RefuseUnstorableURL(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.target, nil))

			assert.Equal(t, tt.want, w.Code)
			if tt.want == http.StatusBadRequest {
				assert.Contains(t, w.Body.String(), "query parameters must be UTF-8 with no NUL characters")
				assert.Equal(t, strings.HasPrefix(tt.target, "/api/"), strings.HasPrefix(w.Header().Get("Content-Type"), "application/json"))
			}
		})
	}
}
