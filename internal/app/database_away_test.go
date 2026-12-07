package app

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
)

// TestServer_DatabaseAway: while the database is away, the whole server answers
// a report 503 and every other route 500, whoever asks. A 503 from the schedule
// tells the apps that the server has none.
func TestServer_DatabaseAway(t *testing.T) {
	away := apitest.NewAwayStore(t)
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	limiter := auth.NewVehicleRateLimiter()
	t.Cleanup(limiter.Stop)
	catalog, _ := serverCatalog(t)
	mux := newMux(serverStore{away, &admintest.NoopStore{}}, tracker, limiter, authtest.TestSecret, authtest.TestTTLs, time.Now(), nil, nil, false, false, "",
		nil, catalog, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)

	checked := map[int]int{}
	for _, route := range extractRegisteredRoutes(t) {
		if !route.auth || route.rider {
			continue
		}
		role := model.RoleDriver
		if route.admin {
			role = model.RoleAdmin
		}
		w := admintest.ServeAs(t, mux, role, route.method, samplePath(t, route.path))
		want := http.StatusInternalServerError
		if strings.HasPrefix(route.path, "/api/v1/locations") {
			want = http.StatusServiceUnavailable
		}
		assert.Equal(t, want, w.Code, "%s: %s", route, w.Body.String())
		checked[want]++
	}
	assert.Equal(t, 2, checked[http.StatusServiceUnavailable], "both report routes were asked")
	assert.Greater(t, checked[http.StatusInternalServerError], 20)
}
