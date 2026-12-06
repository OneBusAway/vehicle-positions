// Package ridertest holds the GTFS test fixtures that the tests of more than
// one package share: the committed test feed as a rider.Index, edited copies of
// it, its trips, and positions along them. It is for tests only, the way
// net/http/httptest is for tests of HTTP handlers.
//
// The feed is read from ../rider/testdata/fixture.zip, relative to the package
// directory go test runs the calling test in, so the helpers work from any
// package directly under internal/.
package ridertest

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// CatalogNow is a Wednesday in the fixture's calendar, mid-morning Pacific.
var CatalogNow = time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC)

// FixtureMember is a GTFS file added to the fixture feed.
type FixtureMember struct{ Name, Body string }

// FixtureZipEdited returns the fixture feed with each member's body replaced
// by what edit returns for it, and with added appended. The committed fixture
// is left untouched, so cases that only one test needs do not have to live in
// it.
func FixtureZipEdited(t *testing.T, edit func(name string, body []byte) []byte, added ...FixtureMember) []byte {
	t.Helper()
	zr, err := zip.OpenReader("../rider/testdata/fixture.zip")
	require.NoError(t, err)
	defer zr.Close()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		r, err := f.Open()
		require.NoError(t, err)
		body, err := io.ReadAll(r)
		r.Close()
		require.NoError(t, err)
		w, err := zw.Create(f.Name)
		require.NoError(t, err)
		_, err = w.Write(edit(f.Name, body))
		require.NoError(t, err)
	}
	for _, m := range added {
		w, err := zw.Create(m.Name)
		require.NoError(t, err)
		_, err = w.Write([]byte(m.Body))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// FixtureIndexEdited builds an index over FixtureZipEdited's feed.
func FixtureIndexEdited(t *testing.T, edit func(name string, body []byte) []byte, added ...FixtureMember) *rider.Index {
	t.Helper()
	ix, err := rider.IndexFromBytes(FixtureZipEdited(t, edit, added...), "edited", CatalogNow)
	require.NoError(t, err)
	return ix
}

// LoadFixtureIndex is the committed test feed as it is, loaded now.
func LoadFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	ix, err := rider.LoadIndex(t.Context(), "../rider/testdata/fixture.zip", nil, time.Now())
	require.NoError(t, err)
	return ix
}

// PlainFixtureIndex is the committed test feed as it is, built at CatalogNow.
func PlainFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	return FixtureIndexEdited(t, func(_ string, body []byte) []byte { return body })
}

// LocatorFixtureIndex is the test feed with three trips added: T1S, a short
// turn on T1's shape that ends at ST2 halfway along it, T5, a second run of
// T3's loop, and T6, an out-and-back that runs up T1's street and back down
// the far side, 15 m east of it.
func LocatorFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	appendLines := func(body []byte, lines ...string) []byte {
		return []byte(string(body) + strings.Join(lines, "\n") + "\n")
	}
	return FixtureIndexEdited(t, func(name string, body []byte) []byte {
		switch name {
		case "trips.txt":
			return appendLines(body, "R1,WEEKDAY,T1S,S1,North,0", "R2,WEEKDAY,T5,S2,Loop,1", "R1,WEEKDAY,T6,S3,Out and back,0")
		case "shapes.txt":
			return appendLines(body,
				"S3,47.600000,-122.330000,1,0.000000",
				"S3,47.609000,-122.330000,2,1001.000000",
				"S3,47.609000,-122.329800,3,1016.000000",
				"S3,47.600000,-122.329800,4,2017.000000",
			)
		case "stops.txt":
			return appendLines(body, "RT2,Stop RT2,47.604500,-122.329800", "RT1,Stop RT1,47.600000,-122.329800")
		case "stop_times.txt":
			return appendLines(body,
				"T1S,11:00:00,11:00:00,ST1,1,0.000000",
				"T1S,11:05:00,11:05:00,ST2,2,500.000000",
				"T5,26:00:00,26:00:00,LP1,1,",
				"T5,26:10:00,26:10:00,LP2,2,",
				"T5,26:15:00,26:15:00,LP3,3,",
				"T5,26:20:00,26:20:00,LP1,4,",
				"T6,12:00:00,12:00:00,ST1,1,0.000000",
				"T6,12:05:00,12:05:00,ST2,2,500.000000",
				"T6,12:10:00,12:10:00,ST3,3,1001.000000",
				"T6,12:15:00,12:15:00,RT2,4,1516.500000",
				"T6,12:20:00,12:20:00,RT1,5,2017.000000",
			)
		}
		return body
	})
}

// MustTrip is trip id in ix, and fails the test if the feed has no such trip.
func MustTrip(t *testing.T, ix *rider.Index, id string) *rider.TripInfo {
	t.Helper()
	trip, ok := ix.Trip(id)
	require.True(t, ok, "fixture trip %s", id)
	return trip
}

// LoopClosingCorner is a fix at the terminal of T3's loop, 4 m north and 1 m
// east of it: nearer the opening pass (1 m) than the closing one (4 m), as
// GPS puts a bus pulling in at the end of the loop about half the time.
func LoopClosingCorner(t3 *rider.TripInfo) rider.LatLon {
	return rider.OffsetMetres(t3.Shape.Points[0], 4, 1)
}

// LoopOpeningCorner is a fix at the terminal of T3's loop, 1 m north and 4 m
// east of it: nearer the closing pass (1 m) than the opening one (4 m), as GPS
// puts a bus waiting to start the loop about half the time.
func LoopOpeningCorner(t3 *rider.TripInfo) rider.LatLon {
	return rider.OffsetMetres(t3.Shape.Points[0], 1, 4)
}

// t1Start is where T1's shape in the test feed starts. The shape runs due
// north from there for 1001 m.
var t1Start = rider.LatLon{Lat: 47.6, Lon: -122.33}

// AlongT1 is a fix north metres up T1's shape and east metres east of it.
// While north is within the shape's length, east is its distance from the
// shape, give or take the metre that OffsetMetres and the projection disagree
// by, so a distance used at a threshold stays a few metres clear of it.
func AlongT1(north, east float64) rider.LatLon {
	return rider.OffsetMetres(t1Start, north, east)
}
