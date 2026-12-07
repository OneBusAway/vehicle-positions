package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStore_ServiceDays: a day saved is read back as it was, a range is read
// with both ends and oldest first, a save replaces a day's row, and pruning
// removes only the days before the cutoff's date.
func TestStore_ServiceDays(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	// Days of their own, cleared after, since the test database is shared.
	day := func(d int) time.Time { return time.Date(2031, 3, d, 0, 0, 0, 0, time.UTC) }
	clear := func() {
		_, err := store.Pool().Exec(ctx, `DELETE FROM service_day_totals WHERE service_date BETWEEN $1 AND $2`, day(1), day(31))
		require.NoError(t, err)
	}
	clear()
	t.Cleanup(clear)

	busy := reporting.DayTotals{
		Version: reportertest.TotalsVersion,
		Routes: []reporting.RouteDayTotals{{RouteID: "R1", ShortName: "1", LongName: "Straight", Hours: []reporting.HourTotals{
			{Hour: 8, Scheduled: 2, Run: 1, OnTime: 5, Early: 1, Late: 2, Unknown: 1},
			{Hour: 25, Scheduled: 1},
		}, Gaps: []reporting.DirectionGapTotals{
			{DirectionID: ptr(0), Headsign: "North", Hours: []reporting.GapHourTotals{
				{Hour: 7, GapCounts: reporting.GapCounts{Gaps: 2, Bunched: 1, LongGaps: 1, Unknown: 1, SumGapS: 1200, SumGapSq: 1180800, SumScheduledS: 1200, SumScheduledSq: 720000}},
			}},
			{Headsign: "Loop", Hours: make([]reporting.GapHourTotals, 0)},
		}}},
		Arrivals:        []reporting.ArrivalMinute{{Minute: -3, Early: 1}, {Minute: 4, OnTime: 1, Late: 1}},
		ArrivalsLeftOut: 1,
		GapRatios:       []reporting.GapRatioCount{{Tenth: 2, Gaps: 1}, {Tenth: 18, Gaps: 1}},
		Drivers: []reporting.DriverDayTotals{{UserID: 7, Routes: []reporting.DriverRouteDayTotals{{RouteID: "R1", Hours: []reporting.DriverHourTotals{
			{Hour: 8, Trips: 3, Timetabled: 2, OnTime: 5, Early: 1, Late: 2, Unknown: 1, FirstOnTime: 1, FirstEarly: 1},
			{Hour: 25, Trips: 1, FirstLate: 1},
		}}}}},
	}
	quiet := reporting.DayTotals{Routes: make([]reporting.RouteDayTotals, 0), Arrivals: make([]reporting.ArrivalMinute, 0), GapRatios: make([]reporting.GapRatioCount, 0)}
	window := func(d time.Time, totals reporting.DayTotals, late time.Duration) reporting.StoredServiceDay {
		return reporting.StoredServiceDay{Date: d, OnTimeEarly: time.Minute, OnTimeLate: late, Totals: totals}
	}
	require.NoError(t, store.SaveServiceDay(ctx, window(day(3), busy, 5*time.Minute)))
	require.NoError(t, store.SaveServiceDay(ctx, window(day(5), quiet, 5*time.Minute)))
	require.NoError(t, store.SaveServiceDay(ctx, window(day(7), busy, 5*time.Minute)))

	got, err := store.ListServiceDays(ctx, day(3), day(5))
	require.NoError(t, err)
	busy.Date, quiet.Date = "2031-03-03", "2031-03-05"
	assert.Equal(t, []reporting.StoredServiceDay{window(day(3), busy, 5*time.Minute), window(day(5), quiet, 5*time.Minute)}, got,
		"both ends, oldest first; a day with no service is kept too")

	busy.Date = ""
	require.NoError(t, store.SaveServiceDay(ctx, window(day(5), busy, 3*time.Minute)))
	got, err = store.ListServiceDays(ctx, day(5), day(5))
	require.NoError(t, err)
	busy.Date = "2031-03-05"
	assert.Equal(t, []reporting.StoredServiceDay{window(day(5), busy, 3*time.Minute)}, got, "saved again, the row is replaced")

	n, err := store.PruneServiceDays(ctx, day(5).Add(15*time.Hour))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(1))
	got, err = store.ListServiceDays(ctx, day(1), day(31))
	require.NoError(t, err)
	kept := make([]time.Time, 0, len(got))
	for _, d := range got {
		kept = append(kept, d.Date)
	}
	assert.Equal(t, []time.Time{day(5), day(7)}, kept, "the cutoff's own day stays")
}

// A row whose totals do not decode, as one written before their shape changed
// would not, is left out of the range rather than failing it, and saving the
// day again replaces it.
func TestStore_ServiceDaysSkipsARowThatDoesNotDecode(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	day := func(d int) time.Time { return time.Date(2031, 4, d, 0, 0, 0, 0, time.UTC) }
	clear := func() {
		_, err := store.Pool().Exec(ctx, `DELETE FROM service_day_totals WHERE service_date BETWEEN $1 AND $2`, day(1), day(30))
		require.NoError(t, err)
	}
	clear()
	t.Cleanup(clear)

	kept := func(d time.Time) reporting.StoredServiceDay {
		return reporting.StoredServiceDay{Date: d, OnTimeEarly: time.Minute, OnTimeLate: 5 * time.Minute,
			Totals: reporting.DayTotals{Routes: []reporting.RouteDayTotals{{RouteID: "R1", Hours: []reporting.HourTotals{{Hour: 8, Scheduled: 1}}}}, Arrivals: make([]reporting.ArrivalMinute, 0)}}
	}
	require.NoError(t, store.SaveServiceDay(ctx, kept(day(3))))
	require.NoError(t, store.SaveServiceDay(ctx, kept(day(5))))
	_, err := store.Pool().Exec(ctx, `INSERT INTO service_day_totals (service_date, on_time_early_s, on_time_late_s, totals)
		VALUES ($1, 60, 300, '{"routes": 5}')`, day(4))
	require.NoError(t, err)

	got, err := store.ListServiceDays(ctx, day(3), day(5))
	require.NoError(t, err, "one bad row does not fail the range")
	dates := func(days []reporting.StoredServiceDay) []time.Time {
		out := make([]time.Time, 0, len(days))
		for _, d := range days {
			out = append(out, d.Date)
		}
		return out
	}
	assert.Equal(t, []time.Time{day(3), day(5)}, dates(got), "the bad row is left out")

	require.NoError(t, store.SaveServiceDay(ctx, kept(day(4))))
	got, err = store.ListServiceDays(ctx, day(3), day(5))
	require.NoError(t, err)
	assert.Equal(t, []time.Time{day(3), day(4), day(5)}, dates(got), "worked out again, it is replaced")
}

// TestStore_ListUserNames: the names come back by id, as the accounts have
// them now, and an id with no account is left out.
func TestStore_ListUserNames(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	emails := []string{"names-asha@example.com", "names-brian@example.com"}
	storetest.CleanupTestUsers(t, store, emails...)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, emails...) })
	asha, err := store.CreateUser(ctx, "Asha", emails[0], "securepass", "driver")
	require.NoError(t, err)
	brian, err := store.CreateUser(ctx, "Brian", emails[1], "securepass", "driver")
	require.NoError(t, err)

	names, err := store.ListUserNames(ctx, []int64{asha.ID, brian.ID, -1})
	require.NoError(t, err)
	assert.Equal(t, map[int64]string{asha.ID: "Asha", brian.ID: "Brian"}, names)

	_, err = store.Pool().Exec(ctx, `UPDATE users SET name = 'Asha Mwangi' WHERE id = $1`, asha.ID)
	require.NoError(t, err)
	names, err = store.ListUserNames(ctx, []int64{asha.ID})
	require.NoError(t, err)
	assert.Equal(t, map[int64]string{asha.ID: "Asha Mwangi"}, names, "renamed, the new name")

	names, err = store.ListUserNames(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, names)
}
