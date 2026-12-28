package store

import (
	"errors"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLikeSubstringPattern pins the escaping the free-text list filters rely
// on: LIKE metacharacters must survive as literals, or a search for "bus_1"
// silently matches "bus-1" and a search for "%" matches everything. The
// mixed case guards the replacement order — the backslash rule has to run
// before the escapes it would otherwise double.
func TestLikeSubstringPattern(t *testing.T) {
	tests := []struct {
		name string
		q    string
		want string
	}{
		{"plain text", "bus", `%bus%`},
		{"underscore is literal", "bus_1", `%bus\_1%`},
		{"percent is literal", "50%", `%50\%%`},
		{"backslash is escaped", `a\b`, `%a\\b%`},
		{"mixed metacharacters", `a\_b`, `%a\\\_b%`},
		{"empty", "", `%%`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, likeSubstringPattern(tt.q))
		})
	}
}

func TestInsertRidePointParam(t *testing.T) {
	acc := 4.5
	dev := -12
	pt := RidePointRecord{
		Latitude:                 47.61,
		Longitude:                -122.33,
		Accuracy:                 &acc,
		Timestamp:                1752566400,
		Outcome:                  "matched",
		Corroboration:            "corroborated",
		AlongShape:               120.5,
		DistanceToShape:          8.2,
		ScheduleDeviationSeconds: &dev,
	}

	got := insertRidePointParam("ride-1", pt)
	recovered := db.InsertRecoveredRidePointParams(got)

	assert.Equal(t, "ride-1", got.RideID)
	assert.Equal(t, 47.61, got.Latitude)
	assert.Equal(t, -122.33, got.Longitude)
	assert.Equal(t, pgtype.Float8{Float64: 4.5, Valid: true}, got.Accuracy)
	assert.False(t, got.Speed.Valid)
	assert.False(t, got.Bearing.Valid)
	assert.Equal(t, int64(1752566400), got.Timestamp)
	assert.Equal(t, "matched", got.Outcome)
	assert.Equal(t, "corroborated", got.Corroboration)
	assert.Equal(t, pgtype.Float8{Float64: 120.5, Valid: true}, got.AlongShape)
	assert.Equal(t, pgtype.Float8{Float64: 8.2, Valid: true}, got.DistanceToShape)
	assert.Equal(t, pgtype.Int4{Int32: -12, Valid: true}, got.ScheduleDeviationSeconds)
	assert.Equal(t, got.RideID, recovered.RideID)
	assert.Equal(t, got.ScheduleDeviationSeconds, recovered.ScheduleDeviationSeconds)
}

type fakeBatchResults struct {
	execErrs []error
	closeErr error
	closed   bool
}

func (f *fakeBatchResults) Exec(fn func(int, error)) {
	for i, err := range f.execErrs {
		fn(i, err)
	}
}

func (f *fakeBatchResults) Close() error {
	f.closed = true
	return f.closeErr
}

func TestExecBatchFirstErr(t *testing.T) {
	first := errors.New("first exec err")
	second := errors.New("second exec err")
	closeErr := errors.New("close err")

	t.Run("no errors still closes", func(t *testing.T) {
		f := &fakeBatchResults{execErrs: []error{nil, nil}}
		require.NoError(t, execBatchFirstErr(f))
		assert.True(t, f.closed)
	})

	t.Run("keeps first exec error ahead of later exec and close errors", func(t *testing.T) {
		f := &fakeBatchResults{execErrs: []error{nil, first, second}, closeErr: closeErr}
		assert.ErrorIs(t, execBatchFirstErr(f), first)
		assert.True(t, f.closed)
	})

	t.Run("surfaces close error when exec succeeds", func(t *testing.T) {
		f := &fakeBatchResults{execErrs: []error{nil}, closeErr: closeErr}
		assert.ErrorIs(t, execBatchFirstErr(f), closeErr)
		assert.True(t, f.closed)
	})
}

type fakeTripRows struct {
	pgx.Rows
	rows    []fakeTripRow
	idx     int
	scanErr error
	rowsErr error
}

type fakeTripRow struct {
	id           int64
	vehicleID    string
	vehicleLabel string
	userID       int64
	driverName   string
	routeID      string
	gtfsTripID   string
	startTime    time.Time
	endTime      pgtype.Timestamptz
	status       string
}

func (f *fakeTripRows) Next() bool {
	if f.idx >= len(f.rows) {
		return false
	}
	f.idx++
	return true
}

func (f *fakeTripRows) Scan(dest ...any) error {
	if f.scanErr != nil {
		return f.scanErr
	}
	r := f.rows[f.idx-1]
	*dest[0].(*int64) = r.id
	*dest[1].(*string) = r.vehicleID
	*dest[2].(*string) = r.vehicleLabel
	*dest[3].(*int64) = r.userID
	*dest[4].(*string) = r.driverName
	*dest[5].(*string) = r.routeID
	*dest[6].(*string) = r.gtfsTripID
	*dest[7].(*time.Time) = r.startTime
	*dest[8].(*pgtype.Timestamptz) = r.endTime
	*dest[9].(*string) = r.status
	return nil
}

func (f *fakeTripRows) Err() error { return f.rowsErr }

func TestScanTripSummaries(t *testing.T) {
	t0 := time.Unix(1752566400, 0).UTC()
	t1 := t0.Add(15 * time.Minute)

	t.Run("empty returns non-nil slice", func(t *testing.T) {
		got, err := scanTripSummaries(&fakeTripRows{})
		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	t.Run("scans rows and nullable end time", func(t *testing.T) {
		got, err := scanTripSummaries(&fakeTripRows{
			rows: []fakeTripRow{
				{1, "v1", "Bus 1", 7, "Ada", "R1", "GTFS1", t0, pgtype.Timestamptz{Time: t1, Valid: true}, "completed"},
				{2, "v2", "Bus 2", 8, "Bob", "R2", "GTFS2", t0, pgtype.Timestamptz{}, "active"},
			},
		})
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.NotNil(t, got[0].EndTime)
		assert.True(t, got[0].EndTime.Equal(t1))
		assert.Nil(t, got[1].EndTime)
		assert.Equal(t, "Ada", got[0].DriverName)
		assert.Equal(t, "active", got[1].Status)
	})

	t.Run("wraps scan error", func(t *testing.T) {
		scanErr := errors.New("bad column")
		_, err := scanTripSummaries(&fakeTripRows{
			rows:    []fakeTripRow{{id: 1}},
			scanErr: scanErr,
		})
		require.ErrorIs(t, err, scanErr)
		assert.Contains(t, err.Error(), "scan trip:")
	})

	t.Run("propagates rows err", func(t *testing.T) {
		rowsErr := errors.New("stream aborted")
		_, err := scanTripSummaries(&fakeTripRows{rowsErr: rowsErr})
		assert.ErrorIs(t, err, rowsErr)
	})
}
