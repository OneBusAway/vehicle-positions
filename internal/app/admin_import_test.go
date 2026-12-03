package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
)

// The import's POSTs are refused cross-origin by the CSRF protection that
// wraps every route, even with an admin session.
func TestImportRoutes_CrossOriginPostRefused(t *testing.T) {
	h := newTestHandler(t, true)
	for _, path := range []string{"/admin/import/vehicles", "/admin/import/vehicles/confirm"} {
		for _, site := range []string{"cross-site", "same-origin"} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(""))
			req.Header.Set("Sec-Fetch-Site", site)
			req.AddCookie(admintest.CookieFor(t, "admin"))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if site == "cross-site" {
				assert.Equal(t, http.StatusForbidden, w.Code, path)
			} else {
				// Reaches the handler, which refuses the empty form.
				assert.Equal(t, http.StatusBadRequest, w.Code, path)
			}
		}
	}
}
