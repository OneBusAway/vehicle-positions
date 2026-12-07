package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// TestRiderStatus_LeavesOutFeedCredentials drives the page and the API through
// newHandler: a viewer may open both, so neither may carry what the feeds'
// addresses sign in with. An admin gets the same addresses.
func TestRiderStatus_LeavesOutFeedCredentials(t *testing.T) {
	body, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	ix, err := rider.IndexFromBytes(body, "https://agency:gtfs-password@gtfs.example/static/feed.zip?api_key=gtfs-key", time.Now())
	require.NoError(t, err)
	env := admintest.NewServerRiderEnv(t, ix)
	env.Trusted.FeedHealth = []rider.FeedHealth{
		{URL: "https://token@feed.example:8443/vehicles.pb?agency=1&api_key=feed-key#feed-fragment", LastSuccess: time.Now(), Entities: 3},
		{URL: "https://feed.example/%zz?api_key=unparsed-key", LastError: "status 403"},
	}
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return ix }, reportertest.Settings)
	h, err := newHandler(&admintest.NoopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", env.Svc, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
	require.NoError(t, err)

	for _, role := range []string{model.RoleViewer, model.RoleAdmin} {
		for _, path := range []string{"/admin/rider", "/api/v1/admin/rider/status"} {
			t.Run(role+" "+path, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.AddCookie(admintest.CookieFor(t, role))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				require.Equal(t, http.StatusOK, w.Code)
				got := w.Body.String()

				assert.Contains(t, got, "https://gtfs.example/static/feed.zip")
				assert.Contains(t, got, "https://feed.example:8443/vehicles.pb")
				assert.Contains(t, got, "status 403")
				for _, secret := range []string{"agency:", "gtfs-password", "gtfs-key", "token@", "feed-key", "feed-fragment", "unparsed-key"} {
					assert.NotContains(t, got, secret)
				}
			})
		}
	}
}
