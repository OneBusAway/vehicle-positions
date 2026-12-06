package storetest

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// InsertReportTrip stores a trip with the start and end given, as a driver
// starting and ending it then would have.
func InsertReportTrip(t *testing.T, store *store.Store, userID int64, vehicleID, routeID, gtfsTripID string, start time.Time, end *time.Time) int64 {
	t.Helper()
	status := "completed"
	if end == nil {
		status = "active"
	}
	var id int64
	err := store.Pool().QueryRow(context.Background(),
		`INSERT INTO trips (user_id, vehicle_id, route_id, gtfs_trip_id, start_time, end_time, status)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		userID, vehicleID, routeID, gtfsTripID, start, end, status).Scan(&id)
	require.NoError(t, err)
	return id
}

// StoreReportDay stores trips with their points, each received a second
// after the phone took it. A trip that has no end time ends a minute after
// its last point, or an hour after it started when it has none. It returns
// the id the database gave each trip, by the id it had.
func StoreReportDay(t *testing.T, store *store.Store, trips []model.TripSummary, trails map[int64][]model.LocationPoint) map[int64]int64 {
	t.Helper()
	ctx := context.Background()
	users := make(map[string]int64)
	ids := make(map[int64]int64, len(trips))
	for _, tr := range trips {
		if _, ok := users[tr.VehicleID]; !ok {
			users[tr.VehicleID] = SetupTripUser(t, store, tr.DriverName, tr.VehicleID+"@test.com", tr.VehicleID, tr.VehicleLabel)
		}
		points := trails[tr.ID]
		end := tr.StartTime.Add(time.Hour)
		switch {
		case tr.EndTime != nil:
			end = *tr.EndTime
		case len(points) > 0:
			end = time.Unix(points[len(points)-1].Timestamp, 0).Add(time.Minute)
		}
		id := InsertReportTrip(t, store, users[tr.VehicleID], tr.VehicleID, tr.RouteID, tr.GtfsTripID, tr.StartTime, &end)
		ids[tr.ID] = id

		batch := &pgx.Batch{}
		for _, p := range points {
			batch.Queue(`INSERT INTO location_points (vehicle_id, driver_id, trip_id, latitude, longitude, timestamp, received_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				tr.VehicleID, strconv.FormatInt(users[tr.VehicleID], 10), tr.GtfsTripID, p.Latitude, p.Longitude, p.Timestamp,
				time.Unix(p.Timestamp, 0).Add(time.Second))
		}
		require.NoError(t, store.Pool().SendBatch(ctx, batch).Close())

		stored, err := store.ListTripLocations(ctx, id)
		require.NoError(t, err)
		require.Len(t, stored, len(points), "trip %s's trail", tr.GtfsTripID)
	}
	return ids
}
