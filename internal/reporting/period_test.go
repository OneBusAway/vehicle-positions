package reporting_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/reporting"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportertest"
	"github.com/OneBusAway/vehicle-positions/internal/reporting/reportingtest"
)

// TestServiceReporter_PeriodTotals: the days kept are read from the store
// and only the others are worked out, by the reporter or by the caller's
// own way of reading a day.
func TestServiceReporter_PeriodTotals(t *testing.T) {
	ctx := context.Background()
	// The fixture clock is on 4 September.
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	kept, err := r.Report(ctx, "2026-09-01")
	require.NoError(t, err)
	r.WaitForSaves()
	require.Equal(t, []string{"2026-09-01"}, reportertest.KeptDates(store))
	last := time.Date(2026, 9, 3, 0, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	var asked []string
	days, err := r.PeriodTotals(ctx, last, 3, func(ctx context.Context, day time.Time) (*reporting.ServiceReport, error) {
		mu.Lock()
		asked = append(asked, day.Format(reporting.ReportDateLayout))
		mu.Unlock()
		return r.Report(ctx, day.Format(reporting.ReportDateLayout))
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"2026-09-02", "2026-09-03"}, asked, "the kept day is not worked out")

	require.Len(t, days, 3)
	assert.Equal(t, []string{"2026-09-01", "2026-09-02", "2026-09-03"}, []string{days[0].Date, days[1].Date, days[2].Date}, "oldest first")
	assert.Equal(t, reporting.NewDayTotals(kept, reportertest.Settings), days[0])
	fixtureDay, err := r.Report(ctx, "2026-09-02")
	require.NoError(t, err)
	assert.Equal(t, reporting.NewDayTotals(fixtureDay, reportertest.Settings), days[1])
	assert.NotEmpty(t, days[1].Drivers)

	own, err := r.PeriodTotals(ctx, last, 3, nil)
	require.NoError(t, err)
	assert.Equal(t, days, own, "with no reader of the caller's, the reporter's own")
}

func TestServiceReporter_PeriodTotalsErrors(t *testing.T) {
	ctx := context.Background()
	r, store, _ := reportertest.NewFixtureReporter(t, reportingtest.ReportFixtureNow)
	last := time.Date(2026, 9, 3, 0, 0, 0, 0, time.UTC)

	failed := errors.New("statement timeout")
	_, err := r.PeriodTotals(ctx, last, 2, func(context.Context, time.Time) (*reporting.ServiceReport, error) {
		return nil, failed
	})
	assert.ErrorIs(t, err, failed, "a day that cannot be worked out fails the period")

	store.Mu.Lock()
	store.DaysErr = errors.New("database is away")
	store.Mu.Unlock()
	_, err = r.PeriodTotals(ctx, last, 2, nil)
	assert.ErrorIs(t, err, store.DaysErr, "as does not knowing which days are kept")
}
