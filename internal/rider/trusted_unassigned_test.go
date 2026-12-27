package rider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestTrustedFeed_NewerUnassignedPositionRetiresPriorTrip(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	feed := feedBytes(t,
		onTrip("previous", "ending-bus", "T1", "20260902", now.Add(-time.Minute)),
		onTrip("unassigned", "ending-bus", "", "", now),
		onTrip("unchanged", "active-bus", "T2", "20260902", now),
		onTrip("earlier-unassigned", "active-bus", "", "", now.Add(-time.Minute)),
		onTrip("running", "other-bus", "T3", "20260902", now),
		onTrip("future-unassigned", "other-bus", "", "", now.Add(10*time.Minute)),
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
}
