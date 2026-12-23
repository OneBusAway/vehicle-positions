package model

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestLocationReport_TimestampSkewBoundary(t *testing.T) {
	// Validate() reads the clock again after this test does, and the second
	// can tick over in between. A tick moves the report one second further
	// into the past, so the accepted cases sit one second inside the window
	// and the rejected-ahead case two seconds outside it: at 301 s a tick
	// would put it right on the limit, and the limit is accepted.
	cases := []struct {
		name    string
		offset  int64
		wantErr string
	}{
		{name: "299 s ahead accepted", offset: 299},
		{name: "302 s ahead rejected", offset: 302, wantErr: "timestamp must be within 5 minutes of server time"},
		{name: "299 s behind accepted", offset: -299},
		{name: "301 s behind rejected", offset: -301, wantErr: "timestamp must be within 5 minutes of server time"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix() + tc.offset}
			err := loc.Validate()
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, tc.wantErr)
		})
	}
}

func TestLocationReportRejectsNonFiniteNumbers(t *testing.T) {
	base := func() LocationReport {
		return LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Timestamp: time.Now().Unix()}
	}

	cases := []struct {
		name   string
		mutate func(*LocationReport)
	}{
		{name: "latitude NaN", mutate: func(r *LocationReport) { r.Latitude = math.NaN() }},
		{name: "latitude infinity", mutate: func(r *LocationReport) { r.Latitude = math.Inf(1) }},
		{name: "longitude NaN", mutate: func(r *LocationReport) { r.Longitude = math.NaN() }},
		{name: "longitude infinity", mutate: func(r *LocationReport) { r.Longitude = math.Inf(1) }},
		{name: "bearing NaN", mutate: func(r *LocationReport) { r.Bearing = ptr(math.NaN()) }},
		{name: "bearing infinity", mutate: func(r *LocationReport) { r.Bearing = ptr(math.Inf(1)) }},
		{name: "speed NaN", mutate: func(r *LocationReport) { r.Speed = ptr(math.NaN()) }},
		{name: "speed infinity", mutate: func(r *LocationReport) { r.Speed = ptr(math.Inf(1)) }},
		{name: "accuracy NaN", mutate: func(r *LocationReport) { r.Accuracy = ptr(math.NaN()) }},
		{name: "accuracy infinity", mutate: func(r *LocationReport) { r.Accuracy = ptr(math.Inf(1)) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc := base()
			tc.mutate(&loc)
			assert.Error(t, loc.Validate())
		})
	}
}

func ptr(v float64) *float64 { return &v }

func TestLocationReport_RejectsNegativeAccuracy(t *testing.T) {
	now := time.Now().Unix()

	for _, acc := range []float64{-0.1, -1, -100} {
		loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Accuracy: ptr(acc), Timestamp: now}
		assert.EqualError(t, loc.Validate(), "accuracy must be non-negative")
		assert.EqualError(t, loc.ValidateWithin(MaxHistoryAge), "accuracy must be non-negative")
		assert.False(t, loc.TooCoarse())
	}

	loc := LocationReport{VehicleID: "bus-1", Latitude: 1, Longitude: 2, Accuracy: ptr(0), Timestamp: now}
	assert.NoError(t, loc.Validate())
	assert.NoError(t, loc.ValidateWithin(MaxHistoryAge))
}
