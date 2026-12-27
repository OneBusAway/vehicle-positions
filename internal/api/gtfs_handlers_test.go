package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testCatalog(t *testing.T) *GTFSCatalog {
	t.Helper()
	ix, err := rider.LoadIndex(context.Background(), "../rider/testdata/fixture.zip", nil, ridertest.CatalogNow)
	require.NoError(t, err)
	c := NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	c.SetClock(func() time.Time { return ridertest.CatalogNow })
	return c
}

func catalogGet(t *testing.T, h http.Handler, path string, pathValues map[string]string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range pathValues {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return rec.Code, body
}

func TestCatalogRoutes(t *testing.T) {
	code, body := catalogGet(t, testCatalog(t).handleRoutes(), "/api/v1/gtfs/routes", nil)
	require.Equal(t, http.StatusOK, code)
	routes := body["routes"].([]any)
	require.Len(t, routes, 2)
	assert.Equal(t, map[string]any{"id": "R2", "short_name": "2", "long_name": "Loop", "color": "", "text_color": "", "type": float64(3)}, routes[0])
	assert.Equal(t, "R1", routes[1].(map[string]any)["id"])
	assert.Equal(t, "0077C0", routes[1].(map[string]any)["color"])
}

func TestCatalogRouteTrips_DefaultsToTodaysServiceDate(t *testing.T) {
	code, body := catalogGet(t, testCatalog(t).handleRouteTrips(), "/api/v1/gtfs/routes/R1/trips", map[string]string{"route_id": "R1"})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "R1", body["route_id"])
	assert.Equal(t, "20260902", body["service_date"])
	assert.Equal(t, "America/Los_Angeles", body["timezone"])
	trips := body["trips"].([]any)
	require.Len(t, trips, 2)
	assert.Equal(t, map[string]any{
		"id": "T1", "headsign": "North", "short_name": "", "block_id": "", "direction_id": float64(0),
		"starts_at": "2026-09-02T08:00:00-07:00", "ends_at": "2026-09-02T08:10:00-07:00",
		"first_stop": "Stop ST1", "last_stop": "Stop ST3", "from_frequencies": false,
	}, trips[0])
	// T4 has no shape in the feed; drivers can still pick it.
	assert.Equal(t, "T4", trips[1].(map[string]any)["id"])
}

// TestCatalogRouteTrips_SaysWhichTripsRunFromFrequencies: the list gives a
// trip in frequencies.txt, run by headway (T1) or at exact times (T4), the
// start and end of the pattern its runs follow, so it says so, as the trip
// itself does, and a client does not list the trip as the run at that time. A
// trip run by timetable (T3) says false, never leaves the field out.
func TestCatalogRouteTrips_SaysWhichTripsRunFromFrequencies(t *testing.T) {
	keep := func(_ string, body []byte) []byte { return body }
	ix := ridertest.FixtureIndexEdited(t, keep, ridertest.FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,06:00:00,22:00:00,600,0\nT4,06:00:00,22:00:00,1200,1\n"})
	c := NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	c.now = func() time.Time { return ridertest.CatalogNow }

	got := make(map[string]any)
	for _, route := range []string{"R1", "R2"} {
		code, body := catalogGet(t, c.handleRouteTrips(), "/api/v1/gtfs/routes/"+route+"/trips?date=20260902", map[string]string{"route_id": route})
		require.Equal(t, http.StatusOK, code, route)
		for _, trip := range body["trips"].([]any) {
			trip := trip.(map[string]any)
			got[trip["id"].(string)] = trip["from_frequencies"]
		}
	}
	assert.Equal(t, map[string]any{"T1": true, "T4": true, "T3": false}, got)
}

func TestCatalogRouteTrips_ExplicitDateAndNullDirection(t *testing.T) {
	code, body := catalogGet(t, testCatalog(t).handleRouteTrips(), "/api/v1/gtfs/routes/R1/trips?date=20260905", map[string]string{"route_id": "R1"})
	require.Equal(t, http.StatusOK, code)
	trips := body["trips"].([]any)
	require.Len(t, trips, 1)
	assert.Equal(t, "T2", trips[0].(map[string]any)["id"])
	assert.Nil(t, trips[0].(map[string]any)["direction_id"])
}

func TestCatalogRouteTrips_ShortNameAndBlockID(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name != "trips.txt" {
			return body
		}
		return []byte("route_id,service_id,trip_id,trip_short_name,shape_id,trip_headsign,direction_id,block_id\n" +
			"R1,WEEKDAY,T1,1503,S1,North,0,599-20\n" +
			"R1,SAT,T2,,S1,North,,\n" +
			"R2,WEEKDAY,T3,,S2,Loop,1,B-7\n" +
			"R1,WEEKDAY,T4,,,North,0,\n")
	})
	c := NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	c.now = func() time.Time { return ridertest.CatalogNow }

	code, body := catalogGet(t, c.handleRouteTrips(), "/api/v1/gtfs/routes/R1/trips?date=20260902", map[string]string{"route_id": "R1"})
	require.Equal(t, http.StatusOK, code)
	trips := body["trips"].([]any)
	require.Len(t, trips, 2)
	t1, t4 := trips[0].(map[string]any), trips[1].(map[string]any)
	require.Equal(t, "T1", t1["id"])
	assert.Equal(t, "1503", t1["short_name"])
	assert.Equal(t, "599-20", t1["block_id"])
	require.Equal(t, "T4", t4["id"])
	assert.Equal(t, "", t4["short_name"])
	assert.Equal(t, "", t4["block_id"])
}

// TestCatalogRouteTrips_ShortNameAndBlockIDAlwaysPresent: the committed
// fixture has neither column, and every trip still carries both keys, so a
// client never has to tell a missing key from an empty one.
func TestCatalogRouteTrips_ShortNameAndBlockIDAlwaysPresent(t *testing.T) {
	code, body := catalogGet(t, testCatalog(t).handleRouteTrips(), "/api/v1/gtfs/routes/R1/trips?date=20260902", map[string]string{"route_id": "R1"})
	require.Equal(t, http.StatusOK, code)
	trips := body["trips"].([]any)
	require.Len(t, trips, 2)
	for _, trip := range trips {
		trip := trip.(map[string]any)
		for _, key := range []string{"short_name", "block_id"} {
			require.Containsf(t, trip, key, "trip %s", trip["id"])
			assert.Equalf(t, "", trip[key], "trip %s %s", trip["id"], key)
		}
	}
}

func TestCatalogRouteTrips_Errors(t *testing.T) {
	c := testCatalog(t)
	code, body := catalogGet(t, c.handleRouteTrips(), "/api/v1/gtfs/routes/R9/trips", map[string]string{"route_id": "R9"})
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, "unknown route", body["error"])

	code, body = catalogGet(t, c.handleRouteTrips(), "/api/v1/gtfs/routes/R1/trips?date=2026-09-02", map[string]string{"route_id": "R1"})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "date must be YYYYMMDD", body["error"])

	code, body = catalogGet(t, c.handleRouteTrips(), "/api/v1/gtfs/routes/R1/trips?date=20261399", map[string]string{"route_id": "R1"})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "date must be YYYYMMDD", body["error"])

	// A date with no service is an empty list, not an error.
	code, body = catalogGet(t, c.handleRouteTrips(), "/api/v1/gtfs/routes/R1/trips?date=20251231", map[string]string{"route_id": "R1"})
	assert.Equal(t, http.StatusOK, code)
	assert.Empty(t, body["trips"])
}

func TestCatalogTrip_AfterMidnightLoop(t *testing.T) {
	code, body := catalogGet(t, testCatalog(t).handleTrip(), "/api/v1/gtfs/trips/T3?date=20260902", map[string]string{"trip_id": "T3"})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "T3", body["id"])
	assert.Equal(t, "R2", body["route_id"])
	assert.Equal(t, "Loop", body["headsign"])
	assert.Equal(t, float64(1), body["direction_id"])
	assert.Equal(t, "20260902", body["service_date"])
	assert.Equal(t, "America/Los_Angeles", body["timezone"])
	assert.Equal(t, map[string]any{"short_name": "2", "long_name": "Loop", "color": "", "text_color": ""}, body["route"])

	shape := body["shape"].(map[string]any)
	assert.InDelta(t, 2000, shape["length_m"], 30)
	assert.Equal(t, false, shape["from_stops"])
	points := shape["points"].([]any)
	require.Len(t, points, 5)
	assert.Equal(t, []any{47.6, -122.33}, points[0])

	stops := body["stops"].([]any)
	require.Len(t, stops, 4)
	first := stops[0].(map[string]any)
	assert.Equal(t, "LP1", first["id"])
	assert.Equal(t, "Stop LP1", first["name"])
	assert.Equal(t, float64(1), first["sequence"])
	assert.Equal(t, "2026-09-03T01:00:00-07:00", first["arrival_at"], "25:00 on the 2nd is 01:00 on the 3rd")
	assert.Equal(t, "2026-09-03T01:00:00-07:00", first["departure_at"])
	assert.InDelta(t, 0, first["along_shape_m"], 2)
	last := stops[3].(map[string]any)
	assert.InDelta(t, shape["length_m"].(float64), last["along_shape_m"].(float64), 5)

	assert.Equal(t, map[string]any{"max_shape_distance_m": float64(60), "schedule_early_s": float64(900), "schedule_late_s": float64(5400)}, body["thresholds"])
}

// TestCatalogTrip_MarksShapeDrawnThroughStops: T4 has no shape in the feed, and
// the response says its shape is drawn through the stops so clients do not
// judge on-route against it.
func TestCatalogTrip_MarksShapeDrawnThroughStops(t *testing.T) {
	code, body := catalogGet(t, testCatalog(t).handleTrip(), "/api/v1/gtfs/trips/T4?date=20260902", map[string]string{"trip_id": "T4"})
	require.Equal(t, http.StatusOK, code)
	shape := body["shape"].(map[string]any)
	assert.Equal(t, true, shape["from_stops"])
	assert.Len(t, shape["points"].([]any), 2)
}

func TestCatalogTrip_DefaultsToTheTripsServiceDate(t *testing.T) {
	code, body := catalogGet(t, testCatalog(t).handleTrip(), "/api/v1/gtfs/trips/T1", map[string]string{"trip_id": "T1"})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "20260902", body["service_date"])
	stops := body["stops"].([]any)
	assert.Equal(t, "2026-09-02T08:00:00-07:00", stops[0].(map[string]any)["departure_at"])
}

// TestCatalogTrip_SaysWhenTheTripRunsFromFrequencies: the stop times of a trip
// in frequencies.txt, run by headway (T1) or at exact times (T4), are only the
// pattern its runs follow, so the answer says so and a client does not show
// them as the times of the run a vehicle is on. A trip run by timetable (T3)
// says false, never leaves the field out.
func TestCatalogTrip_SaysWhenTheTripRunsFromFrequencies(t *testing.T) {
	keep := func(_ string, body []byte) []byte { return body }
	ix := ridertest.FixtureIndexEdited(t, keep, ridertest.FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,06:00:00,22:00:00,600,0\nT4,06:00:00,22:00:00,1200,1\n"})
	c := NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	c.now = func() time.Time { return ridertest.CatalogNow }
	for trip, want := range map[string]bool{"T1": true, "T4": true, "T3": false} {
		code, body := catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/"+trip+"?date=20260902", map[string]string{"trip_id": trip})
		require.Equal(t, http.StatusOK, code, trip)
		assert.Equal(t, want, body["from_frequencies"], trip)
	}
}

func TestCatalogTripExactFrequencyInstance(t *testing.T) {
	keep := func(_ string, body []byte) []byte { return body }
	ix := ridertest.FixtureIndexEdited(t, keep, ridertest.FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,25:00:00,26:00:00,600,1\nT1,26:00:00,27:00:00,600,0\n"})
	c := NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())
	url := "/api/v1/gtfs/trips/T1"
	params := map[string]string{"trip_id": "T1"}
	code, run := catalogGet(t, c.handleTrip(), url+"?date=20260902&start_time=25:10:00", params)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "20260902", run["service_date"])
	assert.Equal(t, true, run["from_frequencies"])
	stops := run["stops"].([]any)
	require.Len(t, stops, 3)
	assert.Equal(t, "2026-09-03T01:10:00-07:00", stops[0].(map[string]any)["departure_at"])
	assert.Equal(t, "2026-09-03T01:20:00-07:00", stops[2].(map[string]any)["arrival_at"])

	code, template := catalogGet(t, c.handleTrip(), url+"?date=20260902", params)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "2026-09-02T08:00:00-07:00", template["stops"].([]any)[0].(map[string]any)["departure_at"])

	for _, tc := range []struct {
		query string
		code  int
	}{
		{"?start_time=25:10:00", http.StatusBadRequest},
		{"?date=20260902&start_time=", http.StatusBadRequest},
		{"?date=20260902&start_time=25:60:00", http.StatusBadRequest},
		{"?date=20260902&start_time=25:11:00", http.StatusUnprocessableEntity},
		{"?date=20260902&start_time=26:00:00", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.query, func(t *testing.T) {
			code, _ := catalogGet(t, c.handleTrip(), url+tc.query, params)
			assert.Equal(t, tc.code, code)
		})
	}
}

// TestCatalogTrip_HeadwayRunAfterMidnight: with no date, a trip in
// frequencies.txt whose window runs past midnight is the day before's while
// that window runs, though its one-run pattern ended that morning. The map
// card asks with no date for the trip of a vehicle on it.
func TestCatalogTrip_HeadwayRunAfterMidnight(t *testing.T) {
	keep := func(_ string, body []byte) []byte { return body }
	ix := ridertest.FixtureIndexEdited(t, keep, ridertest.FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,06:00:00,26:00:00,600,0\n"})
	c := NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())

	// 00:30 on Saturday: Friday's window, to 02:00, still runs. T1 runs on
	// weekdays only, so Saturday's own date is refused.
	c.now = func() time.Time { return time.Date(2026, 9, 5, 7, 30, 0, 0, time.UTC) }
	code, body := catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/T1", map[string]string{"trip_id": "T1"})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "20260904", body["service_date"])
	assert.Equal(t, true, body["from_frequencies"])

	// 10:00 on Saturday, the window over: still not Saturday's trip.
	c.now = func() time.Time { return time.Date(2026, 9, 5, 17, 0, 0, 0, time.UTC) }
	code, body = catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/T1", map[string]string{"trip_id": "T1"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Equal(t, "trip not active on date", body["error"])
}

// TestCatalogTrip_HeadwayRunJustAfterWindowEnds: with no date, a trip in
// frequencies.txt is still the day before's just after its window ends,
// while that day's last run is on the road (#511).
func TestCatalogTrip_HeadwayRunJustAfterWindowEnds(t *testing.T) {
	keep := func(_ string, body []byte) []byte { return body }
	ix := ridertest.FixtureIndexEdited(t, keep, ridertest.FixtureMember{Name: "frequencies.txt",
		Body: "trip_id,start_time,end_time,headway_secs,exact_times\nT1,06:00:00,24:00:00,600,0\n"})
	c := NewGTFSCatalog(func() *rider.Index { return ix }, rider.DefaultThresholds())

	// 00:10 on Saturday: Friday's 23:55 run is still out. T1 runs on
	// weekdays only, so Saturday's own date would be refused.
	c.now = func() time.Time { return time.Date(2026, 9, 5, 7, 10, 0, 0, time.UTC) }
	code, body := catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/T1", map[string]string{"trip_id": "T1"})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "20260904", body["service_date"])
}

func TestCatalogTrip_Errors(t *testing.T) {
	c := testCatalog(t)
	code, body := catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/T9", map[string]string{"trip_id": "T9"})
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, "unknown trip", body["error"])

	code, body = catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/T1?date=20260905", map[string]string{"trip_id": "T1"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Equal(t, "trip not active on date", body["error"])

	code, body = catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/T1?date=nope", map[string]string{"trip_id": "T1"})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "date must be YYYYMMDD", body["error"])

	// No date on Saturday mid-morning: T1 runs on weekdays and Friday's run
	// ended a day ago, so it is not served as the trip's run.
	c.now = func() time.Time { return time.Date(2026, 9, 5, 17, 0, 0, 0, time.UTC) } // 10:00 PDT
	code, body = catalogGet(t, c.handleTrip(), "/api/v1/gtfs/trips/T1", map[string]string{"trip_id": "T1"})
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Equal(t, "trip not active on date", body["error"])
}

func TestCatalog_NoIndexIs503(t *testing.T) {
	c := NewGTFSCatalog(func() *rider.Index { return nil }, rider.DefaultThresholds())
	for _, h := range []http.Handler{c.handleRoutes(), c.handleRouteTrips(), c.handleTrip()} {
		code, body := catalogGet(t, h, "/x", map[string]string{"route_id": "R1", "trip_id": "T1"})
		assert.Equal(t, http.StatusServiceUnavailable, code)
		assert.Equal(t, "schedule data unavailable", body["error"])
	}
}
