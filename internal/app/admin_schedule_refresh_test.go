package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type scheduleDashboardStore struct{ admintest.NoopStore }

func (*scheduleDashboardStore) CountActiveVehicles(context.Context) (int, error) {
	return 1, nil
}

func (*scheduleDashboardStore) CountActiveUsersByRole(_ context.Context, role string) (int, error) {
	if role == model.RoleDriver {
		return 1, nil
	}
	return 0, nil
}

func TestDashboard_ReportsFailedScheduleRefreshUntilRecovery(t *testing.T) {
	feed, err := os.ReadFile("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	var unavailable atomic.Bool
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write(feed)
	}))
	defer host.Close()

	schedule, err := newGTFSRuntime(t.Context(), host.URL, time.Hour, defaultScheduleLate, nil)
	require.NoError(t, err)
	t.Cleanup(schedule.Stop)
	original := schedule.Index()

	st := &scheduleDashboardStore{}
	tracker := tracking.NewTracker(5 * time.Minute)
	t.Cleanup(tracker.Stop)
	alerts := alerting.NewAlertWatcher(st, alertingtest.Settings)
	reports := reporting.NewServiceReporter(&reportertest.Store{}, schedule.Index, reportertest.Settings)
	limiter := auth.NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	ui, err := admin.NewAdminUI(st, tracker, alerts, reports, feedhealth.NewFeedHealth(time.Now), authtest.TestSecret,
		limiter, admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute, ScheduleRefresh: schedule.RefreshStatus})
	require.NoError(t, err)
	mux := http.NewServeMux()
	admin.RegisterAdminUI(mux, ui)
	dashboard := func() string {
		t.Helper()
		res := admintest.ServeAs(t, mux, model.RoleAdmin, http.MethodGet, "/admin/dashboard")
		require.Equal(t, http.StatusOK, res.Code)
		return res.Body.String()
	}

	healthy := dashboard()
	require.Contains(t, healthy, "routes, 4 trips, loaded")
	assert.NotContains(t, healthy, "Refresh failed")
	unavailable.Store(true)
	require.Error(t, schedule.refresher.RefreshNow(t.Context()))
	assert.Same(t, original, schedule.Index(), "a failed download keeps the service schedule")
	assert.True(t, strings.Contains(dashboard(), "Refresh failed"), "a failed refresh is visible to the operator")

	unavailable.Store(false)
	require.NoError(t, schedule.refresher.RefreshNow(t.Context()))
	assert.NotSame(t, original, schedule.Index())
	assert.NotContains(t, dashboard(), "Refresh failed")
}
