package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFetchedAhead(t *testing.T) {
	for _, tc := range []struct {
		purpose string
		want    bool
	}{
		{"prefetch", true},
		// What Chrome sends when it also draws the page ahead of the click.
		{"prefetch;prerender", true},
		{"prefetch;anonymous-client-ip", true},
		{"", false},
		{"navigate", false},
		{"not-a-prefetch", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/admin/trips", nil)
		if tc.purpose != "" {
			r.Header.Set("Sec-Purpose", tc.purpose)
		}
		assert.Equal(t, tc.want, fetchedAhead(r), "Sec-Purpose: %q", tc.purpose)
	}
}

// A page fetched while the pointer rests on its link may never be shown. The
// message for the next page is still there for the page that is.
func TestShell_APageFetchedAheadLeavesTheFlash(t *testing.T) {
	_, mux := newShellMux(t)
	get := func(purpose string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/admin/vehicles", nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		req.AddCookie(&http.Cookie{Name: flashCookieName, Value: "vehicle_created"})
		if purpose != "" {
			req.Header.Set("Sec-Purpose", purpose)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w
	}

	ahead := get("prefetch")
	assert.NotContains(t, ahead.Body.String(), "data-toast")
	assert.Empty(t, ahead.Result().Cookies(), "the flash cookie is not cleared")

	shown := get("")
	assert.Contains(t, shown.Body.String(), "<span>Vehicle created.</span>")
	require.Len(t, shown.Result().Cookies(), 1)
	assert.Equal(t, flashCookieName, shown.Result().Cookies()[0].Name)
	assert.Equal(t, -1, shown.Result().Cookies()[0].MaxAge)
}
