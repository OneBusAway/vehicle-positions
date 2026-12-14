package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/alerting/alertingtest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/arrivals"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/tracking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type forecastCaptureStore struct {
	admintest.NoopStore
	forecasts []arrivals.ForecastSample
}

func (s *forecastCaptureStore) AuthorizeLocation(
	_ context.Context,
	loc *model.LocationReport,
) error {
	loc.ActiveTripID = 42
	return nil
}

func (s *forecastCaptureStore) SaveArrivalForecasts(
	_ context.Context,
	samples []arrivals.ForecastSample,
) error {
	s.forecasts = append(s.forecasts, samples...)
	return nil
}

// quietSinceAnHour is a watcher that has heard nothing from bus-7, on a trip
// for the last hour, so it lists bus-7 as quiet until a report of it is
// recorded.
func quietSinceAnHour(t *testing.T) *alerting.AlertWatcher {
	t.Helper()
	start := time.Now().Add(-time.Hour)
	w := alerting.NewAlertWatcher(&alertingtest.TripLister{Trips: []model.TripSummary{alertingtest.AlertTrip("bus-7", start)}}, alertingtest.Settings)
	w.SetWatchingSince(start)
	require.Len(t, listedAlerts(t, w), 1, "quiet before any report")
	return w
}

// listedAlerts is what w lists now.
func listedAlerts(t *testing.T, w *alerting.AlertWatcher) []alerting.AlertEntry {
	t.Helper()
	alerts, err := w.List(context.Background(), time.Now())
	require.NoError(t, err)
	return alerts
}

func TestAlertFeed_RecordsOnlySavedReports(t *testing.T) {
	loc := &model.LocationReport{VehicleID: "bus-7", Latitude: alertingtest.AlertStop.Lat, Longitude: alertingtest.AlertStop.Lon, Timestamp: time.Now().Unix()}

	t.Run("saved", func(t *testing.T) {
		w := quietSinceAnHour(t)
		require.NoError(t, alertFeed{LocationStore: &apitest.MockStore{}, alerts: w}.SaveLocation(context.Background(), loc))

		assert.Empty(t, listedAlerts(t, w), "a report is recorded when the server accepts it, so the vehicle is quiet no longer")
	})

	t.Run("not saved", func(t *testing.T) {
		w := quietSinceAnHour(t)
		saveErr := errors.New("database down")
		err := alertFeed{LocationStore: &apitest.MockStore{Err: saveErr}, alerts: w}.SaveLocation(context.Background(), loc)

		assert.ErrorIs(t, err, saveErr)
		assert.Len(t, listedAlerts(t, w), 1, "nothing was recorded, so the vehicle is still quiet")
	})
}

// TestLocationRoute_FeedsAlerts drives a report through the real mux: the
// location route must save through alertFeed, or the watcher never hears of
// a vehicle and no vehicle is ever not moving.
func TestLocationRoute_FeedsAlerts(t *testing.T) {
	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()
	limiter := auth.NewVehicleRateLimiter()
	defer limiter.Stop()
	alerts := quietSinceAnHour(t)
	mux := newMux(&admintest.NoopStore{}, tracker, limiter, authtest.TestSecret, authtest.TestTTLs, time.Time{}, nil, nil, false, false, "", nil, nil, nil, alerts, nil, feedhealth.NewFeedHealth(time.Now), nil)
	driverToken, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	body := `{"vehicle_id":"bus-7","latitude":-1.2921,"longitude":36.8219,"timestamp":` + strconv.FormatInt(time.Now().Unix(), 10) + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+driverToken)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Empty(t, listedAlerts(t, alerts), "the watcher heard the report, so the vehicle is quiet no longer")
}

func TestLocationRoute_CapturesForecastsAndFeedsAlerts(t *testing.T) {
	reportAt := time.Now().Truncate(time.Second)

	// Build a fixture trip scheduled around the current time.
	feed, startDate := apitest.NowFixture(t, reportAt)

	ix, err := rider.IndexFromBytes(
		feed,
		"forecast capture test",
		reportAt,
	)
	require.NoError(t, err)

	trip, ok := ix.Trip("TB")
	require.True(t, ok)

	pos := trip.Shape.PointAt(100)

	st := &forecastCaptureStore{}

	tracker := tracking.NewTracker(5 * time.Minute)
	defer tracker.Stop()

	tracker.SetTripLocator(
		tracking.NewTripLocator(
			func() *rider.Index { return ix },
			rider.DefaultThresholds().MaxShapeDistance,
		).PredictingArrivals(
			func(
				_ *rider.TripInfo,
				_ time.Time,
				_ *time.Location,
				_ float64,
				at time.Time,
				_ time.Duration,
			) []tracking.PredictedArrival {
				return []tracking.PredictedArrival{
					{
						StopID:       "ST2",
						StopSequence: 2,
						Time:         at.Add(7 * time.Minute),
					},
					{
						StopID:       "ST3",
						StopSequence: 3,
						Time:         at.Add(15 * time.Minute),
					},
				}
			},
		),
	)

	limiter := auth.NewVehicleRateLimiter()
	defer limiter.Stop()

	alerts := quietSinceAnHour(t)

	mux := newMux(
		st,
		tracker,
		limiter,
		authtest.TestSecret,
		authtest.TestTTLs,
		time.Time{},
		nil,
		nil,
		false,
		false,
		"",
		nil,
		nil,
		nil,
		alerts,
		nil,
		feedhealth.NewFeedHealth(time.Now),
		nil,
	)

	driverToken, err := authtest.GenerateJWT(
		&model.User{
			ID:    1,
			Email: "driver@test.com",
			Role:  "driver",
		},
		authtest.TestSecret,
		auth.DefaultAccessTokenTTL,
	)
	require.NoError(t, err)

	loc := model.LocationReport{
		VehicleID: "bus-7",
		TripID:    "TB",
		StartDate: startDate,
		Latitude:  pos.Lat,
		Longitude: pos.Lon,
		Timestamp: reportAt.Unix(),
	}

	body, err := json.Marshal(loc)
	require.NoError(t, err)

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/locations",
		strings.NewReader(string(body)),
	)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+driverToken)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	require.Len(t, st.forecasts, 2)

	for _, forecast := range st.forecasts {
		assert.Equal(t, int64(42), forecast.TripID)
		assert.Equal(t, reportAt, forecast.ForecastedAt)
	}

	assert.ElementsMatch(
		t,
		[]string{"ST2", "ST3"},
		[]string{
			st.forecasts[0].StopID,
			st.forecasts[1].StopID,
		},
	)

	assert.Empty(
		t,
		listedAlerts(t, alerts),
		"the alert watcher must continue receiving accepted location reports",
	)
}
