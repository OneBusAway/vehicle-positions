package alertingtest

import (
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/alerting"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/rider"
)

// OffRouteSettings are main's defaults, with the off-route distance that
// RIDER_MAX_SHAPE_DISTANCE defaults to.
var OffRouteSettings = alerting.AlertSettings{
	QuietAfter:       alertDefaults.QuietAfter,
	StoppedAfter:     alertDefaults.StoppedAfter,
	OffRouteDistance: alertDefaults.OffRouteDistance,
	OffRouteAfter:    alertDefaults.OffRouteAfter,
}

// RouteFix is a report from bus-7 at pos on GTFS trip tripID, on a run of it
// that started at AlertT0.
func RouteFix(tripID string, pos rider.LatLon, accuracy *float64) *model.LocationReport {
	return &model.LocationReport{VehicleID: "bus-7", TripID: tripID, RouteID: "R1", Latitude: pos.Lat, Longitude: pos.Lon, Accuracy: accuracy, TripStartedAt: AlertT0}
}

// OnRun is fix on the run of its trip that started at start.
func OnRun(fix *model.LocationReport, start time.Time) *model.LocationReport {
	fix.TripStartedAt = start
	return fix
}
