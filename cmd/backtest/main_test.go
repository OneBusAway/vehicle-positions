package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// slowDay is one run of five stops five minutes apart that reaches the third
// two minutes late and stays two minutes late.
func slowDay(date string) string {
	return date + ",T,1,A,8:00:00,8:00:00\n" +
		date + ",T,2,B,8:05:00,8:05:00\n" +
		date + ",T,3,C,8:10:00,8:12:00\n" +
		date + ",T,4,D,8:15:00,8:17:00\n" +
		date + ",T,5,E,8:20:00,8:22:00\n"
}

func writeEvents(t *testing.T, days ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "events.csv")
	body := "service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n"
	for _, day := range days {
		body += slowDay(day)
	}
	require.NoError(t, os.WriteFile(file, []byte(body), 0o600))
	return file
}

// fixtureDay is the report fixture's schedule, its day of trips and their
// trails. The fixture feed is read by a path from a package of internal/, so
// the test moves there for the rest of its run.
func fixtureDay(t *testing.T) (*rider.Index, []model.TripSummary, map[int64][]model.LocationPoint, []byte) {
	t.Helper()
	t.Chdir(filepath.Join("..", "..", "internal", "reporting"))
	ix := reportingtest.ReportFixtureIndex(t)
	trips, trails := reportingtest.ReportFixtureTrips(t, ix)
	return ix, trips, trails, reportingtest.ReportFixtureZip(t, nil)
}

func backtest(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := run(context.Background(), args, &out)
	return out.String(), err
}

// lineOf is the fields of the line of out that starts with label.
func lineOf(t *testing.T, out, label string) []string {
	t.Helper()
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, label) {
			return strings.Fields(strings.TrimPrefix(line, label))
		}
	}
	require.Failf(t, "no line", "no line starts with %q in:\n%s", label, out)
	return nil
}

// Two days of the same slow run, ten predictions each. The timetable misses
// by two minutes on the nine of them for C, D and E: 108 s a prediction. The
// delay measured misses by that on the six made at A and B, before the
// vehicle is late: 72 s. The first day is predicted with nothing learned, so
// the learned prediction is the same 72 s; the second knows the stretch from
// B to C and misses by 50 s (TestRun_EventsScoredFromADay), 61 s over the two.
func TestRun_Events(t *testing.T) {
	file := writeEvents(t, "2026-09-02", "2026-09-03")

	out, err := backtest(t, "-events", file, "-timezone", "Africa/Nairobi")

	require.NoError(t, err)
	assert.Contains(t, out, "runs replayed 2, stretches learned 8, predictions scored 20\n")
	assert.Equal(t, []string{"20", "108", "(125)", "72", "(125)", "61", "(125)", "15.4%", "lower"}, lineOf(t, out, "all"))
	assert.Equal(t, lineOf(t, out, "all"), lineOf(t, out, "week 1 "), "both days are in the first week")
	assert.Equal(t, []string{"0"}, lineOf(t, out, "under 5 min"))
	assert.Equal(t, "8", lineOf(t, out, "5 to 10 min")[0])
	assert.Equal(t, "10", lineOf(t, out, "10 to 20 min")[0])
	assert.Equal(t, "2", lineOf(t, out, "20 to 40 min")[0])
	assert.Equal(t, []string{"0"}, lineOf(t, out, "over 40 min"))
	assert.Contains(t, out, "learned was the closer in 30% of predictions; with delay was closer by over a minute in 0%\n")
}

// Scored from the second day, the first only teaches: one drive of 420 s for
// 300 makes the stretch (420 + 5*(300+20))/6 = 336.7 s, so the six
// predictions across it miss by 83 s where the delay alone misses by 120,
// which is 49.8 s over the ten where the delay alone has 72.
func TestRun_EventsScoredFromADay(t *testing.T) {
	file := writeEvents(t, "2026-09-02", "2026-09-03")

	out, err := backtest(t, "-events", file, "-timezone", "Africa/Nairobi", "-score-from", "2026-09-03")

	require.NoError(t, err)
	assert.Contains(t, out, "runs replayed 2, stretches learned 8, predictions scored 10\n")
	assert.Equal(t, []string{"10", "108", "(125)", "72", "(125)", "50", "(85)", "30.8%", "lower"}, lineOf(t, out, "all"))
}

// New York's clocks went forward on Sunday 8 March 2026, so that service day
// began at 23:00 on the 7th. Taught by the Sunday before and scored from the
// 8th, its run is scored as the run of 3 September is in
// TestRun_EventsScoredFromADay.
func TestRun_EventsScoredFromTheDayAClockGoesForward(t *testing.T) {
	file := writeEvents(t, "2026-03-01", "2026-03-08")

	out, err := backtest(t, "-events", file, "-timezone", "America/New_York", "-score-from", "2026-03-08")

	require.NoError(t, err)
	assert.Contains(t, out, "runs replayed 2, stretches learned 8, predictions scored 10\n")
	assert.Equal(t, []string{"10", "108", "(125)", "72", "(125)", "50", "(85)", "30.8%", "lower"}, lineOf(t, out, "all"))
}

func TestRun_SaysWhenLearnedIsWorse(t *testing.T) {
	file := filepath.Join(t.TempDir(), "events.csv")
	onTime := "2026-09-03,T,1,A,8:00:00,8:00:00\n2026-09-03,T,2,B,8:05:00,8:05:00\n2026-09-03,T,3,C,8:10:00,8:10:00\n2026-09-03,T,4,D,8:15:00,8:15:01\n2026-09-03,T,5,E,8:20:00,8:20:00\n"
	body := "service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n" + slowDay("2026-09-02") + onTime
	require.NoError(t, os.WriteFile(file, []byte(body), 0o600))

	out, err := backtest(t, "-events", file, "-timezone", "UTC", "-score-from", "2026-09-03")

	require.NoError(t, err)
	all := lineOf(t, out, "all")
	require.Len(t, all, 9)
	assert.Equal(t, "HIGHER", all[8])
}

func TestRun_NothingToScore(t *testing.T) {
	file := filepath.Join(t.TempDir(), "events.csv")
	require.NoError(t, os.WriteFile(file, []byte("service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n2026-09-03,T,1,A,8:00:00,8:00:00\n"), 0o600))

	out, err := backtest(t, "-events", file, "-timezone", "UTC")

	require.NoError(t, err)
	assert.Contains(t, out, "runs replayed 1, stretches learned 0, predictions scored 0\n")
	assert.Contains(t, out, "nothing to score")
	assert.NotContains(t, out, "NaN")
}

func TestRun_SaysHowManyRowsItLeftOut(t *testing.T) {
	file := filepath.Join(t.TempDir(), "events.csv")
	body := "service_date,trip_id,stop_sequence,stop_id,scheduled,actual\n" + slowDay("2026-09-02") + "2026-09-02,T,5,E,8:20:00,8:30:00\n"
	require.NoError(t, os.WriteFile(file, []byte(body), 0o600))

	out, err := backtest(t, "-events", file, "-timezone", "UTC")

	require.NoError(t, err)
	assert.Contains(t, out, "1 rows repeat a stop_sequence of their run and were left out\n")
}

func TestRun_Refuses(t *testing.T) {
	file := writeEvents(t, "2026-09-02")
	bad := filepath.Join(t.TempDir(), "bad.csv")
	require.NoError(t, os.WriteFile(bad, []byte("service_date,trip_id\n"), 0o600))
	t.Setenv("DATABASE_URL", "")

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"neither source", nil, "give -database"},
		{"both sources", []string{"-database", "-events", file, "-timezone", "UTC"}, "give -database"},
		{"events with no timezone", []string{"-events", file}, "-events needs -timezone"},
		{"a timezone that is not one", []string{"-events", file, "-timezone", "Mars/Olympus"}, "-timezone:"},
		{"a day that is not one", []string{"-events", file, "-timezone", "UTC", "-score-from", "last week"}, `-score-from "last week" is not YYYY-MM-DD`},
		{"a file that is not there", []string{"-events", filepath.Join(t.TempDir(), "none.csv"), "-timezone", "UTC"}, "no such file"},
		{"a file that is not events", []string{"-events", bad, "-timezone", "UTC"}, "bad.csv: no stop_sequence column"},
		{"a database with no DATABASE_URL", []string{"-database"}, "DATABASE_URL, which is not set"},
		{"a flag it does not have", []string{"-fast"}, "flag provided but not defined"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := backtest(t, c.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
			assert.NotContains(t, out, "runs replayed")
		})
	}
}

// The fixture day in a database: seven runs with trails, T1 again the next
// morning with none, a trip the schedule no longer has and a trip of T2 on a
// day it does not run. The schedule is the one the server kept there.
//
// T1, RE, RL, RG and RM reach all three of their stops, two stretches and
// three predictions each: RG's phone is silent only while it stands at ST2,
// after reaching it. T3's four stops make three stretches and six
// predictions, and OB's five make four and ten.
func TestRun_Database(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	_, trips, trails, feed := fixtureDay(t)
	storetest.StoreReportDay(t, st, trips, trails)
	require.NoError(t, st.SaveGTFSFeed(ctx, "fixture", feed, rider.FeedValidators{}))
	t.Cleanup(func() {
		_, err := st.Pool().Exec(context.Background(), "DELETE FROM gtfs_feed_cache")
		require.NoError(t, err)
	})
	before := storetest.LearnedTrips(t, st)

	var out bytes.Buffer
	err := replayStore(ctx, &out, st, rider.DefaultThresholds().MaxShapeDistance, "", reportingtest.ReportDayStart.Add(72*time.Hour), "text")

	require.NoError(t, err)
	got := out.String()
	assert.Contains(t, got, "8 ended trips, of service days 2026-09-02 to 2026-09-03\n")
	assert.Contains(t, got, "1 ended trips are of a trip the schedule no longer has and were left out\n")
	assert.Contains(t, got, "1 ended trips started on no day their trip runs and were left out\n")
	assert.Contains(t, got, "runs replayed 8, stretches learned 17, predictions scored 31\n")
	assert.Equal(t, "31", lineOf(t, got, "all")[0])

	out.Reset()
	require.NoError(t, replayStore(ctx, &out, st, rider.DefaultThresholds().MaxShapeDistance, "", reportingtest.ReportDayStart.Add(72*time.Hour), "json"))
	var result jsonReport
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	assert.Equal(t, "database", result.Source)
	assert.Equal(t, 8, result.RunsReplayed)
	assert.Equal(t, 31, result.Overall.Predictions)
	assert.Equal(t, replayExclusions{UnknownScheduleTrips: 1, UnmatchedServiceDays: 1}, result.Excluded)
	assert.Equal(t, before, storetest.LearnedTrips(t, st), "a replay marks no trip learned")
	assert.Empty(t, storetest.SegmentTimes(t, st), "and keeps nothing")
}

// The trips come by when they started, and a replay wants them a service day
// at a time: RM and T3 start after midnight and are the day before's, and T1
// run the next morning is the day after's.
func TestListEndedRuns(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	ix, trips, trails, _ := fixtureDay(t)
	storetest.StoreReportDay(t, st, trips, trails)
	day := reportingtest.ReportDayStart
	// A trip still running has not ended.
	storetest.InsertReportTrip(t, st, storetest.SetupTripUser(t, st, "Driver Y", "y@test.com", "bus-y", "Bus Y"), "bus-y", "R1", "T4", day.Add(10*time.Hour), nil)

	ended, err := listEndedRuns(ctx, st, ix, 60, day.Add(72*time.Hour))

	require.NoError(t, err)
	var got []string
	for _, run := range ended.runs {
		got = append(got, run.trip.ID+" "+run.dayStart.Sub(day).String())
	}
	assert.Equal(t, []string{"T1 0s", "RE 0s", "RL 0s", "RG 0s", "OB 0s", "RM 0s", "T3 0s", "T1 24h0m0s"}, got)
	assert.Equal(t, 1, ended.unscheduled)
	assert.Equal(t, 1, ended.undated)
	first, last := ended.span()
	assert.True(t, first.Equal(day))
	assert.True(t, last.Equal(day.Add(24*time.Hour)))

	// A trip that starts after now is not one that has ended before it.
	morning, err := listEndedRuns(ctx, st, ix, 60, day.Add(hoursMinutes(8, 56)))
	require.NoError(t, err)
	require.Len(t, morning.runs, 2)
	assert.Equal(t, "RE", morning.runs[1].trip.ID)

	none, err := listEndedRuns(ctx, st, ix, 60, day)
	require.NoError(t, err)
	first, last = none.span()
	assert.True(t, first.IsZero())
	assert.True(t, last.IsZero())
}

// EM is scheduled at 00:20. Its run on the next day starts at 00:18, before
// the day before's T3, which leaves at 25:00: by when they started EM comes
// first, and by service day T3 does.
func TestListEndedRuns_AreByServiceDayNotByStart(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	t.Chdir(filepath.Join("..", "..", "internal", "reporting"))
	feed := reportingtest.ReportFixtureZip(t, func(name string, body []byte) []byte {
		switch name {
		case "trips.txt":
			body = append(body, "R1,WEEKDAY,EM,S1,North,0\n"...)
		case "stop_times.txt":
			body = append(body, "EM,00:20:00,00:20:00,ST1,1,0.000000\nEM,00:25:00,00:25:00,ST2,2,500.000000\nEM,00:30:00,00:30:00,ST3,3,1001.000000\n"...)
		}
		return body
	})
	ix, err := rider.IndexFromBytes(feed, "edited", ridertest.CatalogNow)
	require.NoError(t, err)
	day := reportingtest.ReportDayStart
	user := storetest.SetupTripUser(t, st, "Driver Z", "z@test.com", "bus-z", "Bus Z")
	for _, run := range []struct {
		trip  string
		start time.Duration
	}{{"T1", hoursMinutes(7, 58)}, {"EM", hoursMinutes(24, 18)}, {"T3", hoursMinutes(24, 58)}} {
		end := day.Add(run.start + 30*time.Minute)
		storetest.InsertReportTrip(t, st, user, "bus-z", "R1", run.trip, day.Add(run.start), &end)
	}

	ended, err := listEndedRuns(ctx, st, ix, 60, day.Add(72*time.Hour))

	require.NoError(t, err)
	var got []string
	for _, run := range ended.runs {
		got = append(got, run.trip.ID+" "+run.dayStart.Sub(day).String())
	}
	assert.Equal(t, []string{"T1 0s", "T3 0s", "EM 24h0m0s"}, got)
}

func hoursMinutes(h, m int) time.Duration {
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute
}

// brokenStore reads trips and no trails.
type brokenStore struct {
	*store.Store
}

func (brokenStore) ListTrails(context.Context, []int64) (map[int64][]model.LocationPoint, error) {
	return nil, errors.New("the database went away")
}

func TestRun_DatabaseThatCannotBeRead(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	storetest.ClearTripTestData(t, st)
	t.Cleanup(func() { storetest.ClearTripTestData(t, st) })
	_, err := st.Pool().Exec(ctx, "DELETE FROM gtfs_feed_cache")
	require.NoError(t, err)
	now := reportingtest.ReportDayStart.Add(72 * time.Hour)

	var out bytes.Buffer
	err = replayStore(ctx, &out, st, 60, "", now, "text")
	require.ErrorIs(t, err, store.ErrNoCachedGTFSFeed)

	_, trips, trails, feed := fixtureDay(t)
	storetest.StoreReportDay(t, st, trips, trails)
	require.NoError(t, st.SaveGTFSFeed(ctx, "fixture", feed, rider.FeedValidators{}))
	t.Cleanup(func() {
		_, err := st.Pool().Exec(context.Background(), "DELETE FROM gtfs_feed_cache")
		require.NoError(t, err)
	})

	out.Reset()
	err = replayStore(ctx, &out, brokenStore{st}, 60, "", now, "text")
	require.ErrorContains(t, err, "the database went away")
	assert.NotContains(t, out.String(), "runs replayed", "half a replay is not printed as a result")

	out.Reset()
	err = replayStore(ctx, &out, brokenStore{st}, 60, "", now, "json")
	require.ErrorContains(t, err, "the database went away")
	assert.Empty(t, out.String(), "a failed replay emits no JSON report")

	err = replayStore(ctx, &out, st, 60, "yesterday", now, "text")
	require.ErrorContains(t, err, "-score-from")
}
