package rider

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/proto"
)

func TestTrustedFeed_NewerUnassignedPositionRetiresPriorTrip(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	nullIsland := vpEntity("null-island-unassigned", "", "", 0, 0, now)
	nullIsland.Vehicle.Vehicle.Id = proto.String("bad-fix-bus")
	outOfRange := vpEntity("oob-unassigned", "", "", 91, -122.33, now)
	outOfRange.Vehicle.Vehicle.Id = proto.String("oob-bus")
	nanPos := vpEntity("nan-unassigned", "", "", math.NaN(), -122.33, now)
	nanPos.Vehicle.Vehicle.Id = proto.String("nan-bus")

	feed := feedBytes(t,
		onTrip("previous", "ending-bus", "T1", "20260902", now.Add(-time.Minute)),
		onTrip("unassigned", "ending-bus", "", "", now),
		onTrip("unchanged", "active-bus", "T2", "20260902", now),
		onTrip("earlier-unassigned", "active-bus", "", "", now.Add(-time.Minute)),
		onTrip("running", "other-bus", "T3", "20260902", now),
		onTrip("future-unassigned", "other-bus", "", "", now.Add(10*time.Minute)),
		onTrip("null-island-trip", "bad-fix-bus", "T4", "20260902", now.Add(-time.Minute)),
		nullIsland,
		onTrip("oob-trip", "oob-bus", "T5", "20260902", now.Add(-time.Minute)),
		outOfRange,
		onTrip("nan-trip", "nan-bus", "T6", "20260902", now.Add(-time.Minute)),
		nanPos,
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(feed) }))
	t.Cleanup(srv.Close)
	f := NewTrustedFeed([]string{srv.URL}, srv.Client(), 5*time.Minute)
	f.Poll(context.Background())

	previous := TripKey{TripID: "T1", StartDate: "20260902"}
	assert.False(t, f.Covers(previous, now))
	_, ok := f.Lookup(previous, now)
	assert.False(t, ok)
	assert.True(t, f.Covers(TripKey{TripID: "T2", StartDate: "20260902"}, now))
	assert.True(t, f.Covers(TripKey{TripID: "T3", StartDate: "20260902"}, now))
	assert.False(t, f.Covers(TripKey{}, now))

	for _, key := range []TripKey{
		{TripID: "T4", StartDate: "20260902"},
		{TripID: "T5", StartDate: "20260902"},
		{TripID: "T6", StartDate: "20260902"},
	} {
		assert.True(t, f.Covers(key, now), "expected %v to stay covered", key.TripID)
		_, ok := f.Lookup(key, now)
		assert.True(t, ok, "expected %v lookup to succeed", key.TripID)
	}
}
