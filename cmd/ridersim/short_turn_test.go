package main

import (
	"encoding/json"
	"math/rand"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRiderStopsAtShortTurnTerminus(t *testing.T) {
	trip, ok := fixtureIndex(t).Trip("T1")
	require.True(t, ok)
	// The scheduled interval runs from 200 to 700 metres on a 1 km shape.
	trip.StopTimes[0].AlongShape = 200
	trip.StopTimes[len(trip.StopTimes)-1].AlongShape = 700

	var got []position
	r := newFlushRun(t, func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "/positions") {
			var batch positionsRequest
			if assert.NoError(t, json.NewDecoder(req.Body).Decode(&batch)) {
				got = batch.Positions
			}
		}
		_, _ = w.Write([]byte(`{"state":"verified","accepted":1}`))
	})
	r.trip, r.buf, r.report = trip, nil, time.Hour
	r.cfg.interval, r.cfg.speed = time.Millisecond, 2_000_000
	reason, err := r.walk(t.Context())
	require.NoError(t, err)
	require.Equal(t, string(rider.EndArrived), reason)
	require.Len(t, got, 1)
	want := trip.Shape.PointAt(700)
	assert.InDelta(t, want.Lat, got[0].Latitude, 1e-7)
	assert.InDelta(t, want.Lon, got[0].Longitude, 1e-7)
	assert.InDelta(t, 500, r.along, 1)
}

func TestRiderTravelsClosedLoopWithCoincidentTerminalOffsets(t *testing.T) {
	loop, ok := fixtureIndex(t).Trip("T3")
	require.True(t, ok)
	trip := *loop
	first, last := loop.StopTimes[0], loop.StopTimes[len(loop.StopTimes)-1]
	require.Equal(t, first.StopID, last.StopID)
	require.Positive(t, trip.Shape.Length)
	// A schedule with no intermediate stops and no distance measures has
	// only the first call's projection as the hint for the final call.
	first.AlongShape = trip.Shape.Project(first.Pos, nil).AlongShape
	last.AlongShape = trip.Shape.Project(last.Pos, &first.AlongShape).AlongShape
	require.Zero(t, first.AlongShape)
	require.Equal(t, first.AlongShape, last.AlongShape)
	trip.StopTimes = []rider.StopTimeInfo{first, last}

	r := riderRun{trip: &trip, rng: rand.New(rand.NewSource(1)),
		cfg: &config{interval: time.Second, speed: trip.Shape.Length / 2}}
	now := time.Now()
	assert.False(t, r.advance(now, now.Add(time.Second)), "half a lap has not reached the final stop")
	assert.InDelta(t, trip.Shape.Length/2, r.along, 1e-6)
	require.Len(t, r.buf, 1)
	want := trip.Shape.PointAt(trip.Shape.Length / 2)
	assert.InDelta(t, want.Lat, r.buf[0].Latitude, 1e-7)
	assert.InDelta(t, want.Lon, r.buf[0].Longitude, 1e-7)
	assert.True(t, r.advance(now, now.Add(2*time.Second)), "one complete lap reaches the final stop")
	assert.InDelta(t, trip.Shape.Length, r.along, 1e-6)
}
