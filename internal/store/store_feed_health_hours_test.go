package store_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/feedhealth"
	"github.com/OneBusAway/vehicle-positions/internal/feedhealth/feedhealthtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// feedHealthTestHour is an hour of the database's own for these tests, cleared
// before and after them, since the test database is shared.
var feedHealthTestHour = time.Date(2031, 4, 10, 12, 0, 0, 0, time.UTC)

func clearFeedHealthHours(t *testing.T, store *Store) {
	t.Helper()
	clear := func() {
		_, err := store.Pool().Exec(context.Background(), `DELETE FROM feed_health_hours WHERE hour BETWEEN $1 AND $2`,
			feedHealthTestHour.Add(-30*24*time.Hour), feedHealthTestHour.Add(30*24*time.Hour))
		require.NoError(t, err)
	}
	clear()
	t.Cleanup(clear)
}

// TestStore_FeedHealthHours: an hour saved is read back as it was, a range is
// read with both ends and oldest first, a save replaces the hour's row, and
// pruning removes only the hours before the cutoff.
func TestStore_FeedHealthHours(t *testing.T) {
	store := storetest.New(t)
	clearFeedHealthHours(t, store)
	ctx := context.Background()
	at := func(h int) time.Time { return feedHealthTestHour.Add(time.Duration(h) * time.Hour) }

	busy := func(h int) feedhealth.HealthHour {
		return feedhealth.HealthHour{
			Hour:     at(h),
			Reports:  feedhealth.ReportOutcomes{Accepted: 3600, Ignored: 9, Invalid: 2, Unauthorized: 3, RateLimited: 4, ServerError: 5},
			Feed:     feedhealth.FeedOutcomes{Served: 1800, Refused: 6, Invalid: 7, ServerError: 8},
			Vehicles: 12,
		}
	}
	quiet := feedhealth.HealthHour{Hour: at(1)}
	require.NoError(t, store.SaveFeedHealthHour(ctx, busy(0)))
	require.NoError(t, store.SaveFeedHealthHour(ctx, quiet))
	require.NoError(t, store.SaveFeedHealthHour(ctx, busy(3)))

	got, err := store.ListFeedHealthHours(ctx, at(0), at(1))
	require.NoError(t, err)
	assert.Equal(t, []feedhealth.HealthHour{busy(0), quiet}, got, "both ends, oldest first; an hour of zeros is kept too")

	again := busy(1)
	again.Reports.Accepted = 1
	require.NoError(t, store.SaveFeedHealthHour(ctx, again))
	got, err = store.ListFeedHealthHours(ctx, at(1), at(1))
	require.NoError(t, err)
	assert.Equal(t, []feedhealth.HealthHour{again}, got, "saved again, the row is replaced")

	n, err := store.PruneFeedHealthHours(ctx, at(1).Add(30*time.Minute))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(2))
	got, err = store.ListFeedHealthHours(ctx, at(-24), at(24))
	require.NoError(t, err)
	assert.Equal(t, []feedhealth.HealthHour{busy(3)}, got, "only the hours that started before the cutoff go")
}

// TestFeedHealthHours_RestartReadsHistoryBack runs a server for two hours,
// stops it, and starts another: the second lists the first's hours from the
// database, and carries on the hour the first stopped in.
func TestFeedHealthHours_RestartReadsHistoryBack(t *testing.T) {
	store := storetest.New(t)
	clearFeedHealthHours(t, store)
	ctx := context.Background()
	clock := feedhealthtest.NewHealthTestClock(feedHealthTestHour.Add(20 * time.Minute))

	first := feedhealth.NewFeedHealth(clock.Now)
	writer := feedhealth.StartHealthHours(ctx, first, store, time.Hour)
	for range 5 {
		feedhealthtest.Record(first, feedhealth.HealthReports, http.StatusCreated)
	}
	feedhealthtest.Record(first, feedhealth.HealthFeed, http.StatusUnauthorized)
	feedhealthtest.SendReport(t, first, "/api/v1/locations", "bus-1", http.StatusCreated)
	clock.Advance(time.Hour)
	feedhealthtest.Record(first, feedhealth.HealthReports, http.StatusInternalServerError)
	writer.Stop()

	clock.Advance(5 * time.Minute)
	second := feedhealth.NewFeedHealth(clock.Now)
	writer = feedhealth.StartHealthHours(ctx, second, store, time.Hour)
	t.Cleanup(writer.Stop)
	feedhealthtest.Record(second, feedhealth.HealthReports, http.StatusCreated)

	report := second.Report(ctx, 1)
	require.Empty(t, report.HoursError)
	hours := report.Hours
	require.Len(t, hours, 24)
	assert.Equal(t, feedhealth.HealthHour{
		Hour:     feedHealthTestHour,
		Reports:  feedhealth.ReportOutcomes{Accepted: 6},
		Feed:     feedhealth.FeedOutcomes{Refused: 1},
		Vehicles: 1,
	}, hours[22], "the hour the first server closed")
	assert.Equal(t, feedhealth.HealthHour{
		Hour:    feedHealthTestHour.Add(time.Hour),
		Reports: feedhealth.ReportOutcomes{Accepted: 1, ServerError: 1},
	}, hours[23], "the hour it stopped in, carried on")
	assert.Equal(t, feedhealth.HealthHour{Hour: feedHealthTestHour.Add(-time.Hour)}, hours[21])

	clock.Advance(time.Hour)
	writer.Stop()
	got, err := store.ListFeedHealthHours(ctx, feedHealthTestHour.Add(time.Hour), feedHealthTestHour.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, []feedhealth.HealthHour{hours[23]}, got, "saved at its close with both servers' counts")
}
