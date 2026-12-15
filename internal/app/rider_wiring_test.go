package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
)

// riderEnvKeys is every environment variable riderConfigFromEnv reads. The
// config test clears them all first so an ambient value in the developer's
// shell cannot make an assertion pass or fail by accident.
var riderEnvKeys = []string{
	"RIDER_MODE_ENABLED", "GTFS_STATIC_REFRESH", "TRUSTED_GTFS_RT_URLS",
	"TRUSTED_FEED_POLL", "TRUSTED_FEED_MAX_AGE", "RIDER_JWT_TTL", "RIDER_POINT_RETENTION",
	"RIDER_MAX_SHAPE_DISTANCE", "RIDER_MAX_SPEED", "RIDER_SCHEDULE_EARLY", "RIDER_SCHEDULE_LATE",
	"RIDER_POINT_MAX_AGE",
}

func TestRiderConfigFromEnv(t *testing.T) {
	for _, k := range riderEnvKeys {
		t.Setenv(k, "")
	}

	t.Setenv("RIDER_MODE_ENABLED", "false")
	cfg := riderConfigFromEnv()
	assert.False(t, cfg.Enabled)

	t.Setenv("RIDER_MODE_ENABLED", "true")
	t.Setenv("TRUSTED_GTFS_RT_URLS", "http://a/vp.pb, http://b/vp.pb")
	t.Setenv("RIDER_MAX_SHAPE_DISTANCE", "80")
	t.Setenv("RIDER_MAX_SPEED", "garbage")
	t.Setenv("RIDER_SCHEDULE_LATE", "2h")
	cfg = riderConfigFromEnv()
	assert.True(t, cfg.Enabled)
	assert.Equal(t, []string{"http://a/vp.pb", "http://b/vp.pb"}, cfg.TrustedURLs)
	assert.Equal(t, 80.0, cfg.Thresholds.MaxShapeDistance)
	assert.Equal(t, 35.0, cfg.Thresholds.MaxSpeed, "invalid float falls back to the default")
	assert.Equal(t, 2*time.Hour, cfg.Thresholds.ScheduleLate)
	assert.Equal(t, 24*time.Hour, cfg.GTFSRefresh)
	assert.Equal(t, 30*time.Second, cfg.TrustedPoll)
	assert.Equal(t, 5*time.Minute, cfg.TrustedMaxAge)
	assert.Equal(t, 8760*time.Hour, cfg.JWTTTL)
	assert.Equal(t, 168*time.Hour, cfg.PointRetention)
	assert.Equal(t, 15*time.Minute, cfg.Thresholds.ScheduleEarly)
	assert.Equal(t, 90*time.Second, cfg.Thresholds.PointMaxAge)
}

func TestRiderConfigFromEnv_RejectsNonPositiveValues(t *testing.T) {
	for _, k := range riderEnvKeys {
		t.Setenv(k, "")
	}
	t.Setenv("RIDER_MODE_ENABLED", "true")
	// Every one of these would disable the check it configures rather than
	// tighten it, so each falls back to its default.
	t.Setenv("RIDER_MAX_SHAPE_DISTANCE", "0")
	t.Setenv("RIDER_MAX_SPEED", "-1")
	t.Setenv("RIDER_POINT_MAX_AGE", "0s")
	t.Setenv("TRUSTED_FEED_MAX_AGE", "-1m")
	t.Setenv("RIDER_JWT_TTL", "0")

	cfg := riderConfigFromEnv()
	assert.Equal(t, 60.0, cfg.Thresholds.MaxShapeDistance)
	assert.Equal(t, 35.0, cfg.Thresholds.MaxSpeed)
	assert.Equal(t, 90*time.Second, cfg.Thresholds.PointMaxAge)
	assert.Equal(t, defaultTrustedMaxAge, cfg.TrustedMaxAge)
	assert.Equal(t, defaultRiderJWTTTL, cfg.JWTTTL)
}

func TestNewRiderRuntime_EndsStaleRidesAndSharesTheIndex(t *testing.T) {
	st := apitest.NewFakeRiderStore()
	r, _, _ := st.RegisterRider(context.Background(), "inst", "ios", "x", "1")
	require.NoError(t, st.StartRide(context.Background(), &store.Ride{ID: "stale", RiderID: r.ID, TripID: "T1", StartDate: "20260902"}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gt, err := newGTFSRuntime(ctx, "../rider/testdata/fixture.zip", time.Hour, defaultScheduleLate, nil)
	require.NoError(t, err)
	defer gt.Stop()

	cfg := riderConfig{Enabled: true, GTFSRefresh: time.Hour, TrustedPoll: time.Hour,
		TrustedMaxAge: 5 * time.Minute, JWTTTL: time.Hour, PointRetention: time.Hour, Thresholds: rider.DefaultThresholds()}
	rt, err := newRiderRuntime(ctx, cfg, gt.Index, st, authtest.TestSecret, false, nil)
	require.NoError(t, err)
	defer rt.Stop()
	assert.Equal(t, "ended", st.Rides["stale"].Status)
	assert.Equal(t, "server_restart", st.Rides["stale"].EndReason)
	assert.Same(t, gt.Index(), rt.svc.Index(), "rider mode serves the shared index")
	assert.False(t, rt.trusted.Configured())
}

func TestRiderRoutes_NotRegisteredWhenDisabled(t *testing.T) {
	mux := newMux(&admintest.NoopStore{}, nil, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/rider/register", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)

	adminTok, _ := authtest.GenerateJWT(&model.User{ID: 1, Email: "a@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	req := httptest.NewRequest("GET", "/api/v1/admin/rider/status", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"enabled":false}`, w.Body.String())
}

func TestRiderRoutes_RoleIsolation(t *testing.T) {
	env := admintest.NewServerRiderEnv(t, ridertest.LoadFixtureIndex(t))
	tracker := tracking.NewTracker(time.Minute)
	defer tracker.Stop()
	mux := newMux(&admintest.NoopStore{}, tracker, nil, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", env.Svc, nil, nil, alerting.NewAlertWatcher(&admintest.NoopStore{}, alertingtest.Settings), nil, feedhealth.NewFeedHealth(time.Now), nil)
	_, riderTok := env.Register(t)
	driverTok, _ := authtest.GenerateJWT(&model.User{ID: 1, Email: "d@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	adminTok, _ := authtest.GenerateJWT(&model.User{ID: 2, Email: "a@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)

	call := func(method, path, tok string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}
	assert.Equal(t, http.StatusForbidden, call("POST", "/api/v1/locations", riderTok))
	assert.Equal(t, http.StatusForbidden, call("GET", "/api/v1/admin/status", riderTok))
	assert.Equal(t, http.StatusForbidden, call("GET", "/api/v1/admin/rider/status", riderTok))
	assert.Equal(t, http.StatusForbidden, call("GET", "/api/v1/rider/trips/T1/status", driverTok))
	assert.Equal(t, http.StatusForbidden, call("GET", "/api/v1/rider/trips/T1/status", adminTok))
	assert.Equal(t, http.StatusForbidden, call("GET", "/api/v1/admin/rider/rides", driverTok))
	assert.Equal(t, http.StatusOK, call("GET", "/api/v1/admin/rider/rides", adminTok))
	assert.Equal(t, http.StatusOK, call("GET", "/api/v1/rider/trips/T1/status", riderTok))
}

func TestMain_GTFSFixtureExists(t *testing.T) {
	_, err := os.Stat("../rider/testdata/fixture.zip")
	require.NoError(t, err)
}

// This checks the startup wiring only: the fake store's recovery and sweep
// ignore pending rows. TestStore_EndAllActiveRides_EndsRidesWithRetainedBatches
// covers the #1125 behaviour against a real database.
func TestNewRiderRuntime_UnflushedBatchDoesNotBlockRiderStartingNewRide(t *testing.T) {
	st := apitest.NewFakeRiderStore()
	r, _, _ := st.RegisterRider(context.Background(), "inst-held", "ios", "x", "1")
	require.NoError(t, st.StartRide(context.Background(), &store.Ride{ID: "held", RiderID: r.ID, TripID: "T1", StartDate: "20260902"}))
	// The previous process retained a batch it could not flush: the row is
	// still in the store when this one boots.
	require.NoError(t, st.SavePendingRideBatch(context.Background(), store.PendingRideBatch{
		RideID: "held", RiderID: r.ID, Records: []byte("[]"), Progress: []byte("{}"),
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gt, err := newGTFSRuntime(ctx, "../rider/testdata/fixture.zip", time.Hour, defaultScheduleLate, nil)
	require.NoError(t, err)
	defer gt.Stop()

	cfg := riderConfig{Enabled: true, GTFSRefresh: time.Hour, TrustedPoll: time.Hour,
		TrustedMaxAge: 5 * time.Minute, JWTTTL: time.Hour, PointRetention: time.Hour, Thresholds: rider.DefaultThresholds()}
	rt, err := newRiderRuntime(ctx, cfg, gt.Index, st, authtest.TestSecret, false, nil)
	require.NoError(t, err)
	defer rt.Stop()

	assert.Equal(t, "ended", st.Rides["held"].Status,
		"no ride survives a restart even if it has an unflushed batch (#1125)")

	// The rider can start a new ride after boot without being blocked by the old ride.
	newRide := &store.Ride{ID: "new-ride", RiderID: r.ID, TripID: "T2", StartDate: "20260902"}
	assert.NoError(t, st.StartRide(context.Background(), newRide))
}
