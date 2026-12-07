package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin"
	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRiderPage_ServedFromTheRiderService drives the page through newHandler,
// so it reads the rider service main hands the router, and api.RiderOff without
// one.
func TestRiderPage_ServedFromTheRiderService(t *testing.T) {
	env := admintest.NewServerRiderEnv(t, ridertest.LoadFixtureIndex(t))
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	ll := auth.NewLoginRateLimiter()
	t.Cleanup(ll.Stop)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, func() *rider.Index { return env.Index }, reportertest.Settings)
	build := func(svc *api.RiderService) http.Handler {
		h, err := newHandler(&admintest.NoopStore{}, tracker, nil, ll, ll, nil, authtest.TestSecret, authtest.TestTTLs, time.Now(), admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute}, false, "", svc, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), reports, feedhealth.NewFeedHealth(time.Now), nil)
		require.NoError(t, err)
		return h
	}
	get := func(h http.Handler) string {
		req := httptest.NewRequest(http.MethodGet, "/admin/rider", nil)
		req.AddCookie(admintest.CookieFor(t, "admin"))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	assert.Contains(t, get(build(env.Svc)), "Rider mode is on")
	assert.Contains(t, get(build(nil)), "Rider mode is off")
}
