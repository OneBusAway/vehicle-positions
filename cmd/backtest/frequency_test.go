package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestRun_DatabaseScoresOnlyExactFrequencyRuns(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	t.Chdir(filepath.Join("..", "..", "internal", "reporting"))

	feed := reportingtest.ReportFixtureZip(t, nil, ridertest.FixtureMember{
		Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\n" +
			"T1,12:00:00,14:00:00,600,0\n" +
			"T1,24:00:00,26:00:00,600,1\n",
	})
	ix, err := rider.IndexFromBytes(feed, "mixed frequency", reportingtest.ReportFixtureNow)
	require.NoError(t, err)
	digest := sha256.Sum256(feed)
	_, err = st.Pool().Exec(ctx, `
		INSERT INTO gtfs_feed_cache (source, body, sha256) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO UPDATE
		SET source = EXCLUDED.source, body = EXCLUDED.body, sha256 = EXCLUDED.sha256
	`, "mixed frequency", feed, digest[:])
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := st.Pool().Exec(context.Background(), "DELETE FROM gtfs_feed_cache")
		require.NoError(t, err)
	})

	trip := ridertest.MustTrip(t, ix, "T1")
	day := reportingtest.ReportDayStart
	hms := reportingtest.HMS
	headway := reportingtest.StraightLegs(hms(12, 0, 0), hms(12, 0, 10), hms(12, 8, 20))(trip)
	exact := reportingtest.StraightLegs(hms(24, 9, 50), hms(24, 10, 0), hms(24, 18, 10))(trip)
	storetest.StoreReportDay(t, st, []model.TripSummary{
		{ID: 1, VehicleID: "headway", DriverName: "Headway", GtfsTripID: trip.ID, RouteID: trip.RouteID, StartTime: day.Add(headway[0].At)},
		{ID: 2, VehicleID: "exact", DriverName: "Exact", GtfsTripID: trip.ID, RouteID: trip.RouteID, StartTime: day.Add(exact[0].At)},
	}, map[int64][]model.LocationPoint{
		1: reportingtest.DriveTrip(trip, day, headway, nil),
		2: reportingtest.DriveTrip(trip, day, exact, nil),
	})

	var out bytes.Buffer
	require.NoError(t, replayStore(ctx, &out, st, rider.DefaultThresholds().MaxShapeDistance, "2026-09-02", reportingtest.ReportFixtureNow, "json"))
	var result jsonReport
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	require.Equal(t, 2, result.RunsReplayed)
	require.Equal(t, 4, result.StretchesLearned)
	require.Equal(t, 3, result.Overall.Predictions)
	// These fixes put ST2 about 3:20 late and ST3 about 16 s early.
	// ST3 contributes twice, from both previous stops.
	require.InDelta(t, 79.3, result.Overall.Timetable.MeanSeconds, 1)
}
