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
	started, release := make(chan struct{}, 1), make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unavailable.Load() {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write(feed)
	}))
	t.Cleanup(host.Close)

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
		limiter, admin.AdminUIConfig{Enabled: true, StalenessThreshold: 5 * time.Minute, ScheduleRefresh: schedule.RefreshStatus, RequestScheduleRefresh: schedule.RequestRefresh})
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
	postRefresh := func(role string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/admin/schedule/refresh", nil)
		req.AddCookie(admintest.CookieFor(t, role))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		return response
	}
	assert.Contains(t, healthy, "Refresh schedule")
	assert.Equal(t, http.StatusForbidden, postRefresh(model.RoleViewer).Code)
	viewerPage := admintest.ServeAs(t, mux, model.RoleViewer, http.MethodGet, "/admin/dashboard")
	assert.False(t, strings.Contains(viewerPage.Body.String(), "Refresh schedule"))
	unavailable.Store(true)
	failed := postRefresh(model.RoleAdmin)
	require.Equal(t, http.StatusSeeOther, failed.Code)
	assert.Equal(t, "/admin/dashboard", failed.Header().Get("Location"))
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("the queued refresh did not reach the feed")
	}
	duplicate := postRefresh(model.RoleAdmin)
	require.Equal(t, http.StatusSeeOther, duplicate.Code)
	assert.Contains(t, duplicate.Header().Get("Set-Cookie"), "schedule_refresh_pending")
	close(release)
	require.Eventually(t, func() bool { return !schedule.queued.Load() && schedule.RefreshStatus().Failed }, time.Second, time.Millisecond)
	assert.Same(t, original, schedule.Index(), "a failed download keeps the service schedule")
	assert.True(t, strings.Contains(dashboard(), "Refresh failed"), "a failed refresh is visible to the operator")

	unavailable.Store(false)
	require.Equal(t, http.StatusSeeOther, postRefresh(model.RoleAdmin).Code)
	require.Eventually(t, func() bool { return original != schedule.Index() }, time.Second, time.Millisecond)
	assert.NotContains(t, dashboard(), "Refresh failed")
}
