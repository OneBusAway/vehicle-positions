package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/api"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// newTripDetailMux serves the admin UI with store's trip and r's schedule.
func newTripDetailMux(t *testing.T, store api.TripTrailStore, r *reporting.ServiceReporter) *http.ServeMux {
	t.Helper()
	ui := newTestAdminUI(t)
	ui.tripTrails = store
	ui.reports = r
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)
	return mux
}

// fixtureTrip is fixture trip id from the report fixture day, with its trail.
func fixtureTrip(t *testing.T, ix *rider.Index, id int64) (model.TripSummary, []model.LocationPoint) {
	t.Helper()
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	for _, trip := range trips {
		if trip.ID == id {
			return trip, trails[id]
		}
	}
	t.Fatalf("no fixture trip %d", id)
	return model.TripSummary{}, nil
}

var tripDataBlob = regexp.MustCompile(`<script type="application/json" id="trip-data">(.*?)</script>`)

// pageTripMap is what the page hands its script.
func pageTripMap(t *testing.T, body string) tripMap {
	t.Helper()
	m := tripDataBlob.FindStringSubmatch(body)
	require.NotNil(t, m, "the page carries the map's data")
	var data tripMap
	require.NoError(t, json.Unmarshal([]byte(m[1]), &data))
	return data
}

func TestTripDetailPage_RequiresAdminSession(t *testing.T) {
	r, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, r)

	for _, role := range []string{"", "driver"} {
		req := httptest.NewRequest(http.MethodGet, "/admin/trips/1", nil)
		if role != "" {
			req.AddCookie(admintest.CookieFor(t, role))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code, "role %q", role)
		// Only the path: the login page may carry where to return to.
		to, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		assert.Equal(t, "/admin/login", to.Path, "role %q", role)
	}

	assert.Contains(t, getAdminPage(t, mux, "/admin/trips/1"), "Stop ST1", "an admin gets the page")
}

func TestTripDetailPage_UnknownTrip(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{TripErr: store.ErrTripNotFound}, r)

	for _, path := range []string{"/admin/trips/999", "/admin/trips/not-a-number"} {
		assert.Equal(t, http.StatusNotFound, requestAdminPage(t, mux, path).Code, path)
	}
}

func TestTripDetailPage_StoreErrors(t *testing.T) {
	r, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip := &model.TripSummary{ID: 1, VehicleID: "bus-1", Status: "completed"}
	for name, store := range map[string]*apitest.FakeTripTrailStore{
		"trip":  {TripErr: errors.New("boom")},
		"trail": {Trip: trip, PointsErr: errors.New("boom")},
	} {
		w := requestAdminPage(t, newTripDetailMux(t, store, r), "/admin/trips/1")
		assert.Equal(t, http.StatusInternalServerError, w.Code, name)
		assert.Contains(t, w.Body.String(), serverErrorTitle, name)
	}
}

// TestTripDetail_AgreesWithTheReportsPage judges each run of the report
// fixture day on its own page and on the Reports page. Every scheduled trip
// that day ran once, so the two must agree: the page's summary is the Reports
// row itself, and the stop rows must reach the same first and last stop times
// and the same on-time and unknown shares.
func TestTripDetail_AgreesWithTheReportsPage(t *testing.T) {
	r, store, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)

	reportRows := make(map[string]reportTripRow)
	for _, route := range []string{"R1", "R2", "R3"} {
		data, status := reportsView(t, r, "date=2026-09-02&route_id="+route)
		require.Equal(t, http.StatusOK, status)
		for _, row := range data["Trips"].([]reportTripRow) {
			reportRows[row.GtfsTripID] = row
		}
	}

	for _, trip := range store.Trips[:len(reportingtest.ReportFixtureRuns)] {
		t.Run(trip.GtfsTripID, func(t *testing.T) {
			want, ok := reportRows[trip.GtfsTripID]
			require.True(t, ok)
			require.Len(t, want.Runs, 1, "the fixture runs each trip once")

			d := newTripDetail(trip, store.Trails[trip.ID], ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
			require.True(t, d.Timetable)
			assert.Equal(t, want, d.Summary)

			require.NotEmpty(t, d.Stops)
			assert.Equal(t, want.Departure, d.Stops[0].Deviation, "first stop")
			assert.Equal(t, want.Arrival, d.Stops[len(d.Stops)-1].Deviation, "last stop")

			var counts reporting.ReportCounts
			for _, row := range d.Stops {
				require.True(t, row.Timed, "the fixture marks no timepoints, so every stop counts")
				switch row.Deviation.Tone {
				case "on-time":
					counts.OnTime++
				case "early":
					counts.Early++
				case "late":
					counts.Late++
				default:
					counts.Unknown++
				}
			}
			// To a tenth, as the report rounds a trip's share.
			var onTime *float64
			if judged := counts.Judged(); judged > 0 {
				onTime = ptrFloat(math.Round(1000*float64(counts.OnTime)/float64(judged)) / 10)
			}
			assert.Equal(t, want.OnTime, formatPercent(onTime), "on time")
			assert.Equal(t, want.NoReport, counts.Unknown, "stops with no report")
		})
	}
}

func TestTripDetail_TimetabledTrip(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)

	// T1 waits at ST1 and leaves on time, is 3:16 late leaving ST2, and
	// reaches ST3 16 s early.
	trip, points := fixtureTrip(t, ix, 1)
	d := newTripDetail(trip, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.Equal(t, "America/Los_Angeles", d.Timezone)
	assert.Equal(t, "07:57", d.StartClock)
	assert.Equal(t, "2 Sep", d.StartDay)
	assert.Equal(t, "Straight to North", d.RouteLine)
	assert.Equal(t, tripRoute{ID: "R1", Name: "1", LongName: "Straight", Color: "#0077C0", TextColor: "#FFFFFF"}, d.Route)
	assert.Equal(t, "#0077C0", d.Map.Color, "the trail is in the route's colour")
	assert.Equal(t, "North", d.Headsign)
	assert.Empty(t, d.Note)
	assert.Equal(t, fmt.Sprintf("/admin/reports/drivers/%d?date=2026-09-02&range=day", trip.UserID), d.DriverURL)
	assert.Contains(t, renderTripDetailContent(t, d), `<a class="row-link" href="`+html.EscapeString(d.DriverURL)+`">`+trip.DriverName+`</a>`,
		"the driver's name opens their day in Analytics")
	assert.Equal(t, []tripStopRow{
		{Sequence: 1, Name: "Stop ST1", Scheduled: "08:00", Passed: "08:00:06", PassedAt: reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 0, 6)).Unix(), Deviation: reportDeviation{Text: "0:06 late", Tone: "on-time", Signed: "+0:06"}, Timed: true},
		{Sequence: 2, Name: "Stop ST2", Scheduled: "08:05", Passed: "08:08:16", PassedAt: reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 8, 16)).Unix(), Deviation: reportDeviation{Text: "3:16 late", Tone: "on-time", Signed: "+3:16"}, Timed: true},
		{Sequence: 3, Name: "Stop ST3", Scheduled: "08:10", Passed: "08:09:44", PassedAt: reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 9, 44)).Unix(), Deviation: reportDeviation{Text: "0:16 early", Tone: "on-time", Signed: "-0:16"}, Timed: true},
	}, d.Stops)
	require.NotNil(t, d.LastStop)
	assert.Equal(t, d.Stops[2].Deviation, *d.LastStop, "the header's verdict is the last stop passed")
	assert.Equal(t, "3 of 3 passed", d.StopsOnTime)
	assert.Equal(t, "On time at 3 of the 3 stops passed", d.StopsSummary)
	assert.Len(t, d.Map.Stops, 3)
	assert.Len(t, d.Map.Shape, 3, "S1's three points")

	// RG's phone is silent around ST2, so its time there is unknown.
	trip, points = fixtureTrip(t, ix, 4)
	require.Equal(t, "RG", trip.GtfsTripID)
	d = newTripDetail(trip, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.Equal(t, tripStopRow{Sequence: 2, Name: "Stop ST2", Scheduled: "13:05", Deviation: reportDeviation{Text: "unknown", Tone: "unknown"}, Timed: true}, d.Stops[1])
	assert.Equal(t, "2 of 2 passed", d.StopsOnTime)
	assert.Equal(t, "On time at 2 of the 2 stops passed; 1 has no report", d.StopsSummary)

	// RM runs after midnight on the service day before the calendar day.
	trip, points = fixtureTrip(t, ix, 5)
	require.Equal(t, "RM", trip.GtfsTripID)
	d = newTripDetail(trip, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.Equal(t, "00:10 next day", d.Stops[0].Scheduled)
	assert.Equal(t, "00:10:06 next day", d.Stops[0].Passed)
	assert.Equal(t, "0:06 late", d.Stops[0].Deviation.Text)
}

// TestTripDetail_UntimedStop marks ST2 as no timepoint: the page still shows
// when the vehicle left it, but, like the Reports page, leaves it out of the
// on-time share.
func TestTripDetail_UntimedStop(t *testing.T) {
	ix := ridertest.FixtureIndexEdited(t, func(name string, body []byte) []byte {
		if name != "stop_times.txt" {
			return body
		}
		lines := strings.Split(strings.TrimSpace(string(body)), "\n")
		for i, line := range lines {
			switch {
			case i == 0:
				lines[i] = line + ",timepoint"
			case strings.HasPrefix(line, "T1,") && strings.Contains(line, ",ST2,"):
				lines[i] = line + ",0"
			default:
				lines[i] = line + ",1"
			}
		}
		return []byte(strings.Join(lines, "\n") + "\n")
	})
	trip := ridertest.MustTrip(t, ix, "T1")
	// Seven minutes late at ST1 and ST2, 3:34 late at ST3.
	points := reportingtest.DriveTrip(trip, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 7, 0), reportingtest.HMS(8, 12, 0))(trip), nil)
	summary := model.TripSummary{ID: 3, VehicleID: "bus-1", RouteID: "R1", GtfsTripID: "T1", StartTime: reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 0, 0)), Status: "completed"}

	d := newTripDetail(summary, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	require.Len(t, d.Stops, 3)
	assert.True(t, d.Stops[0].Timed)
	assert.False(t, d.Stops[1].Timed)
	assert.True(t, d.Stops[2].Timed)
	assert.Equal(t, "7:06 late", d.Stops[1].Deviation.Text, "an untimed stop still shows how far off it was")
	assert.Equal(t, "50.0%", d.Summary.OnTime, "late at ST1, on time at ST3, and ST2 not counted")
}

// TestTripDetail_RunningTripStopsAhead is T1 still running at 08:01, between
// ST1 and ST2: the stops it has not got to are ahead of it, not unknown.
func TestTripDetail_RunningTripStopsAhead(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip, points := fixtureTrip(t, ix, 1)
	var sofar []model.LocationPoint
	for _, p := range points {
		if p.Timestamp <= reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 1, 0)).Unix() {
			sofar = append(sofar, p)
		}
	}
	trip.Status = "active"

	d := newTripDetail(trip, sofar, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	require.Len(t, d.Stops, 3)
	assert.Equal(t, "08:00:06", d.Stops[0].Passed)
	assert.False(t, d.Stops[0].Ahead)
	for _, row := range d.Stops[1:] {
		assert.True(t, row.Ahead, row.Name)
		assert.Empty(t, row.Passed, row.Name)
		assert.Equal(t, reportDeviation{}, row.Deviation, row.Name)
		assert.NotEmpty(t, row.Scheduled, row.Name)
	}
	assert.Equal(t, "100.0%", d.Summary.OnTime)
	assert.Equal(t, "1 of 1 passed", d.StopsOnTime)
	assert.Equal(t, "On time so far at 1 of the 1 stop passed", d.StopsSummary)

	body := renderTripDetailContent(t, d)
	assert.Contains(t, body, "On time so far at")
	assert.Contains(t, body, `<span class="muted">not yet</span>`)
	assert.NotContains(t, body, `<span class="muted">no report</span>`, "a stop ahead of a running trip is not one with no report")
	assert.Contains(t, body, `<span class="pill pill-ok">On time at the last stop</span>`)

	// The same reports from a finished trip: what it never reached is unknown.
	trip.Status = "completed"
	d = newTripDetail(trip, sofar, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	for _, row := range d.Stops[1:] {
		assert.False(t, row.Ahead, row.Name)
		assert.Equal(t, "unknown", row.Deviation.Tone, row.Name)
	}

	// RG at 13:09:30, still running: its phone was silent as it left ST2,
	// which it is now past, so ST2 is unknown and only ST3 is ahead.
	trip, points = fixtureTrip(t, ix, 4)
	require.Equal(t, "RG", trip.GtfsTripID)
	sofar = nil
	for _, p := range points {
		if p.Timestamp <= reportingtest.ReportDayStart.Add(reportingtest.HMS(13, 9, 30)).Unix() {
			sofar = append(sofar, p)
		}
	}
	trip.Status = "active"
	d = newTripDetail(trip, sofar, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.False(t, d.Stops[1].Ahead)
	assert.Equal(t, "unknown", d.Stops[1].Deviation.Tone)
	assert.True(t, d.Stops[2].Ahead)
}

func TestTripDetail_HeadwayTrip(t *testing.T) {
	ix := ridertest.FrequencyFixtureIndex(t)
	trip := ridertest.MustTrip(t, ix, "T1")
	points := reportingtest.DriveTrip(trip, reportingtest.ReportDayStart, reportingtest.StraightLegs(reportingtest.HMS(9, 17, 0), reportingtest.HMS(9, 20, 0), reportingtest.HMS(9, 28, 10))(trip), nil)
	summary := model.TripSummary{ID: 5, VehicleID: "bus-1", RouteID: "R1", GtfsTripID: "T1", StartTime: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 17, 0)), Status: "completed"}

	d := newTripDetail(summary, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.False(t, d.Timetable)
	assert.Equal(t, reportTripRow{}, d.Summary)
	assert.Contains(t, d.Note, "no timetable")
	assert.Equal(t, "/admin/reports/drivers/0?date=2026-09-02&range=day", d.DriverURL, "a run by frequency counts for its driver too")
	assert.Equal(t, []tripStopRow{
		{Sequence: 1, Name: "Stop ST1", Passed: "09:20:06", PassedAt: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 20, 6)).Unix(), Timed: true},
		{Sequence: 2, Name: "Stop ST2", Passed: "09:28:16", PassedAt: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 28, 16)).Unix(), Timed: true},
		{Sequence: 3, Name: "Stop ST3", Passed: "09:29:44", PassedAt: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 29, 44)).Unix(), Timed: true},
	}, d.Stops)
	assert.Nil(t, d.LastStop, "nothing is judged with no timetable")
	assert.Empty(t, d.StopsOnTime)

	body := renderTripDetailContent(t, d)
	assert.NotContains(t, body, "Scheduled")
	assert.NotContains(t, body, "Difference")
	assert.Contains(t, body, "09:28:16")
}

// TestTripDetail_NoRunNearby is T1, a weekday trip, driven on a Saturday: no
// run of it is near enough to judge it against.
func TestTripDetail_NoRunNearby(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip := ridertest.MustTrip(t, ix, "T1")
	saturday := reportingtest.ReportDayStart.AddDate(0, 0, 3)
	points := reportingtest.DriveTrip(trip, saturday, reportingtest.StraightLegs(reportingtest.HMS(7, 57, 0), reportingtest.HMS(8, 0, 0), reportingtest.HMS(8, 8, 10))(trip), nil)
	summary := model.TripSummary{ID: 6, VehicleID: "bus-1", RouteID: "R1", GtfsTripID: "T1", StartTime: saturday.Add(reportingtest.HMS(7, 57, 0)), Status: "completed"}

	d := newTripDetail(summary, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.False(t, d.Timetable)
	assert.Contains(t, d.Note, "No run of trip T1 is scheduled within 12 h")
	assert.Empty(t, d.DriverURL, "a trip that is no run of the schedule's counts for nobody")
	assert.Contains(t, renderTripDetailContent(t, d), `<dt>Driver</dt><dd></dd>`)
	assert.Equal(t, "08:00:06", d.Stops[0].Passed)
	assert.Empty(t, d.Stops[0].Scheduled)
}

func TestTripDetail_RouteOnlyTrip(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip, points := fixtureTrip(t, ix, 1)
	trip.GtfsTripID = ""

	d := newTripDetail(trip, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.Equal(t, "1", d.Route.Name, "the route still comes from the schedule")
	assert.Equal(t, "#0077C0", d.Map.Color)
	assert.False(t, d.Timetable)
	assert.Empty(t, d.Stops)
	assert.Empty(t, d.Note)
	assert.Empty(t, d.Map.Stops)
	assert.Empty(t, d.Map.Shape)
	assert.Equal(t, len(points), d.Reports)
	assert.NotEmpty(t, d.CSV)

	body := renderTripDetailContent(t, d)
	assert.NotContains(t, body, `id="trip-stops"`, "map and gaps only")
	assert.Contains(t, body, `id="trip-gaps"`)
	assert.Contains(t, body, "None, route only")
}

func TestTripDetail_NoStopsToShow(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip, points := fixtureTrip(t, ix, 1)

	d := newTripDetail(trip, points, nil, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.Equal(t, "UTC", d.Timezone)
	assert.Equal(t, "14:57", d.StartClock)
	assert.Equal(t, "The GTFS schedule is not loaded, so the trip's stops can't be shown.", d.Note)
	assert.Empty(t, d.Stops)
	assert.Equal(t, defaultTrailColor, d.Map.Color)

	trip.GtfsTripID = "GONE"
	d = newTripDetail(trip, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.Equal(t, "Trip GONE is not in the GTFS schedule now loaded, so its stops can't be shown.", d.Note)
	assert.Empty(t, d.Stops)
}

// TestTripDetail_ShapeFromStops is T4, which has no shape: as on the Reports
// page, the vehicle is not placed and every stop is unknown.
func TestTripDetail_ShapeFromStops(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip := ridertest.MustTrip(t, ix, "T4")
	require.True(t, trip.ShapeFromStops)
	points := reportingtest.DriveTrip(trip, reportingtest.ReportDayStart, reportingtest.StopLegs(reportingtest.HMS(9, 58, 0), reportingtest.HMS(10, 0, 0))(trip), nil)
	summary := model.TripSummary{ID: 7, VehicleID: "bus-1", RouteID: "R1", GtfsTripID: "T4", StartTime: reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 58, 0)), Status: "completed"}

	d := newTripDetail(summary, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow)
	assert.True(t, d.Timetable)
	assert.Contains(t, d.Note, "has no shape")
	for _, row := range d.Stops {
		assert.Empty(t, row.Passed, row.Name)
		assert.Equal(t, "unknown", row.Deviation.Tone, row.Name)
	}
	assert.Empty(t, d.Map.Shape, "a shape drawn through the stops is not the way the trip goes")
	assert.Len(t, d.Map.Stops, 2)
}

func TestTripGaps(t *testing.T) {
	start := time.Date(2026, 9, 2, 15, 0, 0, 0, time.UTC).Unix()
	points := []model.LocationPoint{
		{Timestamp: start},
		{Timestamp: start + 300}, // exactly the threshold: not a gap
		{Timestamp: start + 601}, // a second over it
		{Timestamp: start + 606},
	}
	gaps := tripGaps(points, 5*time.Minute, time.UTC)
	assert.Equal(t, []tripGap{{From: "15:05:00", To: "15:10:01", Length: "5 min", Index: 1}}, gaps)

	assert.Empty(t, tripGaps(points[:1], 5*time.Minute, time.UTC))
	assert.Empty(t, tripGaps(nil, 5*time.Minute, time.UTC))

	// A phone silent from 15:00:00 to 16:59:00 was silent for 1 h 59 min.
	long := tripGaps([]model.LocationPoint{{Timestamp: start}, {Timestamp: start + 2*3600 - 60}}, 5*time.Minute, time.UTC)
	assert.Equal(t, []tripGap{{From: "15:00:00", To: "16:59:00", Length: "1 h 59 min", Index: 0}}, long)
}

// csvWindow is the from and to a CSV part's link asks the export for.
func csvWindow(t *testing.T, part tripCSVPart) (from, to int64) {
	t.Helper()
	u, err := url.Parse(part.URL)
	require.NoError(t, err)
	assert.Equal(t, "/api/v1/admin/trips/1/locations", u.Path)
	q := u.Query()
	assert.Equal(t, "csv", q.Get("format"))
	assert.Equal(t, strconv.Itoa(api.MaxHistoryLimit), q.Get("limit"))
	from, err = strconv.ParseInt(q.Get("from"), 10, 64)
	require.NoError(t, err)
	to, err = strconv.ParseInt(q.Get("to"), 10, 64)
	require.NoError(t, err)
	return from, to
}

func TestTripCSVParts(t *testing.T) {
	start := time.Date(2026, 9, 2, 15, 0, 0, 0, time.UTC).Unix()
	every := func(n int, timestamp func(i int) int64) []model.LocationPoint {
		points := make([]model.LocationPoint, n)
		for i := range points {
			points[i].Timestamp = timestamp(i)
		}
		return points
	}

	t.Run("one part", func(t *testing.T) {
		parts := tripCSVParts(1, every(3, func(i int) int64 { return start + int64(5*i) }), time.UTC)
		require.Len(t, parts, 1)
		from, to := csvWindow(t, parts[0])
		assert.Equal(t, start, from)
		assert.Equal(t, start+10, to)
		assert.Equal(t, "15:00:00 to 15:00:10", parts[0].Label)
	})

	t.Run("no reports", func(t *testing.T) {
		assert.Empty(t, tripCSVParts(1, nil, time.UTC))
	})

	// No phone sends 1,500 reports in one second, but if one did, the windows
	// must still be ones the export accepts. Whole seconds can't split that
	// second, so its part is the second alone.
	t.Run("a second holding more than one download", func(t *testing.T) {
		points := every(10, func(i int) int64 { return start + int64(i) })
		points = append(points, every(1500, func(int) int64 { return start + 10 })...)
		points = append(points, every(5, func(i int) int64 { return start + 11 + int64(i) })...)

		parts := tripCSVParts(1, points, time.UTC)
		require.Len(t, parts, 3)
		var windows [][2]int64
		for _, part := range parts {
			from, to := csvWindow(t, part)
			require.LessOrEqual(t, from, to, "the export refuses from after to")
			windows = append(windows, [2]int64{from, to})
		}
		assert.Equal(t, [][2]int64{{start, start + 9}, {start + 10, start + 10}, {start + 11, start + 15}}, windows)
	})

	// Each window must hold every report once, and no more than one download
	// returns, however the reports fall across seconds.
	for _, tc := range []struct {
		name      string
		points    []model.LocationPoint
		wantParts int
	}{
		{"exactly one download", every(api.MaxHistoryLimit, func(i int) int64 { return start + int64(i) }), 1},
		{"one over", every(api.MaxHistoryLimit+1, func(i int) int64 { return start + int64(i) }), 2},
		{"several parts", every(2500, func(i int) int64 { return start + int64(5*i) }), 3},
		// Reports 995 to 1004 share a second. The first part ends before it,
		// at 995 reports, since a window that cut through it would push its
		// other reports into the next part and make that 1005.
		{"a second across the boundary", every(2*api.MaxHistoryLimit, func(i int) int64 {
			switch {
			case i < 995:
				return start + int64(i)
			case i < 1005:
				return start + 995
			}
			return start + int64(i) - 9
		}), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parts := tripCSVParts(1, tc.points, time.UTC)
			require.Len(t, parts, tc.wantParts)
			seen := 0
			var prevTo int64
			for i, part := range parts {
				from, to := csvWindow(t, part)
				if i > 0 {
					assert.Equal(t, prevTo+1, from, "part %d starts the second after the last ends", i)
				}
				in := 0
				for _, p := range tc.points {
					if p.Timestamp >= from && p.Timestamp <= to {
						in++
					}
				}
				assert.LessOrEqual(t, in, api.MaxHistoryLimit, "part %d fits one download", i)
				seen += in
				prevTo = to
			}
			assert.Equal(t, len(tc.points), seen, "every report in exactly one part")
		})
	}
}

// renderTripDetailContent renders the trip page's content for d, without the
// layout around it.
func renderTripDetailContent(t *testing.T, d tripDetail) string {
	t.Helper()
	ui := newTestAdminUI(t)
	w := httptest.NewRecorder()
	ui.renderAdmin(w, httptest.NewRequest(http.MethodGet, "/admin/trips/1", nil), http.StatusOK, "trip_detail.html", map[string]interface{}{
		"Title": "Trip", "Page": "trips", "Trip": d,
	})
	require.Equal(t, http.StatusOK, w.Code)
	return w.Body.String()
}

func TestTripDetailPage_CompletedTrip(t *testing.T) {
	r, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	end := trip.StartTime.Add(15 * time.Minute)
	trip.EndTime = &end
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, r)

	la, err := time.LoadLocation("America/Los_Angeles")
	require.NoError(t, err)

	body := getAdminPage(t, mux, "/admin/trips/1")
	assert.Contains(t, body, "Straight to North. Times are America/Los_Angeles time.")
	assert.Contains(t, body, "Bus T1")
	assert.Contains(t, body, "<dt>Vehicle ID</dt><dd>bus-T1</dd>", "the vehicle's id beside its label")
	assert.Contains(t, body, "Driver T1")
	assert.Contains(t, body, `<p class="card-note">Scheduled 08:00 to 08:10. First stop <span class="pill pill-ok">On time</span> <span class="muted">&#43;0:06</span>, last stop <span class="pill pill-ok">On time</span> <span class="muted">-0:16</span>.</p>`, "the Stops card says the scheduled times and how the trip left the first stop and reached the last")
	assert.Contains(t, body, `style="background-color: #0077C0; color: #FFFFFF"`, "the route badge in its colours")
	assert.Contains(t, body, `<dt>Started</dt><dd>07:57 <span class="muted" style="font-weight:400">`+formatDay(trip.StartTime, la, time.Now())+`</span></dd>`)
	assert.Contains(t, body, `<dt>Ended</dt><dd>08:12 `)
	assert.Contains(t, body, "<dd>15 min</dd>")
	assert.Contains(t, body, "<dt>Stops on time</dt><dd>3 of 3 passed</dd>")
	assert.Contains(t, body, "08:08:16")
	assert.Contains(t, body, `<span class="pill pill-ok">On time</span> <span class="muted">&#43;3:16</span>`, "inside the window a stop is on time, with the difference beside it")
	assert.NotContains(t, body, "3:16 late", "a green pill never says late")
	assert.Contains(t, body, `data-passed="`+strconv.FormatInt(reportingtest.ReportDayStart.Add(reportingtest.HMS(8, 8, 16)).Unix(), 10)+`" data-stop="Stop ST2"`, "the timeline places a stop by when it was passed")
	assert.True(t, strings.Contains(body, `data-replay-stop="2"`), "the passed stop has a replay action")
	assert.Contains(t, body, "No gap of over 5 min between reports.")
	assert.Contains(t, body, `id="trip-alerts"`, "trip replay has a region for recorded alerts")
	assert.NotContains(t, body, `action="/admin/trips/1/end"`, "a finished trip can't be ended")
	assert.NotContains(t, body, "New reports are added")

	parts := tripCSVParts(trip.ID, points, ix.Timezone())
	require.Len(t, parts, 1)
	assert.Contains(t, body, `href="`+html.EscapeString(parts[0].URL)+`"`)
	assert.Contains(t, body, "Download CSV")

	data := pageTripMap(t, body)
	assert.Equal(t, "/api/v1/admin/trips/1/locations", data.TrailURL)
	assert.Equal(t, "#0077C0", data.Color)
	assert.Equal(t, 300.0, data.GapSeconds)
	assert.Equal(t, "America/Los_Angeles", data.Timezone)
	assert.False(t, data.Active)
	assert.Len(t, data.Stops, 3)
	assert.Equal(t, "Stop ST1", data.Stops[0].Name)
}

type fakeTripAlerts struct {
	mu        sync.Mutex
	rows      []store.RaisedAlert
	tripID    int64
	startedAt time.Time
	endedAt   time.Time
}

func (f *fakeTripAlerts) ListTripAlerts(_ context.Context, id int64, startedAt, endedAt time.Time) ([]store.RaisedAlert, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tripID, f.startedAt, f.endedAt = id, startedAt, endedAt
	return f.rows, nil
}

func TestTripDetailPage_ShowsAlertsRecordedOnTheTrip(t *testing.T) {
	r, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	end := trip.StartTime.Add(15 * time.Minute)
	trip.EndTime = &end
	clear := trip.StartTime.Add(9 * time.Minute)
	alerts := &fakeTripAlerts{rows: []store.RaisedAlert{
		{Kind: alerting.AlertOffRoute, RaisedAt: trip.StartTime.Add(4 * time.Minute), ClearedAt: &clear},
		{Kind: alerting.AlertQuiet, RaisedAt: trip.StartTime.Add(12 * time.Minute)},
	}}
	ui := newTestAdminUI(t)
	ui.tripTrails = &apitest.FakeTripTrailStore{Trip: &trip, Points: points}
	ui.reports, ui.tripAlerts = r, alerts
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/trips/1")
	assert.Equal(t, trip.ID, alerts.tripID)
	assert.Equal(t, trip.StartTime, alerts.startedAt)
	assert.Equal(t, end, alerts.endedAt)
	assert.Contains(t, body, `<h3 id="trip-alerts-h">Recorded alerts</h3>`)
	assert.Contains(t, body, "Off route")
	assert.Contains(t, body, "08:01:00")
	assert.Contains(t, body, "08:06:00")
	assert.Contains(t, body, `data-label="Lasted">5 min`)
	assert.Contains(t, body, "Gone quiet")
	assert.Contains(t, body, `data-label="Cleared"><span class="muted">Open</span>`)
}

func TestTripDetailPage_ActiveTrip(t *testing.T) {
	r, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	trip.Status = "active"
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, r)

	body := getAdminPage(t, mux, "/admin/trips/1")
	assert.Contains(t, body, `action="/admin/trips/1/end"`, "End trip, through the Trips page's handler")
	assert.Contains(t, body, `<form method="post" action="/admin/trips/1/end" data-confirm="End this trip?" data-confirm-text="Do this only when the driver's phone cannot end it. The driver can then start a new trip." data-confirm-ok="End trip">`)
	assert.Contains(t, body, `<span class="pill pill-ok">Running</span>`)
	assert.Contains(t, body, "so far")
	assert.Contains(t, body, `<p class="card-note">Scheduled 08:00 to 08:10.</p>`, "a running trip has not reached its last stop, so the line stops at the times")
	assert.Contains(t, body, "New reports are added every 10 seconds.")
	assert.True(t, pageTripMap(t, body).Active, "the script fetches the trail again")
}

// TestTripDetail_VehicleIDWhenItDiffers: the stat strip names the vehicle's id
// only when its label is something else, so a vehicle with no label of its own
// is not named twice.
func TestTripDetail_VehicleIDWhenItDiffers(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip, points := fixtureTrip(t, ix, 1)
	trip.VehicleLabel = trip.VehicleID

	body := renderTripDetailContent(t, newTripDetail(trip, points, ix, reportertest.Settings, 5*time.Minute, reportingtest.ReportFixtureNow))
	assert.NotContains(t, body, "<dt>Vehicle ID</dt>")
	assert.Contains(t, body, "bus-T1", "the label, which is the id")
}

func TestTripDetailPage_Gaps(t *testing.T) {
	r, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	// The phone is silent for six minutes from 07:58.
	points = reportingtest.WithoutFixes(points, reportingtest.ReportDayStart, reportingtest.HMS(7, 58, 0), reportingtest.HMS(8, 4, 10))
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, r)

	body := getAdminPage(t, mux, "/admin/trips/1")
	assert.Contains(t, body, "07:58:00")
	assert.Contains(t, body, "08:04:10")
	assert.Contains(t, body, "6 min")
	assert.Regexp(t, `data-gap="\d+"`, body, "a button to show it on the map")
}

func TestTripsPage_LinksTheTripPage(t *testing.T) {
	ui := newTestAdminUI(t)
	start := time.Date(2026, 1, 2, 7, 0, 0, 0, time.UTC)
	ui.trips = &apitest.FakeTripLister{Trips: []model.TripSummary{{ID: 42, VehicleID: "bus-1", VehicleLabel: "Bus One", StartTime: start, Status: "active"}}}
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/trips")
	assert.Contains(t, body, `<a class="row-link" href="/admin/trips/42"><span class="hide-phone">Trip 42</span><span class="only-phone">Bus One</span></a>`)
	assert.Contains(t, body, `<a class="icon-btn" href="/admin/trips/42" aria-label="Open trip 42">`)
	assert.NotContains(t, body, "/admin/map?trip_id=", "a trip opens on its own page, not on the live map")
}

type pagedOnlyTrailStore struct {
	*apitest.FakeTripTrailStore
	listAllCalled bool
}

func (p *pagedOnlyTrailStore) ListTripLocations(_ context.Context, _ int64) ([]model.LocationPoint, error) {
	p.listAllCalled = true
	return nil, errors.New("ListTripLocations should not be called by tripDetailPage")
}

// longTrail is a trail with more reports than one page holds, a second apart.
func longTrail() []model.LocationPoint {
	points := make([]model.LocationPoint, api.MaxHistoryLimit+5)
	base := reportingtest.ReportDayStart.Add(8 * time.Hour)
	for i := range points {
		ts := base.Add(time.Duration(i) * time.Second)
		points[i] = model.LocationPoint{
			ID:         int64(i + 1),
			Latitude:   47.6,
			Longitude:  -122.3,
			Timestamp:  ts.Unix(),
			ReceivedAt: ts,
		}
	}
	return points
}

func TestTripDetailPage_LongTrailHasNoNotice(t *testing.T) {
	r, reports, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, _ := fixtureTrip(t, ix, 1)
	points := longTrail()
	reports.Trails[trip.ID] = points

	fake := &pagedOnlyTrailStore{
		FakeTripTrailStore: &apitest.FakeTripTrailStore{Trip: &trip, Points: points},
	}
	mux := newTripDetailMux(t, fake, r)

	body := getAdminPage(t, mux, "/admin/trips/1")
	assert.False(t, fake.listAllCalled, "the trail the page reads is capped")
	assert.Contains(t, body, fmt.Sprintf("<dt>Reports</dt><dd>%d <span", len(points)))
	assert.Contains(t, body, "Download CSV in 2 parts:")
	assert.Contains(t, body, fmt.Sprintf("from=%d", points[0].Timestamp))
	assert.Contains(t, body, fmt.Sprintf("from=%d", points[api.MaxHistoryLimit].Timestamp))
	assert.NotContains(t, body, "Server-rendered summaries cover the first")
	assert.NotContains(t, body, "Only the first")
	assert.NotContains(t, body, "Showing gaps from the first")
}

// TestTripDetailPage_TruncatedTrail: a trip with more reports than the trail
// read for it says that its summaries stop short.
func TestTripDetailPage_TruncatedTrail(t *testing.T) {
	r, reports, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, _ := fixtureTrip(t, ix, 1)
	points := longTrail()
	read := len(points) - 2
	reports.Trails[trip.ID] = points[:read]
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: points}, r)

	body := getAdminPage(t, mux, "/admin/trips/1")
	assert.Contains(t, body, fmt.Sprintf("<dt>Reports</dt><dd>%d+", read))
	assert.Contains(t, body, fmt.Sprintf("Server-rendered summaries cover the first %d reports; the map replay loads the full trail.", read))
	assert.Contains(t, body, "Download CSV in 2 parts:")
	assert.Contains(t, body, fmt.Sprintf("Only the first %d reports were loaded for this page; later stops may not be reflected here.", read))
	assert.Contains(t, body, fmt.Sprintf("Showing gaps from the first %d reports only.", read))
}

// TestTripDetailPage_LongTripAgreesWithTheTripsList: the stops passed after a
// trip's first page of reports count, so its page heads with the lateness the
// Trips list shows. The whole first page here is from before the vehicle left
// its first stop.
func TestTripDetailPage_LongTripAgreesWithTheTripsList(t *testing.T) {
	ix := reportingtest.ReportFixtureIndex(t)
	trip, points := runningFixtureTrip(t, ix, 3, reportingtest.HMS(11, 12, 30))
	waiting := make([]model.LocationPoint, api.MaxHistoryLimit)
	for i := range waiting {
		waiting[i] = points[0]
	}
	points = append(waiting, points...)

	ui := newTestAdminUI(t)
	ui.trips = &apitest.FakeTripLister{Trips: []model.TripSummary{trip}}
	ui.tripTrails = &apitest.FakeTripTrailStore{Trip: &trip, Points: points}
	ui.reports = reporting.NewServiceReporter(&reportertest.Store{Trails: map[int64][]model.LocationPoint{trip.ID: points}},
		func() *rider.Index { return ix }, reportertest.Settings)
	mux := http.NewServeMux()
	RegisterAdminUI(mux, ui)

	assert.Contains(t, tripListStatus(t, getAdminPage(t, mux, "/admin/trips"), trip.ID), "7:06 late")
	assert.Contains(t, getAdminPage(t, mux, "/admin/trips/3"), `<span class="pill pill-late">7:06 late at the last stop</span>`)
}

func TestTripDetailPage_LongTrailReadFails(t *testing.T) {
	r, reports, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, _ := fixtureTrip(t, ix, 1)
	reports.SetTrailErr(errors.New("connection refused"))
	mux := newTripDetailMux(t, &apitest.FakeTripTrailStore{Trip: &trip, Points: longTrail()}, r)

	w := requestAdminPage(t, mux, "/admin/trips/1")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "connection refused")
}

func TestTripCSVPartsFromCounts_SameSecondAndOverflow(t *testing.T) {
	t.Run("keeps same-second reports together", func(t *testing.T) {
		counts := make([]store.TripTimestampCount, 0, api.MaxHistoryLimit)
		for i := range api.MaxHistoryLimit - 1 {
			counts = append(counts, store.TripTimestampCount{Timestamp: int64(1000 + i), Count: 1})
		}
		counts = append(counts, store.TripTimestampCount{Timestamp: int64(1000 + api.MaxHistoryLimit - 1), Count: 3})

		parts := tripCSVPartsFromCounts(1, counts, time.UTC)
		require.Len(t, parts, 2)
		assert.Contains(t, parts[0].URL, "from=1000")
		assert.Contains(t, parts[0].URL, fmt.Sprintf("to=%d", 1000+api.MaxHistoryLimit-2))
		assert.Contains(t, parts[1].URL, fmt.Sprintf("from=%d", 1000+api.MaxHistoryLimit-1))
		assert.Contains(t, parts[1].URL, fmt.Sprintf("to=%d", 1000+api.MaxHistoryLimit-1))
	})

	t.Run("keeps single second exceeding limit in one part", func(t *testing.T) {
		counts := []store.TripTimestampCount{
			{Timestamp: 2000, Count: api.MaxHistoryLimit + 200},
			{Timestamp: 2001, Count: 5},
		}

		parts := tripCSVPartsFromCounts(1, counts, time.UTC)
		require.Len(t, parts, 2)
		assert.Contains(t, parts[0].URL, "from=2000")
		assert.Contains(t, parts[0].URL, "to=2000")
		assert.Contains(t, parts[1].URL, "from=2001")
		assert.Contains(t, parts[1].URL, "to=2001")
	})
}

func TestTripDetailPage_UntruncatedTrailHasNoNotice(t *testing.T) {
	r, _, ix := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	trip, points := fixtureTrip(t, ix, 1)
	require.LessOrEqual(t, len(points), api.MaxHistoryLimit)

	fake := &pagedOnlyTrailStore{
		FakeTripTrailStore: &apitest.FakeTripTrailStore{Trip: &trip, Points: points},
	}
	mux := newTripDetailMux(t, fake, r)

	body := getAdminPage(t, mux, "/admin/trips/1")
	assert.False(t, fake.listAllCalled)
	assert.NotContains(t, body, "Server-rendered summaries cover the first")
	assert.NotContains(t, body, "Only the first")
	assert.NotContains(t, body, "Showing gaps from the first")
}
