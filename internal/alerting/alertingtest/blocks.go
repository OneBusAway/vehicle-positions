package alertingtest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
	"github.com/OneBusAway/vehicle-positions/internal/rider/ridertest"
)

// NotStartedSettings are main's defaults.
var NotStartedSettings = alerting.AlertSettings{
	QuietAfter:       alertDefaults.QuietAfter,
	StoppedAfter:     alertDefaults.StoppedAfter,
	OffRouteDistance: alertDefaults.OffRouteDistance,
	OffRouteAfter:    alertDefaults.OffRouteAfter,
	NotStartedAfter:  alertDefaults.NotStartedAfter,
}

// FeedZone is the test feed's timezone.
var FeedZone, _ = time.LoadLocation("America/Los_Angeles")

// OnBlockDay is a time on Wednesday 18 November 2026, a weekday, in the test
// feed's timezone.
func OnBlockDay(h, m, s int) time.Time {
	return time.Date(2026, 11, 18, h, m, s, 0, FeedZone)
}

// BlockEdit chains the test feed's North trips into block B1 on weekdays: T1
// at 08:00, T7 at 08:30 and T8 at 09:10, each ten minutes long, with T2, which
// runs at 09:00 on Saturdays only, in the same block. T3 is on block B2, and
// T4 at 10:00 and T6 at 10:30 on none.
func BlockEdit(name string, body []byte) []byte {
	switch name {
	case "trips.txt":
		blocks := map[string]string{"T1": "B1", "T2": "B1", "T3": "B2"}
		lines := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
		lines[0] += ",block_id"
		for i := 1; i < len(lines); i++ {
			lines[i] += "," + blocks[strings.Split(lines[i], ",")[2]]
		}
		lines = append(lines, "R1,WEEKDAY,T7,S1,North,0,B1", "R1,WEEKDAY,T8,S1,North,0,B1", "R1,WEEKDAY,T6,S1,North,0,")
		return []byte(strings.Join(lines, "\n") + "\n")
	case "stop_times.txt":
		return []byte(strings.TrimRight(string(body), "\n") + "\n" +
			"T7,08:30:00,08:30:00,ST1,1,0.000000\nT7,08:40:00,08:40:00,ST3,2,1001.000000\n" +
			"T8,09:10:00,09:10:00,ST1,1,0.000000\nT8,09:20:00,09:20:00,ST3,2,1001.000000\n" +
			"T6,10:30:00,10:30:00,ST1,1,0.000000\nT6,10:40:00,10:40:00,ST3,2,1001.000000\n")
	}
	return body
}

// BlockFixtureIndex is the test feed with BlockEdit's blocks.
func BlockFixtureIndex(t *testing.T) *rider.Index {
	t.Helper()
	return ridertest.FixtureIndexEdited(t, BlockEdit)
}

// BlockRun is trip id, of GTFS trip gtfsTrip on vehicleID, started at start
// and ended at ended, or still running when ended is zero.
func BlockRun(id int64, vehicleID, gtfsTrip string, start, ended time.Time) model.TripSummary {
	trip := model.TripSummary{
		ID:           id,
		VehicleID:    vehicleID,
		VehicleLabel: "Van " + strings.TrimPrefix(vehicleID, "van-"),
		UserID:       3,
		DriverName:   "Achieng",
		RouteID:      "R1",
		GtfsTripID:   gtfsTrip,
		StartTime:    start,
		Status:       "active",
	}
	if !ended.IsZero() {
		trip.EndTime = &ended
		trip.Status = "completed"
	}
	return trip
}

// BlockTripsStore lists active trips as TripLister does, and the trips
// started in a window from Recent, noting the window it was asked for in From
// and To. Its own Err fails that read.
type BlockTripsStore struct {
	TripLister
	Recent   []model.TripSummary
	Err      error
	From, To time.Time
}

// ListTripsStartedBetween returns Recent, whatever the window, or Err.
func (s *BlockTripsStore) ListTripsStartedBetween(_ context.Context, from, to time.Time) ([]model.TripSummary, error) {
	s.From, s.To = from, to
	if s.Err != nil {
		return nil, s.Err
	}
	return s.Recent, nil
}
