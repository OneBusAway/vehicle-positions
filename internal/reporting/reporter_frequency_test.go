package reporting_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// demoReportDay is a Wednesday of the demo feed (docs/demo.md), whose three
// routes run from a timetable every 15 minutes around the clock.
var demoReportDay = time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)

// demoDayRuns drives most of the demo feed's trips on demoReportDay: each
// trip off schedule by its own amount, drifting along the way, some with the
// phone silent for a stretch, some run twice and some not at all, plus the
// next day's run of some of them, which the day must leave out.
func demoDayRuns(t *testing.T, ix *rider.Index) ([]model.TripSummary, map[int64][]model.LocationPoint) {
	t.Helper()
	date := demoReportDay.Format(model.GtfsDateLayout)
	dayStart, err := rider.ServiceDayStart(date, ix.Timezone())
	require.NoError(t, err)
	var trips []model.TripSummary
	trails := make(map[int64][]model.LocationPoint)
	add := func(trip *rider.TripInfo, dayStart time.Time, legs []reportingtest.ReportLeg, silent bool) {
		id := int64(len(trips) + 1)
		points := reportingtest.DriveTrip(trip, dayStart, legs, nil)
		if silent {
			mid := (legs[0].At + legs[len(legs)-1].At) / 2
			points = reportingtest.WithoutFixes(points, dayStart, mid-3*time.Minute, mid+3*time.Minute)
		}
		trips = append(trips, model.TripSummary{
			ID: id, VehicleID: fmt.Sprintf("bus-%d", id), VehicleLabel: fmt.Sprintf("Bus %d", id),
			DriverName: "Driver", RouteID: trip.RouteID, GtfsTripID: trip.ID,
			StartTime: dayStart.Add(legs[0].At), Status: "completed",
		})
		trails[id] = points
	}
	i := 0
	for _, route := range ix.Routes() {
		for _, trip := range ix.TripsOnRoute(route.ID, date) {
			i++
			if i%6 == 0 {
				continue
			}
			offset := time.Duration((i*37)%13-4)*time.Minute + time.Duration((i*17)%60)*time.Second
			drift := time.Duration(i%5-2) * 20 * time.Second
			legs := []reportingtest.ReportLeg{{At: trip.StopTimes[0].Departure + offset - 2*time.Minute, Along: trip.StopTimes[0].AlongShape}}
			for k, stop := range trip.StopTimes {
				shift := offset + time.Duration(k)*drift
				legs = append(legs, reportingtest.ReportLeg{At: stop.Arrival + shift, Along: stop.AlongShape}, reportingtest.ReportLeg{At: stop.Departure + shift, Along: stop.AlongShape})
			}
			add(trip, dayStart, legs, i%7 == 3)
			if i%11 == 5 {
				add(trip, dayStart, legs, false)
			}
			if i%9 == 0 {
				add(trip, dayStart.AddDate(0, 0, 1), legs, false)
			}
		}
	}
	return trips, trails
}

// TestServiceReporter_DemoDayIsUnchanged: on a feed with no frequencies.txt
// the day's report and its kept totals are exactly what they were before
// trips in frequencies.txt were counted by run, at c9c9b691. The route lines
// say it readably; the digest covers every trip's times, runs and verdicts,
// every hour of the totals and the arrival minutes. The gaps between vehicles
// came later and are measured only on trips in frequencies.txt and on
// timetables every 12 minutes or more often, so the feed, every 15 minutes,
// has none, and the digest takes the totals in the shape they had then.
func TestServiceReporter_DemoDayIsUnchanged(t *testing.T) {
	zip, err := os.ReadFile("../../demo/gtfs.zip")
	require.NoError(t, err)
	ix, err := rider.IndexFromBytes(zip, "demo", ridertest.CatalogNow)
	require.NoError(t, err)
	trips, trails := demoDayRuns(t, ix)
	store := &reportertest.Store{Trips: trips, Trails: trails}
	r := reporting.NewServiceReporter(store, func() *rider.Index { return ix }, reportertest.Settings)
	r.SetClock(func() time.Time { return demoReportDay.AddDate(0, 0, 3) })

	rep, err := r.Report(context.Background(), demoReportDay.Format(reporting.ReportDateLayout))
	require.NoError(t, err)
	totals := reporting.NewDayTotals(rep, reportertest.Settings)

	routes := make([]string, 0, len(rep.Routes))
	digest := sha256.New()
	for _, route := range rep.Routes {
		routes = append(routes, fmt.Sprintf("%s scheduled %d run %d stops %d/%d/%d/%d",
			route.RouteID, route.TripsScheduled, route.TripsRun, route.StopsOnTime, route.StopsEarly, route.StopsLate, route.StopsUnknown))
		for _, trip := range route.Trips {
			// A run as it was then, before it named its driver's user id.
			type runThen struct {
				ID                                  int64
				VehicleID, VehicleLabel, DriverName string
			}
			runs := make([]runThen, 0, len(trip.Runs))
			for _, run := range trip.Runs {
				runs = append(runs, runThen{run.ID, run.VehicleID, run.VehicleLabel, run.DriverName})
			}
			fmt.Fprintf(digest, "%s %d %d %v %v %v %d/%d/%d/%d\n", trip.GtfsTripID,
				trip.ScheduledDeparture.Unix(), trip.ScheduledArrival.Unix(), runs,
				deref(trip.DepartureDeviationS), deref(trip.ArrivalDeviationS),
				trip.StopsOnTime, trip.StopsEarly, trip.StopsLate, trip.StopsUnknown)
		}
	}
	type routeTotalsThen struct {
		RouteID   string                 `json:"route_id"`
		ShortName string                 `json:"short_name"`
		LongName  string                 `json:"long_name"`
		Hours     []reporting.HourTotals `json:"hours"`
	}
	then := make([]routeTotalsThen, 0, len(totals.Routes))
	for i, route := range totals.Routes {
		assert.Empty(t, rep.Routes[i].Gaps, route.RouteID)
		assert.Empty(t, route.Gaps, route.RouteID)
		then = append(then, routeTotalsThen{route.RouteID, route.ShortName, route.LongName, route.Hours})
	}
	assert.Empty(t, totals.GapRatios)
	for _, part := range []any{then, totals.Arrivals, totals.ArrivalsLeftOut, rep.ServiceEnds().Unix()} {
		b, err := json.Marshal(part)
		require.NoError(t, err)
		digest.Write(b)
	}

	assert.Equal(t, []string{
		"R1 scheduled 200 run 167 stops 572/291/425/215",
		"R2 scheduled 200 run 167 stops 584/298/405/216",
		"R3 scheduled 200 run 166 stops 755/455/574/42",
	}, routes)
	assert.Equal(t, "0330a9e9db2362ee60a87f8e188671539b6fe7b1c3e39fe4484ff237f7b2fad4", hex.EncodeToString(digest.Sum(nil)))
}

func deref(p *int) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

// TestServiceReporter_HeadwayTripsCountRuns: a trip in frequencies.txt counts
// the runs its windows schedule and the runs that ran, by headway or at exact
// times, and none of its stops is judged against its pattern's times.
func TestServiceReporter_HeadwayTripsCountRuns(t *testing.T) {
	rep, ix := reportertest.HeadwayDay(t)
	dayStart := reportingtest.ReportDayStart.In(ix.Timezone())

	r4 := reportertest.Route(t, rep, "R4")
	assert.Equal(t, 25+3, r4.TripsScheduled, "HW's 12, 8 and 5 runs and HX's 3")
	assert.Equal(t, 7+1, r4.TripsRun)
	assert.Equal(t, [4]int{0, 0, 0, 0}, [4]int{r4.StopsOnTime, r4.StopsEarly, r4.StopsLate, r4.StopsUnknown})
	assert.Nil(t, r4.OnTimePercent)
	assert.Nil(t, r4.UnknownPercent)

	hw := reportertest.Trip(t, r4, "HW")
	assert.Len(t, hw.Runs, 7, "the next morning's run is the next day's")
	assert.Nil(t, hw.DepartureDeviationS)
	assert.Nil(t, hw.ArrivalDeviationS)
	assert.Equal(t, [4]int{0, 0, 0, 0}, [4]int{hw.StopsOnTime, hw.StopsEarly, hw.StopsLate, hw.StopsUnknown})
	assert.Nil(t, hw.OnTimePercent)
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(6, 0, 0)), hw.ScheduledDeparture, 0, "the first run's departure")
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(25, 40, 0)), hw.ScheduledArrival, 0, "the 25:30 run's arrival")
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(25, 40, 0)), rep.ServiceEnds(), 0, "the day is not settled before its last run ends")

	window := func(from, to time.Duration, every time.Duration, exact bool) reporting.FrequencyWindow {
		return reporting.FrequencyWindow{Start: dayStart.Add(from), End: dayStart.Add(to), HeadwayS: int(every / time.Second), ExactTimes: exact}
	}
	require.NotNil(t, hw.Frequencies)
	assert.Equal(t, []reporting.FrequencyWindow{
		window(reportingtest.HMS(6, 0, 0), reportingtest.HMS(8, 0, 0), 10*time.Minute, false),
		window(reportingtest.HMS(19, 0, 0), reportingtest.HMS(21, 0, 0), 15*time.Minute, false),
		window(reportingtest.HMS(23, 30, 0), reportingtest.HMS(26, 0, 0), 30*time.Minute, false),
	}, hw.Frequencies.Windows)
	assert.Equal(t, [2]int{25, 7}, [2]int{hw.Frequencies.RunsScheduled, hw.Frequencies.RunsRun})

	hx := reportertest.Trip(t, r4, "HX")
	require.Len(t, hx.Runs, 1)
	require.NotNil(t, hx.Frequencies)
	assert.Equal(t, []reporting.FrequencyWindow{window(reportingtest.HMS(9, 0, 0), reportingtest.HMS(10, 0, 0), 20*time.Minute, true)}, hx.Frequencies.Windows)
	assert.Equal(t, [2]int{3, 1}, [2]int{hx.Frequencies.RunsScheduled, hx.Frequencies.RunsRun})
	assert.Equal(t, [4]int{0, 0, 0, 0}, [4]int{hx.StopsOnTime, hx.StopsEarly, hx.StopsLate, hx.StopsUnknown},
		"81 minutes after its pattern, but no timetable to be late against")
	assert.Nil(t, hx.DepartureDeviationS)
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 0, 0)), hx.ScheduledDeparture, 0, "its first run's, not its pattern's 08:00")
	assert.WithinDuration(t, reportingtest.ReportDayStart.Add(reportingtest.HMS(9, 50, 0)), hx.ScheduledArrival, 0, "the 09:40 run's arrival")

	encoded, err := json.Marshal(hx.Frequencies)
	require.NoError(t, err)
	assert.JSONEq(t, `{"windows":[{"start":"2026-09-02T09:00:00-07:00","end":"2026-09-02T10:00:00-07:00","headway_s":1200,"exact_times":true}],"runs_scheduled":3,"runs_run":1}`, string(encoded))
}

// TestServiceReporter_HeadwayTripsLeaveTheTimetabledOnesAlone: the other
// routes of the day are reported exactly as they are without route 4.
func TestServiceReporter_HeadwayTripsLeaveTheTimetabledOnesAlone(t *testing.T) {
	rep, _ := reportertest.HeadwayDay(t)
	plain, _, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	want, err := plain.Report(context.Background(), "2026-09-02")
	require.NoError(t, err)

	got := make([]reporting.RouteReport, 0, len(rep.Routes))
	for _, route := range rep.Routes {
		if route.RouteID != "R4" {
			got = append(got, route)
		}
	}
	assert.Equal(t, want.Routes, got)
	for _, route := range got {
		for _, trip := range route.Trips {
			assert.Nil(t, trip.Frequencies, trip.GtfsTripID)
		}
	}
	encoded, err := json.Marshal(reportertest.Trip(t, got[1], "T1"))
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"frequencies":null`)

	gotTotals, wantTotals := reporting.NewDayTotals(rep, reportertest.Settings), reporting.NewDayTotals(want, reportertest.Settings)
	assert.Equal(t, wantTotals.Arrivals, gotTotals.Arrivals, "a run with no timetable reaches its last stop neither early nor late")
	assert.Equal(t, wantTotals.ArrivalsLeftOut, gotTotals.ArrivalsLeftOut)
}

// TestNewDayTotals_HeadwayRunsByHour: the kept totals count a headway trip's
// runs in the hour each is scheduled to start, and each run that ran in the
// hour of the run it filled.
func TestNewDayTotals_HeadwayRunsByHour(t *testing.T) {
	rep, _ := reportertest.HeadwayDay(t)
	totals := reporting.NewDayTotals(rep, reportertest.Settings)
	assert.Equal(t, reporting.DayTotalsVersion, totals.Version)
	for _, route := range totals.Routes {
		if route.RouteID != "R4" {
			continue
		}
		assert.Equal(t, []reporting.HourTotals{
			{Hour: 6, Scheduled: 6, Run: 3},
			{Hour: 7, Scheduled: 6, Run: 1},
			{Hour: 9, Scheduled: 3, Run: 1},
			{Hour: 19, Scheduled: 4, Run: 1},
			{Hour: 20, Scheduled: 4, Run: 1},
			{Hour: 23, Scheduled: 1},
			{Hour: 24, Scheduled: 2, Run: 1},
			{Hour: 25, Scheduled: 2},
		}, route.Hours)
		row := route.AllCounts()
		row.Gaps = reporting.GapCounts{}
		assert.Equal(t, reporting.ReportCounts{Scheduled: 28, Run: 8}, row, "the hours add up to the route's row")
		return
	}
	t.Fatal("R4 is not in the totals")
}
